// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

// Package api serves the read-only JSON API.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/series"
	"github.com/cicdteam/alertdesk/internal/silence"
	"github.com/cicdteam/alertdesk/internal/store"
)

// Reader is the storage the API reads from.
type Reader interface {
	Alerts(ctx context.Context, f store.Filter) (store.Page, error)
	Alert(ctx context.Context, id int64) (store.Alert, error)
	SourceStatuses(ctx context.Context) ([]store.SourceStatus, error)
	FiringCounts(ctx context.Context) ([]store.FiringCount, error)
	MutedCounts(ctx context.Context) ([]store.MutedCount, error)
	DashboardAlerts(ctx context.Context, known []string, cutoff time.Time) (fresh, chronic []store.Alert, truncated bool, err error)
	SnapshotOf(ctx context.Context, alertID int64) (store.SnapshotView, error)
	RequeueSnapshot(ctx context.Context, alertID int64) error
	ClusterStatuses(ctx context.Context) ([]store.ClusterStatus, error)
	AlertMetricsOf(ctx context.Context, alertID int64) (store.AlertMetrics, error)
	AlertResourcesOf(ctx context.Context, alertID int64) (store.AlertResources, error)
	SaveAlertResources(ctx context.Context, alertID int64, r store.AlertResources) error
	Rules(ctx context.Context, cluster string) ([]store.Rule, error)
	RuleSources(ctx context.Context) ([]store.RuleSource, error)
	BrokenRuleCount(ctx context.Context) (int, error)
	ResolvedCounts(ctx context.Context, since time.Time) (map[string]int, error)
	Noisy(ctx context.Context, since time.Time, limit int) ([]store.NoisyRow, error)
	Nearby(ctx context.Context, a store.Alert, from, to time.Time, limit int) ([]store.Alert, error)
	StartedByCluster(ctx context.Context, cluster string, from, to time.Time) (map[string]int, error)
	Earlier(ctx context.Context, a store.Alert, limit int) ([]store.Alert, error)
	EarlierStats(ctx context.Context, a store.Alert) (store.EarlierStats, error)
	StartsOf(ctx context.Context, cluster, alertname string, from, to time.Time) ([]time.Time, error)
	Firings(ctx context.Context, source, fingerprint string, before time.Time) ([]store.Alert, error)
	CountFirings(ctx context.Context, source, fingerprint string) (int, error)
}

// Deps are the non-storage dependencies of the API.
type Deps struct {
	Queriers map[string]series.Querier // by cluster
	Now      func() time.Time          // time.Now in production; nil means time.Now
	Logs     LogSource                 // nil: logs not configured

	Silences   SilenceClient // nil: silence routes are not registered
	MaxSilence time.Duration // longest silence a user may create
	Version    string        // of this build, for the UI
	// Repoll polls one source again after a silence change, so that
	// silenced_by does not wait for the next poll, and on a cluster refresh;
	// nil: none. It must bound its own run: the context it gets is detached
	// from the request.
	Repoll func(ctx context.Context, source string)
	// RepollWait bounds how long a silence change or a refresh waits for its
	// Repoll before answering; 0 means 2 s.
	RepollWait time.Duration
}

// Register adds GET /api/v1/alerts, /api/v1/alerts/{id}, /api/v1/sources and
// /api/v1/clusters, /api/v1/rules and /api/v1/alerts/{id}/graph, /api/v1/alerts/{id}/logs,
// /api/v1/alerts/{id}/resources, /api/v1/dashboard, /api/v1/alerts/{id}/context,
// /api/v1/resolve, /api/v1/settings,
// GET/POST /api/v1/alerts/{id}/snapshot and POST /api/v1/clusters/{cluster}/refresh.
// /api/v1/sources and /api/v1/clusters list every configured entry, including ones never seen.
func Register(mux *http.ServeMux, cfg *config.Config, r Reader, d Deps) {
	if d.Now == nil {
		d.Now = time.Now
	}
	r = excluding(cfg, r)
	heavy := make(slots, heavyAnswers)
	mux.HandleFunc("GET /api/v1/alerts", heavy.limit(listAlerts(cfg, r)))
	mux.HandleFunc("GET /api/v1/alerts/{id}", getAlert(r))
	mux.HandleFunc("GET /api/v1/sources", listSources(cfg, r, d.Now))
	mux.HandleFunc("GET /api/v1/alerts/{id}/snapshot", getSnapshot(r))
	mux.HandleFunc("POST /api/v1/alerts/{id}/snapshot", requeueSnapshot(r))
	mux.HandleFunc("GET /api/v1/clusters", listClusters(cfg, r))
	mux.HandleFunc("GET /api/v1/alerts/{id}/graph", newGraphHandler(cfg, r, d))
	mux.HandleFunc("GET /api/v1/rules", listRules(cfg, r))
	mux.HandleFunc("GET /api/v1/alerts/{id}/logs", newLogsHandler(cfg, r, d))
	mux.HandleFunc("GET /api/v1/alerts/{id}/resources", newResourcesHandler(cfg, r, d))
	mux.HandleFunc("GET /api/v1/dashboard", heavy.limit(getDashboard(cfg, r, d)))
	mux.HandleFunc("POST /api/v1/clusters/{cluster}/refresh", refreshCluster(cfg, d))
	mux.HandleFunc("GET /api/v1/alerts/{id}/context", getContext(cfg, r, d))
	mux.HandleFunc("GET /api/v1/resolve", resolveLink(cfg, r, d, heavy))
	mux.HandleFunc("GET /api/v1/settings", getSettings(cfg, d.MaxSilence, d.Version))
	if d.Silences != nil {
		registerSilences(mux, cfg, r, d)
	}
}

// getSettings answers with the configuration a client needs: to bucket and
// rank severities (config.Load never leaves severity_order empty), the
// alertnames ingest never stores, whose rules have no feed to link to, the
// containers whose alerts are about something else than their own pod, the
// labels that name an app, to tell what a silence is about, the longest
// silence, to tell which can be extended, and the version of this build.
func getSettings(cfg *config.Config, maxSilence time.Duration, version string) http.HandlerFunc {
	unstored := unstoredAlertnames(cfg)
	return func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"app_labels":          append([]string{}, cfg.AppLabels...),
			"max_silence":         shortDuration(maxSilence),
			"reporter_containers": append([]string{}, cfg.Snapshot.ReporterContainers...),
			"severity_order":      cfg.SeverityOrder,
			"unstored_alertnames": unstored,
			"version":             version,
		})
	}
}

// unstoredAlertnames are the alertnames ingest never stores: [], never null,
// when it drops nothing.
func unstoredAlertnames(cfg *config.Config) []string {
	unstored := make([]string, 0, len(cfg.IgnoreAlertnames)+1)
	unstored = append(unstored, cfg.IgnoreAlertnames...)
	if cfg.HeartbeatOn() && !slices.Contains(unstored, cfg.HeartbeatAlertname) {
		unstored = append(unstored, cfg.HeartbeatAlertname)
	}
	return unstored
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	// Encode writes nothing of a value JSON cannot hold, so the status waits
	// for the first byte: that is an error and not an empty 200. Unlike
	// Marshal it makes no second copy of the body.
	b := lateStatus{w: w, code: code}
	err := json.NewEncoder(&b).Encode(v)
	switch {
	case err == nil:
	case b.sent:
		slog.Error("writing response", "err", err)
	default:
		slog.Error("encoding response", "err", err)
		b.code = http.StatusInternalServerError
		_, _ = b.Write([]byte(`{"error":"internal error"}` + "\n"))
	}
}

// lateStatus sends the status code with the first bytes of the body.
type lateStatus struct {
	w    http.ResponseWriter
	code int
	sent bool
}

func (b *lateStatus) Write(p []byte) (int, error) {
	if !b.sent {
		b.sent = true
		b.w.WriteHeader(b.code)
	}
	return b.w.Write(p)
}

func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

// internalError logs err and answers with a fixed message: DB text never leaves.
func internalError(w http.ResponseWriter, r *http.Request, err error) {
	slog.Error("serving request", "path", r.URL.Path, "err", err)
	writeError(w, http.StatusInternalServerError, "internal error")
}

func listAlerts(cfg *config.Config, rd Reader) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f, msg := parseFilter(r, time.Now())
		if msg != "" {
			writeError(w, http.StatusBadRequest, msg)
			return
		}
		f.KnownSeverities = cfg.SeverityOrder
		page, err := rd.Alerts(r.Context(), f)
		if errors.Is(err, store.ErrBadCursor) {
			writeError(w, http.StatusBadRequest, "invalid cursor")
			return
		}
		if err != nil {
			internalError(w, r, err)
			return
		}
		if page.Items == nil {
			page.Items = []store.Alert{}
		}
		for i := range page.Items {
			a := &page.Items[i]
			a.Deployment = silence.Deployment(cfg, a.Labels, a.Hint)
		}
		if err := writePage(w, page); err != nil {
			internalError(w, r, err) // starts the built answer over
		}
	}
}

// writePage writes what writeJSON would, alert by alert, and drops each one
// once written: with thousands of firing alerts the JSON takes as much memory
// as the rows. After an error w holds a part of the page.
func writePage(w http.ResponseWriter, page store.Page) error {
	w.Header().Set("Content-Type", "application/json")
	items := page.Items
	page.Items = []store.Alert{}
	rest, err := json.Marshal(page)
	if err != nil {
		return fmt.Errorf("encoding the page: %w", err)
	}
	const open = `{"items":[`
	if _, err := w.Write(rest[:len(open)]); err != nil {
		return err
	}
	for i := range items {
		b, err := json.Marshal(&items[i])
		if err != nil {
			return fmt.Errorf("encoding alert %d: %w", items[i].ID, err)
		}
		items[i] = store.Alert{}
		if i < len(items)-1 {
			b = append(b, ',')
		}
		if _, err := w.Write(b); err != nil {
			return err
		}
	}
	_, err = w.Write(append(rest[len(open):], '\n'))
	return err
}

// parseFilter builds the filter from the query; msg is non-empty on bad input.
// With no time parameter at all the active window starts 24 hours before now
// and stays open at the end, so a firing alert that starts ahead of the
// clock is still listed. If only one of from/to is given the other bound
// stays open (zero).
func parseFilter(r *http.Request, now time.Time) (f store.Filter, msg string) {
	q := r.URL.Query()
	f = store.Filter{
		Source: q.Get("source"), Cluster: q.Get("cluster"), Alertname: q.Get("alertname"), App: q.Get("app"),
		Fingerprint: q.Get("fingerprint"), Status: store.Status(q.Get("status")), Cursor: q.Get("cursor"),
	}
	if f.Status != "" && f.Status != store.StatusFiring && f.Status != store.StatusResolved {
		return f, "invalid status"
	}
	if f.Fingerprint != "" && !store.ValidFingerprint(f.Fingerprint) {
		return f, "invalid fingerprint"
	}
	if msg := parseSearch(q, &f); msg != "" {
		return f, msg
	}
	if msg := parseTimes(q, &f); msg != "" {
		return f, msg
	}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return f, "invalid limit"
		}
		f.Limit = n
	}
	if f.From.IsZero() && f.To.IsZero() && f.StartedFrom.IsZero() && f.StartedTo.IsZero() {
		f.From = now.Add(-24 * time.Hour)
	}
	return f, ""
}

const (
	maxQuery    = 200 // bytes of q
	maxLabels   = 64  // label.<name> parameters
	maxSilences = 2   // silence parameters: the two of a deployment
)

var labelName = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

// parseSearch fills the feed's search filters: severity, node, q, inhibited,
// silenced (firing silenced alerts are hidden unless it is include), silence
// (the firing alerts these mute, so none of them is hidden) and
// label.<name>=<value> (each name given once).
func parseSearch(q url.Values, f *store.Filter) string {
	f.Severities, f.Node, f.Query = q["severity"], q.Get("node"), q.Get("q")
	if len(f.Query) > maxQuery {
		return "q is too long"
	}
	switch q.Get("inhibited") {
	case "":
	case "include":
		f.IncludeInhibited = true
	default:
		return "invalid inhibited, want include"
	}
	switch q.Get("silenced") {
	case "":
		f.HideSilenced = true
	case "include":
	default:
		return "invalid silenced, want include"
	}
	if f.SilencedBy = q["silence"]; len(f.SilencedBy) > 0 {
		if len(f.SilencedBy) > maxSilences || slices.ContainsFunc(f.SilencedBy, func(id string) bool { return !silence.ValidID(id) }) {
			return "invalid silence, want at most two ids"
		}
		f.HideSilenced = false
	}
	var msg string
	f.Labels, msg = parseLabels(q)
	return msg
}

// parseLabels returns the label.<name>=<value> parameters, each name given
// once, as name -> value (nil when none); msg is non-empty on bad input.
func parseLabels(q url.Values) (labels map[string]string, msg string) {
	for k, vs := range q {
		name, ok := strings.CutPrefix(k, "label.")
		if !ok {
			continue
		}
		if !labelName.MatchString(name) || len(vs) > 1 {
			return nil, "invalid label parameter"
		}
		if len(labels) == maxLabels {
			return nil, "too many label parameters"
		}
		if labels == nil {
			labels = map[string]string{}
		}
		labels[name] = vs[0]
	}
	return labels, ""
}

func getAlert(rd Reader) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid id")
			return
		}
		a, err := rd.Alert(r.Context(), id)
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not found")
			return
		}
		if err != nil {
			internalError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, a)
	}
}

func parseTimes(q url.Values, f *store.Filter) string {
	for _, p := range []struct {
		name string
		dst  *time.Time
	}{{"from", &f.From}, {"to", &f.To}, {"started_from", &f.StartedFrom}, {"started_to", &f.StartedTo}} {
		v := q.Get(p.name)
		if v == "" {
			continue
		}
		t, err := time.Parse(time.RFC3339Nano, v)
		if err != nil {
			return "invalid " + p.name + ", want RFC 3339"
		}
		*p.dst = t
	}
	if !f.From.IsZero() && !f.To.IsZero() && f.From.After(f.To) {
		return "from is after to"
	}
	if !f.StartedFrom.IsZero() && !f.StartedTo.IsZero() && f.StartedFrom.After(f.StartedTo) {
		return "started_from is after started_to"
	}
	return ""
}

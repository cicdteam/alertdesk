// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cicdteam/alertdesk/internal/auth"
	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/screens"
	"github.com/cicdteam/alertdesk/internal/silence"
	"github.com/cicdteam/alertdesk/internal/store"
)

const (
	maxSilenceBody  = 64 << 10
	defaultDuration = time.Hour
	previewAlerts   = 20
	ruleDisabledAge = 30 * 24 * time.Hour
)

// SilenceClient is the Alertmanager side of the silence API.
type SilenceClient interface {
	Create(ctx context.Context, source string, s silence.Silence) (string, error)
	Expire(ctx context.Context, source, id string) error
	List(ctx context.Context, source string) ([]silence.Silence, error)
	Matching(ctx context.Context, source string, ms []silence.Matcher) (alerts []map[string]string, unanswered int, err error)
}

type silenceAPI struct {
	cfg *config.Config
	rd  Reader
	d   Deps
}

func registerSilences(mux *http.ServeMux, cfg *config.Config, rd Reader, d Deps) {
	a := &silenceAPI{cfg: cfg, rd: rd, d: d}
	mux.HandleFunc("GET /api/v1/alerts/{id}/silence", a.presets)
	mux.HandleFunc("POST /api/v1/silences/preview", a.preview)
	mux.HandleFunc("POST /api/v1/silences", a.create)
	mux.HandleFunc("GET /api/v1/silences", a.list)
	mux.HandleFunc("DELETE /api/v1/silences/{source}/{id}", a.expire)
}

func (a *silenceAPI) source(name string) (config.Source, bool) {
	i := slices.IndexFunc(a.cfg.Sources, func(s config.Source) bool { return s.Name == name })
	if i < 0 {
		return config.Source{}, false
	}
	return a.cfg.Sources[i], true
}

// silenceError answers for an error from the silence client.
func silenceError(w http.ResponseWriter, r *http.Request, err error) {
	var am *silence.AMError
	switch {
	case errors.Is(err, silence.ErrUnknownSource):
		writeError(w, http.StatusBadRequest, "unknown source")
	case errors.As(err, &am):
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "alertmanager", "detail": am.Msg})
	case errors.Is(err, silence.ErrUnavailable):
		writeError(w, http.StatusServiceUnavailable, "alertmanager_unavailable")
	case errors.Is(err, silence.ErrNotFound):
		writeError(w, http.StatusNotFound, "not found")
	default:
		internalError(w, r, err)
	}
}

func (a *silenceAPI) presets(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	al, err := a.rd.Alert(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	if err != nil {
		internalError(w, r, err)
		return
	}
	src, ok := a.source(al.Source)
	if !ok {
		writeError(w, http.StatusBadRequest, "unknown source")
		return
	}
	ps := silence.Presets(al.Labels, src, a.cfg.AppLabels, silence.Deployment(a.cfg, al.Labels, al.Hint))
	if ps == nil {
		ps = []silence.Preset{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"source": al.Source, "presets": ps,
		"default_duration": shortDuration(defaultDuration), "max_duration": shortDuration(a.d.MaxSilence),
	})
}

type silenceRequest struct {
	Source    string            `json:"source"`
	ID        string            `json:"id"`
	Matchers  []silence.Matcher `json:"matchers"`
	Duration  string            `json:"duration"`
	EndsAt    time.Time         `json:"ends_at"`
	Comment   string            `json:"comment"`
	Confirmed []string          `json:"confirmed"` // the confirm_reasons the user has agreed to
}

// decode reads the capped body into v; it answers 400 and returns false on failure.
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxSilenceBody)).Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return false
	}
	return true
}

func (a *silenceAPI) preview(w http.ResponseWriter, r *http.Request) {
	var req silenceRequest
	if !decode(w, r, &req) {
		return
	}
	src, ok := a.source(req.Source)
	if !ok {
		writeError(w, http.StatusBadRequest, "unknown source")
		return
	}
	if err := silence.Validate(req.Matchers); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	got, unanswered, err := a.d.Silences.Matching(r.Context(), src.Name, req.Matchers)
	if err != nil {
		silenceError(w, r, err)
		return
	}
	first := got[:min(len(got), previewAlerts)]
	if first == nil {
		first = []map[string]string{}
	}
	reasons := silence.ConfirmReasons(req.Matchers, len(got), src)
	if reasons == nil {
		reasons = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"matched": len(got), "unanswered_peers": unanswered, "alerts": first, "confirm_reasons": reasons,
	})
}

func (a *silenceAPI) create(w http.ResponseWriter, r *http.Request) {
	var req silenceRequest
	if !decode(w, r, &req) {
		return
	}
	user, ok := auth.UserFrom(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}
	action, attrs := createAudit(user.Login, req)
	if !user.CanSilence {
		forbidden(w, action, attrs...)
		return
	}
	src, ok := a.source(req.Source)
	if !ok {
		writeError(w, http.StatusBadRequest, "unknown source")
		return
	}
	if req.ID != "" && !silence.ValidID(req.ID) {
		writeError(w, http.StatusBadRequest, "invalid silence id")
		return
	}
	now := a.d.Now()
	end, msg := endTime(req, now)
	if msg == "" {
		if err := silence.ValidateRequest(req.Matchers, req.Comment, end.Sub(now), a.d.MaxSilence); err != nil {
			msg = err.Error()
		}
	}
	if msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	// The matched count comes from Alertmanager, never from the client.
	got, unanswered, err := a.d.Silences.Matching(r.Context(), src.Name, req.Matchers)
	if err != nil {
		silenceError(w, r, err)
		return
	}
	reasons := silence.ConfirmReasons(req.Matchers, len(got), src)
	if slices.ContainsFunc(reasons, func(r string) bool { return !slices.Contains(req.Confirmed, r) }) {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "confirm_required", "confirm_reasons": reasons, "unanswered_peers": unanswered,
		})
		return
	}
	// A browser that goes away must not cancel a write on its way to
	// Alertmanager; each peer still has its own timeout.
	// Alertmanager makes a start in the past its own now: with that of a clock
	// ahead of it the silence would be pending.
	id, err := a.d.Silences.Create(context.WithoutCancel(r.Context()), src.Name, silence.Silence{
		ID: req.ID, Matchers: req.Matchers, StartsAt: now.Add(-time.Hour), EndsAt: end,
		CreatedBy: user.Login, Comment: strings.TrimSpace(req.Comment),
	})
	attrs = append(attrs, "id", id, "ends_at", end.UTC().Format(time.RFC3339))
	slog.Info(action, append(attrs, auditResult(err)...)...)
	if err != nil {
		createError(w, r, err)
		return
	}
	repoll(r, a.d, src.Name)
	writeJSON(w, http.StatusCreated, map[string]string{"id": id})
}

// createAudit is the message and the first attributes of the audit line of
// a create or update.
func createAudit(user string, req silenceRequest) (action string, attrs []any) {
	attrs = []any{
		"user", user, "source", req.Source,
		"matchers", matcherStrings(req.Matchers), "comment", strings.TrimSpace(req.Comment),
	}
	if req.ID == "" {
		return "silence created", attrs
	}
	// Alertmanager may expire the old silence and return a new id.
	return "silence updated", append(attrs, "replaces", req.ID)
}

// forbidden refuses a write to a user without the right to silence, with
// the audit line of the attempt.
func forbidden(w http.ResponseWriter, action string, attrs ...any) {
	slog.Info(action, append(attrs, "result", "forbidden")...)
	writeError(w, http.StatusForbidden, "silence_forbidden")
}

// createError answers for a failed create or update. A 503 says the silence
// may exist, since the write may have reached a peer: the user checks before
// trying again.
func createError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, silence.ErrUnavailable) {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "alertmanager_unavailable", "may_exist": true})
		return
	}
	silenceError(w, r, err)
}

// repoll polls the sources again in parallel, detached from the request, so
// that the reload the browser makes after the answer shows what Alertmanager
// has now. It waits for the polls up to RepollWait, so a slow Alertmanager
// delays the answer no longer; the polls then finish in the background.
func repoll(r *http.Request, d Deps, sources ...string) {
	if d.Repoll == nil {
		return
	}
	ctx := context.WithoutCancel(r.Context())
	var wg sync.WaitGroup
	for _, s := range sources {
		wg.Go(func() { d.Repoll(ctx, s) })
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	wait := d.RepollWait
	if wait == 0 {
		wait = 2 * time.Second
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
	}
}

// auditResult is the outcome of a silence write for its audit line. It is
// unknown when no peer gave a usable answer: the write may still have happened.
func auditResult(err error) []any {
	switch {
	case err == nil:
		return []any{"result", "ok"}
	case errors.Is(err, silence.ErrUnavailable):
		return []any{"result", "unknown", "err", err}
	}
	return []any{"result", "failed", "err", err}
}

// endTime returns the end of the silence; msg is non-empty on bad input.
func endTime(req silenceRequest, now time.Time) (end time.Time, msg string) {
	switch {
	case req.Duration != "" && !req.EndsAt.IsZero():
		return end, "give either duration or ends_at, not both"
	case req.Duration != "":
		d, err := time.ParseDuration(req.Duration)
		if err != nil {
			return end, "invalid duration"
		}
		return now.Add(d), ""
	case !req.EndsAt.IsZero():
		return req.EndsAt, ""
	}
	return end, "need duration or ends_at"
}

// matcherStrings formats matchers the way Alertmanager prints them.
func matcherStrings(ms []silence.Matcher) []string {
	out := make([]string, len(ms))
	for i, m := range ms {
		op := "="
		switch {
		case m.IsRegex && m.IsEqual:
			op = "=~"
		case m.IsRegex:
			op = "!~"
		case !m.IsEqual:
			op = "!="
		}
		out[i] = m.Name + op + strconv.Quote(m.Value)
	}
	return out
}

type silenceItem struct {
	silence.Silence
	Cluster      string `json:"cluster,omitempty"` // "": of several of its source
	RuleDisabled bool   `json:"rule_disabled,omitempty"`
	PairID       string `json:"pair_id,omitempty"` // of the other of the two silences of a deployment
	Muted        *int   `json:"muted,omitempty"`   // firing alerts it mutes, a pair together; nil: not known
}

type sourceError struct {
	Source string `json:"source"`
	Error  string `json:"error"`
	Detail string `json:"detail,omitempty"`
}

func (a *silenceAPI) list(w http.ResponseWriter, r *http.Request) {
	var names []string
	if s := r.URL.Query().Get("source"); s != "" {
		if _, ok := a.source(s); !ok {
			writeError(w, http.StatusBadRequest, "unknown source")
			return
		}
		names = []string{s}
	} else {
		for _, s := range a.cfg.Sources {
			names = append(names, s.Name)
		}
	}
	lists := make([][]silence.Silence, len(names))
	errs := make([]error, len(names))
	var wg sync.WaitGroup
	for i, n := range names {
		wg.Go(func() { lists[i], errs[i] = a.d.Silences.List(r.Context(), n) })
	}
	wg.Wait()

	polled, counts := a.mutedNow(r.Context())
	items := []silenceItem{}
	failed := []sourceError{}
	for i, n := range names {
		if err := errs[i]; err != nil {
			failed = append(failed, listError(n, err))
			continue
		}
		src, _ := a.source(n)
		pairs := silence.Pairs(lists[i], src)
		for _, s := range lists[i] {
			both := []silence.Silence{s}
			if j := slices.IndexFunc(lists[i], func(o silence.Silence) bool { return o.ID == pairs[s.ID] }); j >= 0 {
				both = append(both, lists[i][j])
			}
			items = append(items, silenceItem{
				Silence: s, Cluster: silence.Cluster(s.Matchers, src),
				RuleDisabled: s.EndsAt.Sub(s.StartsAt) > ruleDisabledAge, PairID: pairs[s.ID],
				Muted: a.muted(src, both, polled[n], counts),
			})
		}
	}
	slices.SortStableFunc(items, func(x, y silenceItem) int { return x.EndsAt.Compare(y.EndsAt) })
	writeJSON(w, http.StatusOK, map[string]any{"silences": items, "errors": failed})
}

// mutedNow reads what muted needs: the last good poll by source and the counts
// of the muted alerts. Without the database both are empty: no source was
// polled then, as far as muted can tell.
func (a *silenceAPI) mutedNow(ctx context.Context) (polled map[string]time.Time, counts []store.MutedCount) {
	// The statuses first: the counts are then of these polls or of later ones.
	statuses, err := a.rd.SourceStatuses(ctx)
	if err == nil {
		counts, err = a.rd.MutedCounts(ctx)
	}
	if err != nil {
		slog.Error("counting muted alerts", "err", err)
		return nil, nil
	}
	polled = make(map[string]time.Time, len(statuses))
	for _, st := range statuses {
		polled[st.Source] = st.LastPollOKAt
	}
	return polled, counts
}

// muted is how many alerts of src, last polled at polled, the silences ss mute
// together, each alert once; nil when alertdesk does not know.
func (a *silenceAPI) muted(src config.Source, ss []silence.Silence, polled time.Time, counts []store.MutedCount) *int {
	if screens.Stale(a.cfg, a.d.Now(), polled) {
		return nil
	}
	n := 0
	for _, c := range counts {
		if c.Source == src.Name && slices.ContainsFunc(ss, func(s silence.Silence) bool { return slices.Contains(c.SilencedBy, s.ID) }) {
			n += c.N
		}
	}
	for _, s := range ss {
		if s.State != "active" || polled.Before(s.StartsAt) {
			return nil
		}
		// A poll is recorded at its end, up to a poll_interval after it read the
		// alerts: one that read them before s began finds nothing muted by s.
		if n == 0 && (polled.Before(s.StartsAt.Add(a.cfg.PollInterval)) || a.mayMuteUnstored(s.Matchers, src)) {
			return nil
		}
	}
	return &n
}

// mayMuteUnstored reports whether a silence of src with matchers ms may mute
// alerts that alertdesk does not store, so that none stored does not mean none:
// src is read only in part, or an alertname that ingest drops passes ms.
// ponytail: the other labels of dropped alerts are not known; a silence that
// names no alertname but needs a label other than the cluster counts as not
// theirs.
func (a *silenceAPI) mayMuteUnstored(ms []silence.Matcher, src config.Source) bool {
	if src.Receiver != "" {
		return true
	}
	dropped := unstoredAlertnames(a.cfg)
	named, needsLabel := false, false
	for _, m := range ms {
		if m.Name == "alertname" {
			named = true
			dropped = slices.DeleteFunc(dropped, func(name string) bool { return !m.Matches(name) })
		} else if !slices.Contains(src.ClusterLabels, m.Name) && !m.Matches("") {
			needsLabel = true
		}
	}
	return len(dropped) > 0 && (named || !needsLabel)
}

// listError describes a failed source without any raw error text.
func listError(source string, err error) sourceError {
	var am *silence.AMError
	switch {
	case errors.As(err, &am):
		return sourceError{Source: source, Error: "alertmanager", Detail: am.Msg}
	case errors.Is(err, silence.ErrUnavailable):
		return sourceError{Source: source, Error: "alertmanager_unavailable"}
	}
	slog.Error("listing silences", "source", source, "err", err)
	return sourceError{Source: source, Error: "internal error"}
}

func (a *silenceAPI) expire(w http.ResponseWriter, r *http.Request) {
	user, ok := auth.UserFrom(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}
	src, id := r.PathValue("source"), r.PathValue("id")
	if !user.CanSilence {
		forbidden(w, "silence expired", "user", user.Login, "source", src, "id", id)
		return
	}
	if _, ok := a.source(src); !ok {
		writeError(w, http.StatusBadRequest, "unknown source")
		return
	}
	if !silence.ValidID(id) {
		writeError(w, http.StatusBadRequest, "invalid silence id")
		return
	}
	err := a.d.Silences.Expire(context.WithoutCancel(r.Context()), src, id)
	slog.Info("silence expired", append([]any{"user", user.Login, "source", src, "id", id}, auditResult(err)...)...)
	if err != nil {
		silenceError(w, r, err)
		return
	}
	repoll(r, a.d, src)
	w.WriteHeader(http.StatusNoContent)
}

// shortDuration formats d as 1h or 1h30m rather than 1h0m0s.
func shortDuration(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = s[:len(s)-2]
	}
	if strings.HasSuffix(s, "h0m") {
		s = s[:len(s)-2]
	}
	return s
}

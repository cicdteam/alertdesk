// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	commoncfg "github.com/prometheus/common/config"

	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/store"
)

const (
	pollTimeout  = 10 * time.Second
	pollMaxBody  = 64 << 20
	alertsAPIv2  = "/api/v2/alerts"
	errTextLimit = 500
	// maxLostRounds is after how many scheduled rounds in a row that reached no
	// source a leader term ends.
	maxLostRounds = 3
)

// PollStore is satisfied by *store.Store.
type PollStore interface {
	AlertWriter
	Now(ctx context.Context) (time.Time, error)
	ResolveStale(ctx context.Context, source string, cutoff time.Time) (int64, error)
	ResolveByRules(ctx context.Context, source string, pollStart time.Time) (int64, error)
	ResolveRemovedSources(ctx context.Context, keep []string, cutoff time.Time) (int64, error)
	RecordPoll(ctx context.Context, source string, pollErr string) error
}

// Poller reads every Alertmanager peer of every source and reconciles the store.
type Poller struct {
	cfg     *config.Config
	store   PollStore
	m       *Metrics
	clients map[string]*http.Client
	repolls map[string]repoll

	// cleanSince holds, per source, the database time at which its current
	// streak of scheduled polls that every peer answered began.
	// ponytail: in memory, so it starts over with each leader term, which only
	// delays closing by one poll_grace; a table if that delay ever matters.
	mu         sync.Mutex
	cleanSince map[string]time.Time
}

// repoll merges the re-polls of one source: one runs and one more waits;
// a request while one waits is dropped, since the waiting one starts after it.
type repoll struct {
	src             config.Source
	queued, running chan struct{} // capacity 1 each
}

// NewPoller builds one HTTP client per source from its http_config.
func NewPoller(cfg *config.Config, s PollStore, m *Metrics) (*Poller, error) {
	p := &Poller{
		cfg: cfg, store: s, m: m,
		clients: make(map[string]*http.Client, len(cfg.Sources)),
		repolls: make(map[string]repoll, len(cfg.Sources)),

		cleanSince: make(map[string]time.Time, len(cfg.Sources)),
	}
	for _, src := range cfg.Sources {
		p.repolls[src.Name] = repoll{src: src, queued: make(chan struct{}, 1), running: make(chan struct{}, 1)}
		c, err := commoncfg.NewClientFromConfig(src.HTTPConfig, "alertdesk")
		if err != nil {
			return nil, fmt.Errorf("building HTTP client for source %q: %w", src.Name, err)
		}
		c.Timeout = pollTimeout
		p.clients[src.Name] = c
	}
	return p, nil
}

// SourceNames returns the names of the configured sources.
func (p *Poller) SourceNames() []string {
	names := make([]string, len(p.cfg.Sources))
	for i, s := range p.cfg.Sources {
		names[i] = s.Name
	}
	return names
}

// Run calls PollOnce every cfg.PollInterval until ctx is done, or until
// maxLostRounds rounds in a row reached none of the sources: another replica
// may reach them. Each call is a leader term: the clean streaks start over,
// since this replica did not watch the sources while another led.
func (p *Poller) Run(ctx context.Context) {
	p.mu.Lock()
	clear(p.cleanSince)
	p.mu.Unlock()
	t := time.NewTicker(p.cfg.PollInterval)
	defer t.Stop()
	lost := 0
	for {
		lost++
		if p.PollOnce(ctx) || len(p.cfg.Sources) == 0 {
			lost = 0
		}
		if lost == maxLostRounds && ctx.Err() == nil { // a round that ctx broke off tells nothing
			slog.Warn("giving up the lead: no source could be reached, another replica may reach them", "rounds", lost)
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// PollOnce resolves long-unseen rows of removed sources, then polls all
// sources in parallel; one failing source does not affect the others. It
// reports whether any source was reached, as pollSource tells.
func (p *Poller) PollOnce(ctx context.Context) bool {
	// The grace period keeps a rolling deploy that adds a source from
	// resolving the new source's rows on a leader still running the old config.
	now, err := p.store.Now(ctx)
	if err == nil {
		_, err = p.store.ResolveRemovedSources(ctx, p.SourceNames(), now.Add(-p.cfg.PollGrace))
	}
	if err != nil && ctx.Err() == nil {
		slog.Error("resolving removed sources", "err", err)
	}
	var wg sync.WaitGroup
	var reached atomic.Bool
	for _, src := range p.cfg.Sources {
		wg.Go(func() {
			if p.pollSource(ctx, src, true) {
				reached.Store(true)
			}
		})
	}
	wg.Wait()
	return reached.Load()
}

// PollSource polls the one source named source as PollOnce polls each; an
// unknown name does nothing. Any replica may run it after a silence change:
// its upsert is as idempotent as the webhook's. Once every peer answered it
// closes the absent rows that the stored rule state confirms gone (the rules
// data is in Postgres), but never by poll_grace, since a replica that does not
// lead polls too seldom to vouch for the source in between. It bounds itself
// to one poll interval. Calls for one source are merged: one runs, one more
// waits for it, and a call while one waits returns at once. A failure is
// logged and counted, not recorded: on a replica that is not the leader it
// would mark the source failed until the leader's next poll.
func (p *Poller) PollSource(ctx context.Context, source string) {
	r, ok := p.repolls[source]
	if !ok {
		return
	}
	select {
	case r.queued <- struct{}{}:
	default:
		return // the waiting one starts after this caller's change
	}
	r.running <- struct{}{}
	<-r.queued
	defer func() { <-r.running }()
	p.pollSource(ctx, r.src, false)
}

// peerResult is the outcome of one Alertmanager peer; alerts are those read
// before err.
type peerResult struct {
	alerts []amAlert
	err    error
}

// listed reports whether the peer listed its alerts, if only some of them.
func (r peerResult) listed() bool { return r.err == nil || len(r.alerts) > 0 }

// truncateErrText cuts text to errTextLimit bytes on a rune boundary
// (Postgres rejects invalid UTF-8).
func truncateErrText(text string) string {
	if len(text) <= errTextLimit {
		return text
	}
	return strings.ToValidUTF8(text[:errTextLimit], "")
}

// pollSource polls src and records the outcome. Only a scheduled poll (the
// leader's) records a failure and closes rows by poll_grace; any failure ends
// the clean streak. reached reports whether a peer listed its alerts and the
// outcome was recorded, also when the poll failed otherwise: another replica
// would do no better then.
func (p *Poller) pollSource(parent context.Context, src config.Source, scheduled bool) (reached bool) {
	// One cycle may not outlive the next tick.
	ctx, cancel := context.WithTimeout(parent, p.cfg.PollInterval)
	defer cancel()
	begin := time.Now()
	reached, err := p.pollSourceErr(ctx, src, scheduled)
	p.m.pollDuration.WithLabelValues(src.Name).Observe(time.Since(begin).Seconds())
	if err != nil && parent.Err() != nil {
		return false // leader handover or shutdown, not a source failure
	}
	text := ""
	if err != nil {
		p.mu.Lock()
		delete(p.cleanSince, src.Name)
		p.mu.Unlock()
		text = truncateErrText(err.Error())
		p.m.pollErrors.WithLabelValues(src.Name).Inc()
		slog.Error("polling source", "source", src.Name, "err", err)
		if !scheduled {
			return false
		}
	}
	// Record with a fresh context so a cancelled poll still leaves a trace.
	rctx, rcancel := context.WithTimeout(context.WithoutCancel(parent), pollTimeout)
	defer rcancel()
	if rerr := p.store.RecordPoll(rctx, src.Name, text); rerr != nil {
		slog.Error("recording poll", "source", src.Name, "err", rerr)
		return false
	}
	if err == nil {
		p.m.pollLastSuccess.WithLabelValues(src.Name).SetToCurrentTime()
	}
	return reached
}

// pollSourceErr fetches all peers and upserts the union. If every peer
// answered, it resolves the rows this poll did not list whose rule state
// confirms them gone. A scheduled poll then resolves rows not seen within the
// grace period, but only once every peer has answered for a whole grace
// period: a restarted Alertmanager lists nothing until Prometheus sends its
// alerts again. reached reports whether at least one peer listed its alerts.
func (p *Poller) pollSourceErr(ctx context.Context, src config.Source, scheduled bool) (reached bool, err error) {
	start, err := p.store.Now(ctx)
	if err != nil {
		return false, fmt.Errorf("reading database time: %w", err)
	}
	results := make([]peerResult, len(src.AlertmanagerURLs))
	var wg sync.WaitGroup
	for i, u := range src.AlertmanagerURLs {
		wg.Go(func() { results[i].alerts, results[i].err = p.fetch(ctx, src, u) })
	}
	wg.Wait()
	reached = slices.ContainsFunc(results, peerResult.listed)

	var firstErr error
	var union []amAlert
	for _, r := range results {
		if r.err != nil && firstErr == nil {
			firstErr = r.err
		}
		union = append(union, r.alerts...)
	}
	out, heartbeats := p.convert(src, union)
	if len(heartbeats) > 0 {
		if err := p.store.RecordHeartbeat(ctx, src.Name, heartbeats); err != nil {
			slog.Error("recording heartbeat", "source", src.Name, "err", err)
		}
	}
	if _, err := p.store.UpsertAlerts(ctx, out, store.UpsertOptions{Origin: store.OriginPoll, PollStart: start}); err != nil {
		return reached, fmt.Errorf("storing polled alerts: %w", err)
	}
	for _, a := range out {
		p.m.received.WithLabelValues(src.Name, string(store.OriginPoll), string(a.Status)).Inc()
	}
	if firstErr != nil {
		return reached, firstErr
	}
	// The rule check only speeds closes up: its failure leaves the poll clean.
	if _, err := p.store.ResolveByRules(ctx, src.Name, start); err != nil {
		p.m.pollErrors.WithLabelValues(src.Name).Inc()
		slog.Error("resolving by rules", "source", src.Name, "err", err)
	}
	if !scheduled || start.Sub(p.streakStart(src.Name, start)) < p.cfg.PollGrace {
		return reached, nil
	}
	if _, err := p.store.ResolveStale(ctx, src.Name, start.Add(-p.cfg.PollGrace)); err != nil {
		return reached, fmt.Errorf("resolving stale alerts: %w", err)
	}
	return reached, nil
}

// streakStart returns when the clean streak of source began, starting one at
// now if there is none.
func (p *Poller) streakStart(source string, now time.Time) time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	since, ok := p.cleanSince[source]
	if !ok {
		p.cleanSince[source] = now
		since = now
	}
	return since
}

// convert validates and converts the union, dropping duplicates across peers,
// ignored alertnames and the heartbeat alerts, whose distinct clusters are
// returned as heartbeats.
func (p *Poller) convert(src config.Source, alerts []amAlert) (out []store.Alert, heartbeats []string) {
	type key struct {
		fp string
		ms int64
	}
	seen := make(map[key]bool, len(alerts))
	for _, a := range alerts {
		reason, trimmedLabels, trimmedAnnotations := validateAlert(&a)
		if reason != "" {
			p.m.rejected.WithLabelValues(src.Name, reason).Inc()
			continue
		}
		k := key{a.Fingerprint, normTime(a.StartsAt).UnixMilli()}
		if seen[k] {
			continue
		}
		seen[k] = true
		p.m.countTrimmed(src.Name, trimmedLabels, trimmedAnnotations) // once per alert, not per HA peer
		name := a.Labels["alertname"]
		if p.cfg.HeartbeatOn() && name == p.cfg.HeartbeatAlertname {
			heartbeats = addCluster(heartbeats, src, a.Labels)
			continue
		}
		if slices.Contains(p.cfg.IgnoreAlertnames, name) {
			continue
		}
		out = append(out, toStoreAlert(p.cfg, src, a, p.m))
	}
	return out, heartbeats
}

// gettableAlert is the API v2 alert; every returned alert is active from
// Alertmanager's point of view.
type gettableAlert struct {
	Labels       map[string]string `json:"labels"`
	Annotations  map[string]string `json:"annotations"`
	StartsAt     time.Time         `json:"startsAt"`
	EndsAt       time.Time         `json:"endsAt"`
	GeneratorURL string            `json:"generatorURL"`
	Fingerprint  string            `json:"fingerprint"`
	Status       struct {
		State       string   `json:"state"`
		SilencedBy  []string `json:"silencedBy"`
		InhibitedBy []string `json:"inhibitedBy"`
	} `json:"status"`
}

// fetch reads the alerts of one peer. With an error it returns the alerts read
// before it. Errors carry the URL without userinfo.
func (p *Poller) fetch(ctx context.Context, src config.Source, base string) ([]amAlert, error) {
	u, err := url.Parse(base + alertsAPIv2)
	if err != nil {
		return nil, fmt.Errorf("parsing peer URL: %w", errors.Unwrap(err))
	}
	if src.Receiver != "" {
		u.RawQuery = url.Values{"receiver": {src.Receiver}}.Encode()
	}
	noUser := *u
	noUser.User = nil
	shown := noUser.String()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("building request for %s: %w", shown, err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := p.clients[src.Name].Do(req)
	if err != nil {
		if ue, ok := errors.AsType[*url.Error](err); ok {
			err = ue.Err // the url.Error text would repeat the URL with userinfo
		}
		return nil, fmt.Errorf("GET %s: %w", shown, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("GET %s: status %d", shown, resp.StatusCode)
	}
	out, err := decodeAlerts(json.NewDecoder(io.LimitReader(resp.Body, pollMaxBody)), func(g gettableAlert) amAlert {
		state := cleanText(g.Status.State)
		if state != "" && !slices.Contains(alertStates, state) {
			// Keep the alert (a webhook-stored row must still be refreshed);
			// the counter makes the anomaly visible.
			p.m.rejected.WithLabelValues(src.Name, "state").Inc()
			g.Status.State = "active"
		}
		return amAlert{
			Status: string(store.StatusFiring), Labels: g.Labels, Annotations: g.Annotations,
			StartsAt: g.StartsAt, EndsAt: g.EndsAt, GeneratorURL: g.GeneratorURL, Fingerprint: g.Fingerprint,
			State: g.Status.State, SilencedBy: g.Status.SilencedBy, InhibitedBy: g.Status.InhibitedBy,
		}
	})
	if err != nil {
		return out, fmt.Errorf("decoding response of %s: %w", shown, err)
	}
	return out, nil
}

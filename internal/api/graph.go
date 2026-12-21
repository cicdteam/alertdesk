// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/cicdteam/alertdesk/internal/series"
	"github.com/cicdteam/alertdesk/internal/store"
)

const (
	graphCacheTTL  = 30 * time.Second
	graphCacheSize = 1000
	maxReason      = 512
	// handlerTimeout bounds the graph and logs handlers below the server's
	// 60 s WriteTimeout, so a slow backend still gets its error JSON out.
	handlerTimeout = 50 * time.Second
)

type graphFiring struct {
	Start time.Time  `json:"start"`
	End   *time.Time `json:"end,omitempty"`
}

type graphResponse struct {
	Status string            `json:"status"`
	Reason string            `json:"reason,omitempty"`
	Source string            `json:"source,omitempty"`
	Rule   *series.AlertRule `json:"rule,omitempty"`
	Firing *graphFiring      `json:"firing,omitempty"`
	Graph  *series.Graph     `json:"graph,omitempty"`
}

type graphEntry struct {
	resp    graphResponse
	expires time.Time
}

type graphHandler struct {
	rd    Reader
	d     Deps
	sf    singleflight.Group // one live query per alert, however many viewers
	mu    sync.Mutex
	cache map[int64]graphEntry
}

type fetched struct {
	g   series.Graph
	err error
}

func newGraphHandler(rd Reader, d Deps) http.HandlerFunc {
	return (&graphHandler{rd: rd, d: d, cache: map[int64]graphEntry{}}).serve
}

func (h *graphHandler) serve(w http.ResponseWriter, r *http.Request) {
	id, ok := alertID(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), handlerTimeout)
	defer cancel()
	a, err := h.rd.Alert(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	if err != nil {
		internalError(w, r, err)
		return
	}
	m, err := h.rd.AlertMetricsOf(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		// No graph will come for a row that will never be: ok without one, and why.
		resp := graphResponse{Status: string(store.MetricsPending)}
		if why := store.Uncaptured(a, h.d.Now()); why != "" {
			resp = graphResponse{Status: string(store.MetricsOK), Reason: why}
		}
		writeJSON(w, http.StatusOK, resp)
		return
	}
	if err != nil {
		internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, h.respond(ctx, a, m, h.d.Now()))
}

// respond builds the answer for a stored metrics row: live points when the
// TSDB has them, else the points stored at fire or tail time. A stored rule
// is always answered, with the stored reason when no graph can be drawn.
func (h *graphHandler) respond(ctx context.Context, a store.Alert, m store.AlertMetrics, now time.Time) graphResponse {
	if m.Status == store.MetricsPending {
		return graphResponse{Status: string(m.Status)}
	}
	var rule series.AlertRule
	if m.Rule == nil || json.Unmarshal(m.Rule, &rule) != nil {
		if m.Status == store.MetricsNoRule || m.Status == store.MetricsFailed {
			return graphResponse{Status: string(m.Status), Reason: cut(m.Reason)}
		}
		return graphResponse{Status: string(store.MetricsFailed), Reason: "no rule stored"}
	}
	base := graphResponse{Status: string(store.MetricsOK), Rule: &rule, Firing: &graphFiring{Start: a.StartsAt}}
	if !a.EndsAt.IsZero() {
		base.Firing.End = &a.EndsAt
	}

	h.mu.Lock()
	e, hit := h.cache[a.ID]
	h.mu.Unlock()
	if hit && now.Before(e.expires) {
		return e.resp
	}

	q := h.d.Queriers[a.Cluster]
	reason := "no metrics source"
	if q != nil {
		f := h.fetch(ctx, a, q, rule, now)
		switch {
		case f.err != nil:
			reason = cut("tsdb: " + f.err.Error())
		case f.g.Empty():
			reason = "no data in the TSDB for this window"
		default:
			base.Source, base.Graph = "live", &f.g
			h.store(a.ID, graphEntry{resp: base, expires: now.Add(graphCacheTTL)}, now)
			return base
		}
	}
	if g := stored(m); g != nil {
		base.Source, base.Graph, base.Reason = "snapshot", g, reason
		return base
	}
	// No graph: the stored reason (the query that matched nothing, a refusal) is the clue.
	base.Reason = cut(cmp.Or(m.Reason, reason))
	switch {
	case m.Status != store.MetricsOK:
		base.Status = string(m.Status)
	case q != nil:
		base.Status = string(store.MetricsFailed)
	}
	return base
}

// stored returns the tail graph, else the fire graph, when they hold points.
func stored(m store.AlertMetrics) *series.Graph {
	for _, raw := range []json.RawMessage{m.Tail, m.Fire} {
		var g series.Graph
		if raw != nil && json.Unmarshal(raw, &g) == nil && !g.Empty() {
			return &g
		}
	}
	return nil
}

// fetch runs one live query per alert at a time: concurrent viewers share it.
// The shared query is not cancelled when one viewer leaves; each viewer still
// stops waiting at its own deadline.
func (h *graphHandler) fetch(ctx context.Context, a store.Alert, q series.Querier, rule series.AlertRule, now time.Time) fetched {
	ch := h.sf.DoChan(strconv.FormatInt(a.ID, 10), func() (any, error) {
		fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), handlerTimeout)
		defer cancel()
		g, err := series.Fetch(fctx, q, rule, series.Windows(a.StartsAt, a.EndsAt, now), now)
		return fetched{g: g, err: err}, nil
	})
	select {
	case <-ctx.Done():
		return fetched{err: ctx.Err()}
	case r := <-ch:
		return r.Val.(fetched)
	}
}

// store caches e and drops expired entries, so the cache holds only the
// graphs of the last 30 s (at most graphCacheSize).
func (h *graphHandler) store(id int64, e graphEntry, now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	maps.DeleteFunc(h.cache, func(_ int64, v graphEntry) bool { return !now.Before(v.expires) })
	if len(h.cache) >= graphCacheSize {
		clear(h.cache)
	}
	h.cache[id] = e
}

func cut(s string) string {
	if len(s) > maxReason {
		return s[:maxReason]
	}
	return s
}

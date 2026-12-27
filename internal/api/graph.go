// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/series"
	"github.com/cicdteam/alertdesk/internal/snapshot"
	"github.com/cicdteam/alertdesk/internal/store"
)

const (
	maxReason = 512
	// handlerTimeout bounds the graph, logs and resources handlers below the
	// server's 60 s WriteTimeout, so a slow backend still gets its error JSON out.
	handlerTimeout = 50 * time.Second
	// noTSDBData is the reason of stored points when the TSDB has none.
	noTSDBData = "no data in the TSDB for this window"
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

type graphHandler struct {
	cfg    *config.Config
	rd     Reader
	d      Deps
	graphs live[series.Graph]
}

func newGraphHandler(cfg *config.Config, rd Reader, d Deps) http.HandlerFunc {
	return (&graphHandler{cfg: cfg, rd: rd, d: d}).serve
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
	// As series.Capturer does: a graph stored before the namespace was excluded is not shown.
	if slices.Contains(h.cfg.ExcludedNamespaces(a.Cluster), snapshot.Namespace(a.Labels, h.cfg.Snapshot.LabelAliases)) {
		writeJSON(w, http.StatusOK, graphResponse{Status: string(store.MetricsNoRule), Reason: snapshot.ExcludedNamespace})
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

	q := h.d.Queriers[a.Cluster]
	reason := "no metrics source"
	if q != nil {
		g, err := h.graphs.get(ctx, a.ID, now, func(ctx context.Context) (series.Graph, bool, error) {
			g, err := series.Fetch(ctx, q, rule, series.Windows(a.StartsAt, a.EndsAt, now), now)
			return g, err == nil && !g.Empty(), err
		})
		switch {
		case err != nil:
			reason = cut("tsdb: " + err.Error())
		case g.Empty():
			reason = noTSDBData
		default:
			base.Source, base.Graph = "live", &g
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

func cut(s string) string {
	if len(s) > maxReason {
		return s[:maxReason]
	}
	return s
}

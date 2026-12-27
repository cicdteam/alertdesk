// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/kube"
	"github.com/cicdteam/alertdesk/internal/series"
	"github.com/cicdteam/alertdesk/internal/snapshot"
	"github.com/cicdteam/alertdesk/internal/store"
)

// resourcesMargin is how long before the viewer's deadline the queries stop, so
// that what a slow TSDB did answer still reaches the card.
const resourcesMargin = 5 * time.Second

const (
	// resourcesSettle is how long the last points take to reach the TSDB.
	resourcesSettle = time.Minute
	// resourcesSaveTimeout is short: the viewer waits for the save.
	resourcesSaveTimeout = 2 * time.Second
)

type resourcesResponse struct {
	Status string          `json:"status"`           // ok | pending | no_target | not_configured | no_data | error
	Reason string          `json:"reason,omitempty"` // with stored: why the TSDB was of no use
	Source string          `json:"source,omitempty"` // live | stored
	Until  time.Time       `json:"until,omitzero"`   // of stored: complete up to here
	Firing *graphFiring    `json:"firing,omitempty"`
	Limits []resourceLimit `json:"limits,omitempty"` // by the index of lines
	*series.Resources
}

// resourceLimit is the limits of a container; nil where the snapshot knows none.
type resourceLimit struct {
	Memory *float64 `json:"memory,omitempty"` // bytes
	CPU    *float64 `json:"cpu,omitempty"`    // cores
}

type resourcesHandler struct {
	rd        Reader
	cfg       *config.Config
	d         Deps
	planner   *snapshot.Planner
	resources live[series.Resources]
}

func newResourcesHandler(cfg *config.Config, rd Reader, d Deps) http.HandlerFunc {
	return (&resourcesHandler{rd: rd, cfg: cfg, d: d, planner: snapshot.NewPlanner(cfg)}).serve
}

func (h *resourcesHandler) serve(w http.ResponseWriter, r *http.Request) {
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
	resp, err := h.respond(ctx, a)
	if err != nil {
		internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (h *resourcesHandler) respond(ctx context.Context, a store.Alert) (resourcesResponse, error) {
	doc, docCluster, hasDoc, pending, err := snapshotDoc(ctx, h.cfg, h.rd, a)
	if err != nil {
		return resourcesResponse{}, err
	}
	pl := h.planner.Labels(a.Labels, a.Cluster)
	cluster := cmp.Or(docCluster, pl.Cluster)
	q := h.d.Queriers[cluster]
	namespace, pods := resourcePods(pl, doc)
	excluded := h.cfg.ExcludedNamespaces(cluster)
	if hasDoc && docCluster == "" {
		// What is stored may be of any cluster: hide what any of them excludes.
		excluded = h.cfg.ExcludedNamespaces("")
	}
	// What will never have a section is told before pending, which shows one.
	switch {
	case q == nil:
		return resourcesResponse{Status: "not_configured"}, nil
	case pl.Skip != "" || slices.Contains(excluded, namespace):
		return resourcesResponse{Status: "no_target"}, nil
	case pending && pl.Kind != snapshot.TargetNone: // no target: no pods to wait for
		return resourcesResponse{Status: "pending"}, nil
	case len(pods) == 0:
		return resourcesResponse{Status: "no_target"}, nil
	}

	lines := resourceLines(pl, pods)
	return h.charts(ctx, a, pods, func(ctx context.Context, wins []series.Window) (series.Resources, error) {
		return series.FetchResources(ctx, q, namespace, lines, wins)
	})
}

type resourcesQuery func(context.Context, []series.Window) (series.Resources, error)

// charts answers with what is stored when that is complete, else from the TSDB,
// and with what is stored after all when the TSDB is of no use.
func (h *resourcesHandler) charts(ctx context.Context, a store.Alert, pods []snapshot.PodView, query resourcesQuery) (resourcesResponse, error) {
	old, until, err := h.stored(ctx, a.ID)
	if err != nil {
		return resourcesResponse{}, err
	}
	resp := resourcesResponse{Status: "ok", Source: "live", Firing: &graphFiring{Start: a.StartsAt}}
	if !a.EndsAt.IsZero() {
		resp.Firing.End = &a.EndsAt
	}
	fromStored := func(reason string) resourcesResponse {
		resp.Source, resp.Reason, resp.Until = "stored", reason, until
		resp.Limits, resp.Resources = resourceLimits(pods, old.Lines), old
		return resp
	}

	now := h.d.Now()
	wins := series.Windows(a.StartsAt, a.EndsAt, now)
	if old != nil && complete(*old, until, wins) {
		return fromStored(""), nil
	}
	res, err := h.fetch(ctx, a.ID, now, wins, query)
	reason := noTSDBData
	if err != nil {
		reason = cut("tsdb: " + err.Error())
	}
	switch {
	case len(res.Lines) == 0 && old != nil: // an error comes without lines
		return fromStored(reason), nil
	case err != nil:
		return resourcesResponse{Status: "error", Reason: reason}, nil
	case len(res.Lines) == 0:
		resp.Status = "no_data"
	}
	resp.Limits, resp.Resources = resourceLimits(pods, res.Lines), &res
	return resp, nil
}

// complete reports whether res, good up to until, covers the last of wins. It is
// told by the window, not by a flag: a resolved alert can fire again. And not by
// until alone: an alert may be resolved with an end hours back, before the last
// window that was stored while it fired.
func complete(res series.Resources, until time.Time, wins []series.Window) bool {
	if len(res.Windows) == 0 || len(wins) == 0 {
		return false
	}
	have, due := res.Windows[len(res.Windows)-1], wins[len(wins)-1]
	return have.Start <= due.Start.Unix() && !until.Before(due.End)
}

// fetch asks the TSDB, once for all viewers of the alert, and stores an answer
// that has lines, no failed metric and is not partial.
func (h *resourcesHandler) fetch(ctx context.Context, id int64, now time.Time, wins []series.Window, query resourcesQuery) (series.Resources, error) {
	deadline, _ := ctx.Deadline() // set by serve
	return h.resources.get(ctx, id, now, func(ctx context.Context) (series.Resources, bool, error) {
		qctx, cancel := context.WithDeadline(ctx, deadline.Add(-resourcesMargin))
		defer cancel()
		res, err := query(qctx, wins)
		if err == nil && len(res.Lines) == 0 && len(res.Failed) > 0 {
			// Nobody checked whether the failed ones have data: not no_data.
			err = errors.New("no data, failed queries: " + strings.Join(res.Failed, ", "))
		}
		whole := err == nil && len(res.Failed) == 0 && !res.Partial
		if whole && len(res.Lines) > 0 {
			until := now.Add(-resourcesSettle)
			if end := wins[len(wins)-1].End; end.Before(until) {
				until = end
			}
			h.save(ctx, id, until, res) // not qctx, which may be about to end
		}
		return res, whole, err
	})
}

// stored returns the resources stored for the alert and up to when they are
// complete; nil when there are none, or none that can be shown.
func (h *resourcesHandler) stored(ctx context.Context, id int64) (*series.Resources, time.Time, error) {
	row, err := h.rd.AlertResourcesOf(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, time.Time{}, nil
	}
	if err != nil {
		return nil, time.Time{}, err
	}
	var res series.Resources
	if err := json.Unmarshal(row.Data, &res); err != nil {
		slog.Warn("decoding stored pod resources", "alert", id, "err", err)
		return nil, time.Time{}, nil
	}
	if len(res.Lines) == 0 {
		return nil, time.Time{}, nil
	}
	return &res, row.Until, nil
}

// save stores res. The card has its charts without it: a failure is only logged.
func (h *resourcesHandler) save(ctx context.Context, id int64, until time.Time, res series.Resources) {
	ctx, cancel := context.WithTimeout(ctx, resourcesSaveTimeout)
	defer cancel()
	data, err := json.Marshal(res)
	if err == nil {
		err = h.rd.SaveAlertResources(ctx, id, store.AlertResources{Until: until, Data: data})
	}
	if err != nil {
		slog.Warn("storing pod resources", "alert", id, "err", err)
	}
}

// resourcePods is the pod the alert's labels name, alone: its neighbors, such as
// those of a DaemonSet on other nodes, tell nothing about it. For another target
// it is the pods of the snapshot in its namespace, those with problems first.
func resourcePods(pl snapshot.Plan, doc snapshot.Document) (namespace string, pods []snapshot.PodView) {
	all := doc.Pods.Data.Pods
	if pl.Kind == snapshot.TargetPod {
		i := slices.IndexFunc(all, func(p snapshot.PodView) bool { return p.Namespace == pl.Namespace && p.Name == pl.Name })
		if i < 0 { // not in the snapshot
			return pl.Namespace, []snapshot.PodView{{Pod: kube.Pod{Namespace: pl.Namespace, Name: pl.Name}}}
		}
		return pl.Namespace, all[i : i+1]
	}
	namespace = doc.Target.Namespace
	for _, problem := range []bool{true, false} {
		for _, p := range all {
			if p.Namespace == namespace && p.Problem == problem {
				pods = append(pods, p)
			}
		}
	}
	return namespace, pods
}

// resourceLines is the containers of pods: the one the labels name, else those
// of the snapshot, else any. Those of the snapshot that are not ready stand
// first in their pod, then those that restarted: the caption of a chart is of
// the first line, and a sidecar can stand before the app.
func resourceLines(pl snapshot.Plan, pods []snapshot.PodView) []series.Line {
	var lines []series.Line
	for _, p := range pods {
		if pl.Container != "" || len(p.Containers) == 0 {
			lines = append(lines, series.Line{Pod: p.Name, Container: pl.Container})
			continue
		}
		byTrouble := func(a, b kube.Container) int { return cmp.Compare(troubleRank(a), troubleRank(b)) }
		for _, c := range slices.SortedStableFunc(slices.Values(p.Containers), byTrouble) {
			lines = append(lines, series.Line{Pod: p.Name, Container: c.Name})
		}
	}
	return lines
}

// troubleRank orders containers: not ready, then restarted, then the others.
func troubleRank(c kube.Container) int {
	switch {
	case !c.Ready:
		return 0
	case c.RestartCount > 0:
		return 1
	default:
		return 2
	}
}

// resourceLimits is the limits of every line, joined by name: the lines are
// those with data, not all that were asked for.
func resourceLimits(pods []snapshot.PodView, lines []series.Line) []resourceLimit {
	byLine := map[series.Line]resourceLimit{}
	for _, p := range pods {
		for _, c := range p.Containers {
			byLine[series.Line{Pod: p.Name, Container: c.Name}] = resourceLimit{
				Memory: quantity(c.Limits["memory"]), CPU: quantity(c.Limits["cpu"]),
			}
		}
	}
	out := make([]resourceLimit, len(lines))
	for i, l := range lines {
		out[i] = byLine[l]
	}
	return out
}

// quantity parses a limit; nil when there is none.
func quantity(s string) *float64 {
	q, err := resource.ParseQuantity(s)
	if err != nil || q.IsZero() {
		return nil
	}
	return new(q.AsApproximateFloat64())
}

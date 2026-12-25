// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package api

import (
	"cmp"
	"context"
	"errors"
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

type resourcesResponse struct {
	Status string          `json:"status"` // ok | pending | no_target | not_configured | no_data | error
	Reason string          `json:"reason,omitempty"`
	Source string          `json:"source,omitempty"` // live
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
	doc, docCluster, _, pending, err := snapshotDoc(ctx, h.rd, a.ID)
	if err != nil {
		return resourcesResponse{}, err
	}
	pl := h.planner.Labels(a.Labels, a.Cluster)
	cluster := cmp.Or(docCluster, pl.Cluster)
	q := h.d.Queriers[cluster]
	namespace, pods := resourcePods(pl, doc)
	cl, _ := h.cfg.Cluster(cluster)
	// What will never have a section is told before pending, which shows one.
	switch {
	case q == nil:
		return resourcesResponse{Status: "not_configured"}, nil
	case pl.Skip != "" || slices.Contains(cl.ExcludeNamespaces, namespace):
		return resourcesResponse{Status: "no_target"}, nil
	case pending && pl.Kind != snapshot.TargetNone: // no target: no pods to wait for
		return resourcesResponse{Status: "pending"}, nil
	case len(pods) == 0:
		return resourcesResponse{Status: "no_target"}, nil
	}

	now := h.d.Now()
	deadline, _ := ctx.Deadline() // set by serve
	res, err := h.resources.get(ctx, a.ID, now, func(ctx context.Context) (series.Resources, bool, error) {
		ctx, cancel := context.WithDeadline(ctx, deadline.Add(-resourcesMargin))
		defer cancel()
		res, err := series.FetchResources(ctx, q, namespace, resourceLines(pl, pods), series.Windows(a.StartsAt, a.EndsAt, now))
		if err == nil && len(res.Lines) == 0 && len(res.Failed) > 0 {
			// Nobody checked whether the failed ones have data: not no_data.
			err = errors.New("no data, failed queries: " + strings.Join(res.Failed, ", "))
		}
		return res, err == nil && len(res.Failed) == 0, err
	})
	if err != nil {
		return resourcesResponse{Status: "error", Reason: cut("tsdb: " + err.Error())}, nil
	}
	resp := resourcesResponse{
		Status: "ok", Source: "live", Firing: &graphFiring{Start: a.StartsAt},
		Limits: resourceLimits(pods, res.Lines), Resources: &res,
	}
	if !a.EndsAt.IsZero() {
		resp.Firing.End = &a.EndsAt
	}
	if len(res.Lines) == 0 {
		resp.Status = "no_data"
	}
	return resp, nil
}

// resourcePods is the pod the alert's labels name, then the problem pods of
// the snapshot, then its others, all of one namespace. The snapshot's focus
// does not count: a shared snapshot may be of another alert's pod.
func resourcePods(pl snapshot.Plan, doc snapshot.Document) (namespace string, pods []snapshot.PodView) {
	namespace = doc.Target.Namespace
	own := pl.Kind == snapshot.TargetPod
	if own {
		namespace = pl.Namespace
	}
	add := func(want func(snapshot.PodView) bool) {
		for _, p := range doc.Pods.Data.Pods {
			known := slices.ContainsFunc(pods, func(o snapshot.PodView) bool { return o.Name == p.Name })
			if p.Namespace == namespace && !known && want(p) {
				pods = append(pods, p)
			}
		}
	}
	if own {
		add(func(p snapshot.PodView) bool { return p.Name == pl.Name })
		if len(pods) == 0 { // not in the snapshot
			pods = append(pods, snapshot.PodView{Pod: kube.Pod{Namespace: namespace, Name: pl.Name}})
		}
	}
	add(func(p snapshot.PodView) bool { return p.Problem })
	add(func(snapshot.PodView) bool { return true })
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

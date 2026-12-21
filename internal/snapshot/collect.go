// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package snapshot

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/cicdteam/alertdesk/internal/kube"
	"github.com/cicdteam/alertdesk/internal/store"
)

const (
	recentDeath = time.Hour       // a termination this recent marks a pod as a problem
	deathWindow = 5 * time.Minute // around the alert's startsAt
	appLabel    = "app.kubernetes.io/name"
)

// Collect resolves the plan and fills the document parts. The error is
// non-nil only when Resolve fails with kube.ErrUnavailable or ErrBudget, so
// the caller can retry; later failures only fail their part.
func Collect(ctx context.Context, k Kube, p Plan, a store.Alert, lim Limits, now time.Time) (Result, error) {
	bk := newBudgetKube(k, lim.Budget)
	k = bk
	t, err := Resolve(ctx, k, p, lim.MaxPods)
	if err != nil {
		return Result{}, fmt.Errorf("resolving target: %w", err)
	}
	doc := Document{
		Version:      1,
		TakenAt:      now,
		AfterResolve: a.Status == store.StatusResolved,
		Pods:         Part[PodsView]{Status: PartSkipped},
		Node:         Part[NodeView]{Status: PartSkipped},
		Services:     Part[[]ServiceView]{Status: PartSkipped},
		Events:       Part[[]EventGroup]{Status: PartSkipped},
		Owner:        Part[OwnerView]{Status: PartSkipped},
		Logs:         Part[[]LogView]{Status: PartSkipped},
	}
	switch {
	case len(t.Pods) > 0:
		doc.Pods = Part[PodsView]{Status: PartOK, Data: podsView(t, now)}
	case p.Kind != TargetNone && t.NoTarget != "":
		doc.Pods = noPods(t.NoTarget)
	}
	if t.Node != "" {
		doc.Node = nodePart(ctx, k, t.Node, a.StartsAt, p.Excluded)
		// A name from instance is any scrape host; one that is no node is no target.
		if doc.Node.Status == PartNotFound && p.Kind == TargetNone && p.NodeVia == "instance" {
			t.Node, t.NodeVia, t.NoTarget = "", "", noNode
			doc.Node = Part[NodeView]{Status: PartSkipped}
		}
	}
	doc.Target = targetView(p, t)
	doc.Owner = ownerPart(ctx, k, t)
	doc.Events = eventsPart(ctx, k, t, p.Kind == TargetNone, doc.Owner, lim, now)
	reporter := ""
	if p.Reporter != nil {
		reporter = p.Reporter.Container
	}
	doc.Logs = logsPart(ctx, k, t, p.Container, reporter, a.StartsAt, lim, now)
	if len(t.Services) > 0 {
		doc.Services = servicesPart(ctx, k, t.Services)
	}
	return Result{
		Doc: doc, Status: overall(doc, t), App: appName(t),
		Unavailable: bk.unavailable.Load(), Unauthorized: bk.unauthorized.Load(),
	}, nil
}

// noPods turns the reason Resolve found no pods into the pods part, so that
// "could not look" is never shown as an empty list.
func noPods(why string) Part[PodsView] {
	switch why {
	case "no access":
		return Part[PodsView]{Status: PartForbidden}
	case "not found":
		return Part[PodsView]{Status: PartNotFound}
	}
	return Part[PodsView]{Status: PartError, Error: why}
}

func targetView(p Plan, t Target) TargetView {
	v := TargetView{
		Kind: string(p.Kind), Namespace: p.Namespace, Name: p.Name,
		WorkloadKind: p.WorkloadKind, Container: p.Container, Why: t.Why,
		NoTarget: t.NoTarget, Node: t.Node, NodeVia: t.NodeVia, Focus: t.Focus,
		OriginalPodGone: t.OriginalPodGone,
	}
	if p.Kind == TargetRoute {
		v.RouteRule = new(p.RouteRule)
	}
	if r := t.Reporter; r != nil {
		v.Reporter = &ReporterView{
			Namespace: r.Namespace, Pod: r.Name, Node: r.Node,
			Ready: allReady(*r), Restarts: restarts(*r),
		}
		if p.Reporter != nil {
			v.Reporter.Container = p.Reporter.Container
		}
	}
	return v
}

func allReady(p kube.Pod) bool {
	return len(p.Containers) > 0 && !slices.ContainsFunc(p.Containers, func(c kube.Container) bool { return !c.Ready })
}

func podsView(t Target, now time.Time) PodsView {
	v := PodsView{Total: t.TotalPods, More: t.MorePods, Pods: make([]PodView, 0, len(t.Pods))}
	for _, p := range t.Pods {
		v.Pods = append(v.Pods, PodView{Pod: p, Problem: problem(p, now)})
	}
	return v
}

func problem(p kube.Pod, now time.Time) bool {
	if isProblem(p) || restarts(p) > 0 {
		return true
	}
	return slices.ContainsFunc(p.Containers, func(c kube.Container) bool {
		return c.LastTerminated != nil && c.LastTerminated.FinishedAt.After(now.Add(-recentDeath))
	})
}

// partFail maps an error to the status and text of a failed part.
func partFail[T any](err error) Part[T] {
	switch {
	case errors.Is(err, kube.ErrForbidden):
		return Part[T]{Status: PartForbidden}
	case errors.Is(err, kube.ErrNotFound):
		return Part[T]{Status: PartNotFound}
	case errors.Is(err, ErrBudget):
		return Part[T]{Status: PartBudget}
	case errors.Is(err, kube.ErrUnauthorized):
		return Part[T]{Status: PartError, Error: "unauthorized"}
	}
	return Part[T]{Status: PartError, Error: err.Error()}
}

// servicesPart keeps the services that were read, and takes the status from
// the first failure.
func servicesPart(ctx context.Context, k Kube, refs []ServiceRef) Part[[]ServiceView] {
	var out Part[[]ServiceView]
	for _, r := range refs {
		if r.Reason != "" {
			out.Data = append(out.Data, ServiceView{Namespace: r.Namespace, Name: r.Name, Reason: r.Reason})
			continue
		}
		e, err := k.Endpoints(ctx, r.Namespace, r.Name)
		if err != nil {
			if out.Status == "" {
				f := partFail[[]ServiceView](err)
				out.Status, out.Error = f.Status, f.Error
			}
			if fatal(err) {
				break
			}
			continue
		}
		out.Data = append(out.Data, ServiceView{Namespace: r.Namespace, Name: r.Name, Endpoints: e})
	}
	if out.Status == "" {
		out.Status = PartOK
	}
	return out
}

// nodePart reads the node and its pods; pods of excluded namespaces are left out.
func nodePart(ctx context.Context, k Kube, name string, startsAt time.Time, excluded []string) Part[NodeView] {
	n, err := k.Node(ctx, name)
	if err != nil {
		return partFail[NodeView](err)
	}
	pods, err := k.PodsOnNode(ctx, name)
	if err != nil {
		return partFail[NodeView](err)
	}
	v := NodeView{Node: n}
	for _, p := range pods {
		if slices.Contains(excluded, p.Namespace) {
			continue
		}
		if p.Phase != "Succeeded" && !allReady(p) {
			v.NotReadyPods++
		}
		for _, c := range p.Containers {
			if lt := c.LastTerminated; lt != nil && lt.FinishedAt.Sub(startsAt).Abs() <= deathWindow {
				v.DiedNearStart = append(v.DiedNearStart, Death{Namespace: p.Namespace, Pod: p.Name, Container: c.Name, Reason: lt.Reason, ExitCode: lt.ExitCode, FinishedAt: lt.FinishedAt})
			}
		}
	}
	slices.SortStableFunc(v.DiedNearStart, func(a, b Death) int {
		return cmp.Or(
			cmp.Compare(b2i(b.Reason == "OOMKilled"), b2i(a.Reason == "OOMKilled")),
			a.FinishedAt.Compare(b.FinishedAt),
		)
	})
	return Part[NodeView]{Status: PartOK, Data: v}
}

// overall: no_target when nothing was found; ok when every attempted part is
// ok; failed when none is; else partial.
func overall(d Document, t Target) store.SnapshotStatus {
	if t.NoTarget != "" && t.Node == "" {
		return store.SnapshotNoTarget
	}
	var tried, ok int
	for _, s := range []PartStatus{d.Pods.Status, d.Node.Status, d.Services.Status, d.Events.Status, d.Owner.Status, d.Logs.Status} {
		if s != PartSkipped {
			tried++
		}
		if s == PartOK {
			ok++
		}
	}
	if ok == tried {
		return store.SnapshotOK
	}
	if ok == 0 {
		return store.SnapshotFailed
	}
	return store.SnapshotPartial
}

// appName is the app label of the workload, else of the focus pod, else the
// workload name.
func appName(t Target) string {
	if w := t.Workload; w != nil {
		if a := w.Labels[appLabel]; a != "" {
			return a
		}
	}
	if i := slices.IndexFunc(t.Pods, func(p kube.Pod) bool { return p.Name == t.Focus }); t.Focus != "" && i >= 0 {
		if a := t.Pods[i].Labels[appLabel]; a != "" {
			return a
		}
	}
	if t.Workload != nil {
		return t.Workload.Name
	}
	return ""
}

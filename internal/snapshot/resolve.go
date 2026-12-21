// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package snapshot

import (
	"cmp"
	"context"
	"errors"
	"regexp"
	"slices"
	"strconv"

	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/cicdteam/alertdesk/internal/kube"
)

// namespaceLimit is how many pods of a namespace make it too big to inspect.
const namespaceLimit = 20

const (
	noSelectorExpr = "workload selector uses matchExpressions"
	maxBackends    = 3
	noNode         = "instance is not a node"
)

// Target is what a Plan resolved to in the cluster.
type Target struct {
	Pods            []kube.Pod // problem pods first, at most maxPods
	TotalPods       int        // pods found, before cutting
	MorePods        bool       // a pod list was cut by the API server: TotalPods is a lower bound
	Workload        *kube.Workload
	Node            string // resolved node name
	NodeVia         string
	Reporter        *kube.Pod
	Services        []ServiceRef // service targets, route backends, at most 3
	Focus           string       // the alert's own pod, when it exists
	OriginalPodGone bool
	Why             string
	NoTarget        string // why nothing was found
}

// Resolve looks the plan up in the cluster through k. Not finding the target
// is not an error (see Target.NoTarget); the error only wraps
// kube.ErrUnavailable or ErrBudget, after which the caller should stop.
func Resolve(ctx context.Context, k Kube, p Plan, maxPods int) (Target, error) {
	r := &resolver{ctx: ctx, k: k, p: p}
	r.t.Why = p.Why
	if err := r.run(); err != nil {
		return Target{}, err
	}
	t := r.t
	switch {
	case p.Kind != TargetNone && t.NoTarget == "" && len(r.pods) == 0:
		t.NoTarget = "no pods found"
	case p.Kind == TargetNone && t.Node == "" && t.NoTarget == "" && p.NodeVia == "instance":
		t.NoTarget = noNode
	case p.Kind == TargetNone && t.Node == "" && t.NoTarget == "":
		t.NoTarget = "no target in labels"
	}
	problemFirst(r.pods)
	t.TotalPods = len(r.pods)
	t.Pods = r.pods
	if len(t.Pods) > maxPods {
		t.Pods = t.Pods[:maxPods]
		// The alert's own pod stays visible even when it is healthy.
		if f := slices.IndexFunc(r.pods, func(p kube.Pod) bool { return p.Name == t.Focus }); t.Focus != "" && f >= maxPods {
			t.Pods[maxPods-1] = r.pods[f]
		}
	}
	return t, nil
}

type resolver struct {
	ctx  context.Context
	k    Kube
	p    Plan
	t    Target
	pods []kube.Pod
}

// fatal reports errors that end the resolution; any other error is a missing
// or unreadable object and only becomes a NoTarget text.
func fatal(err error) bool {
	return errors.Is(err, kube.ErrUnavailable) || errors.Is(err, ErrBudget)
}

// fail records err as the reason for no target, or returns it when fatal.
func (r *resolver) fail(err error) error {
	if fatal(err) {
		return err
	}
	switch {
	case errors.Is(err, kube.ErrNotFound):
		r.t.NoTarget = "not found"
	case errors.Is(err, kube.ErrForbidden):
		r.t.NoTarget = "no access"
	case errors.Is(err, kube.ErrUnauthorized):
		r.t.NoTarget = "unauthorized"
	default:
		r.t.NoTarget = err.Error()
	}
	return nil
}

func (r *resolver) run() error {
	if rp := r.p.Reporter; rp != nil && rp.Name != "" {
		pod, err := r.k.Pod(r.ctx, rp.Namespace, rp.Name)
		switch {
		case fatal(err):
			return err
		case err == nil:
			r.t.Reporter = &pod
		}
	}
	if err := r.node(); err != nil {
		return err
	}
	switch r.p.Kind {
	case TargetPod:
		return r.pod()
	case TargetWorkload:
		return r.workload()
	case TargetSelector:
		return r.selector(r.p.Selector)
	case TargetService:
		return r.service(ServiceRef{Namespace: r.p.Namespace, Name: r.p.Name})
	case TargetNamespace:
		return r.namespace()
	case TargetRoute:
		return r.route()
	}
	return nil
}

// node resolves the node: by name, by IP of a host-network pod, else, when
// the plan has no target, from a reporter that is a DaemonSet pod (an
// ingress controller's node says nothing about the service it reports on).
func (r *resolver) node() error {
	t := &r.t
	switch {
	case r.p.NodeName != "":
		t.Node, t.NodeVia = r.p.NodeName, r.p.NodeVia
	case r.p.NodeIP != "":
		pods, err := r.k.PodsByIP(r.ctx, r.p.NodeIP)
		if err != nil {
			return r.fail(err) // a 401 or 403 is not "instance is not a node"
		}
		for _, p := range pods {
			if p.HostNetwork && p.Node != "" {
				t.Node, t.NodeVia = p.Node, r.p.NodeVia+" (by IP)"
				break
			}
		}
	}
	if r.p.Kind == TargetNone && r.p.NodeName == "" && r.p.NodeIP == "" && t.Reporter != nil && t.Reporter.Owner.Kind == "DaemonSet" {
		t.Node, t.NodeVia = t.Reporter.Node, "reporter DaemonSet pod"
	}
	return nil
}

// owner returns the top-level workload above ref: a ReplicaSet is followed to
// its Deployment.
func (r *resolver) owner(ns string, ref kube.OwnerRef) (kube.Workload, error) {
	w, err := r.k.Workload(r.ctx, ref.Kind, ns, ref.Name)
	if err != nil || ref.Kind != "ReplicaSet" || w.Owner.Kind == "" {
		return w, err
	}
	return r.k.Workload(r.ctx, w.Owner.Kind, ns, w.Owner.Name)
}

// workloadPods lists the pods of w. A Job is found by the job-name label.
func (r *resolver) workloadPods(w kube.Workload) error {
	sel := w.Selector
	if w.Kind == "Job" {
		sel = map[string]string{"job-name": w.Name}
	}
	if len(sel) == 0 {
		r.t.NoTarget = noSelectorExpr
		return nil
	}
	return r.listPods(w.Namespace, sel)
}

func (r *resolver) listPods(ns string, sel map[string]string) error {
	pods, more, err := r.k.Pods(r.ctx, ns, sel)
	if err != nil {
		return r.fail(err)
	}
	r.addPods(pods, more)
	return nil
}

// addPods adds pods not yet found; more marks a list the API server cut.
func (r *resolver) addPods(pods []kube.Pod, more bool) {
	r.t.MorePods = r.t.MorePods || more
	for _, p := range pods {
		if !slices.ContainsFunc(r.pods, func(q kube.Pod) bool { return q.Namespace == p.Namespace && q.Name == p.Name }) {
			r.pods = append(r.pods, p)
		}
	}
}

func (r *resolver) pod() error {
	ns, name := r.p.Namespace, r.p.Name
	pod, err := r.k.Pod(r.ctx, ns, name)
	if errors.Is(err, kube.ErrNotFound) {
		return r.podGone()
	}
	if err != nil {
		return r.fail(err)
	}
	r.t.Focus = name
	r.pods = []kube.Pod{pod}
	if pod.Owner.Kind == "" {
		return nil
	}
	w, err := r.owner(ns, pod.Owner)
	if fatal(err) {
		return err
	}
	if err != nil {
		return nil // owner unreadable: the pod alone is still useful
	}
	r.t.Workload = &w
	if len(w.Selector) == 0 {
		return nil // matchExpressions: no siblings
	}
	pods, more, err := r.k.Pods(r.ctx, ns, w.Selector)
	if fatal(err) {
		return err
	}
	r.addPods(pods, more) // siblings are a bonus; the pod itself was found
	return nil
}

var ordinal = regexp.MustCompile(`-[0-9]+$`)

// podGone guesses the owner of a pod that no longer exists from the
// generated suffixes of its name: StatefulSet, ReplicaSet, then Deployment. A
// name without such a suffix guesses nothing, so a Job pod such as
// api-migrate-7xkq2 never shows an unrelated Deployment api.
func (r *resolver) podGone() error {
	ns, name := r.p.Namespace, r.p.Name
	r.t.OriginalPodGone = true
	var guesses []kube.OwnerRef
	// An ordinal suffix is most likely a StatefulSet; an unrelated
	// Deployment named like the prefix must not win.
	if loc := ordinal.FindStringIndex(name); loc != nil {
		guesses = append(guesses, kube.OwnerRef{Kind: "StatefulSet", Name: name[:loc[0]]})
	}
	if loc := ownerSuffixes[2].FindStringIndex(name); loc != nil {
		guesses = append(guesses, kube.OwnerRef{Kind: "ReplicaSet", Name: name[:loc[0]]})
	}
	if loc := ownerSuffixes[0].FindStringIndex(name); loc != nil {
		guesses = append(guesses, kube.OwnerRef{Kind: "Deployment", Name: name[:loc[0]]})
	}
	var lastErr error // last error that was not "not found"
	for _, g := range guesses {
		w, err := r.owner(ns, g)
		if fatal(err) {
			return err
		}
		if err != nil {
			if !errors.Is(err, kube.ErrNotFound) {
				lastErr = err
			}
			continue
		}
		r.t.Workload = &w
		return r.workloadPods(w)
	}
	if lastErr != nil {
		return r.fail(lastErr)
	}
	r.t.NoTarget = "not found"
	return nil
}

func (r *resolver) workload() error {
	w, err := r.k.Workload(r.ctx, r.p.WorkloadKind, r.p.Namespace, r.p.Name)
	if err == nil && w.Kind == "HorizontalPodAutoscaler" {
		w, err = r.k.Workload(r.ctx, w.ScaleTarget.Kind, r.p.Namespace, w.ScaleTarget.Name)
	}
	if err != nil {
		return r.fail(err)
	}
	r.t.Workload = &w
	return r.workloadPods(w)
}

func (r *resolver) selector(sel map[string]string) error {
	return r.listPods(r.p.Namespace, sel)
}

func (r *resolver) service(ref ServiceRef) error {
	r.t.Services = append(r.t.Services, ref)
	sel, err := r.k.Service(r.ctx, ref.Namespace, ref.Name)
	if err != nil {
		return r.fail(err)
	}
	if len(sel) == 0 {
		r.t.NoTarget = "service has no selector"
		return nil
	}
	return r.listPods(ref.Namespace, sel)
}

func (r *resolver) namespace() error {
	pods, more, err := r.k.FirstPods(r.ctx, r.p.Namespace, namespaceLimit+1)
	if err != nil {
		return r.fail(err)
	}
	if more || len(pods) > namespaceLimit {
		r.t.NoTarget = "more than 20 pods in namespace"
		return nil
	}
	owners := map[string]bool{}
	for _, p := range pods {
		owners[ownerGuess(p.Name)] = true
	}
	if len(owners) > 1 {
		r.t.NoTarget = "pods have different owners"
		return nil
	}
	r.addPods(pods, false) // a cut list ended in NoTarget above
	return nil
}

func (r *resolver) route() error {
	rt, err := r.k.Route(r.ctx, r.p.WorkloadKind, r.p.Namespace, r.p.Name)
	if errors.Is(err, kube.ErrNotFound) {
		r.t.NoTarget = "route not found"
		return nil
	}
	if err != nil {
		return r.fail(err)
	}
	if r.p.RouteRule < 0 || r.p.RouteRule >= len(rt.Rules) {
		r.t.NoTarget = "route has no rule " + strconv.Itoa(r.p.RouteRule)
		return nil
	}
	refs := r.backends(rt)
	if len(refs) == 0 {
		r.t.NoTarget = "route rule has no service backends"
		return nil
	}
	// A backend that cannot be read does not hide the others; its reason is
	// kept for when no backend yields pods.
	var first string
	for _, ref := range refs {
		r.t.NoTarget = ""
		if ref.Reason != "" {
			r.t.Services = append(r.t.Services, ref)
			r.t.NoTarget = ref.Reason
		} else if err := r.service(ref); err != nil {
			return err
		}
		if first == "" {
			first = r.t.NoTarget
		}
	}
	r.t.NoTarget = ""
	if len(r.pods) == 0 {
		r.t.NoTarget = first
	}
	return nil
}

// backends returns at most maxBackends Service backends of the plan's rule.
// Their namespaces come from the route, past the planner's checks, so one that
// is excluded or invalid is marked and never read.
func (r *resolver) backends(rt kube.Route) []ServiceRef {
	var refs []ServiceRef
	for _, b := range rt.Rules[r.p.RouteRule] {
		if (b.Kind != "" && b.Kind != "Service") || len(refs) == maxBackends {
			continue
		}
		ref := ServiceRef{Namespace: cmp.Or(b.Namespace, rt.Namespace), Name: b.Name}
		if len(validation.IsDNS1123Label(ref.Namespace)) > 0 || slices.Contains(r.p.Excluded, ref.Namespace) {
			ref.Reason = "excluded"
		}
		refs = append(refs, ref)
	}
	return refs
}

// problemFirst sorts pods in place: not ready or waiting first, then by
// restarts descending, then by name.
func problemFirst(pods []kube.Pod) {
	slices.SortStableFunc(pods, func(a, b kube.Pod) int {
		if c := cmp.Compare(b2i(isProblem(b)), b2i(isProblem(a))); c != 0 {
			return c
		}
		if c := cmp.Compare(restarts(b), restarts(a)); c != 0 {
			return c
		}
		return cmp.Compare(a.Name, b.Name)
	})
}

func isProblem(p kube.Pod) bool {
	for _, c := range p.Containers {
		if !c.Ready || c.State == "waiting" {
			return true
		}
	}
	return false
}

func restarts(p kube.Pod) int32 {
	var n int32
	for _, c := range p.Containers {
		n += c.RestartCount
	}
	return n
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

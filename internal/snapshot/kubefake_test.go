// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package snapshot

import (
	"context"
	"sort"
	"time"

	"github.com/cicdteam/alertdesk/internal/kube"
)

// kubeFake is an in-memory Kube. Maps are keyed by "ns/name" (workloads by
// "Kind/ns/name", routes likewise, nodes by name). A set err fails every call.
type kubeFake struct {
	err       error            // fails every call
	errs      map[string]error // fails calls of one method
	more      bool             // Pods reports a cut list
	calls     map[string]int
	pods      map[string]kube.Pod
	byIP      map[string][]kube.Pod
	nodes     map[string]kube.Node
	events    map[string][]kube.Event // by UID, or "Node/name"
	logs      map[string]string       // "ns/pod/container"
	services  map[string]map[string]string
	workloads map[string]kube.Workload
	revisions map[string][]kube.Revision // by workload name
	endpoints map[string]kube.Endpoints
	routes    map[string]kube.Route
	denied    map[string]bool // services ("ns/name") that answer ErrForbidden
	eventQs   []kube.EventQuery
	logCalls  []logCall
}

// logCall is one recorded Log call.
type logCall struct {
	ns, pod, container string
	opts               kube.LogOptions
	deadline           time.Time // of the call's context; zero when none
}

func newKubeFake() *kubeFake {
	return &kubeFake{
		calls:     map[string]int{},
		pods:      map[string]kube.Pod{},
		byIP:      map[string][]kube.Pod{},
		nodes:     map[string]kube.Node{},
		events:    map[string][]kube.Event{},
		logs:      map[string]string{},
		services:  map[string]map[string]string{},
		workloads: map[string]kube.Workload{},
		revisions: map[string][]kube.Revision{},
		endpoints: map[string]kube.Endpoints{},
		routes:    map[string]kube.Route{},
	}
}

func (f *kubeFake) addPod(p kube.Pod)           { f.pods[p.Namespace+"/"+p.Name] = p }
func (f *kubeFake) addWorkload(w kube.Workload) { f.workloads[w.Kind+"/"+w.Namespace+"/"+w.Name] = w }

func (f *kubeFake) enter(method string) error {
	f.calls[method]++
	if e := f.errs[method]; e != nil {
		return e
	}
	return f.err
}

func matches(p kube.Pod, sel map[string]string) bool {
	for k, v := range sel {
		if p.Labels[k] != v {
			return false
		}
	}
	return true
}

func sortedPods(m []kube.Pod) []kube.Pod {
	sort.Slice(m, func(i, j int) bool { return m[i].Name < m[j].Name })
	return m
}

func (f *kubeFake) Pod(_ context.Context, ns, name string) (kube.Pod, error) {
	if err := f.enter("Pod"); err != nil {
		return kube.Pod{}, err
	}
	p, ok := f.pods[ns+"/"+name]
	if !ok {
		return kube.Pod{}, kube.ErrNotFound
	}
	return p, nil
}

func (f *kubeFake) Pods(_ context.Context, ns string, sel map[string]string) ([]kube.Pod, bool, error) {
	if err := f.enter("Pods"); err != nil {
		return nil, false, err
	}
	var out []kube.Pod
	for _, p := range f.pods {
		if p.Namespace == ns && matches(p, sel) {
			out = append(out, p)
		}
	}
	return sortedPods(out), f.more, nil
}

func (f *kubeFake) PodsOnNode(_ context.Context, node string) ([]kube.Pod, error) {
	if err := f.enter("PodsOnNode"); err != nil {
		return nil, err
	}
	var out []kube.Pod
	for _, p := range f.pods {
		if p.Node == node {
			out = append(out, p)
		}
	}
	return sortedPods(out), nil
}

func (f *kubeFake) PodsByIP(_ context.Context, ip string) ([]kube.Pod, error) {
	if err := f.enter("PodsByIP"); err != nil {
		return nil, err
	}
	return f.byIP[ip], nil
}

func (f *kubeFake) FirstPods(_ context.Context, ns string, n int64) ([]kube.Pod, bool, error) {
	if err := f.enter("FirstPods"); err != nil {
		return nil, false, err
	}
	var out []kube.Pod
	for _, p := range f.pods {
		if p.Namespace == ns {
			out = append(out, p)
		}
	}
	sortedPods(out)
	if int64(len(out)) > n {
		return out[:n], true, nil
	}
	return out, false, nil
}

func (f *kubeFake) Node(_ context.Context, name string) (kube.Node, error) {
	if err := f.enter("Node"); err != nil {
		return kube.Node{}, err
	}
	n, ok := f.nodes[name]
	if !ok {
		return kube.Node{}, kube.ErrNotFound
	}
	return n, nil
}

func (f *kubeFake) Events(_ context.Context, q kube.EventQuery) ([]kube.Event, error) {
	if err := f.enter("Events"); err != nil {
		return nil, err
	}
	f.eventQs = append(f.eventQs, q)
	if q.UID != "" {
		return f.events[q.UID], nil
	}
	return f.events[q.Kind+"/"+q.Name], nil
}

func (f *kubeFake) Workload(_ context.Context, kind, ns, name string) (kube.Workload, error) {
	if err := f.enter("Workload"); err != nil {
		return kube.Workload{}, err
	}
	w, ok := f.workloads[kind+"/"+ns+"/"+name]
	if !ok {
		return kube.Workload{}, kube.ErrNotFound
	}
	return w, nil
}

func (f *kubeFake) Revisions(_ context.Context, w kube.Workload) ([]kube.Revision, error) {
	if err := f.enter("Revisions"); err != nil {
		return nil, err
	}
	return f.revisions[w.Name], nil
}

func (f *kubeFake) Service(_ context.Context, ns, name string) (map[string]string, error) {
	if err := f.enter("Service"); err != nil {
		return nil, err
	}
	if f.denied[ns+"/"+name] {
		return nil, kube.ErrForbidden
	}
	s, ok := f.services[ns+"/"+name]
	if !ok {
		return nil, kube.ErrNotFound
	}
	return s, nil
}

func (f *kubeFake) Log(ctx context.Context, ns, pod, container string, o kube.LogOptions) (string, error) {
	d, _ := ctx.Deadline()
	f.logCalls = append(f.logCalls, logCall{ns, pod, container, o, d})
	if err := f.enter("Log"); err != nil {
		return "", err
	}
	l, ok := f.logs[ns+"/"+pod+"/"+container]
	if !ok {
		return "", kube.ErrNotFound
	}
	return l, nil
}

func (f *kubeFake) Endpoints(_ context.Context, ns, service string) (kube.Endpoints, error) {
	if err := f.enter("Endpoints"); err != nil {
		return kube.Endpoints{}, err
	}
	return f.endpoints[ns+"/"+service], nil
}

func (f *kubeFake) Route(_ context.Context, kind, ns, name string) (kube.Route, error) {
	if err := f.enter("Route"); err != nil {
		return kube.Route{}, err
	}
	r, ok := f.routes[kind+"/"+ns+"/"+name]
	if !ok {
		return kube.Route{}, kube.ErrNotFound
	}
	return r, nil
}

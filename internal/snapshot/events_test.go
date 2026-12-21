// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package snapshot

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/cicdteam/alertdesk/internal/kube"
)

func TestGroupEvents(t *testing.T) {
	now := t0
	var evs []kube.Event
	for i := range 12 {
		evs = append(evs, kube.Event{Object: "Pod/api-x", Type: "Warning", Reason: "BackOff", Message: fmt.Sprint("m", i), Count: 1, First: now.Add(-time.Duration(i+1) * time.Minute), Last: now.Add(-time.Duration(i) * time.Minute)})
	}
	evs = append(evs, kube.Event{Object: "Pod/api-x", Type: "Warning", Reason: "Killing", Message: "liveness", Count: 1, Last: now})
	for i := range 40 {
		evs = append(evs, kube.Event{Object: fmt.Sprintf("Pod/p%d", i%3), Type: "Warning", Reason: "DNSConfigForming", Count: 1, Last: now.Add(-time.Minute)})
	}
	evs = append(evs,
		kube.Event{Object: "Pod/api-x", Type: "Normal", Reason: "Pulled", Count: 1, Last: now},
		kube.Event{Object: "Pod/api-x", Type: "Normal", Reason: "Pulled", Count: 1, Last: now.Add(-time.Minute)},
		kube.Event{Object: "Pod/api-x", Type: "Warning", Reason: "Old", Count: 1, Last: now.Add(-2 * time.Hour)},
	)
	got := groupEvents(evs, now.Add(-time.Hour), map[string]bool{"DNSConfigForming": true})
	type row struct {
		Object, Reason string
		Count          int32
		Noisy          bool
	}
	var rows []row
	for _, g := range got {
		rows = append(rows, row{g.Object, g.Reason, g.Count, g.Noisy})
	}
	want := []row{
		{"Pod/api-x", "Killing", 1, false},
		{"Pod/api-x", "BackOff", 12, false},
		{"*", "DNSConfigForming", 40, true},
		{"Pod/api-x", "Pulled", 2, false},
	}
	if d := cmp.Diff(want, rows); d != "" {
		t.Errorf("groupEvents() rows mismatch (-want +got):\n%s", d)
	}
	if got[1].Message != "m0" {
		t.Errorf("BackOff Message = %q, want latest m0", got[1].Message)
	}
}

func TestCollectEventsCallsBounded(t *testing.T) {
	f := apiFake(0)
	f.workloads["Deployment/shop/api"] = kube.Workload{Kind: "Deployment", Namespace: "shop", Name: "api", UID: "wl", Selector: appSel}
	f.revisions["api"] = []kube.Revision{{Name: "api-7d9f8c6b5", UID: "rs", Revision: 1}}
	f.nodes["w1"] = kube.Node{Name: "w1"}
	for i := range 30 {
		f.addPod(kube.Pod{
			Namespace: "shop", Name: fmt.Sprintf("api-7d9f8c6b5-x%02d", i), UID: fmt.Sprintf("u%02d", i), Node: "w1", Labels: appSel,
			Owner:      kube.OwnerRef{Kind: "ReplicaSet", Name: "api-7d9f8c6b5"},
			Containers: []kube.Container{{Name: "api", Ready: false}},
		})
	}
	lim := testLim
	lim.Budget = 100
	r, err := Collect(t.Context(), f, Plan{Kind: TargetWorkload, WorkloadKind: "Deployment", Namespace: "shop", Name: "api", NodeName: "w1"}, testAlert(), lim, t0)
	if err != nil {
		t.Fatal(err)
	}
	// Events have no watch cache: each call reads the namespace's events from
	// etcd, so one pod stands for its siblings.
	want := []kube.EventQuery{{Namespace: "shop", UID: "u00"}, {Namespace: "shop", UID: "wl"}, {Namespace: "shop", UID: "rs"}}
	if d := cmp.Diff(want, f.eventQs); d != "" {
		t.Errorf("event queries mismatch, want the first problem pod, workload and replica set (-want +got):\n%s", d)
	}
	if r.Doc.Events.Status != PartOK {
		t.Errorf("Events.Status = %q, want ok", r.Doc.Events.Status)
	}
}

// Node events are listed only for a node target: in namespace default the
// field selector is not served from an index, so every node's events are scanned.
func TestCollectEventsOfFocusPod(t *testing.T) {
	f := apiFake(0)
	f.addPod(kube.Pod{Namespace: "shop", Name: "sick", UID: "u-sick", Labels: appSel, Owner: kube.OwnerRef{Kind: "ReplicaSet", Name: "api-7d9f8c6b5"}, Containers: []kube.Container{{Name: "api"}}})
	f.addPod(kube.Pod{Namespace: "shop", Name: "focus", UID: "u-focus", Labels: appSel, Owner: kube.OwnerRef{Kind: "ReplicaSet", Name: "api-7d9f8c6b5"}, Containers: []kube.Container{{Name: "api", Ready: true}}})
	collect(t, f, podPlan("focus"))
	want := []kube.EventQuery{{Namespace: "shop", UID: "u-focus"}}
	if d := cmp.Diff(want, f.eventQs); d != "" {
		t.Errorf("event queries mismatch, want the focus pod only (-want +got):\n%s", d)
	}
}

func TestCollectNodeEventsOnlyForNodeTarget(t *testing.T) {
	nodeQ := kube.EventQuery{Namespace: "default", Kind: "Node", Name: "w1"}
	f := nodeFake()
	f.addPod(kube.Pod{Namespace: "shop", Name: "solo", UID: "u1", Node: "w1", Containers: []kube.Container{{Name: "c", Ready: false}}})
	collect(t, f, Plan{Kind: TargetPod, Namespace: "shop", Name: "solo", NodeName: "w1", NodeVia: "node"})
	if slices.Contains(f.eventQs, nodeQ) {
		t.Errorf("pod target event queries = %+v, want no node query", f.eventQs)
	}
	g := nodeFake()
	collect(t, g, Plan{Kind: TargetNone, NodeName: "w1", NodeVia: "node"})
	if !slices.Contains(g.eventQs, nodeQ) {
		t.Errorf("node target event queries = %+v, want %+v", g.eventQs, nodeQ)
	}
}

func TestCollectStopsLoopsWhenUnavailable(t *testing.T) {
	f := apiFake(0)
	for i := range 3 {
		f.addPod(kube.Pod{Namespace: "shop", Name: apiPod(i), UID: fmt.Sprint("u", i), Labels: appSel, Containers: []kube.Container{{Name: "api"}}})
	}
	f.errs = map[string]error{"Events": kube.ErrUnavailable}
	r := collect(t, f, Plan{Kind: TargetSelector, Namespace: "shop", Selector: appSel})
	if f.calls["Events"] != 1 || r.Doc.Events.Status != PartError {
		t.Errorf("Events calls = %d, status = %q; want 1, error", f.calls["Events"], r.Doc.Events.Status)
	}

	g := routeFake()
	g.services["shop/a"], g.services["shop/b"] = appSel, appSel
	g.addPod(kube.Pod{Namespace: "shop", Name: "a-1", Labels: appSel})
	g.errs = map[string]error{"Endpoints": kube.ErrUnavailable}
	r = collect(t, g, routePlan)
	if g.calls["Endpoints"] != 1 || r.Doc.Services.Status != PartError {
		t.Errorf("Endpoints calls = %d, status = %q; want 1, error", g.calls["Endpoints"], r.Doc.Services.Status)
	}
}

func TestCollectEventsForbiddenIsStatus(t *testing.T) {
	f := apiFake(0)
	f.addPod(kube.Pod{Namespace: "shop", Name: "p", UID: "u", Containers: []kube.Container{{Name: "c"}}})
	f.errs = map[string]error{"Events": kube.ErrForbidden}
	r := collect(t, f, podPlan("p"))
	if r.Doc.Events.Status != PartForbidden {
		t.Errorf("Events.Status = %q, want forbidden", r.Doc.Events.Status)
	}
}

func TestCollectOwnerRevisions(t *testing.T) {
	f := apiFake(0)
	f.workloads["Deployment/shop/api"] = kube.Workload{Kind: "Deployment", Namespace: "shop", Name: "api", Selector: appSel}
	for i := 1; i <= 7; i++ {
		f.revisions["api"] = append(f.revisions["api"], kube.Revision{Name: fmt.Sprint("rs", i), Revision: int64(i)})
	}
	f.addPod(kube.Pod{Namespace: "shop", Name: "a", Labels: appSel, Created: t0.Add(-time.Hour), Containers: []kube.Container{{Name: "c", Ready: true}}})
	f.addPod(kube.Pod{Namespace: "shop", Name: "b", Labels: appSel, Created: t0.Add(-time.Minute), Containers: []kube.Container{{Name: "c", Ready: true}}})
	r := collect(t, f, Plan{Kind: TargetWorkload, WorkloadKind: "Deployment", Namespace: "shop", Name: "api"})
	o := r.Doc.Owner
	if o.Status != PartOK {
		t.Fatalf("Owner.Status = %q, want ok", o.Status)
	}
	var revs []int64
	for _, v := range o.Data.Revisions {
		revs = append(revs, v.Revision)
	}
	if d := cmp.Diff([]int64{7, 6, 5, 4, 3}, revs); d != "" {
		t.Errorf("revisions mismatch (-want +got):\n%s", d)
	}
	if !o.Data.OldestPod.Equal(t0.Add(-time.Hour)) || !o.Data.NewestPod.Equal(t0.Add(-time.Minute)) {
		t.Errorf("pod ages = %v, %v", o.Data.OldestPod, o.Data.NewestPod)
	}
}

func TestCollectOwnerSkippedWithoutWorkload(t *testing.T) {
	f := apiFake(0)
	f.addPod(kube.Pod{Namespace: "shop", Name: "p", Containers: []kube.Container{{Name: "c", Ready: true}}})
	if got := collect(t, f, podPlan("p")).Doc.Owner.Status; got != PartSkipped {
		t.Errorf("Owner.Status = %q, want skipped", got)
	}
}

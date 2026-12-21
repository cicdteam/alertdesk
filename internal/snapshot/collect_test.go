// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package snapshot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/cicdteam/alertdesk/internal/kube"
	"github.com/cicdteam/alertdesk/internal/store"
)

var (
	t0      = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	testLim = Limits{
		Budget: 30, MaxPods: 50, DetailPods: 5, LogLines: 200, LogBytes: 65536,
		ReporterLogs: map[string]bool{"node-problem-detector": true},
	}
)

func testAlert() store.Alert {
	return store.Alert{Status: store.StatusFiring, StartsAt: t0}
}

func collect(t *testing.T, k Kube, p Plan) Result {
	t.Helper()
	r, err := Collect(context.Background(), k, p, testAlert(), testLim, t0.Add(10*time.Minute))
	if err != nil {
		t.Fatalf("Collect() error = %v", err)
	}
	return r
}

func TestCollectCrashLoopingPod(t *testing.T) {
	f := apiFake(0)
	f.workloads["Deployment/shop/api"] = kube.Workload{
		Kind: "Deployment", Namespace: "shop", Name: "api", Selector: appSel,
		Labels: map[string]string{"app.kubernetes.io/name": "shop-api"},
	}
	f.addPod(kube.Pod{
		Namespace: "shop", Name: "api-7d9f8c6b5-x1", Labels: appSel,
		Owner: kube.OwnerRef{Kind: "ReplicaSet", Name: "api-7d9f8c6b5"},
		Containers: []kube.Container{{
			Name: "api", Ready: true, RestartCount: 4,
			LastTerminated: &kube.Terminated{Reason: "OOMKilled", FinishedAt: t0.Add(5 * time.Minute)},
		}},
	})
	f.logs["shop/api-7d9f8c6b5-x1/api"] = "previous run"
	r := collect(t, f, podPlan("api-7d9f8c6b5-x1"))
	if r.Status != store.SnapshotOK {
		t.Errorf("Status = %q, want ok", r.Status)
	}
	if r.Doc.Version != 1 {
		t.Errorf("Version = %d, want 1", r.Doc.Version)
	}
	if r.App != "shop-api" {
		t.Errorf("App = %q, want shop-api", r.App)
	}
	pods := r.Doc.Pods.Data.Pods
	if r.Doc.Pods.Status != PartOK || len(pods) != 1 || !pods[0].Problem {
		t.Errorf("Pods = %+v, want one problem pod", r.Doc.Pods)
	}
	if r.Doc.Node.Status != PartSkipped {
		t.Errorf("Node.Status = %q, want skipped", r.Doc.Node.Status)
	}
}

func nodeFake() *kubeFake {
	f := newKubeFake()
	f.nodes["w1"] = kube.Node{Name: "w1"}
	term := func(reason string, at time.Time) []kube.Container {
		return []kube.Container{{Name: "c", Ready: true, LastTerminated: &kube.Terminated{Reason: reason, ExitCode: 1, FinishedAt: at}}}
	}
	f.addPod(kube.Pod{Namespace: "a", Name: "p1", Node: "w1", Containers: term("Error", t0.Add(3*time.Minute))})
	f.addPod(kube.Pod{Namespace: "a", Name: "p2", Node: "w1", Containers: term("OOMKilled", t0.Add(-3*time.Minute))})
	f.addPod(kube.Pod{Namespace: "a", Name: "p3", Node: "w1", Containers: term("Error", t0.Add(-30*time.Minute))})
	f.addPod(kube.Pod{Namespace: "a", Name: "p4", Node: "w1", Containers: []kube.Container{{Name: "c", Ready: false}}})
	return f
}

func TestCollectNodeDeaths(t *testing.T) {
	r := collect(t, nodeFake(), Plan{Kind: TargetNone, NodeName: "w1", NodeVia: "node"})
	n := r.Doc.Node
	if n.Status != PartOK {
		t.Fatalf("Node.Status = %q (%s), want ok", n.Status, n.Error)
	}
	want := []Death{
		{Namespace: "a", Pod: "p2", Container: "c", Reason: "OOMKilled", ExitCode: 1, FinishedAt: t0.Add(-3 * time.Minute)},
		{Namespace: "a", Pod: "p1", Container: "c", Reason: "Error", ExitCode: 1, FinishedAt: t0.Add(3 * time.Minute)},
	}
	if d := cmp.Diff(want, n.Data.DiedNearStart); d != "" {
		t.Errorf("DiedNearStart mismatch (-want +got):\n%s", d)
	}
	if n.Data.NotReadyPods != 1 {
		t.Errorf("NotReadyPods = %d, want 1", n.Data.NotReadyPods)
	}
	if r.Status != store.SnapshotOK || r.App != "" {
		t.Errorf("Status = %q, App = %q, want ok and empty", r.Status, r.App)
	}
}

func TestCollectPartFailureIsPartial(t *testing.T) {
	f := nodeFake()
	f.addPod(kube.Pod{Namespace: "shop", Name: "solo", Containers: []kube.Container{{Name: "c", Ready: true}}})
	f.errs = map[string]error{"PodsOnNode": kube.ErrForbidden}
	r := collect(t, f, Plan{Kind: TargetPod, Namespace: "shop", Name: "solo", NodeName: "w1"})
	if r.Doc.Node.Status != PartForbidden {
		t.Errorf("Node.Status = %q, want forbidden", r.Doc.Node.Status)
	}
	if r.Doc.Pods.Status != PartOK {
		t.Errorf("Pods.Status = %q, want ok", r.Doc.Pods.Status)
	}
	if r.Status != store.SnapshotPartial {
		t.Errorf("Status = %q, want partial", r.Status)
	}
}

func TestCollectServiceEndpoints(t *testing.T) {
	f := apiFake(1)
	f.services["shop/api"] = appSel
	f.endpoints["shop/api"] = kube.Endpoints{NotReady: 3}
	f.addPod(kube.Pod{Namespace: "ing", Name: "ctl-0", Node: "w1", Containers: []kube.Container{{Name: "nginx", Ready: false, RestartCount: 2}}})
	f.nodes["w1"] = kube.Node{Name: "w1"}
	p := Plan{
		Kind: TargetService, Namespace: "shop", Name: "api",
		Reporter: &PodRef{Namespace: "ing", Name: "ctl-0", Container: "nginx"},
	}
	r := collect(t, f, p)
	svc := r.Doc.Services
	if svc.Status != PartOK || len(svc.Data) != 1 || svc.Data[0].Endpoints.Ready != 0 || svc.Data[0].Endpoints.NotReady != 3 {
		t.Errorf("Services = %+v, want api with 0 ready, 3 not ready", svc)
	}
	rep := r.Doc.Target.Reporter
	if rep == nil || rep.Ready || rep.Restarts != 2 || rep.Pod != "ctl-0" || rep.Container != "nginx" {
		t.Errorf("Reporter = %+v, want not ready ctl-0 with 2 restarts", rep)
	}
}

func TestCollectNoTarget(t *testing.T) {
	f := newKubeFake()
	r := collect(t, f, podPlan("ghost"))
	if r.Status != store.SnapshotNoTarget {
		t.Errorf("Status = %q, want no_target", r.Status)
	}
	if f.calls["PodsOnNode"] != 0 || f.calls["Node"] != 0 {
		t.Errorf("node calls = %v, want none", f.calls)
	}
	if r.Doc.Pods.Status != PartNotFound || r.Doc.Target.NoTarget == "" {
		t.Errorf("Pods = %q, NoTarget = %q", r.Doc.Pods.Status, r.Doc.Target.NoTarget)
	}
}

func TestCollectBudget(t *testing.T) {
	f := nodeFake()
	f.addPod(kube.Pod{Namespace: "shop", Name: "solo", Containers: []kube.Container{{Name: "c", Ready: true}}})
	lim := testLim
	lim.Budget = 1
	r, err := Collect(context.Background(), f, Plan{Kind: TargetPod, Namespace: "shop", Name: "solo", NodeName: "w1"}, testAlert(), lim, t0)
	if err != nil {
		t.Fatal(err)
	}
	if r.Doc.Pods.Status != PartOK || r.Doc.Node.Status != PartBudget || r.Status != store.SnapshotPartial {
		t.Errorf("pods = %q, node = %q, status = %q; want ok, budget, partial", r.Doc.Pods.Status, r.Doc.Node.Status, r.Status)
	}
}

func TestCollectUnavailableBeforeResolve(t *testing.T) {
	f := newKubeFake()
	f.err = kube.ErrUnavailable
	_, err := Collect(context.Background(), f, podPlan("x"), testAlert(), testLim, t0)
	if !errors.Is(err, kube.ErrUnavailable) {
		t.Errorf("Collect() error = %v, want ErrUnavailable", err)
	}
}

func TestCollectUnavailableAfterResolveFailsPart(t *testing.T) {
	f := nodeFake()
	f.errs = map[string]error{"Node": kube.ErrUnavailable, "Events": kube.ErrUnavailable}
	r := collect(t, f, Plan{Kind: TargetNone, NodeName: "w1"})
	if r.Doc.Node.Status != PartError || r.Doc.Node.Error == "" || r.Status != store.SnapshotFailed {
		t.Errorf("node = %+v, status = %q; want error with text, failed", r.Doc.Node, r.Status)
	}
}

func TestCollectPodsForbiddenIsPartial(t *testing.T) {
	f := nodeFake()
	f.errs = map[string]error{"Pod": kube.ErrForbidden}
	r := collect(t, f, Plan{Kind: TargetPod, Namespace: "shop", Name: "x", NodeName: "w1"})
	if r.Doc.Pods.Status != PartForbidden || r.Doc.Node.Status != PartOK || r.Status != store.SnapshotPartial {
		t.Errorf("pods = %q, node = %q, status = %q; want forbidden, ok, partial", r.Doc.Pods.Status, r.Doc.Node.Status, r.Status)
	}
}

func TestCollectPodsNotFound(t *testing.T) {
	f := nodeFake()
	r := collect(t, f, Plan{Kind: TargetPod, Namespace: "shop", Name: "gone-7d9f8c6b5-x1", NodeName: "w1"})
	if r.Doc.Pods.Status != PartNotFound || r.Status != store.SnapshotPartial {
		t.Errorf("pods = %q, status = %q; want not_found, partial", r.Doc.Pods.Status, r.Status)
	}
}

func TestCollectNodeBeforeServices(t *testing.T) {
	f := nodeFake()
	f.services["shop/api"] = appSel
	lim := testLim
	lim.Budget = 4 // Service, Pods, Node, PodsOnNode; Endpoints starves
	r, err := Collect(context.Background(), f, Plan{Kind: TargetService, Namespace: "shop", Name: "api", NodeName: "w1"}, testAlert(), lim, t0)
	if err != nil {
		t.Fatal(err)
	}
	if r.Doc.Node.Status == PartBudget {
		t.Errorf("Node.Status = budget, want node collected before services")
	}
}

func TestDocumentJSONShape(t *testing.T) {
	d := Document{
		Version: 1,
		Target:  TargetView{Kind: "route", Namespace: "shop", Name: "api", WorkloadKind: "HTTPRoute", RouteRule: new(0), Container: "envoy", Focus: "api-1"},
		Pods: Part[PodsView]{Status: PartOK, Data: PodsView{Total: 1, Pods: []PodView{{
			Pod: kube.Pod{Namespace: "a", Name: "p", Containers: []kube.Container{{
				Name: "c", RestartCount: 1,
				LastTerminated: &kube.Terminated{Reason: "OOMKilled", ExitCode: 137},
			}}},
			Problem: true,
		}}}},
		Node:   Part[NodeView]{Status: PartOK, Data: NodeView{Node: kube.Node{Name: "w1"}}},
		Events: Part[[]EventGroup]{Status: PartOK, Data: []EventGroup{{Object: "Pod/p", Type: "Warning", Reason: "BackOff", Message: "back", Count: 3, Noisy: true}}},
		Owner: Part[OwnerView]{Status: PartOK, Data: OwnerView{
			Workload:  kube.Workload{Kind: "Deployment", Namespace: "a", Name: "d"},
			Revisions: []kube.Revision{{Name: "rs1", UID: "u1", Revision: 2, Replicas: 1}},
		}},
		Logs: Part[[]LogView]{Status: PartOK, Data: []LogView{{Pod: "p", Container: "c", Previous: true, Text: "x", Truncated: true}}},
	}
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"version":1,"taken_at":"0001-01-01T00:00:00Z","after_resolve":false,` +
		`"target":{"kind":"route","namespace":"shop","name":"api","workload_kind":"HTTPRoute","route_rule":0,"container":"envoy","focus":"api-1"},` +
		`"pods":{"status":"ok","data":{"total":1,"pods":[{"namespace":"a","name":"p","containers":[{"name":"c","ready":false,"restart_count":1,` +
		`"last_terminated":{"reason":"OOMKilled","exit_code":137}}],"problem":true}]}},` +
		`"node":{"status":"ok","data":{"node":{"name":"w1"},"not_ready_pods":0,"died_near_start":null}},` +
		`"services":{"status":""},` +
		`"events":{"status":"ok","data":[{"object":"Pod/p","type":"Warning","reason":"BackOff","message":"back","count":3,"noisy":true}]},` +
		`"owner":{"status":"ok","data":{"workload":{"kind":"Deployment","namespace":"a","name":"d","generation":0,"observed_generation":0,"replicas":0,"ready_replicas":0},` +
		`"revisions":[{"name":"rs1","uid":"u1","revision":2,"replicas":1}]}},` +
		`"logs":{"status":"ok","data":[{"pod":"p","container":"c","previous":true,"text":"x","truncated":true}]}}`
	if got := string(b); got != want {
		t.Errorf("json =\n%s\nwant\n%s", got, want)
	}
	b, _ = json.Marshal(Document{Node: Part[NodeView]{Status: PartSkipped}})
	if !strings.Contains(string(b), `"node":{"status":"skipped"}`) {
		t.Errorf("skipped node json = %s", b)
	}
}

func TestCollectFlagsUnavailablePart(t *testing.T) {
	f := apiFake(1)
	f.errs = map[string]error{"Revisions": kube.ErrUnavailable}
	r := collect(t, f, podPlan(apiPod(0)))
	if !r.Unavailable {
		t.Error("Unavailable = false, want true")
	}
	if r2 := collect(t, apiFake(1), podPlan(apiPod(0))); r2.Unavailable {
		t.Error("healthy Unavailable = true, want false")
	}
}

func TestCollectNodeDropsExcludedNamespaces(t *testing.T) {
	f := nodeFake()
	f.addPod(kube.Pod{Namespace: "vault", Name: "v1", Node: "w1", Containers: []kube.Container{{
		Name: "c", LastTerminated: &kube.Terminated{Reason: "OOMKilled", FinishedAt: t0},
	}}})
	r := collect(t, f, Plan{Kind: TargetNone, NodeName: "w1", NodeVia: "node", Excluded: []string{"vault"}})
	n := r.Doc.Node.Data
	if n.NotReadyPods != 1 || len(n.DiedNearStart) != 2 {
		t.Errorf("NotReadyPods = %d, deaths = %+v; want vault pods left out", n.NotReadyPods, n.DiedNearStart)
	}
}

func TestCollectTargetless(t *testing.T) {
	pl := NewPlanner(loadConfig(t, ""))
	tests := []struct {
		name    string
		plan    Plan
		key     string
		noTgt   string
		hostPod bool
	}{
		{name: "no labels", plan: Plan{Kind: TargetNone}, noTgt: "no target in labels"},
		{name: "blackbox instance", plan: pl.Plan(map[string]string{"instance": "host.example:443"}, "c1"), key: "n:host.example", noTgt: "instance is not a node"},
		{name: "instance IP", plan: pl.Plan(map[string]string{"instance": "10.0.0.7:9100"}, "c1"), key: "n:10.0.0.7", noTgt: "instance is not a node"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.plan.Kind != TargetNone || tt.plan.Key != tt.key {
				t.Fatalf("plan = %+v, want kind none, key %q", tt.plan, tt.key)
			}
			f := newKubeFake()
			r := collect(t, f, tt.plan)
			if r.Status != store.SnapshotNoTarget || r.Doc.Target.NoTarget != tt.noTgt {
				t.Errorf("Status = %q, NoTarget = %q; want no_target, %q", r.Status, r.Doc.Target.NoTarget, tt.noTgt)
			}
			if r.Doc.Node.Status != PartSkipped || r.Doc.Target.Node != "" || f.calls["Events"] != 0 {
				t.Errorf("Node = %q, Target.Node = %q, Events calls = %d; want skipped, none, 0", r.Doc.Node.Status, r.Doc.Target.Node, f.calls["Events"])
			}
		})
	}
}

func TestCollectUnauthorized(t *testing.T) {
	f := nodeFake()
	f.errs = map[string]error{"Node": fmt.Errorf("%w: token expired", kube.ErrUnauthorized)}
	r := collect(t, f, Plan{Kind: TargetNone, NodeName: "w1", NodeVia: "node"})
	if n := r.Doc.Node; n.Status != PartError || n.Error != "unauthorized" {
		t.Errorf("Node = %+v, want error unauthorized", n)
	}
	if !r.Unauthorized {
		t.Error("Unauthorized = false, want true")
	}

	g := newKubeFake()
	g.err = kube.ErrUnauthorized
	r = collect(t, g, podPlan("p"))
	if r.Doc.Target.NoTarget != "unauthorized" || r.Doc.Pods.Error != "unauthorized" || !r.Unauthorized {
		t.Errorf("NoTarget = %q, Pods = %+v, Unauthorized = %v; want unauthorized", r.Doc.Target.NoTarget, r.Doc.Pods, r.Unauthorized)
	}
}

func TestCollectTargetViewForTheSPA(t *testing.T) {
	f := routeFake()
	p := routePlan
	p.Container = "envoy"
	r := collect(t, f, p)
	want := TargetView{Kind: "route", Namespace: "shop", Name: "api", WorkloadKind: "HTTPRoute", RouteRule: new(0), Container: "envoy", NoTarget: "not found"}
	if d := cmp.Diff(want, r.Doc.Target); d != "" {
		t.Errorf("Target mismatch (-want +got):\n%s", d)
	}
}

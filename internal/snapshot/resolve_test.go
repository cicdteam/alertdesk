// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package snapshot

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/cicdteam/alertdesk/internal/kube"
)

var appSel = map[string]string{"app": "api"}

// apiPod is the name of the i-th pod of ReplicaSet api-7d9f8c6b5, with a
// suffix from the generated-name alphabet (digits become consonants).
func apiPod(i int) string {
	return "api-7d9f8c6b5-x" + strings.Map(func(r rune) rune { return rune("bcdfghjklm"[r-'0']) }, fmt.Sprintf("%04d", i))
}

// apiFake has Deployment shop/api with RS api-7d9f8c6b5 and n pods.
func apiFake(n int) *kubeFake {
	f := newKubeFake()
	f.addWorkload(kube.Workload{Kind: "Deployment", Namespace: "shop", Name: "api", Selector: appSel})
	f.addWorkload(kube.Workload{Kind: "ReplicaSet", Namespace: "shop", Name: "api-7d9f8c6b5", Owner: kube.OwnerRef{Kind: "Deployment", Name: "api"}})
	for i := range n {
		f.addPod(kube.Pod{
			Namespace: "shop", Name: apiPod(i), Labels: appSel,
			Owner:      kube.OwnerRef{Kind: "ReplicaSet", Name: "api-7d9f8c6b5"},
			Containers: []kube.Container{{Name: "api", Ready: true}},
		})
		f.logs["shop/"+apiPod(i)+"/api"] = "started"
	}
	return f
}

func podPlan(name string) Plan {
	return Plan{Kind: TargetPod, Namespace: "shop", Name: name, Why: "why"}
}

func TestResolvePodWithOwner(t *testing.T) {
	f := apiFake(2)
	f.addPod(kube.Pod{Namespace: "shop", Name: "api-7d9f8c6b5-x2b4z", Labels: appSel, Owner: kube.OwnerRef{Kind: "ReplicaSet", Name: "api-7d9f8c6b5"}})
	got, err := Resolve(context.Background(), f, podPlan("api-7d9f8c6b5-x2b4z"), 50)
	if err != nil {
		t.Fatal(err)
	}
	if got.Workload == nil || got.Workload.Name != "api" {
		t.Errorf("Workload = %+v, want api", got.Workload)
	}
	if len(got.Pods) != 3 || got.TotalPods != 3 {
		t.Errorf("pods = %d, total = %d, want 3", len(got.Pods), got.TotalPods)
	}
	if got.Focus != "api-7d9f8c6b5-x2b4z" || got.OriginalPodGone {
		t.Errorf("Focus = %q, gone = %v", got.Focus, got.OriginalPodGone)
	}
	if got.Why != "why" {
		t.Errorf("Why = %q", got.Why)
	}
}

func TestResolvePodWithoutOwner(t *testing.T) {
	f := newKubeFake()
	f.addPod(kube.Pod{Namespace: "shop", Name: "solo"})
	got, err := Resolve(context.Background(), f, podPlan("solo"), 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Pods) != 1 || got.Workload != nil {
		t.Errorf("pods = %d, workload = %v", len(got.Pods), got.Workload)
	}
}

func TestResolvePodGoneFallsBackToReplicaSet(t *testing.T) {
	f := apiFake(3)
	got, err := Resolve(context.Background(), f, podPlan("api-7d9f8c6b5-zzzzz"), 50)
	if err != nil {
		t.Fatal(err)
	}
	if !got.OriginalPodGone || got.Workload == nil || got.Workload.Name != "api" || len(got.Pods) != 3 {
		t.Errorf("got %+v", got)
	}
}

func TestResolvePodAndReplicaSetGoneFallsBackToDeployment(t *testing.T) {
	f := apiFake(3)
	delete(f.workloads, "ReplicaSet/shop/api-7d9f8c6b5")
	got, err := Resolve(context.Background(), f, podPlan("api-7d9f8c6b5-zzzzz"), 50)
	if err != nil {
		t.Fatal(err)
	}
	if !got.OriginalPodGone || got.Workload == nil || got.Workload.Name != "api" || len(got.Pods) != 3 {
		t.Errorf("got %+v", got)
	}
}

func TestResolveStatefulSetPodGone(t *testing.T) {
	f := newKubeFake()
	f.addWorkload(kube.Workload{Kind: "StatefulSet", Namespace: "shop", Name: "web", Selector: map[string]string{"app": "web"}})
	f.addPod(kube.Pod{Namespace: "shop", Name: "web-1", Labels: map[string]string{"app": "web"}})
	got, err := Resolve(context.Background(), f, podPlan("web-0"), 50)
	if err != nil {
		t.Fatal(err)
	}
	if !got.OriginalPodGone || got.Workload == nil || got.Workload.Name != "web" || len(got.Pods) != 1 {
		t.Errorf("got %+v", got)
	}
}

func TestResolvePodNothingFound(t *testing.T) {
	got, err := Resolve(context.Background(), newKubeFake(), podPlan("api-7d9f8c6b5-zzzzz"), 50)
	if err != nil {
		t.Fatal(err)
	}
	if got.NoTarget == "" || !got.OriginalPodGone {
		t.Errorf("got %+v", got)
	}
}

func TestResolveNodeByIP(t *testing.T) {
	f := newKubeFake()
	f.byIP["10.0.0.9"] = []kube.Pod{{Name: "a", Node: "w9"}, {Name: "b", Node: "w1", HostNetwork: true}}
	got, err := Resolve(context.Background(), f, Plan{NodeIP: "10.0.0.9", NodeVia: "instance"}, 50)
	if err != nil {
		t.Fatal(err)
	}
	if got.Node != "w1" || !strings.Contains(got.NodeVia, "by IP") {
		t.Errorf("Node = %q via %q", got.Node, got.NodeVia)
	}
}

func TestResolveNodeName(t *testing.T) {
	got, err := Resolve(context.Background(), newKubeFake(), Plan{NodeName: "w3", NodeVia: "node"}, 50)
	if err != nil {
		t.Fatal(err)
	}
	if got.Node != "w3" || got.NodeVia != "node" {
		t.Errorf("Node = %q via %q", got.Node, got.NodeVia)
	}
}

func TestResolveReporterDaemonSetNode(t *testing.T) {
	f := newKubeFake()
	f.addPod(kube.Pod{Namespace: "mon", Name: "exporter-x2b4z", Node: "w4", Owner: kube.OwnerRef{Kind: "DaemonSet", Name: "exporter"}})
	p := Plan{Kind: TargetNone, Reporter: &PodRef{Namespace: "mon", Name: "exporter-x2b4z"}}
	got, err := Resolve(context.Background(), f, p, 50)
	if err != nil {
		t.Fatal(err)
	}
	if got.Node != "w4" || got.Reporter == nil {
		t.Errorf("Node = %q, Reporter = %v", got.Node, got.Reporter)
	}
	if f.calls["Pod"] != 1 {
		t.Errorf("Pod calls = %d, want 1", f.calls["Pod"])
	}
}

// An ingress controller run as a DaemonSet reports for a service: its node
// says nothing about the service.
func TestResolveReporterDaemonSetNodeOnlyWithoutTarget(t *testing.T) {
	f := apiFake(1)
	f.services["shop/api"] = appSel
	f.addPod(kube.Pod{Namespace: "ing", Name: "controller-x2b4z", Node: "w5", Owner: kube.OwnerRef{Kind: "DaemonSet", Name: "controller"}})
	p := Plan{Kind: TargetService, Namespace: "shop", Name: "api", Reporter: &PodRef{Namespace: "ing", Name: "controller-x2b4z"}}
	got, err := Resolve(context.Background(), f, p, 50)
	if err != nil {
		t.Fatal(err)
	}
	if got.Node != "" || got.NodeVia != "" || got.Reporter == nil {
		t.Errorf("Node = %q via %q, Reporter = %v; want no node and the reporter", got.Node, got.NodeVia, got.Reporter)
	}
}

func TestResolveReporterAlwaysFetched(t *testing.T) {
	f := apiFake(1)
	f.addPod(kube.Pod{Namespace: "ing", Name: "controller-x", Node: "w2"})
	p := Plan{Kind: TargetService, Namespace: "shop", Name: "api", Reporter: &PodRef{Namespace: "ing", Name: "controller-x"}}
	f.services["shop/api"] = appSel
	got, err := Resolve(context.Background(), f, p, 50)
	if err != nil {
		t.Fatal(err)
	}
	if got.Reporter == nil || got.Reporter.Name != "controller-x" {
		t.Errorf("Reporter = %v", got.Reporter)
	}
	if got.Node != "" {
		t.Errorf("Node = %q, want none (not a DaemonSet)", got.Node)
	}
	p.Reporter.Name = "gone"
	got, err = Resolve(context.Background(), f, p, 50)
	if err != nil || got.Reporter != nil {
		t.Errorf("missing reporter: err = %v, Reporter = %v", err, got.Reporter)
	}
}

func TestResolveNamespaceLimits(t *testing.T) {
	ctx := context.Background()
	p := Plan{Kind: TargetNamespace, Namespace: "shop"}

	f := newKubeFake()
	for i := range 21 {
		f.addPod(kube.Pod{Namespace: "shop", Name: apiPod(i)})
	}
	got, _ := Resolve(ctx, f, p, 50)
	if !strings.Contains(got.NoTarget, "20") {
		t.Errorf("21 pods: NoTarget = %q", got.NoTarget)
	}

	f = newKubeFake()
	f.addPod(kube.Pod{Namespace: "shop", Name: "api-7d9f8c6b5-ccccc"})
	f.addPod(kube.Pod{Namespace: "shop", Name: "api-7d9f8c6b5-bbbbb"})
	f.addPod(kube.Pod{Namespace: "shop", Name: "web-0"})
	got, _ = Resolve(ctx, f, p, 50)
	if got.NoTarget != "pods have different owners" {
		t.Errorf("two owners: NoTarget = %q", got.NoTarget)
	}

	delete(f.pods, "shop/web-0")
	got, _ = Resolve(ctx, f, p, 50)
	if got.NoTarget != "" || len(got.Pods) != 2 {
		t.Errorf("one owner: NoTarget = %q, pods = %d", got.NoTarget, len(got.Pods))
	}
	if f.calls["FirstPods"] != 2 {
		t.Errorf("FirstPods calls = %d", f.calls["FirstPods"])
	}
}

func TestResolveRoute(t *testing.T) {
	ctx := context.Background()
	f := newKubeFake()
	f.routes["HTTPRoute/shop/api"] = kube.Route{Kind: "HTTPRoute", Namespace: "shop", Name: "api", Rules: [][]kube.BackendRef{
		{{Name: "other"}},
		{{Name: "api"}, {Kind: "Service", Name: "api-canary"}, {Kind: "Other", Name: "skip"}},
	}}
	f.services["shop/api"] = map[string]string{"app": "api"}
	f.services["shop/api-canary"] = map[string]string{"app": "canary"}
	f.addPod(kube.Pod{Namespace: "shop", Name: "api-1", Labels: map[string]string{"app": "api"}})
	f.addPod(kube.Pod{Namespace: "shop", Name: "canary-1", Labels: map[string]string{"app": "canary"}})
	p := Plan{Kind: TargetRoute, Namespace: "shop", Name: "api", WorkloadKind: "HTTPRoute", RouteRule: 1}

	got, err := Resolve(ctx, f, p, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Pods) != 2 || len(got.Services) != 2 || got.Services[1] != (ServiceRef{Namespace: "shop", Name: "api-canary"}) {
		t.Errorf("pods = %d, services = %v", len(got.Pods), got.Services)
	}

	p.RouteRule = 5
	got, _ = Resolve(ctx, f, p, 50)
	if got.NoTarget != "route has no rule 5" {
		t.Errorf("NoTarget = %q", got.NoTarget)
	}

	p.Name = "missing"
	got, _ = Resolve(ctx, f, p, 50)
	if got.NoTarget != "route not found" {
		t.Errorf("NoTarget = %q", got.NoTarget)
	}
}

func TestResolveServiceWithoutSelector(t *testing.T) {
	f := newKubeFake()
	f.services["shop/ext"] = nil
	got, err := Resolve(context.Background(), f, Plan{Kind: TargetService, Namespace: "shop", Name: "ext"}, 50)
	if err != nil {
		t.Fatal(err)
	}
	if got.NoTarget != "service has no selector" {
		t.Errorf("NoTarget = %q", got.NoTarget)
	}
}

func TestResolveHPA(t *testing.T) {
	f := apiFake(2)
	f.addWorkload(kube.Workload{Kind: "HorizontalPodAutoscaler", Namespace: "shop", Name: "api", ScaleTarget: kube.OwnerRef{Kind: "Deployment", Name: "api"}})
	p := Plan{Kind: TargetWorkload, Namespace: "shop", Name: "api", WorkloadKind: "HorizontalPodAutoscaler"}
	got, err := Resolve(context.Background(), f, p, 50)
	if err != nil {
		t.Fatal(err)
	}
	if got.Workload == nil || got.Workload.Kind != "Deployment" || len(got.Pods) != 2 {
		t.Errorf("got %+v", got)
	}
}

func TestResolveJob(t *testing.T) {
	f := newKubeFake()
	f.addWorkload(kube.Workload{Kind: "Job", Namespace: "shop", Name: "migrate"})
	f.addPod(kube.Pod{Namespace: "shop", Name: "migrate-x2b4z", Labels: map[string]string{"job-name": "migrate"}})
	f.addPod(kube.Pod{Namespace: "shop", Name: "other", Labels: map[string]string{"job-name": "x"}})
	p := Plan{Kind: TargetWorkload, Namespace: "shop", Name: "migrate", WorkloadKind: "Job"}
	got, err := Resolve(context.Background(), f, p, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Pods) != 1 || got.Pods[0].Name != "migrate-x2b4z" {
		t.Errorf("pods = %+v", got.Pods)
	}
}

func TestResolveMatchExpressionsSelector(t *testing.T) {
	f := newKubeFake()
	f.addWorkload(kube.Workload{Kind: "Deployment", Namespace: "shop", Name: "api"})
	p := Plan{Kind: TargetWorkload, Namespace: "shop", Name: "api", WorkloadKind: "Deployment"}
	got, _ := Resolve(context.Background(), f, p, 50)
	if got.NoTarget != "workload selector uses matchExpressions" || f.calls["Pods"] != 0 {
		t.Errorf("NoTarget = %q, Pods calls = %d", got.NoTarget, f.calls["Pods"])
	}
}

func TestResolveWorkloadForbidden(t *testing.T) {
	f := newKubeFake()
	f.err = kube.ErrForbidden
	p := Plan{Kind: TargetWorkload, Namespace: "shop", Name: "api", WorkloadKind: "Deployment"}
	got, err := Resolve(context.Background(), f, p, 50)
	if err != nil || got.NoTarget != "no access" {
		t.Errorf("err = %v, NoTarget = %q", err, got.NoTarget)
	}
}

func TestResolveCapsPods(t *testing.T) {
	f := apiFake(120)
	for _, i := range []int{7, 50, 99} {
		p := f.pods["shop/"+apiPod(i)]
		p.Containers = []kube.Container{{Name: "api", State: "waiting", StateReason: "CrashLoopBackOff"}}
		f.addPod(p)
	}
	got, err := Resolve(context.Background(), f, Plan{Kind: TargetWorkload, Namespace: "shop", Name: "api", WorkloadKind: "Deployment"}, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Pods) != 50 || got.TotalPods != 120 {
		t.Fatalf("pods = %d, total = %d", len(got.Pods), got.TotalPods)
	}
	for i := range 3 {
		if got.Pods[i].Containers[0].State != "waiting" {
			t.Errorf("Pods[%d] is not a problem pod", i)
		}
	}
}

// TestResolveMorePods checks that a cut sibling list marks the target, so the
// card says there are more pods than it counted.
func TestResolveMorePods(t *testing.T) {
	f := apiFake(2)
	f.more = true
	got, err := Resolve(context.Background(), f, podPlan(apiPod(0)), 50)
	if err != nil {
		t.Fatal(err)
	}
	if !got.MorePods {
		t.Errorf("Resolve(pod with cut siblings).MorePods = false, want true")
	}
	if v := podsView(got, time.Now()); !v.More || v.Total != 2 {
		t.Errorf("podsView() more = %v, total = %d; want true, 2", v.More, v.Total)
	}

	f.more = false
	if got, _ := Resolve(context.Background(), f, podPlan(apiPod(0)), 50); got.MorePods {
		t.Errorf("Resolve(pod with all siblings).MorePods = true, want false")
	}
}

func TestResolveUnavailable(t *testing.T) {
	f := apiFake(1)
	f.err = kube.ErrUnavailable
	_, err := Resolve(context.Background(), f, podPlan(apiPod(0)), 50)
	if !errors.Is(err, kube.ErrUnavailable) {
		t.Errorf("err = %v, want ErrUnavailable", err)
	}
}

func TestResolveBudget(t *testing.T) {
	f := apiFake(1)
	_, err := Resolve(context.Background(), WithBudget(f, 1), podPlan(apiPod(0)), 50)
	if !errors.Is(err, ErrBudget) {
		t.Errorf("err = %v, want ErrBudget", err)
	}
}

func TestProblemFirst(t *testing.T) {
	ok := []kube.Container{{Ready: true}}
	pods := []kube.Pod{
		{Name: "a", Containers: ok},
		{Name: "b", Containers: []kube.Container{{Ready: false, RestartCount: 1}}},
		{Name: "c", Containers: []kube.Container{{Ready: false, RestartCount: 5}}},
		{Name: "d", Containers: ok},
	}
	problemFirst(pods)
	var got string
	for _, p := range pods {
		got += p.Name
	}
	if got != "cbad" {
		t.Errorf("order = %s, want cbad", got)
	}
}

func TestWithBudget(t *testing.T) {
	f := newKubeFake()
	k := WithBudget(f, 2)
	ctx := context.Background()
	k.Pod(ctx, "a", "b")
	k.Node(ctx, "n")
	if _, _, err := k.Pods(ctx, "a", nil); !errors.Is(err, ErrBudget) {
		t.Errorf("third call err = %v, want ErrBudget", err)
	}
	if n := f.calls["Pod"] + f.calls["Node"] + f.calls["Pods"]; n != 2 {
		t.Errorf("fake saw %d calls, want 2", n)
	}
}

func TestResolveReporterDaemonSetIgnoredWithNodeIP(t *testing.T) {
	f := newKubeFake()
	f.addPod(kube.Pod{Namespace: "mon", Name: "probe-x2b4z", Node: "w4", Owner: kube.OwnerRef{Kind: "DaemonSet", Name: "probe"}})
	f.byIP["10.0.0.9"] = []kube.Pod{{Name: "a", Node: "w9"}}
	p := Plan{NodeIP: "10.0.0.9", Reporter: &PodRef{Namespace: "mon", Name: "probe-x2b4z"}}
	got, err := Resolve(context.Background(), f, p, 50)
	if err != nil {
		t.Fatal(err)
	}
	if got.Node != "" {
		t.Errorf("Node = %q, want empty", got.Node)
	}
}

func routeFake() *kubeFake {
	f := newKubeFake()
	f.routes["HTTPRoute/shop/api"] = kube.Route{Kind: "HTTPRoute", Namespace: "shop", Name: "api", Rules: [][]kube.BackendRef{{{Name: "a"}, {Name: "b"}}}}
	return f
}

var routePlan = Plan{Kind: TargetRoute, Namespace: "shop", Name: "api", WorkloadKind: "HTTPRoute"}

func TestResolveRouteOneBackendForbidden(t *testing.T) {
	f := routeFake()
	f.services["shop/b"] = map[string]string{"app": "b"}
	f.addPod(kube.Pod{Namespace: "shop", Name: "b-1", Labels: map[string]string{"app": "b"}})
	f.denied = map[string]bool{"shop/a": true}
	got, err := Resolve(context.Background(), f, routePlan, 50)
	if err != nil {
		t.Fatal(err)
	}
	if got.NoTarget != "" || len(got.Pods) != 1 || len(got.Services) != 2 {
		t.Errorf("NoTarget = %q, pods = %d, Services = %v", got.NoTarget, len(got.Pods), got.Services)
	}
	delete(f.pods, "shop/b-1")
	got, _ = Resolve(context.Background(), f, routePlan, 50)
	if got.NoTarget != "no access" {
		t.Errorf("no pods: NoTarget = %q, want the backend reason", got.NoTarget)
	}
}

func TestResolveRouteAllBackendsNotFound(t *testing.T) {
	got, err := Resolve(context.Background(), routeFake(), routePlan, 50)
	if err != nil {
		t.Fatal(err)
	}
	if got.NoTarget != "not found" || len(got.Services) != 2 {
		t.Errorf("NoTarget = %q, Services = %v", got.NoTarget, got.Services)
	}
}

func TestResolvePodGoneForbidden(t *testing.T) {
	f := newKubeFake()
	f.errs = map[string]error{"Workload": kube.ErrForbidden}
	got, err := Resolve(context.Background(), f, podPlan("api-7d9f8c6b5-zzzzz"), 50)
	if err != nil || got.NoTarget != "no access" {
		t.Errorf("err = %v, NoTarget = %q", err, got.NoTarget)
	}
}

func TestResolvePodGoneStatefulSetBeforeDeployment(t *testing.T) {
	f := newKubeFake()
	f.addWorkload(kube.Workload{Kind: "Deployment", Namespace: "shop", Name: "kafka", Selector: map[string]string{"app": "x"}})
	f.addWorkload(kube.Workload{Kind: "StatefulSet", Namespace: "shop", Name: "kafka-broker", Selector: map[string]string{"app": "kafka"}})
	got, err := Resolve(context.Background(), f, podPlan("kafka-broker-0"), 50)
	if err != nil {
		t.Fatal(err)
	}
	if got.Workload == nil || got.Workload.Kind != "StatefulSet" || got.Workload.Name != "kafka-broker" {
		t.Errorf("Workload = %+v", got.Workload)
	}
}

// A gone pod is guessed to a ReplicaSet or Deployment only when its name has
// their generated suffixes: Deployment api is unrelated to these pods.
func TestResolvePodGoneIgnoresUnrelatedDeployment(t *testing.T) {
	for _, name := range []string{"api-migrate-7xkq2", "api-debug-shell"} {
		got, err := Resolve(context.Background(), apiFake(3), podPlan(name), 50)
		if err != nil {
			t.Fatal(err)
		}
		if !got.OriginalPodGone || got.Workload != nil || len(got.Pods) != 0 || got.NoTarget != "not found" {
			t.Errorf("Resolve(%s): gone = %v, workload = %+v, pods = %d, no target = %q; want gone, none, 0, not found",
				name, got.OriginalPodGone, got.Workload, len(got.Pods), got.NoTarget)
		}
	}
}

func TestResolveRouteSkipsExcludedBackends(t *testing.T) {
	f := newKubeFake()
	f.routes["HTTPRoute/shop/api"] = kube.Route{Kind: "HTTPRoute", Namespace: "shop", Name: "api", Rules: [][]kube.BackendRef{
		{{Name: "vault", Namespace: "vault"}, {Name: "x", Namespace: "Bad_NS"}, {Name: "api"}},
	}}
	f.services["shop/api"] = appSel
	f.addPod(kube.Pod{Namespace: "shop", Name: "api-1", Labels: appSel})
	p := routePlan
	p.Excluded = []string{"vault"}
	got, err := Resolve(context.Background(), f, p, 50)
	if err != nil {
		t.Fatal(err)
	}
	want := []ServiceRef{
		{Namespace: "vault", Name: "vault", Reason: "excluded"},
		{Namespace: "Bad_NS", Name: "x", Reason: "excluded"},
		{Namespace: "shop", Name: "api"},
	}
	if d := cmp.Diff(want, got.Services); d != "" {
		t.Errorf("Services mismatch (-want +got):\n%s", d)
	}
	if f.calls["Service"] != 1 || len(got.Pods) != 1 {
		t.Errorf("Service calls = %d, pods = %d; want 1, 1", f.calls["Service"], len(got.Pods))
	}

	f.routes["HTTPRoute/shop/api"] = kube.Route{Kind: "HTTPRoute", Namespace: "shop", Name: "api", Rules: [][]kube.BackendRef{{{Name: "vault", Namespace: "vault"}}}}
	got, _ = Resolve(context.Background(), f, p, 50)
	if got.NoTarget != "excluded" {
		t.Errorf("only excluded backends: NoTarget = %q, want excluded", got.NoTarget)
	}
	r := collect(t, f, p)
	if s := r.Doc.Services; s.Status != PartOK || len(s.Data) != 1 || s.Data[0].Reason != "excluded" || f.calls["Endpoints"] != 0 {
		t.Errorf("Services part = %+v, Endpoints calls = %d; want the excluded backend unread", s, f.calls["Endpoints"])
	}
}

func TestResolveNoTargetKindNone(t *testing.T) {
	tests := []struct {
		name string
		plan Plan
		want string
	}{
		{name: "no labels", plan: Plan{Kind: TargetNone}, want: "no target in labels"},
		{name: "instance IP without a host pod", plan: Plan{Kind: TargetNone, NodeIP: "10.0.0.7", NodeVia: "instance"}, want: "instance is not a node"},
		{name: "node label", plan: Plan{Kind: TargetNone, NodeName: "w1", NodeVia: "node"}, want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Resolve(context.Background(), newKubeFake(), tt.plan, 50)
			if err != nil {
				t.Fatal(err)
			}
			if got.NoTarget != tt.want {
				t.Errorf("NoTarget = %q, want %q", got.NoTarget, tt.want)
			}
		})
	}
}

func TestResolveNodeByIPErrorIsNoTarget(t *testing.T) {
	tests := []struct {
		err  error
		want string
	}{
		{err: fmt.Errorf("%w: token expired", kube.ErrUnauthorized), want: "unauthorized"},
		{err: kube.ErrForbidden, want: "no access"},
	}
	for _, tt := range tests {
		f := newKubeFake()
		f.errs = map[string]error{"PodsByIP": tt.err}
		got, err := Resolve(context.Background(), f, Plan{Kind: TargetNone, NodeIP: "10.0.0.7", NodeVia: "instance"}, 50)
		if err != nil {
			t.Fatal(err)
		}
		if got.NoTarget != tt.want {
			t.Errorf("PodsByIP error %v: NoTarget = %q, want %q", tt.err, got.NoTarget, tt.want)
		}
	}
}

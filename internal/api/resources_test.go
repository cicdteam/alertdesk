// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/cicdteam/alertdesk/internal/api"
	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/kube"
	"github.com/cicdteam/alertdesk/internal/prom"
	"github.com/cicdteam/alertdesk/internal/series"
	"github.com/cicdteam/alertdesk/internal/snapshot"
	"github.com/cicdteam/alertdesk/internal/store"
)

// resourcesQuerierStub answers every query with series, but those that contain
// fail with an error. With partial the answers are partial ones.
type resourcesQuerierStub struct {
	exprs   []string
	series  []prom.Series
	fail    string
	partial bool
}

func (q *resourcesQuerierStub) QueryRange(_ context.Context, expr string, _, _ time.Time, _ time.Duration) ([]prom.Series, error) {
	q.exprs = append(q.exprs, expr)
	if q.fail != "" && strings.Contains(expr, q.fail) {
		return nil, errors.New("boom")
	}
	if q.partial {
		return q.series, prom.ErrPartial
	}
	return q.series, nil
}

// containerSeries has one point of every "pod/container".
func containerSeries(names ...string) []prom.Series {
	out := make([]prom.Series, 0, len(names))
	for _, n := range names {
		pod, container, _ := strings.Cut(n, "/")
		out = append(out, prom.Series{
			Labels: map[string]string{"pod": pod, "container": container},
			Points: [][2]float64{{float64(graphStarts.Unix()), 1}},
		})
	}
	return out
}

func withContainers(p snapshot.PodView, names ...string) snapshot.PodView {
	for _, n := range names {
		p.Containers = append(p.Containers, kube.Container{Name: n})
	}
	return p
}

func shopDoc(pods ...snapshot.PodView) snapshot.Document {
	return snapshot.Document{
		Target: snapshot.TargetView{Kind: "workload", Namespace: "shop"},
		Pods:   snapshot.Part[snapshot.PodsView]{Status: snapshot.PartOK, Data: snapshot.PodsView{Total: len(pods), Pods: pods}},
	}
}

func resourcesReader(t *testing.T, doc snapshot.Document, labels map[string]string) *readerFake {
	t.Helper()
	r := logsReader(t, doc, labels)
	r.alert.StartsAt = graphStarts
	return r
}

type resourcesBody struct {
	Status string
	Reason string
	Source string
	Firing map[string]string
	Limits []map[string]float64
	Lines  []series.Line
	Total  int
	Failed []string
	Until  time.Time
}

// resourcesServer returns a GET of the resources of alert 5. Cluster prod-1
// excludes kube-system, prod-2 billing.
func resourcesServer(t *testing.T, r *readerFake, qs map[string]series.Querier) func() *httptest.ResponseRecorder {
	t.Helper()
	get := resourcesServerCtx(t, r, qs)
	return func() *httptest.ResponseRecorder { return get(context.Background()) }
}

// resourcesServerCtx is resourcesServer with the context of each request.
func resourcesServerCtx(t *testing.T, r *readerFake, qs map[string]series.Querier) func(context.Context) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	api.Register(mux, &config.Config{Clusters: []config.Cluster{
		{Name: "prod-1", ExcludeNamespaces: []string{"kube-system"}}, {Name: "prod-2", ExcludeNamespaces: []string{"billing"}},
	}}, r, api.Deps{Now: func() time.Time { return graphNow }, Queriers: qs})
	return func(ctx context.Context) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "GET", "/api/v1/alerts/5/resources", nil))
		return w
	}
}

func getResources(t *testing.T, r *readerFake, q series.Querier) resourcesBody {
	t.Helper()
	qs := map[string]series.Querier{}
	if q != nil {
		qs["prod-1"] = q
	}
	w := resourcesServer(t, r, qs)()
	if w.Code != http.StatusOK {
		t.Fatalf("GET resources = %d %s, want 200", w.Code, w.Body)
	}
	var b resourcesBody
	if err := json.Unmarshal(w.Body.Bytes(), &b); err != nil {
		t.Fatal(err)
	}
	return b
}

// An alert about one pod of a DaemonSet: its neighbors are other nodes'.
func TestResourcesOwnPodAlone(t *testing.T) {
	agent, proxy := kube.Container{Name: "agent"}, kube.Container{Name: "proxy", Ready: true}
	mine := podView("node-7", false)
	mine.Containers = []kube.Container{proxy, agent}
	// The namesake is of another namespace.
	namesake := withContainers(podView("node-7", true), "db")
	namesake.Namespace = "billing"
	data := containerSeries("node-7/proxy", "node-7/agent", "node-1/agent", "node-2/agent")
	neighbors := []snapshot.PodView{namesake, withContainers(podView("node-1", true), "agent"), withContainers(podView("node-2", false), "agent")}
	for _, tc := range []struct {
		name      string
		container string
		pods      []snapshot.PodView
		wantSel   string
		want      []series.Line
	}{
		{
			name: "container named", container: "agent", pods: append(neighbors, mine),
			wantSel: `{namespace="shop",pod=~"node-7",container=~"agent"`,
			want:    []series.Line{{Pod: "node-7", Container: "agent"}},
		},
		{
			name: "containers of the snapshot", pods: append(neighbors, mine),
			wantSel: `{namespace="shop",pod=~"node-7",container=~"agent|proxy"`,
			want:    []series.Line{{Pod: "node-7", Container: "agent"}, {Pod: "node-7", Container: "proxy"}},
		},
		{
			name: "not in the snapshot", pods: neighbors,
			wantSel: `{namespace="shop",pod=~"node-7",container!="",container!="POD"`,
			want:    []series.Line{{Pod: "node-7", Container: "agent"}, {Pod: "node-7", Container: "proxy"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := shopDoc(tc.pods...)
			doc.Target.Focus = "node-1" // a shared snapshot may be of another alert's pod
			q := &resourcesQuerierStub{series: data}
			labels := map[string]string{"namespace": "shop", "daemonset": "node", "pod": "node-7", "container": tc.container}
			b := getResources(t, resourcesReader(t, doc, labels), q)
			if len(q.exprs) != 3 {
				t.Errorf("queries = %d, want 3", len(q.exprs))
			}
			for _, expr := range q.exprs {
				if !strings.Contains(expr, tc.wantSel) {
					t.Errorf("expr = %s, want it to contain %s", expr, tc.wantSel)
				}
			}
			if d := cmp.Diff(tc.want, b.Lines); d != "" {
				t.Errorf("lines (-want +got):\n%s", d)
			}
			if b.Status != "ok" || b.Total != len(tc.want) {
				t.Errorf("status = %q, total = %d, want ok and %d", b.Status, b.Total, len(tc.want))
			}
		})
	}
}

// Data of the neighbors does not stand in for that of the alert's pod.
func TestResourcesOwnPodWithoutData(t *testing.T) {
	doc := shopDoc(withContainers(podView("api-1", true), "app"), withContainers(podView("api-2", false), "app"))
	q := &resourcesQuerierStub{series: containerSeries("api-2/app")}
	b := getResources(t, resourcesReader(t, doc, map[string]string{"namespace": "shop", "pod": "api-1"}), q)
	if b.Status != "no_data" || len(b.Lines) != 0 || b.Total != 1 {
		t.Errorf("got %+v, want no_data, no lines and total 1", b)
	}
}

// The caption of a chart is of the first line: an injected sidecar that stands
// first in the pod does not take it from the container that crashes.
func TestResourcesTroubledContainersFirst(t *testing.T) {
	pod := podView("api-1", true)
	pod.Containers = []kube.Container{
		{Name: "proxy", Ready: true},
		{Name: "worker", Ready: true, RestartCount: 2},
		{Name: "app", RestartCount: 1},
		{Name: "batch"},
	}
	foreign := withContainers(podView("db-1", true), "db")
	foreign.Namespace = "billing"
	// The order holds within a pod: the other pod stays behind.
	doc := shopDoc(foreign, withContainers(podView("api-2", false), "app"), pod)
	q := &resourcesQuerierStub{series: containerSeries("api-1/proxy", "api-1/worker", "api-1/app", "api-1/batch", "api-2/app")}
	b := getResources(t, resourcesReader(t, doc, map[string]string{"namespace": "shop", "deployment": "api"}), q)
	want := []series.Line{
		{Pod: "api-1", Container: "app"},
		{Pod: "api-1", Container: "batch"},
		{Pod: "api-1", Container: "worker"},
		{Pod: "api-1", Container: "proxy"},
		{Pod: "api-2", Container: "app"},
	}
	if d := cmp.Diff(want, b.Lines); d != "" {
		t.Errorf("lines (-want +got):\n%s", d)
	}
	// The pod of another namespace is neither queried nor counted.
	for _, expr := range q.exprs {
		if strings.Contains(expr, "db-1") {
			t.Errorf("expr = %s, want it without db-1", expr)
		}
	}
	if b.Total != len(want) {
		t.Errorf("total = %d, want %d", b.Total, len(want))
	}
}

// slowQuerierStub answers the memory queries and lets the others wait for the
// end of their context.
type slowQuerierStub struct{ series []prom.Series }

func (q slowQuerierStub) QueryRange(ctx context.Context, expr string, _, _ time.Time, _ time.Duration) ([]prom.Series, error) {
	if strings.Contains(expr, "container_memory") {
		return q.series, nil
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

// The viewer waits 50 s: what arrived must be on its way before.
func TestResourcesSlowTSDB(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		began := time.Now()
		r := resourcesReader(t, shopDoc(podView("api-1", false)), map[string]string{"namespace": "shop", "pod": "api-1"})
		b := getResources(t, r, slowQuerierStub{series: containerSeries("api-1/app")})
		if b.Status != "ok" || len(b.Lines) != 1 {
			t.Errorf("got %+v, want ok with a line", b)
		}
		if d := cmp.Diff([]string{"cpu", "throttling"}, b.Failed); d != "" {
			t.Errorf("failed (-want +got):\n%s", d)
		}
		if took := time.Since(began); took != 45*time.Second {
			t.Errorf("answered after %v, want 45s", took)
		}
	})
}

func TestResourcesOnlyNamedContainer(t *testing.T) {
	doc := shopDoc(withContainers(podView("api-1", false), "app", "proxy"))
	q := &resourcesQuerierStub{series: containerSeries("api-1/app", "api-1/proxy")}
	b := getResources(t, resourcesReader(t, doc, map[string]string{"namespace": "shop", "pod": "api-1", "container": "proxy"}), q)
	if d := cmp.Diff([]series.Line{{Pod: "api-1", Container: "proxy"}}, b.Lines); d != "" {
		t.Errorf("lines (-want +got):\n%s", d)
	}
}

func TestResourcesWorkload(t *testing.T) {
	doc := shopDoc(withContainers(podView("api-1", false), "app", "proxy"), withContainers(podView("api-2", false), "app", "proxy"))
	q := &resourcesQuerierStub{series: containerSeries("api-2/proxy", "api-2/app", "api-1/proxy", "api-1/app")}
	b := getResources(t, resourcesReader(t, doc, map[string]string{"namespace": "shop", "deployment": "api"}), q)
	if b.Status != "ok" || b.Source != "live" || b.Firing["start"] == "" || b.Firing["end"] != "" {
		t.Errorf("got %+v, want ok, live and a firing without an end", b)
	}
	want := []series.Line{
		{Pod: "api-1", Container: "app"},
		{Pod: "api-1", Container: "proxy"},
		{Pod: "api-2", Container: "app"},
		{Pod: "api-2", Container: "proxy"},
	}
	if d := cmp.Diff(want, b.Lines); d != "" {
		t.Errorf("lines (-want +got):\n%s", d)
	}
}

func TestResourcesFiringEnd(t *testing.T) {
	r := resourcesReader(t, shopDoc(podView("api-1", false)), map[string]string{"namespace": "shop", "pod": "api-1"})
	r.alert.EndsAt = graphNow.Add(-30 * time.Minute)
	b := getResources(t, r, &resourcesQuerierStub{series: containerSeries("api-1/app")})
	if want := r.alert.EndsAt.Format(time.RFC3339); b.Firing["end"] != want {
		t.Errorf("firing = %v, want end %s", b.Firing, want)
	}
}

func TestResourcesTotalCountsEveryPod(t *testing.T) {
	var pods []snapshot.PodView
	for _, n := range []string{"api-1", "api-2", "api-3", "api-4", "api-5", "api-6", "api-7"} {
		pods = append(pods, withContainers(podView(n, false), "app"))
	}
	q := &resourcesQuerierStub{series: containerSeries("api-1/app")}
	b := getResources(t, resourcesReader(t, shopDoc(pods...), map[string]string{"namespace": "shop", "deployment": "api"}), q)
	if b.Total != 7 {
		t.Errorf("total = %d, want 7", b.Total)
	}
}

func TestResourcesWithoutSnapshot(t *testing.T) {
	r := resourcesReader(t, snapshot.Document{}, map[string]string{"namespace": "shop", "pod": "api-1"})
	r.view = store.SnapshotView{Status: store.SnapshotNoTarget}
	q := &resourcesQuerierStub{series: containerSeries("api-1/app", "api-1/proxy")}
	b := getResources(t, r, q)
	if b.Status != "ok" || !strings.Contains(q.exprs[0], `container!=""`) {
		t.Errorf("status = %q, expr = %s, want ok and any container", b.Status, q.exprs[0])
	}
	if d := cmp.Diff([]map[string]float64{{}, {}}, b.Limits); d != "" {
		t.Errorf("limits (-want +got):\n%s", d)
	}
}

// The first container has a limit but no data: the limits are those of the
// lines that are left, in their order.
func TestResourcesLimits(t *testing.T) {
	pod := podView("api-1", false)
	for _, c := range []struct{ name, memory, cpu string }{
		{name: "idle", memory: "1Ki", cpu: "7"},
		{name: "a", memory: "512Mi", cpu: "500m"},
		{name: "b", memory: "1Gi", cpu: "1.5"},
		{name: "c", memory: "x", cpu: ""},
		{name: "d", memory: "0", cpu: "0"},
	} {
		pod.Containers = append(pod.Containers, kube.Container{Name: c.name, Limits: map[string]string{"memory": c.memory, "cpu": c.cpu}})
	}
	q := &resourcesQuerierStub{series: containerSeries("api-1/a", "api-1/b", "api-1/c", "api-1/d")}
	b := getResources(t, resourcesReader(t, shopDoc(pod), map[string]string{"namespace": "shop", "pod": "api-1"}), q)
	if len(b.Lines) != 4 || b.Lines[0].Container != "a" {
		t.Fatalf("lines = %v, want a, b, c and d", b.Lines)
	}
	want := []map[string]float64{{"memory": 536870912, "cpu": 0.5}, {"memory": 1073741824, "cpu": 1.5}, {}, {}}
	if d := cmp.Diff(want, b.Limits); d != "" {
		t.Errorf("limits (-want +got):\n%s", d)
	}
}

func TestResourcesStates(t *testing.T) {
	shop := map[string]string{"namespace": "shop", "pod": "api-1"}
	node := map[string]string{"node": "n1"}
	system := map[string]string{"namespace": "kube-system", "pod": "dns-1"}
	workload := map[string]string{"namespace": "shop", "deployment": "api"}
	systemPod := podView("dns-1", true)
	systemPod.Namespace = "kube-system"
	systemDoc := shopDoc(systemPod)
	systemDoc.Target.Namespace = "kube-system"
	for _, tc := range []struct {
		name       string
		labels     map[string]string
		doc        snapshot.Document
		pending    bool
		noQuerier  bool
		fail       string
		wantStatus string
		wantReason string
		wantCalls  int
	}{
		{name: "snapshot pending", labels: shop, pending: true, wantStatus: "pending"},
		{name: "no querier", labels: shop, noQuerier: true, wantStatus: "not_configured"},
		{name: "node alert", labels: node, wantStatus: "no_target"},
		{name: "excluded namespace", labels: system, wantStatus: "no_target"},
		{name: "snapshot of an excluded namespace", labels: workload, doc: systemDoc, wantStatus: "no_target"},
		{name: "workload without pods", labels: workload, doc: shopDoc(), wantStatus: "no_target"},
		// What will never have a section does not wait for the snapshot.
		{name: "pending, no querier", labels: shop, pending: true, noQuerier: true, wantStatus: "not_configured"},
		{name: "pending, node alert", labels: node, pending: true, wantStatus: "no_target"},
		{name: "pending, excluded namespace", labels: system, pending: true, wantStatus: "no_target"},
		{name: "empty answer", labels: shop, wantStatus: "no_data", wantCalls: 3},
		{name: "querier error", labels: shop, fail: "container_", wantStatus: "error", wantReason: "tsdb: query memory: boom", wantCalls: 3},
		{name: "empty answer, one metric failed", labels: shop, fail: "container_memory", wantStatus: "error", wantReason: "tsdb: no data, failed queries: memory", wantCalls: 3},
		{name: "empty answer, two metrics failed", labels: shop, fail: "container_cpu", wantStatus: "error", wantReason: "tsdb: no data, failed queries: cpu, throttling", wantCalls: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := resourcesReader(t, tc.doc, tc.labels)
			if tc.pending {
				r.view = store.SnapshotView{Status: store.SnapshotPending}
			}
			stub := &resourcesQuerierStub{fail: tc.fail}
			var q series.Querier = stub
			if tc.noQuerier {
				q = nil
			}
			b := getResources(t, r, q)
			if b.Status != tc.wantStatus || b.Reason != tc.wantReason || b.Limits != nil {
				t.Errorf("got %+v, want status %q, reason %q and no limits", b, tc.wantStatus, tc.wantReason)
			}
			if len(stub.exprs) != tc.wantCalls {
				t.Errorf("queries = %d, want %d", len(stub.exprs), tc.wantCalls)
			}
		})
	}
}

func TestResourcesOverrideCluster(t *testing.T) {
	r := resourcesReader(t, shopDoc(podView("api-1", false)), map[string]string{"namespace": "shop", "pod": "api-1"})
	r.view.Snapshot.Cluster = "prod-2"
	own, target := &resourcesQuerierStub{}, &resourcesQuerierStub{series: containerSeries("api-1/app")}
	resourcesServer(t, r, map[string]series.Querier{"prod-1": own, "prod-2": target})()
	if len(own.exprs) != 0 || len(target.exprs) != 3 {
		t.Errorf("queries of prod-1, prod-2 = %d, %d, want 0, 3", len(own.exprs), len(target.exprs))
	}
}

// Cluster prod-1 does not exclude billing, the snapshot's cluster does.
func TestResourcesOverrideClusterExcludes(t *testing.T) {
	r := resourcesReader(t, snapshot.Document{}, map[string]string{"namespace": "billing", "pod": "db-1"})
	r.view.Snapshot.Cluster = "prod-2"
	q := &resourcesQuerierStub{series: containerSeries("db-1/app")}
	w := resourcesServer(t, r, map[string]series.Querier{"prod-1": q, "prod-2": q})()
	var b resourcesBody
	if err := json.Unmarshal(w.Body.Bytes(), &b); err != nil {
		t.Fatal(err)
	}
	if b.Status != "no_target" || len(q.exprs) != 0 {
		t.Errorf("status = %q after %d queries, want no_target after 0", b.Status, len(q.exprs))
	}
}

func TestResourcesCached(t *testing.T) {
	for _, tc := range []struct {
		name   string
		series []prom.Series
		fail   string
		want   int
		saves  int
	}{
		{name: "ok", series: containerSeries("api-1/app"), want: 3, saves: 1},
		{name: "no data", want: 3},
		{name: "one metric failed", series: containerSeries("api-1/app"), fail: "container_memory", want: 6},
		{name: "no data, one metric failed", fail: "container_memory", want: 6},
		{name: "error", fail: "container_", want: 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := &resourcesQuerierStub{series: tc.series, fail: tc.fail}
			r := resourcesReader(t, shopDoc(podView("api-1", false)), map[string]string{"namespace": "shop", "pod": "api-1"})
			get := resourcesServer(t, r, map[string]series.Querier{"prod-1": q})
			first, second := get().Body.String(), get().Body.String()
			if len(q.exprs) != tc.want {
				t.Errorf("queries of two GETs = %d, want %d", len(q.exprs), tc.want)
			}
			if len(r.savedResources) != tc.saves {
				t.Errorf("saves of two GETs = %d, want %d", len(r.savedResources), tc.saves)
			}
			if first != second {
				t.Errorf("second answer = %s, want that of the first: %s", second, first)
			}
		})
	}
}

func TestResourcesNotFound(t *testing.T) {
	if w := resourcesServer(t, &readerFake{alertErr: store.ErrNotFound}, nil)(); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), `"error":"not found"`) {
		t.Errorf("unknown alert = %d %s, want 404 from the handler", w.Code, w.Body)
	}
}

// shopReader is of an alert about the pod api-1, whose container app has a
// memory limit.
func shopReader(t *testing.T, starts, ends time.Time) *readerFake {
	t.Helper()
	pod := podView("api-1", false)
	pod.Containers = []kube.Container{{Name: "app", Limits: map[string]string{"memory": "1Ki"}}}
	r := resourcesReader(t, shopDoc(pod), map[string]string{"namespace": "shop", "pod": "api-1"})
	r.alert.StartsAt, r.alert.EndsAt = starts, ends
	return r
}

// appSeries has one point of api-1/app, at a time in the first window.
func appSeries(at time.Time) []prom.Series {
	s := containerSeries("api-1/app")
	s[0].Points[0][0] = float64(at.Unix())
	return s
}

// storedLines is what storedRow holds.
var storedLines = []series.Line{{Pod: "api-1", Container: "app"}}

func storedRow(t *testing.T, until time.Time) store.AlertResources {
	t.Helper()
	b, err := json.Marshal(series.Resources{
		Lines: storedLines, Total: 2,
		Windows: []series.ResourceWindow{{Start: 60, End: 60, Step: 30, Memory: [][]*float64{{new(7.0)}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return store.AlertResources{Until: until, Data: b}
}

func TestResourcesSavedUntil(t *testing.T) {
	ago := func(d time.Duration) time.Time { return graphNow.Add(-d) }
	for _, tc := range []struct {
		name         string
		starts, ends time.Time
		want         time.Time
		wantWindows  int
	}{
		{name: "firing", starts: ago(time.Hour), want: ago(time.Minute), wantWindows: 1},
		{name: "resolved 10m ago", starts: ago(time.Hour), ends: ago(10 * time.Minute), want: ago(time.Minute), wantWindows: 1},
		{name: "resolved 15m30s ago", starts: ago(time.Hour), ends: ago(15*time.Minute + 30*time.Second), want: ago(time.Minute), wantWindows: 1},
		{name: "resolved 16m ago", starts: ago(time.Hour), ends: ago(16 * time.Minute), want: ago(time.Minute), wantWindows: 1},
		{name: "resolved 3h ago", starts: ago(4 * time.Hour), ends: ago(3 * time.Hour), want: ago(165 * time.Minute), wantWindows: 1},
		{name: "two windows", starts: ago(12 * time.Hour), ends: ago(3 * time.Hour), want: ago(165 * time.Minute), wantWindows: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := shopReader(t, tc.starts, tc.ends)
			w := resourcesServer(t, r, map[string]series.Querier{"prod-1": &resourcesQuerierStub{series: appSeries(tc.starts)}})()
			var answer, saved series.Resources
			if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil {
				t.Fatal(err)
			}
			if len(r.savedResources) != 1 {
				t.Fatalf("saves = %d, want 1", len(r.savedResources))
			}
			if got := r.savedResources[0].Until; !got.Equal(tc.want) {
				t.Errorf("saved until = %v, want %v", got, tc.want)
			}
			if err := json.Unmarshal(r.savedResources[0].Data, &saved); err != nil {
				t.Fatal(err)
			}
			if len(saved.Lines) != 1 || len(saved.Windows) != tc.wantWindows {
				t.Errorf("saved %d lines and %d windows, want 1 and %d", len(saved.Lines), len(saved.Windows), tc.wantWindows)
			}
			if d := cmp.Diff(answer, saved); d != "" {
				t.Errorf("saved data (-answer +saved):\n%s", d)
			}
		})
	}
}

func TestResourcesNotSaved(t *testing.T) {
	for _, tc := range []struct {
		name       string
		series     []prom.Series
		fail       string
		wantStatus string
	}{
		{name: "no data", wantStatus: "no_data"},
		{name: "one metric failed", series: appSeries(graphStarts), fail: "container_memory", wantStatus: "ok"},
		{name: "all failed", series: appSeries(graphStarts), fail: "container_", wantStatus: "error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := shopReader(t, graphStarts, time.Time{})
			b := getResources(t, r, &resourcesQuerierStub{series: tc.series, fail: tc.fail})
			if b.Status != tc.wantStatus {
				t.Errorf("status = %q, want %q", b.Status, tc.wantStatus)
			}
			if len(r.savedResources) != 0 {
				t.Errorf("saves = %d, want 0", len(r.savedResources))
			}
		})
	}
}

// A storage node of the TSDB is down: what it holds must not be missing for good.
func TestResourcesPartialAnswer(t *testing.T) {
	r := shopReader(t, graphStarts, graphNow.Add(-30*time.Minute))
	q := &resourcesQuerierStub{series: appSeries(graphStarts), partial: true}
	get := resourcesServer(t, r, map[string]series.Querier{"prod-1": q})
	for i := 1; i <= 2; i++ {
		w := get()
		var b resourcesBody
		if err := json.Unmarshal(w.Body.Bytes(), &b); err != nil {
			t.Fatal(err)
		}
		if b.Status != "ok" || b.Source != "live" || len(b.Lines) != 1 || len(b.Failed) != 0 {
			t.Errorf("GET %d = %+v, want ok and live with a line and none failed", i, b)
		}
		if strings.Contains(strings.ToLower(w.Body.String()), "partial") {
			t.Errorf("GET %d = %s, want no word of partial", i, w.Body)
		}
		if len(q.exprs) != 3*i || len(r.savedResources) != 0 {
			t.Errorf("after GET %d: queries, saves = %d, %d, want %d, 0", i, len(q.exprs), len(r.savedResources), 3*i)
		}
	}
}

func TestResourcesStoredComplete(t *testing.T) {
	r := shopReader(t, graphStarts, graphNow.Add(-30*time.Minute))
	r.resources = storedRow(t, r.alert.EndsAt.Add(15*time.Minute))
	q := &resourcesQuerierStub{series: appSeries(graphStarts)}
	b := getResources(t, r, q)
	if b.Status != "ok" || b.Source != "stored" || b.Reason != "" || !b.Until.Equal(r.resources.Until) || b.Firing["end"] == "" {
		t.Errorf("got %+v, want ok, stored, no reason, until %v and the end of the firing", b, r.resources.Until)
	}
	if d := cmp.Diff(storedLines, b.Lines); d != "" {
		t.Errorf("lines (-want +got):\n%s", d)
	}
	if b.Total != 2 {
		t.Errorf("total = %d, want the stored 2", b.Total)
	}
	if d := cmp.Diff([]map[string]float64{{"memory": 1024}}, b.Limits); d != "" {
		t.Errorf("limits (-want +got):\n%s", d)
	}
	if len(q.exprs) != 0 || len(r.savedResources) != 0 {
		t.Errorf("queries, saves = %d, %d, want 0, 0", len(q.exprs), len(r.savedResources))
	}
}

// What is stored of an alert over 6 hours has two windows, the last one around its end.
func TestResourcesStoredCompleteLong(t *testing.T) {
	r := shopReader(t, graphNow.Add(-12*time.Hour), graphNow.Add(-3*time.Hour))
	b := getResources(t, r, &resourcesQuerierStub{series: appSeries(r.alert.StartsAt)})
	if b.Source != "live" || len(r.savedResources) != 1 {
		t.Fatalf("first: source = %q, saves = %d, want live and 1", b.Source, len(r.savedResources))
	}
	r.resources = r.savedResources[0]

	q := &resourcesQuerierStub{series: appSeries(r.alert.StartsAt)}
	b = getResources(t, r, q)
	if b.Status != "ok" || b.Source != "stored" || b.Reason != "" || len(q.exprs) != 0 {
		t.Errorf("again: status = %q, source = %q, reason = %q after %d queries, want ok and stored without a reason after 0", b.Status, b.Source, b.Reason, len(q.exprs))
	}
}

// An alert fires again in the same row: what was complete is not any more.
func TestResourcesReopened(t *testing.T) {
	starts, resolved := graphNow.Add(-5*time.Hour), graphNow.Add(-4*time.Hour)
	for _, tc := range []struct {
		name string
		ends time.Time
		want time.Time
	}{
		{name: "fires", want: graphNow.Add(-time.Minute)},
		{name: "resolved again", ends: resolved.Add(2 * time.Hour), want: resolved.Add(2*time.Hour + 15*time.Minute)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := shopReader(t, starts, tc.ends)
			r.resources = storedRow(t, resolved.Add(15*time.Minute))
			q := &resourcesQuerierStub{series: appSeries(starts)}
			b := getResources(t, r, q)
			if b.Status != "ok" || b.Source != "live" || len(q.exprs) != 3 {
				t.Errorf("status = %q, source = %q after %d queries, want ok and live after 3", b.Status, b.Source, len(q.exprs))
			}
			if len(r.savedResources) != 1 {
				t.Fatalf("saves = %d, want 1", len(r.savedResources))
			}
			if got := r.savedResources[0].Until; !got.Equal(tc.want) {
				t.Errorf("saved until = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestResourcesFallsBackToStored(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail string
		want string
	}{
		{name: "TSDB fails", fail: "container_", want: "tsdb: query memory: boom"},
		{name: "no data", want: "no data in the TSDB for this window"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := shopReader(t, graphStarts, time.Time{})
			r.resources = storedRow(t, graphNow.Add(-20*time.Minute))
			b := getResources(t, r, &resourcesQuerierStub{fail: tc.fail})
			if b.Status != "ok" || b.Source != "stored" || b.Reason != tc.want || !b.Until.Equal(r.resources.Until) {
				t.Errorf("got %+v, want ok, stored, reason %q and until %v", b, tc.want, r.resources.Until)
			}
			if d := cmp.Diff(storedLines, b.Lines); d != "" {
				t.Errorf("lines (-want +got):\n%s", d)
			}
			if d := cmp.Diff([]map[string]float64{{"memory": 1024}}, b.Limits); d != "" {
				t.Errorf("limits (-want +got):\n%s", d)
			}
			if len(r.savedResources) != 0 {
				t.Errorf("saves = %d, want 0", len(r.savedResources))
			}
		})
	}
}

// A namespace may be excluded after its charts were stored.
func TestResourcesStoredExcluded(t *testing.T) {
	pod := withContainers(podView("api-1", false), "app")
	pod.Namespace = "kube-system"
	doc := shopDoc(pod)
	doc.Target.Namespace = "kube-system"
	for _, tc := range []struct {
		name   string
		labels map[string]string
	}{
		{name: "by the labels", labels: map[string]string{"namespace": "kube-system", "pod": "api-1"}},
		{name: "by the snapshot", labels: map[string]string{"namespace": "shop", "deployment": "api"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := resourcesReader(t, doc, tc.labels)
			r.alert.EndsAt = graphNow.Add(-30 * time.Minute)
			r.resources = storedRow(t, r.alert.EndsAt.Add(15*time.Minute))
			b := getResources(t, r, &resourcesQuerierStub{})
			if b.Status != "no_target" || len(b.Lines) != 0 || b.Source != "" {
				t.Errorf("got %+v, want no_target without lines", b)
			}
		})
	}
}

func TestResourcesStoredBroken(t *testing.T) {
	for _, tc := range []struct {
		data         string
		wantWarnings int
	}{
		{data: `{"lines":7}`, wantWarnings: 1},
		{data: `{"lines":[]}`},
		{data: `{"lines":[{"pod":"api-1","container":"app"}]}`}, // no windows
	} {
		t.Run(tc.data, func(t *testing.T) {
			logs := captureLogs(t)
			r := shopReader(t, graphStarts, graphNow.Add(-30*time.Minute))
			r.resources = store.AlertResources{Until: graphNow, Data: json.RawMessage(tc.data)}
			q := &resourcesQuerierStub{series: appSeries(graphStarts)}
			b := getResources(t, r, q)
			if b.Status != "ok" || b.Source != "live" || len(q.exprs) != 3 {
				t.Errorf("status = %q, source = %q after %d queries, want ok and live after 3", b.Status, b.Source, len(q.exprs))
			}
			if n := strings.Count(logs.String(), "level=WARN"); n != tc.wantWarnings {
				t.Errorf("warnings = %d, want %d:\n%s", n, tc.wantWarnings, logs)
			}
		})
	}
}

// An alert is often resolved with an end in the past: a card opened before, while
// it fired, may have stored nothing around that end.
func TestResourcesResolvedBackInTime(t *testing.T) {
	for _, tc := range []struct {
		name        string
		firing      time.Duration // since the start
		wantSource  string
		wantQueries int
	}{
		{name: "the end is between the stored windows", firing: 12 * time.Hour, wantSource: "live", wantQueries: 6},
		{name: "one stored window covers more than is due", firing: 4 * time.Hour, wantSource: "stored"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := shopReader(t, graphNow.Add(-tc.firing), time.Time{})
			getResources(t, r, &resourcesQuerierStub{series: appSeries(r.alert.StartsAt)})
			if len(r.savedResources) != 1 {
				t.Fatalf("saves while firing = %d, want 1", len(r.savedResources))
			}
			r.resources = r.savedResources[0]
			r.alert.EndsAt = graphNow.Add(-3 * time.Hour)

			q := &resourcesQuerierStub{series: appSeries(r.alert.StartsAt)}
			b := getResources(t, r, q)
			if b.Status != "ok" || b.Source != tc.wantSource || len(q.exprs) != tc.wantQueries {
				t.Errorf("status = %q, source = %q after %d queries, want ok and %s after %d", b.Status, b.Source, len(q.exprs), tc.wantSource, tc.wantQueries)
			}
		})
	}
}

// What is stored does not stand in for a state told before it.
func TestResourcesStoredStates(t *testing.T) {
	for _, tc := range []struct {
		name string
		view store.SnapshotStatus
		q    series.Querier
		want string
	}{
		{name: "snapshot pending", view: store.SnapshotPending, q: &resourcesQuerierStub{}, want: "pending"},
		{name: "no querier", view: store.SnapshotNoTarget, want: "not_configured"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := shopReader(t, graphStarts, graphNow.Add(-30*time.Minute))
			r.view = store.SnapshotView{Status: tc.view}
			r.resources = storedRow(t, r.alert.EndsAt.Add(15*time.Minute))
			b := getResources(t, r, tc.q)
			if b.Status != tc.want || len(b.Lines) != 0 || b.Source != "" {
				t.Errorf("got %+v, want %s without lines", b, tc.want)
			}
		})
	}
}

// The queries of a viewer who leaves are paid for: their answer is stored.
func TestResourcesSavedForLeftViewer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		began := time.Now()
		r := shopReader(t, graphStarts, time.Time{})
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(time.Second, cancel)
		resourcesServerCtx(t, r, map[string]series.Querier{"prod-1": lateQuerierStub{series: appSeries(graphStarts)}})(ctx)
		if took := time.Since(began); took != time.Second {
			t.Fatalf("the viewer left after %v, want 1s", took)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if len(r.savedResources) != 1 || r.saveCtxErr != nil {
			t.Errorf("saves = %d on a context with error %v, want 1 on a live one", len(r.savedResources), r.saveCtxErr)
		}
	})
}

func TestResourcesStoredReadFails(t *testing.T) {
	r := shopReader(t, graphStarts, time.Time{})
	r.resourcesErr = errors.New("pq: secret")
	w := resourcesServer(t, r, map[string]series.Querier{"prod-1": &resourcesQuerierStub{}})()
	if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "secret") {
		t.Errorf("GET resources = %d %s, want 500 without the detail", w.Code, w.Body)
	}
}

// lateQuerierStub answers each query after 14.5 s: the three end 1.5 s before
// no more is asked of the TSDB.
type lateQuerierStub struct{ series []prom.Series }

func (q lateQuerierStub) QueryRange(context.Context, string, time.Time, time.Time, time.Duration) ([]prom.Series, error) {
	time.Sleep(14500 * time.Millisecond)
	return q.series, nil
}

// captureLogs returns what is logged until the end of the test.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &logs
}

func TestResourcesSaveFails(t *testing.T) {
	for _, tc := range []struct {
		name  string
		err   error
		hangs bool
		want  time.Duration
	}{
		{name: "error", err: errors.New("boom"), want: 43500 * time.Millisecond},
		{name: "hangs", hangs: true, want: 45500 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLogs(t)
			synctest.Test(t, func(t *testing.T) {
				began := time.Now()
				r := shopReader(t, graphStarts, time.Time{})
				r.saveErr, r.saveHangs = tc.err, tc.hangs
				b := getResources(t, r, lateQuerierStub{series: appSeries(graphStarts)})
				if b.Status != "ok" || b.Source != "live" || b.Reason != "" {
					t.Errorf("got %+v, want ok and live without a reason", b)
				}
				if took := time.Since(began); took != tc.want {
					t.Errorf("answered after %v, want %v", took, tc.want)
				}
			})
			if n := strings.Count(logs.String(), "level=WARN"); n != 1 {
				t.Errorf("warnings = %d, want 1:\n%s", n, logs)
			}
		})
	}
}

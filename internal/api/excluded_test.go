// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cicdteam/alertdesk/internal/api"
	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/series"
	"github.com/cicdteam/alertdesk/internal/snapshot"
	"github.com/cicdteam/alertdesk/internal/store"
)

// excludedReader has an alert with a snapshot, a summary and a graph, all
// stored before the config excluded kube-system.
func excludedReader(t *testing.T, namespace string) *readerFake {
	t.Helper()
	pod := podView("earlier-pod-1", true)
	pod.Namespace = namespace
	r := logsReader(t, snapshot.Document{
		Target: snapshot.TargetView{Kind: "pod", Namespace: namespace, Name: "earlier-pod-1"},
		Pods:   snapshot.Part[snapshot.PodsView]{Status: snapshot.PartOK, Data: snapshot.PodsView{Pods: []snapshot.PodView{pod}}},
	}, map[string]string{"namespace": namespace, "pod": "earlier-pod-1"})
	r.view.Snapshot.ID, r.view.Snapshot.Status, r.view.Snapshot.Cluster = 9, store.SnapshotOK, "prod-1"
	r.alert.ID, r.alert.SnapshotID, r.alert.SnapshotStatus = 5, 9, store.SnapshotOK
	r.alert.Hint = json.RawMessage(`{"deployment":"earlier-deploy","images":["earlier-image"]}`)
	r.metrics = store.AlertMetrics{Status: store.MetricsOK, Rule: graphRuleExpr(t, "earlier_metric > 1"), Fire: storedGraph(t, "earlier_metric")}
	r.page = store.Page{Items: []store.Alert{r.alert}}
	r.fresh, r.nearby, r.earlier = []store.Alert{r.alert}, []store.Alert{r.alert}, []store.Alert{r.alert}
	r.chronic = []store.Alert{r.alert}
	r.nearby[0].ID = 6 // the alert itself is not listed near it
	r.resources = store.AlertResources{Until: logsStart, Data: json.RawMessage(`{"lines":[{"pod":"earlier-line","container":"app"}],"windows":[{"start":1}]}`)}
	return r
}

// setClusters files the alerts and the snapshot under these clusters.
func (r *readerFake) setClusters(alert, snapshot string) {
	r.view.Snapshot.Cluster = snapshot
	r.alert.Cluster = alert
	for _, list := range [][]store.Alert{r.page.Items, r.fresh, r.chronic, r.nearby, r.earlier} {
		for i := range list {
			list[i].Cluster = alert
		}
	}
}

// excludedServer serves r with prod-1 excluding kube-system.
func excludedServer(r *readerFake, src api.LogSource) func(path string) *httptest.ResponseRecorder {
	cfg := logsConfig()
	cfg.Sources = []config.Source{{Name: "am", Cluster: "prod-1"}}
	mux := http.NewServeMux()
	api.Register(mux, cfg, r, api.Deps{Logs: src, Queriers: map[string]series.Querier{"prod-1": &resourcesQuerierStub{}}})
	return func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		return w
	}
}

// TestExcludedLater: a namespace excluded after alertdesk read it is hidden
// wherever what was stored of it is read, also when it was stored under a name
// of the cluster that the config no longer has.
func TestExcludedLater(t *testing.T) {
	for _, tc := range []struct{ name, alert, snapshot string }{
		{name: "same name", alert: "prod-1", snapshot: "prod-1"},
		{name: "renamed, firing", alert: "prod-1", snapshot: "old-1"},
		{name: "renamed, resolved", alert: "old-1", snapshot: "old-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for path, want := range map[string]string{
				"/api/v1/alerts":             `"hint":{"no_target":"excluded namespace"}`,
				"/api/v1/alerts/5":           `"snapshot_status":"skipped"`,
				"/api/v1/dashboard":          `"hint":{"no_target":"excluded namespace"}`,
				"/api/v1/alerts/5/context":   `"hint":{"no_target":"excluded namespace"}`,
				"/api/v1/alerts/5/snapshot":  `"no_target":"excluded namespace"`,
				"/api/v1/alerts/5/graph":     `{"status":"no_rule","reason":"excluded namespace"}`,
				"/api/v1/alerts/5/logs":      `"status":"no_target"`,
				"/api/v1/alerts/5/resources": `"status":"no`, // no_target, or not_configured under a gone name
			} {
				src := &logSourceStub{}
				r := excludedReader(t, "kube-system")
				r.setClusters(tc.alert, tc.snapshot)
				w := excludedServer(r, src)(path)
				body := w.Body.String()
				if w.Code != http.StatusOK || !strings.Contains(body, want) {
					t.Errorf("GET %s = %d %s, want 200 with %s", path, w.Code, body, want)
				}
				for _, earlier := range []string{"earlier-deploy", "earlier-image", "earlier_metric", "earlier-line", `"focus"`, `"containers"`} {
					if strings.Contains(body, earlier) {
						t.Errorf("GET %s = %s, want no %s", path, body, earlier)
					}
				}
				if len(src.logsQ)+len(src.accessQ) != 0 {
					t.Errorf("GET %s asked Elasticsearch, want no query", path)
				}
			}
		})
	}
}

// Another namespace of the same cluster stays whole.
func TestExcludedLaterLeavesOthers(t *testing.T) {
	for _, path := range []string{"", "/5", "/5/context", "/5/snapshot", "/5/graph", "/5/logs"} {
		w := excludedServer(excludedReader(t, "shop"), &logSourceStub{})("/api/v1/alerts" + path)
		if body := w.Body.String(); w.Code != http.StatusOK || strings.Contains(body, "excluded namespace") || !strings.Contains(body, "earlier") {
			t.Errorf("GET alerts%s of another namespace = %d %s, want it whole", path, w.Code, body)
		}
	}
}

// Each list of the dashboard is hidden, not only the first.
func TestExcludedLaterChronic(t *testing.T) {
	r := excludedReader(t, "kube-system")
	r.fresh = nil
	if body := excludedServer(r, nil)("/api/v1/dashboard").Body.String(); strings.Contains(body, "earlier-image") || !strings.Contains(body, "excluded namespace") {
		t.Errorf("GET dashboard = %s, want the chronic alert without its summary", body)
	}
}

// A node is not in a namespace: an alert about one that names its exporter's
// namespace keeps the snapshot and its summary, under a gone name too.
func TestExcludedLaterNode(t *testing.T) {
	r := excludedReader(t, "")
	r.alert.Labels = map[string]string{"namespace": "kube-system", "container": "node-exporter", "node": "worker-1"}
	r.setClusters("old-1", "old-1")
	cfg := logsConfig()
	cfg.Snapshot.ReporterContainers = []string{"node-exporter"}
	mux := http.NewServeMux()
	api.Register(mux, cfg, r, api.Deps{})
	for _, path := range []string{"/api/v1/alerts/5", "/api/v1/alerts/5/snapshot"} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if body := w.Body.String(); strings.Contains(body, "excluded namespace") {
			t.Errorf("GET %s of a node = %s, want it shown", path, body)
		}
	}
}

// A reporter in an excluded namespace is hidden with its log; what the
// snapshot has of its target stays.
func TestExcludedLaterReporter(t *testing.T) {
	for _, cluster := range []string{"prod-1", "old-1"} {
		r := logsReader(t, snapshot.Document{
			Target: snapshot.TargetView{
				Kind: "service", Namespace: "shop", Name: "api",
				Reporter: &snapshot.ReporterView{Namespace: "kube-system", Pod: "ingress-1", Container: "controller"},
			},
			Logs: snapshot.Part[[]snapshot.LogView]{Status: snapshot.PartOK, Data: []snapshot.LogView{
				{Pod: "api-1", Container: "app", Text: "app line"},
				{Pod: "ingress-1", Container: "controller", Text: "ingress line"},
			}},
		}, map[string]string{"namespace": "shop"})
		r.setClusters("prod-1", cluster)
		src := &logSourceStub{}
		get := excludedServer(r, src)
		body := get("/api/v1/alerts/5/snapshot").Body.String()
		if strings.Contains(body, "ingress") || !strings.Contains(body, "app line") || !strings.Contains(body, `"name":"api"`) {
			t.Errorf("snapshot in %s = %s, want it without the reporter and its log", cluster, body)
		}
		get("/api/v1/alerts/5/logs")
		if len(src.accessQ) != 0 {
			t.Errorf("snapshot in %s: access log queries = %v, want none", cluster, src.accessQ)
		}
	}
}

// Without the reporter's log the logs are not read, but why the others are
// missing stays.
func TestExcludedLaterReporterOnlyLog(t *testing.T) {
	for status, want := range map[snapshot.PartStatus]snapshot.PartStatus{
		snapshot.PartOK:        snapshot.PartSkipped,
		snapshot.PartForbidden: snapshot.PartForbidden,
		snapshot.PartError:     snapshot.PartError,
	} {
		msg := ""
		if status != snapshot.PartOK {
			msg = "why"
		}
		r := logsReader(t, snapshot.Document{
			Target: snapshot.TargetView{
				Kind: "service", Namespace: "shop", Name: "api",
				Reporter: &snapshot.ReporterView{Namespace: "kube-system", Pod: "ingress-1", Container: "controller"},
			},
			Logs: snapshot.Part[[]snapshot.LogView]{Status: status, Error: msg, Data: []snapshot.LogView{
				{Pod: "ingress-1", Container: "controller", Text: "ingress line"},
			}},
		}, map[string]string{"namespace": "shop"})
		r.setClusters("prod-1", "prod-1")
		body := excludedServer(r, nil)("/api/v1/alerts/5/snapshot").Body.Bytes()
		var got struct {
			Snapshot struct{ Data snapshot.Document }
		}
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatal(err)
		}
		if l := got.Snapshot.Data.Logs; l.Status != want || l.Error != msg || len(l.Data) != 0 {
			t.Errorf("logs that were %s = %+v, want %s %q without lines", status, l, want, msg)
		}
	}
}

// A cluster that only a source names is not a former name of another: nothing
// excludes its namespaces.
func TestLogsClusterOfSourceOnly(t *testing.T) {
	r := excludedReader(t, "kube-system")
	r.setClusters("prod-2", "prod-2")
	cfg := logsConfig()
	cfg.Sources = []config.Source{{Name: "am", Cluster: "prod-1", Clusters: map[string]string{"two": "prod-2"}}}
	src := &logSourceStub{}
	if m := getLogsCfg(t, cfg, r, src, "/api/v1/alerts/5/logs"); m["status"] != "ok" || len(src.logsQ) != 1 {
		t.Errorf("status = %v after %d queries, want ok after one", m["status"], len(src.logsQ))
	}
}

// A snapshot on its way stays so: it ends as skipped by itself.
func TestExcludedLaterPending(t *testing.T) {
	r := excludedReader(t, "kube-system")
	r.view.Status, r.alert.SnapshotStatus = store.SnapshotPending, store.SnapshotPending
	get := excludedServer(r, nil)
	for _, path := range []string{"/api/v1/alerts/5", "/api/v1/alerts/5/snapshot"} {
		if body := get(path).Body.String(); !strings.Contains(body, `status":"pending"`) || strings.Contains(body, "earlier-deploy") || strings.Contains(body, `"containers"`) {
			t.Errorf("GET %s = %s, want pending without what was read", path, body)
		}
	}
}

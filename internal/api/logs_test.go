// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/cicdteam/alertdesk/internal/api"
	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/kube"
	"github.com/cicdteam/alertdesk/internal/logs"
	"github.com/cicdteam/alertdesk/internal/snapshot"
	"github.com/cicdteam/alertdesk/internal/store"
)

type logSourceStub struct {
	deadline   time.Time
	logsQ      []logs.Query
	accessQ    []logs.AccessQuery
	logsErr    error
	accessErr  error
	accessResp logs.AccessResult
}

const stubLink = "https://kibana.example.com/logs"

func (s *logSourceStub) Logs(ctx context.Context, q logs.Query) (logs.Result, error) {
	s.deadline, _ = ctx.Deadline()
	s.logsQ = append(s.logsQ, q)
	return logs.Result{Lines: []logs.Line{{Message: "boom"}}, Link: stubLink}, s.logsErr
}

func (s *logSourceStub) Access(_ context.Context, q logs.AccessQuery) (logs.AccessResult, error) {
	s.accessQ = append(s.accessQ, q)
	return s.accessResp, s.accessErr
}

var logsStart = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

func podView(name string, problem bool) snapshot.PodView {
	return snapshot.PodView{Pod: kube.Pod{Namespace: "shop", Name: name}, Problem: problem}
}

func logsReader(t *testing.T, doc snapshot.Document, labels map[string]string) *readerFake {
	t.Helper()
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return &readerFake{
		alert: store.Alert{Cluster: "prod-1", StartsAt: logsStart, Labels: labels},
		view:  store.SnapshotView{Status: store.SnapshotOK, Snapshot: &store.SnapshotRecord{Data: b}},
	}
}

func logsConfig() *config.Config {
	return &config.Config{
		Clusters: []config.Cluster{{Name: "prod-1", Kubernetes: &config.Kubernetes{}, ExcludeNamespaces: []string{"kube-system"}}},
		Logs: &config.Logs{Elasticsearch: config.Elasticsearch{
			KibanaURL: "https://kibana.example.com/?q={query}", Fields: config.LogFields{Namespace: "kubernetes.namespace"},
		}},
	}
}

func getLogs(t *testing.T, r *readerFake, src api.LogSource, target string) map[string]any {
	t.Helper()
	return getLogsCfg(t, logsConfig(), r, src, target)
}

func getLogsCfg(t *testing.T, cfg *config.Config, r *readerFake, src api.LogSource, target string) map[string]any {
	t.Helper()
	mux := http.NewServeMux()
	api.Register(mux, cfg, r, api.Deps{Logs: src})
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", target, nil))
	if w.Code != 200 {
		t.Fatalf("GET %s = %d", target, w.Code)
	}
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestLogsFromSnapshot(t *testing.T) {
	doc := snapshot.Document{
		Target: snapshot.TargetView{Kind: "workload", Namespace: "shop", Container: "api", Focus: "api-2"},
		Pods:   snapshot.Part[snapshot.PodsView]{Status: snapshot.PartOK, Data: snapshot.PodsView{Pods: []snapshot.PodView{podView("api-3", false), podView("api-1", true), podView("api-2", false)}}},
	}
	src := &logSourceStub{}
	m := getLogs(t, logsReader(t, doc, nil), src, "/api/v1/alerts/5/logs?levels=all")
	if m["status"] != "ok" || len(src.logsQ) != 1 {
		t.Fatalf("status = %v, queries = %d", m["status"], len(src.logsQ))
	}
	want := logs.Query{
		Cluster: "prod-1", Namespace: "shop", Pods: []string{"api-2", "api-1", "api-3"}, Container: "api",
		From: logsStart.Add(-10 * time.Minute), To: logsStart.Add(5 * time.Minute), AllLevels: true,
	}
	if d := cmp.Diff(want, src.logsQ[0]); d != "" {
		t.Errorf("query mismatch (-want +got):\n%s", d)
	}
	if got := m["target"].(map[string]any)["from"]; got != "snapshot" {
		t.Errorf("target.from = %v, want snapshot", got)
	}
}

func TestLogsPendingAndNoTarget(t *testing.T) {
	src := &logSourceStub{}
	r := logsReader(t, snapshot.Document{}, nil)
	r.view = store.SnapshotView{Status: store.SnapshotPending}
	m := getLogs(t, r, src, "/api/v1/alerts/5/logs")
	if m["status"] != "pending" {
		t.Errorf("status = %v, want pending", m["status"])
	}
	if l, _ := m["logs"].(map[string]any); l == nil || !strings.HasPrefix(l["link"].(string), "https://kibana.example.com/") {
		t.Errorf("pending: logs = %v, want a Kibana link", m["logs"])
	}

	doc := snapshot.Document{Target: snapshot.TargetView{Kind: "none"}}
	m = getLogs(t, logsReader(t, doc, map[string]string{"namespace": "kube-system"}), src, "/api/v1/alerts/5/logs")
	if m["status"] != "no_target" {
		t.Errorf("status = %v, want no_target", m["status"])
	}
	link := m["logs"].(map[string]any)["link"].(string)
	if strings.Contains(link, "kube-system") || !strings.HasPrefix(link, "https://kibana.example.com/") {
		t.Errorf("link = %q, want a link without the excluded namespace", link)
	}
	m = getLogs(t, logsReader(t, doc, map[string]string{"namespace": "shop"}), src, "/api/v1/alerts/5/logs")
	if link := m["logs"].(map[string]any)["link"].(string); !strings.Contains(link, "shop") {
		t.Errorf("link = %q, want the namespace in it", link)
	}
	if len(src.logsQ) != 0 {
		t.Errorf("queries = %d, want 0", len(src.logsQ))
	}
}

func TestLogsFallsBackToLabels(t *testing.T) {
	doc := snapshot.Document{Pods: snapshot.Part[snapshot.PodsView]{Status: snapshot.PartSkipped}}
	src := &logSourceStub{}
	m := getLogs(t, logsReader(t, doc, map[string]string{"namespace": "shop", "pod": "api-1"}), src, "/api/v1/alerts/5/logs")
	if m["status"] != "ok" || len(src.logsQ) != 1 {
		t.Fatalf("status = %v, queries = %d", m["status"], len(src.logsQ))
	}
	if q := src.logsQ[0]; q.Namespace != "shop" || len(q.Pods) != 1 || q.Pods[0] != "api-1" {
		t.Errorf("query = %+v", q)
	}
	if got := m["target"].(map[string]any)["from"]; got != "labels" {
		t.Errorf("target.from = %v, want labels", got)
	}
}

func TestLogsFromLabelsWithoutKubernetes(t *testing.T) {
	cfg := logsConfig()
	cfg.Clusters[0].Kubernetes = nil
	doc := snapshot.Document{Pods: snapshot.Part[snapshot.PodsView]{Status: snapshot.PartSkipped}}
	src := &logSourceStub{}
	m := getLogsCfg(t, cfg, logsReader(t, doc, map[string]string{"namespace": "shop", "pod": "api-1"}), src, "/api/v1/alerts/5/logs")
	if m["status"] != "ok" || len(src.logsQ) != 1 {
		t.Fatalf("status = %v, queries = %d, want ok from the labels", m["status"], len(src.logsQ))
	}
	if q := src.logsQ[0]; q.Cluster != "prod-1" || q.Namespace != "shop" || len(q.Pods) != 1 || q.Pods[0] != "api-1" {
		t.Errorf("query = %+v", q)
	}
}

func TestLogsUseSnapshotCluster(t *testing.T) {
	doc := snapshot.Document{
		Target: snapshot.TargetView{Kind: "workload", Namespace: "shop", Focus: "api-1"},
		Pods:   snapshot.Part[snapshot.PodsView]{Status: snapshot.PartOK, Data: snapshot.PodsView{Pods: []snapshot.PodView{podView("api-1", false)}}},
	}
	r := logsReader(t, doc, nil)
	r.view.Snapshot.Cluster = "prod-2"
	cfg := logsConfig()
	cfg.Clusters = append(cfg.Clusters, config.Cluster{Name: "prod-2"})
	src := &logSourceStub{}
	getLogsCfg(t, cfg, r, src, "/api/v1/alerts/5/logs")
	if len(src.logsQ) != 1 || src.logsQ[0].Cluster != "prod-2" {
		t.Errorf("queries = %+v, want one in the snapshot's cluster prod-2", src.logsQ)
	}
}

func TestLogsAccessForIngressReporter(t *testing.T) {
	reporter := &snapshot.ReporterView{Namespace: "ingress-nginx", Pod: "controller-1", Container: "controller"}
	doc := snapshot.Document{
		Target:   snapshot.TargetView{Kind: "service", Namespace: "shop", Name: "api", Reporter: reporter},
		Services: snapshot.Part[[]snapshot.ServiceView]{Status: snapshot.PartOK, Data: []snapshot.ServiceView{{Namespace: "shop", Name: "api"}}},
	}
	src := &logSourceStub{}
	m := getLogs(t, logsReader(t, doc, nil), src, "/api/v1/alerts/5/logs")
	if len(src.accessQ) != 1 || strings.Join(src.accessQ[0].Services, ",") != "api" || src.accessQ[0].Reporter != "ingress-nginx/controller" {
		t.Fatalf("access queries = %+v", src.accessQ)
	}
	if _, ok := m["access"]; !ok {
		t.Error("response has no access")
	}

	rule := 0
	doc.Target = snapshot.TargetView{Kind: "route", Namespace: "shop", Name: "api", WorkloadKind: "HTTPRoute", RouteRule: &rule, Reporter: reporter}
	src = &logSourceStub{accessErr: logs.ErrNoAccessLogs}
	m = getLogs(t, logsReader(t, doc, nil), src, "/api/v1/alerts/5/logs")
	if len(src.accessQ) != 1 || src.accessQ[0].Route != "httproute/shop/api/rule/0" {
		t.Fatalf("access queries = %+v", src.accessQ)
	}
	if _, ok := m["access"]; ok {
		t.Error("response has access, want none")
	}
	if _, ok := m["access_error"]; ok {
		t.Error("response has access_error, want none")
	}
}

func TestLogsBackendError(t *testing.T) {
	doc := snapshot.Document{
		Target: snapshot.TargetView{Kind: "pod", Namespace: "shop"},
		Pods:   snapshot.Part[snapshot.PodsView]{Status: snapshot.PartOK, Data: snapshot.PodsView{Pods: []snapshot.PodView{podView("api-1", false)}}},
	}
	src := &logSourceStub{logsErr: errors.New(strings.Repeat("x", 600))}
	m := getLogs(t, logsReader(t, doc, nil), src, "/api/v1/alerts/5/logs")
	if m["status"] != "error" {
		t.Errorf("status = %v, want error", m["status"])
	}
	if e, _ := m["logs_error"].(string); len(e) != 512 {
		t.Errorf("len(logs_error) = %d, want 512", len(e))
	}
	l, _ := m["logs"].(map[string]any)
	if l == nil || l["link"] != stubLink || len(l["lines"].([]any)) != 0 {
		t.Errorf("logs = %v, want only the Kibana link", m["logs"])
	}
}

func TestLogsAccessErrorKeepsLink(t *testing.T) {
	reporter := &snapshot.ReporterView{Namespace: "ingress-nginx", Container: "controller"}
	doc := snapshot.Document{Target: snapshot.TargetView{Kind: "service", Namespace: "shop", Name: "api", Reporter: reporter}}
	src := &logSourceStub{accessErr: errors.New("elasticsearch: status 401"), accessResp: logs.AccessResult{Link: stubLink}}
	m := getLogs(t, logsReader(t, doc, nil), src, "/api/v1/alerts/5/logs")
	if m["status"] != "error" || m["access_error"] == nil {
		t.Errorf("status = %v access_error = %v, want error", m["status"], m["access_error"])
	}
	a, _ := m["access"].(map[string]any)
	if a == nil || a["link"] != stubLink || len(a["lines"].([]any)) != 0 {
		t.Errorf("access = %v, want only the Kibana link", m["access"])
	}
}

func TestLogsNotConfigured(t *testing.T) {
	m := getLogs(t, logsReader(t, snapshot.Document{}, nil), nil, "/api/v1/alerts/5/logs")
	if m["status"] != "not_configured" {
		t.Errorf("status = %v, want not_configured", m["status"])
	}
}

func TestLogsBadSnapshotData(t *testing.T) {
	r := logsReader(t, snapshot.Document{}, map[string]string{"namespace": "shop", "pod": "api-1"})
	r.view.Snapshot.Data = json.RawMessage(`{not json`)
	src := &logSourceStub{}
	m := getLogs(t, r, src, "/api/v1/alerts/5/logs")
	if m["status"] != "ok" || len(src.logsQ) != 1 {
		t.Errorf("status = %v, queries = %d, want ok from labels", m["status"], len(src.logsQ))
	}
}

func TestLogsAccessSkipsServicesWithReason(t *testing.T) {
	reporter := &snapshot.ReporterView{Namespace: "ingress-nginx", Container: "controller"}
	doc := snapshot.Document{
		Target: snapshot.TargetView{Kind: "namespace", Namespace: "shop", Reporter: reporter},
		Services: snapshot.Part[[]snapshot.ServiceView]{Status: snapshot.PartOK, Data: []snapshot.ServiceView{
			{Namespace: "shop", Name: "api"}, {Namespace: "shop", Name: "web", Reason: "forbidden"},
		}},
	}
	src := &logSourceStub{}
	getLogs(t, logsReader(t, doc, nil), src, "/api/v1/alerts/5/logs")
	if len(src.accessQ) != 1 || strings.Join(src.accessQ[0].Services, ",") != "api" {
		t.Errorf("access queries = %+v, want services [api]", src.accessQ)
	}
}

func TestLogsOnlyTargetNamespacePods(t *testing.T) {
	other := podView("db-1", true)
	other.Namespace = "billing"
	doc := snapshot.Document{
		Target: snapshot.TargetView{Kind: "workload", Namespace: "shop"},
		Pods:   snapshot.Part[snapshot.PodsView]{Status: snapshot.PartOK, Data: snapshot.PodsView{Pods: []snapshot.PodView{other, podView("api-1", false)}}},
	}
	src := &logSourceStub{}
	getLogs(t, logsReader(t, doc, nil), src, "/api/v1/alerts/5/logs")
	if len(src.logsQ) != 1 || strings.Join(src.logsQ[0].Pods, ",") != "api-1" {
		t.Errorf("queries = %+v, want pods [api-1]", src.logsQ)
	}
}

func TestLogsHaveDeadlineBelowWriteTimeout(t *testing.T) {
	doc := snapshot.Document{Pods: snapshot.Part[snapshot.PodsView]{Status: snapshot.PartSkipped}}
	src := &logSourceStub{}
	getLogs(t, logsReader(t, doc, map[string]string{"namespace": "shop", "pod": "api-1"}), src, "/api/v1/alerts/5/logs")
	// The handler started before now, so its deadline is at most now+50s.
	if limit := time.Now().Add(50 * time.Second); src.deadline.IsZero() || src.deadline.After(limit) {
		t.Errorf("logs deadline = %v, want at most %v", src.deadline, limit)
	}
}

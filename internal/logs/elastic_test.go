// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package logs

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/cicdteam/alertdesk/internal/config"
)

type esFake struct {
	t      *testing.T
	bodies []map[string]any
	reqs   []*http.Request
	resp   []string // one per request, the last repeats
	status int
}

func (f *esFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		f.t.Errorf("body is not JSON: %v", err)
	}
	f.bodies = append(f.bodies, m)
	f.reqs = append(f.reqs, r)
	i := min(len(f.bodies)-1, len(f.resp)-1)
	if f.status != 0 {
		w.WriteHeader(f.status)
	}
	_, _ = io.WriteString(w, f.resp[i])
}

func testdata(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func logsCfg(url string) *config.Logs {
	return &config.Logs{
		Elasticsearch: config.Elasticsearch{
			URL: url, Index: "logs-*",
			Fields: config.LogFields{
				Time: "@timestamp", Message: "message", Level: "log.level",
				Namespace: "kubernetes.namespace", Pod: "kubernetes.pod.name", Container: "kubernetes.container.name",
			},
			Levels: []string{"error", "ERROR", "fatal", "FATAL", "critical", "CRITICAL"},
			Limit:  100, Timeout: 5 * time.Second,
			KibanaURL: "https://k/app/discover#/?_g=(time:(from:{from},to:{to}))&_a=(query:(language:kuery,query:{query}))",
		},
		Access: []config.AccessLogs{{
			Reporter: "gw/envoy", Index: "access-*", KibanaURL: "https://k/access?q={query}",
			Fields: config.AccessFields{
				Time: "@timestamp", Status: "status", Namespace: "ns", Service: "svc", Route: "route_name",
				UpstreamStatus: "upstream_status", UpstreamAddr: "upstream_addr", Request: "request",
			},
		}},
	}
}

func newTest(t *testing.T, f *esFake, mod func(*config.Logs)) *Elastic {
	t.Helper()
	f.t = t
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	cfg := logsCfg(srv.URL)
	if mod != nil {
		mod(cfg)
	}
	e, err := NewElastic(cfg, []string{"prod-1"})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

var (
	t0 = time.Date(2026, 12, 17, 13, 40, 0, 0, time.UTC)
	t1 = time.Date(2026, 12, 17, 13, 55, 0, 0, time.UTC)
)

func walk(v any, bad map[string]bool, t *testing.T) {
	switch v := v.(type) {
	case map[string]any:
		for k, c := range v {
			if bad[k] {
				t.Errorf("forbidden key %q in request", k)
			}
			walk(c, bad, t)
		}
	case []any:
		for _, c := range v {
			walk(c, bad, t)
		}
	}
}

func TestLogsRequestUsesOnlyFilters(t *testing.T) {
	f := &esFake{resp: []string{testdata(t, "search.json")}}
	e := newTest(t, f, nil)
	q := Query{Namespace: "sh\"op", Pods: []string{"a\\b", "api-2"}, Container: "api", From: t0, To: t1}
	if _, err := e.Logs(context.Background(), q); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{}
	pinned := `{"size":100,"sort":[{"@timestamp":{"order":"desc"}}],"_source":false,
 "fields":["@timestamp","message","log.level","kubernetes.pod.name","kubernetes.container.name"],
 "query":{"bool":{"filter":[
  {"range":{"@timestamp":{"gte":"2026-12-17T13:40:00Z","lte":"2026-12-17T13:55:00Z","format":"strict_date_optional_time"}}},
  {"term":{"kubernetes.namespace":"sh\"op"}},
  {"terms":{"kubernetes.pod.name":["a\\b","api-2"]}},
  {"term":{"kubernetes.container.name":"api"}},
  {"terms":{"log.level":["error","ERROR","fatal","FATAL","critical","CRITICAL"]}}]}}}`
	if err := json.Unmarshal([]byte(pinned), &want); err != nil {
		t.Fatal(err)
	}
	if d := cmp.Diff(want, f.bodies[0]); d != "" {
		t.Errorf("body mismatch (-want +got):\n%s", d)
	}
	r := f.reqs[0]
	if r.Method != http.MethodPost || r.URL.Path != "/logs-*/_search" {
		t.Errorf("request = %s %s", r.Method, r.URL.Path)
	}
	if r.URL.Query().Get("ignore_unavailable") != "true" || r.URL.Query().Get("allow_no_indices") != "true" {
		t.Errorf("query = %v", r.URL.RawQuery)
	}
	walk(f.bodies[0], map[string]bool{"query_string": true, "match": true, "wildcard": true, "regexp": true, "script": true}, t)
}

func TestLogsParsesHits(t *testing.T) {
	f := &esFake{resp: []string{testdata(t, "search.json")}}
	e := newTest(t, f, nil)
	res, err := e.Logs(context.Background(), Query{Namespace: "shop", Pods: []string{"api-1"}, From: t0, To: t1})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Lines) != 2 {
		t.Fatalf("lines = %d, want 2", len(res.Lines))
	}
	if got, want := res.Lines[0].Message, "boom"; got != want {
		t.Errorf("message = %q, want %q", got, want)
	}
	if got := len(res.Lines[1].Message); got != 2048 {
		t.Errorf("long message len = %d, want 2048", got)
	}
	if l := res.Lines[0]; l.Pod != "api-1" || l.Level != "error" || l.Container != "api" || l.Time.IsZero() {
		t.Errorf("line = %+v", l)
	}
	if res.Total != 10000 || res.TotalExact {
		t.Errorf("total = %d exact %v, want 10000 false", res.Total, res.TotalExact)
	}
	if !res.LevelFiltered {
		t.Error("LevelFiltered = false, want true")
	}
	if !strings.HasPrefix(res.Link, "https://k/app/discover") || !json.Valid(res.Request) {
		t.Errorf("link %q request %s", res.Link, res.Request)
	}
}

func hasLevels(body map[string]any) bool {
	b, _ := json.Marshal(body)
	return strings.Contains(string(b), "log.level\":[")
}

func TestLogsAllLevelsAndNoLevelField(t *testing.T) {
	f := &esFake{resp: []string{testdata(t, "search.json")}}
	e := newTest(t, f, nil)
	res, err := e.Logs(context.Background(), Query{Namespace: "shop", Pods: []string{"api-1"}, From: t0, To: t1, AllLevels: true})
	if err != nil {
		t.Fatal(err)
	}
	if hasLevels(f.bodies[0]) || res.LevelFiltered {
		t.Errorf("AllLevels: levels sent %v, LevelFiltered %v", hasLevels(f.bodies[0]), res.LevelFiltered)
	}
	f2 := &esFake{resp: []string{testdata(t, "search.json")}}
	e = newTest(t, f2, func(c *config.Logs) { c.Elasticsearch.Fields.Level = "" })
	res, err = e.Logs(context.Background(), Query{Namespace: "shop", Pods: []string{"api-1"}, From: t0, To: t1})
	if err != nil {
		t.Fatal(err)
	}
	if hasLevels(f2.bodies[0]) || res.LevelFiltered {
		t.Errorf("no level field: levels sent %v, LevelFiltered %v", hasLevels(f2.bodies[0]), res.LevelFiltered)
	}
}

func TestLogsClusterTerm(t *testing.T) {
	f := &esFake{resp: []string{testdata(t, "search.json")}}
	e := newTest(t, f, func(c *config.Logs) {
		c.Elasticsearch.Fields.Cluster = "cluster"
		c.Elasticsearch.ClusterValues = map[string]string{"prod-1": "p1"}
	})
	for cluster, want := range map[string]string{"prod-1": "p1", "prod-2": "prod-2"} {
		f.bodies = nil
		if _, err := e.Logs(context.Background(), Query{Cluster: cluster, Namespace: "shop", Pods: []string{"a"}, From: t0, To: t1}); err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(f.bodies[0])
		if !strings.Contains(string(b), `{"term":{"cluster":"`+want+`"}}`) {
			t.Errorf("cluster %s: body %s lacks cluster term %q", cluster, b, want)
		}
	}
}

func TestLogsLastSeenWhenEmpty(t *testing.T) {
	empty := `{"hits":{"total":{"value":0,"relation":"eq"},"hits":[]}}`
	seen := `{"hits":{"total":{"value":1,"relation":"eq"},"hits":[{"fields":{"@timestamp":["2026-12-17T10:00:00Z"],"message":["old"]}}]}}`
	f := &esFake{resp: []string{empty, seen}}
	e := newTest(t, f, nil)
	res, err := e.Logs(context.Background(), Query{Namespace: "shop", Pods: []string{"api-1"}, From: t0, To: t1})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.bodies) != 2 {
		t.Fatalf("requests = %d, want 2", len(f.bodies))
	}
	b, _ := json.Marshal(f.bodies[1])
	if f.bodies[1]["size"] != float64(1) || hasLevels(f.bodies[1]) || !strings.Contains(string(b), `"gte":"now-24h"`) {
		t.Errorf("second body = %s", b)
	}
	if want := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC); !res.LastSeen.Equal(want) {
		t.Errorf("LastSeen = %v, want %v", res.LastSeen, want)
	}
	if f.bodies[1]["track_total_hits"] != false {
		t.Errorf("second body = %s, want track_total_hits false", b)
	}
}

// The window was searched whole: that it is empty stays true when the search
// for the last line before was not, and the line found is shown.
func TestLogsLastSeenPartial(t *testing.T) {
	const part = `{"_shards":{"total":6,"successful":5,"failed":1},"hits":{"hits":[`
	for name, hit := range map[string]string{"found": `{"fields":{"@timestamp":["2026-12-17T10:00:00Z"]}}`, "none": ""} {
		f := &esFake{resp: []string{`{"hits":{"total":{"value":0,"relation":"eq"},"hits":[]}}`, part + hit + `]}}`}}
		res, err := newTest(t, f, nil).Logs(context.Background(), Query{Namespace: "shop", Pods: []string{"api-1"}, From: t0, To: t1})
		if err != nil {
			t.Fatalf("%s: Logs() = %v", name, err)
		}
		if res.Partial || !res.TotalExact || res.LastSeen.IsZero() != (hit == "") {
			t.Errorf("%s: partial = %v, total exact = %v, last seen = %v, want a whole result with what was found", name, res.Partial, res.TotalExact, res.LastSeen)
		}
	}
}

func TestLogsLastSeenErrorKeepsResult(t *testing.T) {
	empty := `{"hits":{"total":{"value":0,"relation":"eq"},"hits":[]}}`
	f := &esFake{resp: []string{empty}}
	e := newTest(t, f, nil)
	e.hc.Transport = &failSecond{rt: e.hc.Transport}
	res, err := e.Logs(context.Background(), Query{Namespace: "shop", Pods: []string{"api-1"}, From: t0, To: t1})
	if err != nil {
		t.Fatalf("Logs() = %v, want the empty primary result", err)
	}
	if res.Lines == nil || !res.LastSeen.IsZero() || res.Link == "" {
		t.Errorf("result = %+v, want empty lines, no LastSeen, a link", res)
	}
}

// failSecond fails every request after the first.
type failSecond struct {
	rt http.RoundTripper
	n  int
}

func (f *failSecond) RoundTrip(r *http.Request) (*http.Response, error) {
	if f.n++; f.n > 1 {
		return nil, errors.New("timeout")
	}
	return f.rt.RoundTrip(r)
}

func TestLogsLimits(t *testing.T) {
	f := &esFake{resp: []string{`{}`}}
	e := newTest(t, f, nil)
	pods := make([]string, 11)
	if _, err := e.Logs(context.Background(), Query{Namespace: "shop", Pods: pods, From: t0, To: t1}); err == nil {
		t.Error("11 pods: want error")
	}
	if len(f.bodies) != 0 {
		t.Errorf("11 pods sent %d requests", len(f.bodies))
	}

	f = &esFake{status: 500, resp: []string{`{"error":{"type":"search_phase_execution_exception","reason":"too many"}}`}}
	e = newTest(t, f, nil)
	_, err := e.Logs(context.Background(), Query{Namespace: "shop", Pods: []string{"a"}, From: t0, To: t1})
	if err == nil || !strings.Contains(err.Error(), "search_phase_execution_exception") {
		t.Errorf("500 error = %v", err)
	}
	if err != nil && strings.Contains(err.Error(), "127.0.0.1") {
		t.Errorf("error leaks URL: %v", err)
	}

	f = &esFake{resp: []string{`{"hits":{"hits":[]},"pad":"` + strings.Repeat("x", 8<<20) + `"}`}}
	e = newTest(t, f, nil)
	if _, err = e.Logs(context.Background(), Query{Namespace: "shop", Pods: []string{"a"}, From: t0, To: t1}); err == nil {
		t.Error("oversized body: want error")
	}
}

// TestLogsLongLinesRetrySmaller: Elasticsearch returns whole messages, so 100
// stack traces can exceed the response cap; a tenth of them still fits.
func TestLogsLongLinesRetrySmaller(t *testing.T) {
	big := `{"hits":{"hits":[]},"pad":"` + strings.Repeat("x", 8<<20) + `"}`
	f := &esFake{resp: []string{big, testdata(t, "search.json")}}
	e := newTest(t, f, nil)
	res, err := e.Logs(context.Background(), Query{Namespace: "shop", Pods: []string{"api-1"}, From: t0, To: t1})
	if err != nil {
		t.Fatalf("Logs() = %v, want the smaller answer", err)
	}
	if len(f.bodies) != 2 || f.bodies[0]["size"] != float64(100) || f.bodies[1]["size"] != float64(10) {
		t.Fatalf("requests = %d, want sizes 100 then 10", len(f.bodies))
	}
	if len(res.Lines) != 2 || !res.Truncated || res.Link == "" {
		t.Errorf("result = %d lines truncated %v link %q, want 2 lines, truncated, a link", len(res.Lines), res.Truncated, res.Link)
	}
	var sent map[string]any
	if err := json.Unmarshal(res.Request, &sent); err != nil || sent["size"] != float64(10) {
		t.Errorf("request = %s, want the body actually sent (size 10)", res.Request)
	}
}

func TestAccessByServiceAndRoute(t *testing.T) {
	f := &esFake{resp: []string{testdata(t, "access.json")}}
	e := newTest(t, f, nil)
	res, err := e.Access(context.Background(), AccessQuery{
		Reporter: "gw/envoy", Namespace: "shop", Services: []string{"api"}, From: t0, To: t1,
	})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(f.bodies[0])
	for _, s := range []string{
		`"size":50`,
		`{"range":{"status":{"gte":"500","lte":"599"}}}`,
		`{"term":{"ns":"shop"}}`,
		`{"terms":{"svc":["api"]}}`,
		`"aggs":{"upstream":{"terms":{"field":"upstream_status","size":10}}}`,
	} {
		if !strings.Contains(string(b), s) {
			t.Errorf("body %s lacks %s", b, s)
		}
	}
	if d := cmp.Diff(map[string]int{"502": 40, "504": 3}, res.UpstreamStatuses); d != "" {
		t.Errorf("statuses (-want +got):\n%s", d)
	}
	if res.Total != 43 || !res.TotalExact || len(res.Lines) != 1 {
		t.Errorf("result = %+v", res)
	}
	if l := res.Lines[0]; l.Status != "502" || l.UpstreamAddr != "10.0.0.1:8080" || l.Request != "GET /x HTTP/1.1" {
		t.Errorf("line = %+v", l)
	}

	f.bodies = nil
	_, err = e.Access(context.Background(), AccessQuery{Reporter: "gw/envoy", Route: "httproute/shop/api/rule/0", From: t0, To: t1})
	if err != nil {
		t.Fatal(err)
	}
	b, _ = json.Marshal(f.bodies[0])
	if !strings.Contains(string(b), `{"prefix":{"route_name":"httproute/shop/api/rule/0/"}}`) || strings.Contains(string(b), `"terms":{"svc"`) {
		t.Errorf("route body = %s", b)
	}

	// bare container config matches any namespace
	e2 := newTest(t, &esFake{resp: []string{testdata(t, "access.json")}}, func(c *config.Logs) { c.Access[0].Reporter = "envoy" })
	if _, err := e2.Access(context.Background(), AccessQuery{Reporter: "other/envoy", Namespace: "shop", Services: []string{"api"}, From: t0, To: t1}); err != nil {
		t.Errorf("bare reporter: %v", err)
	}
	if _, err := e.Access(context.Background(), AccessQuery{Reporter: "gw/other", Services: []string{"api"}}); !errors.Is(err, ErrNoAccessLogs) {
		t.Errorf("unknown reporter error = %v, want ErrNoAccessLogs", err)
	}
}

func TestLogsTransportErrorHidesURL(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	u := strings.Replace(srv.URL, "http://", "http://user:secret@", 1) + "/prefix"
	srv.Close()
	e, err := NewElastic(logsCfg(u), nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.Logs(context.Background(), Query{Namespace: "shop", Pods: []string{"a"}, From: t0, To: t1})
	if err == nil {
		t.Fatal("want error")
	}
	for _, s := range []string{"secret", "user:", "/prefix", "_search"} {
		if strings.Contains(err.Error(), s) {
			t.Errorf("error %q contains %q", err, s)
		}
	}
}

func TestLogsNonJSONErrorBody(t *testing.T) {
	f := &esFake{status: 502, resp: []string{"<html>bad gateway</html>"}}
	e := newTest(t, f, nil)
	_, err := e.Logs(context.Background(), Query{Namespace: "shop", Pods: []string{"a"}, From: t0, To: t1})
	if err == nil || !strings.Contains(err.Error(), "502") {
		t.Errorf("error = %v, want status 502", err)
	}
}

func TestAccessErrors(t *testing.T) {
	q := AccessQuery{Reporter: "gw/envoy", Namespace: "shop", Services: []string{"api"}, From: t0, To: t1}

	f := &esFake{status: 500, resp: []string{`{"error":{"type":"boom_exception","reason":"x"}}`}}
	if _, err := newTest(t, f, nil).Access(context.Background(), q); err == nil || !strings.Contains(err.Error(), "boom_exception") {
		t.Errorf("non-200 error = %v", err)
	}

	f = &esFake{resp: []string{`{"hits":{"hits":[]},"pad":"` + strings.Repeat("x", 8<<20) + `"}`}}
	if _, err := newTest(t, f, nil).Access(context.Background(), q); err == nil {
		t.Error("oversized body: want error")
	}

	f = &esFake{resp: []string{`{}`}}
	e := newTest(t, f, nil)
	big := q
	big.Services = make([]string, 11)
	if _, err := e.Access(context.Background(), big); err == nil {
		t.Error("11 services: want error")
	}
	if len(f.bodies) != 0 {
		t.Errorf("validation errors sent %d requests", len(f.bodies))
	}

	f = &esFake{resp: []string{`{}`}}
	e = newTest(t, f, func(c *config.Logs) { c.Access[0].Fields.Namespace, c.Access[0].Fields.Service = "", "" })
	if _, err := e.Access(context.Background(), q); !errors.Is(err, ErrNoAccessLogs) {
		t.Errorf("services without namespace field: error = %v, want ErrNoAccessLogs", err)
	}
	e = newTest(t, f, func(c *config.Logs) { c.Access[0].Fields.Route = "" })
	if _, err := e.Access(context.Background(), AccessQuery{Reporter: "gw/envoy", Route: "httproute/shop/api/rule/0"}); !errors.Is(err, ErrNoAccessLogs) {
		t.Errorf("route without route field: error = %v, want ErrNoAccessLogs", err)
	}
	if len(f.bodies) != 0 {
		t.Errorf("missing fields sent %d requests", len(f.bodies))
	}
}

func TestAccessRouteHasClusterNoNamespace(t *testing.T) {
	f := &esFake{resp: []string{testdata(t, "access.json")}}
	e := newTest(t, f, func(c *config.Logs) { c.Access[0].Fields.Cluster = "cluster" })
	_, err := e.Access(context.Background(), AccessQuery{
		Reporter: "gw/envoy", Cluster: "prod-1", Namespace: "shop", Route: "httproute/shop/api/rule/0", From: t0, To: t1,
	})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(f.bodies[0])
	if strings.Contains(string(b), `"ns"`) {
		t.Errorf("route body has namespace term: %s", b)
	}
	if !strings.Contains(string(b), `{"term":{"cluster":"prod-1"}}`) {
		t.Errorf("route body lacks cluster term: %s", b)
	}
}

// TestErrorKeepsKibanaLink: when Elasticsearch fails (expired credentials
// here), Kibana with the user's own login is the fallback.
func TestErrorKeepsKibanaLink(t *testing.T) {
	f := &esFake{status: 401, resp: []string{`{"error":{"type":"security_exception","reason":"unable to authenticate"}}`}}
	e := newTest(t, f, nil)
	res, err := e.Logs(context.Background(), Query{Namespace: "shop", Pods: []string{"api-1"}, From: t0, To: t1})
	if err == nil {
		t.Fatal("Logs() error = nil, want the 401")
	}
	if !strings.HasPrefix(res.Link, "https://k/app/discover") || res.Lines == nil || len(res.Lines) != 0 {
		t.Errorf("Logs() = link %q lines %v, want a Kibana link and no lines", res.Link, res.Lines)
	}
	ares, err := e.Access(context.Background(), AccessQuery{Reporter: "gw/envoy", Namespace: "shop", Services: []string{"api"}, From: t0, To: t1})
	if err == nil {
		t.Fatal("Access() error = nil, want the 401")
	}
	if !strings.HasPrefix(ares.Link, "https://k") || ares.Lines == nil || len(ares.Lines) != 0 {
		t.Errorf("Access() = link %q lines %v, want a Kibana link and no lines", ares.Link, ares.Lines)
	}
}

// Elasticsearch answers 200 with what it could read and tells the rest only
// beside the hits. A shard without a node to serve it counts neither as
// successful nor as failed.
func TestSearchPartial(t *testing.T) {
	const hits = `"hits":{"total":{"value":0,"relation":"eq"},"hits":[]}`
	tests := []struct {
		name string
		resp string
		want bool
	}{
		{name: "whole", resp: `{"timed_out":false,"_shards":{"total":6,"successful":6,"skipped":4,"failed":0},` + hits + `}`},
		{name: "not told", resp: `{` + hits + `}`},
		{name: "failed shard", resp: `{"_shards":{"total":6,"successful":5,"failed":1},` + hits + `}`, want: true},
		{name: "unassigned shard", resp: `{"_shards":{"total":6,"successful":5,"failed":0},` + hits + `}`, want: true},
		{name: "timed out", resp: `{"timed_out":true,"_shards":{"total":6,"successful":6},` + hits + `}`, want: true},
		{name: "skipped cluster", resp: `{"_shards":{"total":6,"successful":6},"_clusters":{"total":2,"successful":1,"skipped":1},` + hits + `}`, want: true},
		{name: "every cluster skipped", resp: `{"_shards":{"total":0,"successful":0},"_clusters":{"total":1,"skipped":1},` + hits + `}`, want: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := &esFake{resp: []string{tc.resp}}
			e := newTest(t, f, nil)
			l, err := e.Logs(context.Background(), Query{Namespace: "shop", Pods: []string{"a"}, From: t0, To: t1})
			if err != nil {
				t.Fatalf("Logs() = %v", err)
			}
			if l.Partial != tc.want || l.TotalExact == tc.want {
				t.Errorf("Logs() partial = %v, total exact = %v, want %v, %v", l.Partial, l.TotalExact, tc.want, !tc.want)
			}
			// Where the window may hold lines, the last one before is not asked for.
			if want := map[bool]int{true: 1, false: 2}[tc.want]; len(f.bodies) != want {
				t.Errorf("Logs() sent %d requests, want %d", len(f.bodies), want)
			}
			a, err := e.Access(context.Background(), AccessQuery{Reporter: "gw/envoy", Namespace: "shop", Services: []string{"api"}, From: t0, To: t1})
			if err != nil {
				t.Fatalf("Access() = %v", err)
			}
			if a.Partial != tc.want || a.TotalExact == tc.want {
				t.Errorf("Access() partial = %v, total exact = %v, want %v, %v", a.Partial, a.TotalExact, tc.want, !tc.want)
			}
		})
	}
}

// With allow_no_indices a pattern that matches nothing, or nothing that the
// role may read, is an empty 200.
func TestSearchNoIndex(t *testing.T) {
	e := newTest(t, &esFake{resp: []string{`{"_shards":{"total":0,"successful":0,"failed":0},"hits":{"total":{"value":0,"relation":"eq"},"hits":[]}}`}}, nil)
	l, err := e.Logs(context.Background(), Query{Namespace: "shop", Pods: []string{"a"}, From: t0, To: t1})
	if want := "elasticsearch: index not found: logs-*"; err == nil || err.Error() != want {
		t.Errorf("Logs() error = %v, want %q", err, want)
	}
	if l.Link == "" {
		t.Error("Logs() without a Kibana link")
	}
	_, err = e.Access(context.Background(), AccessQuery{Reporter: "gw/envoy", Namespace: "shop", Services: []string{"api"}, From: t0, To: t1})
	if want := "elasticsearch: index not found: access-*"; err == nil || err.Error() != want {
		t.Errorf("Access() error = %v, want %q", err, want)
	}
}

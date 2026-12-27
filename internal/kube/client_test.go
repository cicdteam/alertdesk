// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package kube

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/cicdteam/alertdesk/internal/config"
)

type request struct {
	Path  string
	Query url.Values
}

// apiServerFake serves fixtures by path, records requests and answers 400 to
// any LIST that is not scoped (see scoped).
type apiServerFake struct {
	*httptest.Server

	mu     sync.Mutex
	reqs   []request
	bad    []string
	status int    // when set, every request gets this status
	body   string // with status: the response body instead of a bare Status
}

var fixtures = map[string]string{
	"/api/v1/namespaces/shop/pods/api-7d9f-x1":                                    "pod.json",
	"/api/v1/namespaces/shop/pods":                                                "podlist.json",
	"/api/v1/namespaces/default/pods":                                             "podlist_nocontinue.json",
	"/api/v1/pods":                                                                "podlist_nocontinue.json",
	"/api/v1/nodes/w1":                                                            "node.json",
	"/api/v1/namespaces/shop/events":                                              "events.json",
	"/api/v1/namespaces/default/events":                                           "events.json",
	"/apis/apps/v1/namespaces/shop/deployments/api":                               "deployment.json",
	"/apis/apps/v1/namespaces/shop/statefulsets/db":                               "statefulset.json",
	"/apis/autoscaling/v2/namespaces/shop/horizontalpodautoscalers/api":           "hpa.json",
	"/apis/apps/v1/namespaces/shop/replicasets":                                   "replicasets.json",
	"/apis/apps/v1/namespaces/shop/controllerrevisions":                           "controllerrevisions.json",
	"/api/v1/namespaces/shop/services/api":                                        "service.json",
	"/apis/discovery.k8s.io/v1/namespaces/shop/endpointslices":                    "endpointslices.json",
	"/apis/gateway.networking.k8s.io/v1/namespaces/shop/httproutes/api":           "httproute.json",
	"/apis/gateway.networking.k8s.io/v1/namespaces/shop/httproutes/missing":       "notfound.json",
	"/apis/gateway.networking.k8s.io/v1/namespaces/shop/grpcroutes/not-installed": "notfound.json",
}

func newAPIServerFake(t *testing.T) *apiServerFake {
	t.Helper()
	f := new(apiServerFake)
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

// scoped reports whether a collection GET is allowed.
func scoped(path string, q url.Values) bool {
	if q.Get("watch") != "" {
		return false
	}
	hasSel := q.Get("labelSelector") != "" || q.Get("fieldSelector") != ""
	ns := strings.Contains(path, "/namespaces/")
	switch {
	case path == "/api/v1/pods":
		fs := q.Get("fieldSelector")
		return q.Get("labelSelector") == "" && q.Get("resourceVersion") == "0" &&
			(strings.HasPrefix(fs, "spec.nodeName=") || strings.HasPrefix(fs, "status.podIP="))
	case ns && strings.HasSuffix(path, "/pods"):
		// A namespace's pod list is paged: a limit and no resourceVersion.
		return q.Get("limit") != "" && q.Get("resourceVersion") == ""
	}
	return ns && hasSel && q.Get("resourceVersion") == "0"
}

func isCollection(path string) bool {
	for _, s := range []string{"/pods", "/events", "/replicasets", "/controllerrevisions", "/endpointslices"} {
		if strings.HasSuffix(path, s) {
			return true
		}
	}
	return false
}

func (f *apiServerFake) serve(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f.mu.Lock()
	f.reqs = append(f.reqs, request{r.URL.Path, q})
	status, sbody := f.status, f.body
	if (isCollection(r.URL.Path) && !scoped(r.URL.Path, q)) || q.Get("watch") != "" {
		f.bad = append(f.bad, r.URL.RequestURI())
		f.mu.Unlock()
		http.Error(w, "unscoped", http.StatusBadRequest)
		return
	}
	f.mu.Unlock()
	if status != 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if sbody == "" {
			sbody = `{"kind":"Status","apiVersion":"v1","status":"Failure","code":` + strconv.Itoa(status) + `}`
		}
		_, _ = w.Write([]byte(sbody))
		return
	}
	if strings.HasSuffix(r.URL.Path, "/log") {
		_, _ = w.Write([]byte("line1\nline2\n"))
		return
	}
	name, ok := fixtures[r.URL.Path]
	if !ok {
		http.NotFound(w, r)
		return
	}
	body, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if name == "notfound.json" {
		w.WriteHeader(http.StatusNotFound)
	}
	_, _ = w.Write(body)
}

func (f *apiServerFake) last(t *testing.T) request {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.reqs) == 0 {
		t.Fatal("no request recorded")
	}
	return f.reqs[len(f.reqs)-1]
}

func newClient(t *testing.T, f *apiServerFake, o Options) *Client {
	t.Helper()
	tok := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tok, []byte("tok"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := New(config.Kubernetes{APIURL: f.URL, TokenFile: tok, QPS: 1000, Burst: 1000, Timeout: 5 * time.Second}, o)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	return c
}

func wantQuery(t *testing.T, got request, wantPath string, want map[string]string) {
	t.Helper()
	if got.Path != wantPath {
		t.Errorf("path = %q, want %q", got.Path, wantPath)
	}
	for k, v := range want {
		if g := got.Query.Get(k); g != v {
			t.Errorf("query %s = %q, want %q (all: %v)", k, g, v, got.Query)
		}
	}
}

func TestEveryListIsScoped(t *testing.T) {
	f := newAPIServerFake(t)
	c := newClient(t, f, Options{Cluster: "c1"})
	ctx := context.Background()

	var errs []error
	add := func(err error) { errs = append(errs, err) }
	_, err := c.Pod(ctx, "shop", "api-7d9f-x1")
	add(err)
	_, _, err = c.Pods(ctx, "shop", map[string]string{"app": "api"})
	add(err)
	_, err = c.PodsOnNode(ctx, "w1")
	add(err)
	_, err = c.PodsByIP(ctx, "10.0.0.5")
	add(err)
	_, _, err = c.FirstPods(ctx, "shop", 21)
	add(err)
	_, err = c.Node(ctx, "w1")
	add(err)
	_, err = c.Events(ctx, EventQuery{Namespace: "shop", UID: "u-pod1"})
	add(err)
	_, err = c.Events(ctx, EventQuery{Namespace: "default", Kind: "Node", Name: "w1"})
	add(err)
	dep, err := c.Workload(ctx, "Deployment", "shop", "api")
	add(err)
	sts, err := c.Workload(ctx, "StatefulSet", "shop", "db")
	add(err)
	_, err = c.Workload(ctx, "HorizontalPodAutoscaler", "shop", "api")
	add(err)
	_, err = c.Revisions(ctx, dep)
	add(err)
	_, err = c.Revisions(ctx, sts)
	add(err)
	_, err = c.Service(ctx, "shop", "api")
	add(err)
	_, err = c.Log(ctx, "shop", "api-7d9f-x1", "api", LogOptions{TailLines: 10})
	add(err)
	_, err = c.Endpoints(ctx, "shop", "api")
	add(err)
	_, err = c.Route(ctx, "HTTPRoute", "shop", "api")
	add(err)
	for i, err := range errs {
		if err != nil {
			t.Errorf("call %d: %v", i, err)
		}
	}
	if len(f.bad) != 0 {
		t.Errorf("unscoped requests: %v", f.bad)
	}
}

func TestRejectsUnscopedInput(t *testing.T) {
	f := newAPIServerFake(t)
	c := newClient(t, f, Options{})
	ctx := context.Background()
	if _, _, err := c.Pods(ctx, "shop", nil); err == nil {
		t.Error("Pods with empty selector: want error")
	}
	if _, _, err := c.Pods(ctx, "", map[string]string{"app": "a"}); err == nil {
		t.Error("Pods with empty namespace: want error")
	}
	if _, _, err := c.FirstPods(ctx, "", 21); err == nil {
		t.Error("FirstPods with empty namespace: want error")
	}
	if _, err := c.Pod(ctx, "Bad_NS", "x"); err == nil {
		t.Error("Pod with invalid namespace: want error")
	}
	if _, err := c.Events(ctx, EventQuery{Namespace: "shop"}); err == nil {
		t.Error("Events without uid or kind+name: want error")
	}
	if _, err := c.Revisions(ctx, Workload{Kind: "Deployment", Namespace: "shop", Name: "api"}); err == nil {
		t.Error("Revisions with empty selector: want error")
	}
	if len(f.reqs) != 0 {
		t.Errorf("rejected calls reached the server: %v", f.reqs)
	}
}

// TestPodsListsWithLimit checks that a pod list by label selector asks for at
// most 500 pods, pages (no resourceVersion, or the server may ignore the
// limit) and reports a cut list.
func TestPodsListsWithLimit(t *testing.T) {
	tests := []struct {
		ns       string
		wantMore bool
	}{
		{ns: "shop", wantMore: true}, // podlist.json has metadata.continue
		{ns: "default", wantMore: false},
	}
	for _, tt := range tests {
		f := newAPIServerFake(t)
		c := newClient(t, f, Options{})
		pods, more, err := c.Pods(context.Background(), tt.ns, map[string]string{"app": "api"})
		if err != nil {
			t.Fatalf("Pods(%q) error: %v", tt.ns, err)
		}
		got := f.last(t)
		wantQuery(t, got, "/api/v1/namespaces/"+tt.ns+"/pods", map[string]string{"labelSelector": "app=api", "limit": "500"})
		if got.Query.Has("resourceVersion") {
			t.Errorf("Pods(%q) resourceVersion = %q, want none", tt.ns, got.Query.Get("resourceVersion"))
		}
		if more != tt.wantMore {
			t.Errorf("Pods(%q) more = %v, want %v", tt.ns, more, tt.wantMore)
		}
		if len(pods) != 1 {
			t.Errorf("Pods(%q) len = %d, want 1", tt.ns, len(pods))
		}
	}
}

// TestNodeAndIPPodListsUseWatchCache checks that the pod lists by node and by
// IP send resourceVersion=0 and no limit, so the API server answers them from
// its watch cache in memory. Paged, they would read every pod of the cluster
// from etcd on a server without consistent reads from the cache.
func TestNodeAndIPPodListsUseWatchCache(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name          string
		list          func(c *Client) error
		fieldSelector string
	}{
		{
			name:          "PodsOnNode",
			list:          func(c *Client) error { _, err := c.PodsOnNode(ctx, "w1"); return err },
			fieldSelector: "spec.nodeName=w1",
		},
		{
			name:          "PodsByIP",
			list:          func(c *Client) error { _, err := c.PodsByIP(ctx, "10.0.0.5"); return err },
			fieldSelector: "status.podIP=10.0.0.5",
		},
	}
	for _, tt := range tests {
		f := newAPIServerFake(t)
		if err := tt.list(newClient(t, f, Options{})); err != nil {
			t.Errorf("%s error: %v", tt.name, err)
			continue
		}
		got := f.last(t)
		wantQuery(t, got, "/api/v1/pods", map[string]string{"fieldSelector": tt.fieldSelector, "resourceVersion": "0"})
		if got.Query.Has("limit") {
			t.Errorf("%s limit = %q, want none", tt.name, got.Query.Get("limit"))
		}
	}
}

func TestEventsQuery(t *testing.T) {
	f := newAPIServerFake(t)
	c := newClient(t, f, Options{})
	ctx := context.Background()
	evs, err := c.Events(ctx, EventQuery{Namespace: "shop", UID: "u-pod1"})
	if err != nil {
		t.Fatal(err)
	}
	wantQuery(t, f.last(t), "/api/v1/namespaces/shop/events", map[string]string{"fieldSelector": "involvedObject.uid=u-pod1", "resourceVersion": "0", "limit": "500"})
	want := []Event{
		{
			Object: "Pod/api-7d9f-x1", Type: "Warning", Reason: "BackOff", Message: "Back-off restarting failed container", Count: 7,
			First: time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC), Last: time.Date(2026, 12, 17, 10, 10, 0, 0, time.UTC),
		},
		{
			Object: "Pod/api-7d9f-x1", Type: "Normal", Reason: "Pulled", Message: "ok", Count: 3,
			First: time.Date(2026, 12, 17, 10, 1, 0, 0, time.UTC), Last: time.Date(2026, 12, 17, 10, 12, 0, 0, time.UTC),
		},
	}
	if d := cmp.Diff(want, evs); d != "" {
		t.Errorf("Events() mismatch (-want +got):\n%s", d)
	}
	if _, err := c.Events(ctx, EventQuery{Namespace: "default", Kind: "Node", Name: "w1"}); err != nil {
		t.Fatal(err)
	}
	wantQuery(t, f.last(t), "/api/v1/namespaces/default/events", map[string]string{
		"fieldSelector": "involvedObject.kind=Node,involvedObject.name=w1", "resourceVersion": "0", "limit": "500",
	})
}

func TestFirstPodsLimit(t *testing.T) {
	f := newAPIServerFake(t)
	c := newClient(t, f, Options{})
	pods, more, err := c.FirstPods(context.Background(), "shop", 21)
	if err != nil {
		t.Fatal(err)
	}
	q := f.last(t).Query
	if q.Get("limit") != "21" {
		t.Errorf("limit = %q, want 21", q.Get("limit"))
	}
	if !more {
		t.Error("more = false, want true")
	}
	if len(pods) != 1 {
		t.Errorf("len(pods) = %d, want 1", len(pods))
	}
}

func TestEndpointsQuery(t *testing.T) {
	f := newAPIServerFake(t)
	c := newClient(t, f, Options{})
	got, err := c.Endpoints(context.Background(), "shop", "api")
	if err != nil {
		t.Fatal(err)
	}
	wantQuery(t, f.last(t), "/apis/discovery.k8s.io/v1/namespaces/shop/endpointslices", map[string]string{
		"labelSelector": "kubernetes.io/service-name=api", "resourceVersion": "0",
	})
	want := Endpoints{Ready: 2, NotReady: 2, Terminating: 1, NotReadyPods: []string{"api-nr1", "api-nr2"}}
	if d := cmp.Diff(want, got); d != "" {
		t.Errorf("Endpoints() mismatch (-want +got):\n%s", d)
	}
}

func TestRouteGet(t *testing.T) {
	f := newAPIServerFake(t)
	c := newClient(t, f, Options{})
	ctx := context.Background()
	got, err := c.Route(ctx, "HTTPRoute", "shop", "api")
	if err != nil {
		t.Fatal(err)
	}
	wantQuery(t, f.last(t), "/apis/gateway.networking.k8s.io/v1/namespaces/shop/httproutes/api", nil)
	want := Route{Kind: "HTTPRoute", Namespace: "shop", Name: "api", Rules: [][]BackendRef{
		{{Name: "api", Port: 8080}, {Kind: "Service", Namespace: "other", Name: "canary", Port: 80}},
		{{Name: "static", Port: 80}},
	}}
	if d := cmp.Diff(want, got); d != "" {
		t.Errorf("Route() mismatch (-want +got):\n%s", d)
	}
	if _, err := c.Route(ctx, "HTTPRoute", "shop", "missing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Route(missing) error = %v, want ErrNotFound", err)
	}
	if _, err := c.Route(ctx, "Ingress", "shop", "x"); err == nil {
		t.Error("Route(Ingress): want error")
	}
}

func TestLogQuery(t *testing.T) {
	f := newAPIServerFake(t)
	c := newClient(t, f, Options{})
	got, err := c.Log(context.Background(), "shop", "api-7d9f-x1", "api", LogOptions{Previous: true, TailLines: 200, LimitBytes: 65536})
	if err != nil {
		t.Fatal(err)
	}
	if got != "line1\nline2\n" {
		t.Errorf("Log() = %q", got)
	}
	wantQuery(t, f.last(t), "/api/v1/namespaces/shop/pods/api-7d9f-x1/log", map[string]string{
		"previous": "true", "tailLines": "200", "limitBytes": "65536", "container": "api",
	})
}

func TestLogReadIsBounded(t *testing.T) {
	f := newAPIServerFake(t) // serves 12 bytes and ignores limitBytes
	c := newClient(t, f, Options{})
	got, err := c.Log(context.Background(), "shop", "api-7d9f-x1", "api", LogOptions{LimitBytes: 3})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) > 4 {
		t.Errorf("Log(LimitBytes 3) = %q, want at most 4 bytes", got)
	}
}

func TestLogPreviousContainerNotFound(t *testing.T) {
	status := func(msg string) string {
		return `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"BadRequest","code":400,"message":"` + msg + `"}`
	}
	tests := []struct {
		name    string
		body    string
		want    error
		notWant error
	}{
		{
			name: "previous container gone",
			body: status(`previous terminated container \"api\" in pod \"api-7d9f-x1\" not found`),
			want: ErrNotFound,
		},
		{
			name:    "other bad request",
			body:    status(`container \"x\" in pod \"api-7d9f-x1\" is not valid`),
			notWant: ErrNotFound,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newAPIServerFake(t)
			f.status, f.body = http.StatusBadRequest, tc.body
			c := newClient(t, f, Options{})
			_, err := c.Log(context.Background(), "shop", "api-7d9f-x1", "api", LogOptions{Previous: true})
			if err == nil {
				t.Fatal("Log() error = nil, want an error")
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Errorf("Log() error = %v, want %v", err, tc.want)
			}
			if tc.notWant != nil && errors.Is(err, tc.notWant) {
				t.Errorf("Log() error = %v, must not be %v", err, tc.notWant)
			}
		})
	}
}

func TestPodDropsSecrets(t *testing.T) {
	f := newAPIServerFake(t)
	c := newClient(t, f, Options{Keys: []string{"team"}})
	p, err := c.Pod(context.Background(), "shop", "api-7d9f-x1")
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "SECRET-") {
		t.Errorf("pod JSON leaks a secret: %s", b)
	}
	if !strings.Contains(string(b), "payments") {
		t.Errorf("pod JSON lacks the team annotation: %s", b)
	}
}

func TestPodFields(t *testing.T) {
	f := newAPIServerFake(t)
	c := newClient(t, f, Options{Keys: []string{"team"}})
	got, err := c.Pod(context.Background(), "shop", "api-7d9f-x1")
	if err != nil {
		t.Fatal(err)
	}
	want := Pod{
		Namespace: "shop", Name: "api-7d9f-x1", UID: "u-pod1", Node: "w1", Phase: "Running", IP: "10.0.0.5",
		Created:     time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC),
		Owner:       OwnerRef{Kind: "ReplicaSet", Name: "api-7d9f"},
		Labels:      map[string]string{"app": "api"},
		Annotations: map[string]string{"team": "payments"},
		Conditions: []Condition{{
			Type: "Ready", Status: "False", Reason: "ContainersNotReady",
			Message: "containers with unready status: [api]", LastTransition: time.Date(2026, 12, 17, 10, 5, 0, 0, time.UTC),
		}},
		Containers: []Container{{
			Name: "api", Image: "example/api:1.2", RestartCount: 4,
			State: "waiting", StateReason: "CrashLoopBackOff", StateMessage: "back-off 2m40s restarting",
			LastTerminated: &Terminated{
				Reason: "OOMKilled", ExitCode: 137,
				StartedAt: time.Date(2026, 12, 17, 10, 6, 0, 0, time.UTC), FinishedAt: time.Date(2026, 12, 17, 10, 6, 30, 0, time.UTC),
			},
			Requests: map[string]string{"cpu": "100m", "memory": "256Mi"},
			Limits:   map[string]string{"memory": "512Mi"},
		}},
	}
	if d := cmp.Diff(want, got); d != "" {
		t.Errorf("Pod() mismatch (-want +got):\n%s", d)
	}
}

func TestNodeFields(t *testing.T) {
	f := newAPIServerFake(t)
	c := newClient(t, f, Options{})
	got, err := c.Node(context.Background(), "w1")
	if err != nil {
		t.Fatal(err)
	}
	want := Node{
		Name: "w1", UID: "u-node", Unschedulable: true,
		Taints:      []string{"dedicated=gpu:NoSchedule", "node.kubernetes.io/unreachable:NoExecute"},
		InternalIPs: []string{"10.0.1.1"},
		Conditions: []Condition{{
			Type: "Ready", Status: "False", Reason: "KubeletNotReady", Message: "down",
			LastTransition: time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC),
		}},
	}
	if d := cmp.Diff(want, got); d != "" {
		t.Errorf("Node() mismatch (-want +got):\n%s", d)
	}
}

func TestWorkloadAndRevisions(t *testing.T) {
	f := newAPIServerFake(t)
	c := newClient(t, f, Options{Keys: []string{"team"}})
	ctx := context.Background()
	dep, err := c.Workload(ctx, "Deployment", "shop", "api")
	if err != nil {
		t.Fatal(err)
	}
	want := Workload{
		Kind: "Deployment", Namespace: "shop", Name: "api", UID: "u-dep", Generation: 5, ObservedGeneration: 4,
		Replicas: 3, ReadyReplicas: 2, Selector: map[string]string{"app": "api"},
		Created: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		Labels:  map[string]string{"app": "api"}, Annotations: map[string]string{"team": "payments"},
	}
	if d := cmp.Diff(want, dep); d != "" {
		t.Errorf("Workload() mismatch (-want +got):\n%s", d)
	}
	revs, err := c.Revisions(ctx, dep)
	if err != nil {
		t.Fatal(err)
	}
	wantRevs := []Revision{
		{Name: "api-7d9f", Revision: 2, Created: time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC), Images: []string{"example/api:1.2"}, Replicas: 3},
		{Name: "api-old", Revision: 1, Created: time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC), Images: []string{"example/api:1.1"}},
	}
	if d := cmp.Diff(wantRevs, revs); d != "" {
		t.Errorf("Revisions(Deployment) mismatch (-want +got):\n%s", d)
	}
	sts, err := c.Workload(ctx, "StatefulSet", "shop", "db")
	if err != nil {
		t.Fatal(err)
	}
	revs, err = c.Revisions(ctx, sts)
	if err != nil {
		t.Fatal(err)
	}
	wantRevs = []Revision{{Name: "db-aaa", Revision: 3, Created: time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC), Images: []string{"example/db:5", "example/sidecar:1"}}}
	if d := cmp.Diff(wantRevs, revs); d != "" {
		t.Errorf("Revisions(StatefulSet) mismatch (-want +got):\n%s", d)
	}
	hpa, err := c.Workload(ctx, "HorizontalPodAutoscaler", "shop", "api")
	if err != nil {
		t.Fatal(err)
	}
	if want := (OwnerRef{Kind: "Deployment", Name: "api"}); hpa.ScaleTarget != want {
		t.Errorf("hpa.ScaleTarget = %v, want %v", hpa.ScaleTarget, want)
	}
	if r, err := c.Revisions(ctx, hpa); r != nil || err != nil {
		t.Errorf("Revisions(hpa) = %v, %v; want nil, nil", r, err)
	}
	if _, err := c.Workload(ctx, "CronJob", "shop", "x"); err == nil {
		t.Error("Workload(CronJob): want error")
	}
}

func TestErrorMapping(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{name: "not found", status: 404, want: ErrNotFound},
		{name: "forbidden", status: 403, want: ErrForbidden},
		{name: "unauthorized", status: 401, want: ErrUnauthorized},
		{name: "too many requests", status: 429, want: ErrUnavailable},
		{name: "unavailable", status: 503, want: ErrUnavailable},
		{name: "internal", status: 500, want: ErrUnavailable},
		{name: "bad gateway status", status: 502, want: ErrUnavailable},
		{name: "bad gateway html", status: 502, body: "<html>bad gateway</html>", want: ErrUnavailable},
		{
			name: "500 with a known reason", status: 500, want: ErrUnavailable,
			body: `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Conflict","code":500}`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newAPIServerFake(t)
			f.status, f.body = tc.status, tc.body
			c := newClient(t, f, Options{})
			_, err := c.Node(context.Background(), "w1")
			if !errors.Is(err, tc.want) {
				t.Errorf("Node() error = %v, want %v", err, tc.want)
			}
		})
	}
	t.Run("closed server", func(t *testing.T) {
		f := newAPIServerFake(t)
		c := newClient(t, f, Options{})
		f.Close()
		_, err := c.Node(context.Background(), "w1")
		if !errors.Is(err, ErrUnavailable) {
			t.Errorf("Node() error = %v, want ErrUnavailable", err)
		}
	})
}

func TestMetrics(t *testing.T) {
	f := newAPIServerFake(t)
	reg := prometheus.NewRegistry()
	c := newClient(t, f, Options{Cluster: "c1", Metrics: NewMetrics(reg)})
	if _, err := c.Node(context.Background(), "w1"); err != nil {
		t.Fatal(err)
	}
	n, err := testutil.GatherAndCount(reg, "alertdesk_kube_requests_total", "alertdesk_kube_request_duration_seconds")
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("metric series = %d, want 2", n)
	}
}

func TestNewFromToken(t *testing.T) {
	var gotAuth, gotAccept string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotAccept = r.Header.Get("Authorization"), r.Header.Get("Accept")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"kind":"Node","apiVersion":"v1","metadata":{"name":"w1"}}`))
	}))
	defer srv.Close()
	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.crt")
	pemBytes := pemCert(srv)
	if err := os.WriteFile(ca, pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	tok := filepath.Join(dir, "token")
	if err := os.WriteFile(tok, []byte("s3cret"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := New(config.Kubernetes{APIURL: srv.URL, TokenFile: tok, CAFile: ca, QPS: 100, Burst: 100, Timeout: 5 * time.Second}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Node(context.Background(), "w1"); err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer s3cret" {
		t.Errorf("Authorization = %q, want Bearer s3cret", gotAuth)
	}
	if !strings.HasPrefix(gotAccept, "application/vnd.kubernetes.protobuf") {
		t.Errorf("Accept = %q, want protobuf first", gotAccept)
	}
}

func TestTypedAndDynamicShareRateLimit(t *testing.T) {
	f := newAPIServerFake(t)
	tok := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tok, []byte("tok"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := New(config.Kubernetes{APIURL: f.URL, TokenFile: tok, QPS: 5, Burst: 1, Timeout: 5 * time.Second}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	start := time.Now()
	if _, err := c.Node(ctx, "w1"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Route(ctx, "HTTPRoute", "shop", "api"); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d < 150*time.Millisecond {
		t.Errorf("typed + dynamic calls took %v, want >= 150ms (one shared bucket, QPS 5 burst 1)", d)
	}
}

// TestLogRemovedRunNotFound checks that the kubelet's 200 answer for a run
// whose log file is gone reads as ErrNotFound, not as the log.
func TestLogRemovedRunNotFound(t *testing.T) {
	f := newAPIServerFake(t)
	f.status, f.body = http.StatusOK, "unable to retrieve container logs for containerd://3cf8fdd448250125"
	c := newClient(t, f, Options{})
	got, err := c.Log(context.Background(), "shop", "api-7d9f-x1", "api", LogOptions{Previous: true})
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("Log() = %q, %v, want ErrNotFound", got, err)
	}
}

// TestLogStartingWithRemovedPhraseIsLog checks that a real log whose first
// line happens to read like the kubelet's answer is returned as the log.
func TestLogStartingWithRemovedPhraseIsLog(t *testing.T) {
	f := newAPIServerFake(t)
	want := "unable to retrieve container logs for upstream\nretrying in 5s\n"
	f.status, f.body = http.StatusOK, want
	c := newClient(t, f, Options{})
	got, err := c.Log(context.Background(), "shop", "api-7d9f-x1", "api", LogOptions{})
	if err != nil || got != want {
		t.Errorf("Log() = %q, %v, want %q, nil", got, err, want)
	}
}

// guardServer answers every GET of the API with h and returns a client of it,
// without metrics.
func guardServer(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return newClient(t, &apiServerFake{Server: srv}, Options{Cluster: "c1"})
}

// guardCalls are one call through the typed client, one stream and one
// through the dynamic client.
func guardCalls(c *Client) map[string]func() error {
	ctx := context.Background()
	return map[string]func() error{
		"Pod":   func() error { _, err := c.Pod(ctx, "shop", "api"); return err },
		"Log":   func() error { _, err := c.Log(ctx, "shop", "api", "app", LogOptions{}); return err },
		"Route": func() error { _, err := c.Route(ctx, "HTTPRoute", "shop", "api"); return err },
	}
}

func TestAnswerOverLimitRefused(t *testing.T) {
	c := guardServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"kind":"Pod","apiVersion":"v1","metadata":{"name":"api"}`))
		pad := bytes.Repeat([]byte(" "), 1<<20)
		for range 33 {
			if _, err := w.Write(pad); err != nil {
				return // the client gave up
			}
		}
		_, _ = w.Write([]byte("}"))
	})
	for name, call := range guardCalls(c) {
		if err := call(); !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "answer over 32 MiB") {
			t.Errorf("%s of 33 MiB = %v, want ErrUnavailable with the limit", name, err)
		}
	}
}

func TestRedirectRefused(t *testing.T) {
	var followed atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		followed.Add(1)
		_, _ = w.Write([]byte("elsewhere"))
	}))
	defer other.Close()
	for _, code := range []int{http.StatusMovedPermanently, http.StatusFound, http.StatusTemporaryRedirect} {
		c := guardServer(t, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL, code) })
		for name, call := range guardCalls(c) {
			if err := call(); !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "redirect refused") {
				t.Errorf("%s with a %d = %v, want ErrUnavailable for the redirect", name, code, err)
			}
		}
	}
	if n := followed.Load(); n != 0 {
		t.Errorf("redirects followed = %d, want 0", n)
	}
}

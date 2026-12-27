// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package snapshot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/kube"
	"github.com/cicdteam/alertdesk/internal/store"
	"github.com/cicdteam/alertdesk/internal/store/storetest"
)

const runnerConfigYAML = `
database_url: postgres://x
auth: {mode: none}
sources:
  - name: s
    webhook_token: abcdefghijklmnopqrstuvwx
    alertmanager_urls: [http://am:9093]
clusters:
  - name: a
    kubernetes: {kubeconfig_file: /k}
  - name: b
    kubernetes: {kubeconfig_file: /k}
  - name: nok8s
`

func runnerConfig(t *testing.T, extra string) *config.Config {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte(runnerConfigYAML+extra), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	cfg, err := config.Load(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return cfg
}

func newRunner(t *testing.T, clusters map[string]Kube) (*Runner, *store.Store) {
	t.Helper()
	return newRunnerWith(t, "", clusters)
}

func newRunnerWith(t *testing.T, extra string, clusters map[string]Kube) (*Runner, *store.Store) {
	t.Helper()
	s := storetest.New(t)
	m := NewMetrics(prometheus.NewRegistry())
	return NewRunner(runnerConfig(t, extra), s, clusters, m), s
}

func upsertAlert(t *testing.T, s *store.Store, a store.Alert) int64 {
	t.Helper()
	if a.Source == "" {
		a.Source = "s"
	}
	if a.StartsAt.IsZero() {
		a.StartsAt = time.Now().Add(-time.Minute).UTC().Truncate(time.Millisecond)
	}
	if a.Status == "" {
		a.Status = store.StatusFiring
	}
	a.Alertname = "Alert"
	r, err := s.UpsertAlerts(context.Background(), []store.Alert{a}, store.UpsertOptions{Origin: store.OriginWebhook})
	if err != nil {
		t.Fatalf("UpsertAlerts() = %v", err)
	}
	return r[0].ID
}

func podAlert(cluster, fp, pod string) store.Alert {
	return store.Alert{
		Cluster: cluster, Fingerprint: fp,
		Labels: map[string]string{"alertname": "Alert", "namespace": "shop", "pod": pod},
	}
}

func sqlExec(t *testing.T, s *store.Store, q string) {
	t.Helper()
	ctx := context.Background()
	c, err := pgx.ConnectConfig(ctx, s.ConnConfig())
	if err != nil {
		t.Fatalf("connecting: %v", err)
	}
	defer func() { _ = c.Close(ctx) }()
	if _, err := c.Exec(ctx, q); err != nil {
		t.Fatalf("exec %q: %v", q, err)
	}
}

func drain(t *testing.T, r *Runner) int {
	t.Helper()
	n := 0
	for {
		ran, err := r.RunOnce(context.Background())
		if err != nil {
			t.Fatalf("RunOnce() = %v", err)
		}
		if !ran {
			return n
		}
		n++
	}
}

func alertOf(t *testing.T, s *store.Store, id int64) store.Alert {
	t.Helper()
	a, err := s.Alert(context.Background(), id)
	if err != nil {
		t.Fatalf("Alert(%d) = %v", id, err)
	}
	return a
}

func (f *kubeFake) total() int {
	n := 0
	for _, c := range f.calls {
		n += c
	}
	return n
}

func snapshotDoc(t *testing.T, s *store.Store, alertID int64) Document {
	t.Helper()
	v, err := s.SnapshotOf(context.Background(), alertID)
	if err != nil || v.Snapshot == nil {
		t.Fatalf("SnapshotOf(%d) = %+v, %v; want a snapshot", alertID, v, err)
	}
	var d Document
	if err := json.Unmarshal(v.Snapshot.Data, &d); err != nil {
		t.Fatalf("decoding snapshot: %v", err)
	}
	return d
}

func TestRunnerSnapshotsCrashLoopingPod(t *testing.T) {
	f := apiFake(0)
	f.workloads["Deployment/shop/api"] = kube.Workload{
		Kind: "Deployment", Namespace: "shop", Name: "api", Selector: appSel,
		Labels: map[string]string{"app.kubernetes.io/name": "shop-api"},
	}
	f.addPod(kube.Pod{
		Namespace: "shop", Name: "api-7d9f8c6b5-x1", Labels: appSel,
		Owner: kube.OwnerRef{Kind: "ReplicaSet", Name: "api-7d9f8c6b5"}, Node: "worker-3",
		Containers: []kube.Container{{Name: "api", Ready: true, RestartCount: 4}},
	})
	f.logs["shop/api-7d9f8c6b5-x1/api"] = "started"
	r, s := newRunner(t, map[string]Kube{"a": f})
	id := upsertAlert(t, s, podAlert("a", "f1", "api-7d9f8c6b5-x1"))

	ran, err := r.RunOnce(context.Background())
	if err != nil || !ran {
		t.Fatalf("RunOnce() = %v, %v; want true, nil", ran, err)
	}
	a := alertOf(t, s, id)
	if a.SnapshotStatus != store.SnapshotOK || a.App != "shop-api" || a.Node != "worker-3" {
		t.Errorf("alert status = %q, app = %q, node = %q; want ok, shop-api, worker-3", a.SnapshotStatus, a.App, a.Node)
	}
	var hint Summary
	if err := json.Unmarshal(a.Hint, &hint); err != nil || hint.Pods != 1 || hint.Restarts != 4 {
		t.Errorf("alert hint = %s (%v), want 1 pod and 4 restarts", a.Hint, err)
	}
	if d := snapshotDoc(t, s, id); d.Version != 1 {
		t.Errorf("document version = %d, want 1", d.Version)
	}
	if ran, err := r.RunOnce(context.Background()); ran || err != nil {
		t.Errorf("second RunOnce() = %v, %v; want false, nil", ran, err)
	}
}

func TestRunnerStormTakesOneSnapshot(t *testing.T) {
	f := apiFake(50)
	r, s := newRunner(t, map[string]Kube{"a": f})
	ids := make([]int64, 50)
	for i := range ids {
		ids[i] = upsertAlert(t, s, podAlert("a", fmt.Sprintf("f%d", i), apiPod(i)))
	}
	if n := drain(t, r); n != 50 {
		t.Errorf("jobs processed = %d, want 50", n)
	}
	seen := map[int64]bool{}
	for _, id := range ids {
		a := alertOf(t, s, id)
		if a.SnapshotStatus != store.SnapshotOK {
			t.Errorf("alert %d status = %q, want ok", id, a.SnapshotStatus)
		}
		seen[a.SnapshotID] = true
	}
	if len(seen) != 1 {
		t.Errorf("distinct snapshot ids = %d, want 1", len(seen))
	}
	if got := f.total(); got > 30 {
		t.Errorf("fake calls = %d, want <= 30", got)
	}
}

func TestRunnerSharedSnapshotKeepsOwnNode(t *testing.T) {
	f := apiFake(3)
	for i := range 3 {
		p := f.pods["shop/"+apiPod(i)]
		p.Node = fmt.Sprintf("worker-%d", i)
		f.addPod(p)
	}
	r, s := newRunner(t, map[string]Kube{"a": f})
	ids := make([]int64, 3)
	for i := range ids {
		ids[i] = upsertAlert(t, s, podAlert("a", fmt.Sprintf("f%d", i), apiPod(i)))
	}
	drain(t, r)
	seen := map[int64]bool{}
	for i, id := range ids {
		a := alertOf(t, s, id)
		seen[a.SnapshotID] = true
		// The shared document's focus is the first alert's pod, not this one's.
		if want := fmt.Sprintf("worker-%d", i); a.Node != want {
			t.Errorf("alert %d node = %q, want %q", id, a.Node, want)
		}
		if a.Hint == nil {
			t.Errorf("alert %d hint = nil, want the shared snapshot's", id)
		}
	}
	if len(seen) != 1 {
		t.Errorf("distinct snapshot ids = %d, want 1", len(seen))
	}
}

func TestRunnerBreakerIsolatesCluster(t *testing.T) {
	fa, fb := newKubeFake(), newKubeFake()
	fa.err = kube.ErrUnavailable
	r, s := newRunner(t, map[string]Kube{"a": fa, "b": fb})
	var aIDs, bIDs []int64
	for i := range 5 {
		aIDs = append(aIDs, upsertAlert(t, s, podAlert("a", fmt.Sprintf("a%d", i), fmt.Sprintf("web%d", i))))
		pod := fmt.Sprintf("bweb%d", i)
		fb.addPod(kube.Pod{Namespace: "shop", Name: pod})
		bIDs = append(bIDs, upsertAlert(t, s, podAlert("b", fmt.Sprintf("b%d", i), pod)))
	}
	for range 2 {
		drain(t, r)
		sqlExec(t, s, "UPDATE snapshot_jobs SET not_before = now() - interval '1 minute'")
	}
	if got := fa.total(); got != 3 {
		t.Errorf("calls to failing cluster = %d, want 3", got)
	}
	for _, id := range bIDs {
		if a := alertOf(t, s, id); a.SnapshotStatus != store.SnapshotOK {
			t.Errorf("healthy alert %d status = %q, want ok", id, a.SnapshotStatus)
		}
	}
	for _, id := range aIDs {
		if a := alertOf(t, s, id); a.SnapshotStatus != store.SnapshotPending {
			t.Errorf("failing alert %d status = %q, want pending", id, a.SnapshotStatus)
		}
	}
	if n := countRows(t, s, "SELECT count(*) FROM snapshot_jobs WHERE cluster='a' AND last_error <> ''"); n != 3 {
		t.Errorf("a jobs with last_error = %d, want 3", n)
	}
	if n := countRows(t, s, "SELECT count(*) FROM snapshot_jobs WHERE cluster='a'"); n != 5 {
		t.Errorf("queued a jobs = %d, want 5", n)
	}
}

func countRows(t *testing.T, s *store.Store, q string) int {
	t.Helper()
	ctx := context.Background()
	c, err := pgx.ConnectConfig(ctx, s.ConnConfig())
	if err != nil {
		t.Fatalf("connecting: %v", err)
	}
	defer func() { _ = c.Close(ctx) }()
	var n int
	if err := c.QueryRow(ctx, q).Scan(&n); err != nil {
		t.Fatalf("query %q: %v", q, err)
	}
	return n
}

func TestRunnerExpiredJobFails(t *testing.T) {
	f := newKubeFake()
	r, s := newRunner(t, map[string]Kube{"a": f})
	id := upsertAlert(t, s, podAlert("a", "f1", "web1"))
	sqlExec(t, s, "UPDATE snapshot_jobs SET deadline = now() - interval '1 minute', last_error = 'boom'")
	drain(t, r)
	if a := alertOf(t, s, id); a.SnapshotStatus != store.SnapshotFailed {
		t.Errorf("status = %q, want failed", a.SnapshotStatus)
	}
	if d := snapshotDoc(t, s, id); d.Pods.Error != "boom" || d.Target.NoTarget == "" {
		t.Errorf("document pods error = %q, no_target = %q; want boom and a reason", d.Pods.Error, d.Target.NoTarget)
	}
	if got := f.total(); got != 0 {
		t.Errorf("fake calls = %d, want 0", got)
	}
}

func TestRunnerSkipsByPolicy(t *testing.T) {
	f := newKubeFake()
	r, s := newRunner(t, map[string]Kube{"a": f})
	al := podAlert("a", "f1", "web1")
	al.Labels["dest_server"] = "https://k8s.example"
	id := upsertAlert(t, s, al)
	drain(t, r)
	if a := alertOf(t, s, id); a.SnapshotStatus != store.SnapshotSkipped {
		t.Errorf("status = %q, want skipped", a.SnapshotStatus)
	}
	if got := f.total(); got != 0 {
		t.Errorf("fake calls = %d, want 0", got)
	}
}

func TestRunnerNoClientForCluster(t *testing.T) {
	r, s := newRunner(t, map[string]Kube{"a": newKubeFake()})
	id := upsertAlert(t, s, podAlert("nok8s", "f1", "web1"))
	drain(t, r)
	if a := alertOf(t, s, id); a.SnapshotStatus != store.SnapshotSkipped {
		t.Errorf("status = %q, want skipped", a.SnapshotStatus)
	}
}

func TestRunnerAfterResolve(t *testing.T) {
	f := newKubeFake()
	f.addPod(kube.Pod{Namespace: "shop", Name: "web1"})
	r, s := newRunner(t, map[string]Kube{"a": f})
	al := podAlert("a", "f1", "web1")
	now := time.Now().UTC().Truncate(time.Millisecond)
	al.Status, al.StartsAt, al.EndsAt = store.StatusResolved, now.Add(-10*time.Minute), now.Add(-2*time.Minute)
	id := upsertAlert(t, s, al)
	drain(t, r)
	if d := snapshotDoc(t, s, id); !d.AfterResolve {
		t.Error("AfterResolve = false, want true")
	}
}

func TestRunStopsOnCancel(t *testing.T) {
	r, _ := newRunner(t, map[string]Kube{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	time.Sleep(100 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not return within 1s after cancel")
	}
}

func TestLimitsFromConfig(t *testing.T) {
	cfg := runnerConfig(t, `
snapshot:
  noisy_event_reasons: [DNSConfigForming]
  reporter_logs: [node-problem-detector]
  request_budget: 12
  max_pods: 7
  detail_pods: 2
  log_lines: 33
  log_bytes: 4444
`)
	want := Limits{
		Budget: 12, MaxPods: 7, DetailPods: 2, LogLines: 33, LogBytes: 4444,
		NoisyReasons: map[string]bool{"DNSConfigForming": true},
		ReporterLogs: map[string]bool{"node-problem-detector": true},
	}
	if diff := cmp.Diff(want, limitsFrom(cfg)); diff != "" {
		t.Errorf("limitsFrom() mismatch (-want +got):\n%s", diff)
	}
}

// slowKube delays Pod so that concurrent snapshots overlap, and serializes
// the Pod calls into the (unsynchronized) kubeFake.
type slowKube struct {
	Kube
	delay time.Duration
	mu    *sync.Mutex
}

func newSlowKube(k Kube, delay time.Duration) slowKube {
	return slowKube{Kube: k, delay: delay, mu: new(sync.Mutex)}
}

func (k slowKube) Pod(ctx context.Context, ns, name string) (kube.Pod, error) {
	time.Sleep(k.delay)
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.Kube.Pod(ctx, ns, name)
}

// panicKube panics on Pod.
type panicKube struct{ Kube }

func (panicKube) Pod(context.Context, string, string) (kube.Pod, error) { panic("boom") }

// blockKube blocks Pod until the context ends.
type blockKube struct{ Kube }

func (blockKube) Pod(ctx context.Context, _, _ string) (kube.Pod, error) {
	<-ctx.Done()
	return kube.Pod{}, ctx.Err()
}

// leaseLostStoreFake loses every lease and records breaker updates.
type leaseLostStoreFake struct {
	Store
	mu      sync.Mutex
	records []string
}

func (f *leaseLostStoreFake) CompleteSnapshotJob(context.Context, store.SnapshotJob, store.SnapshotRecord) (int64, error) {
	return 0, store.ErrLeaseLost
}

func (f *leaseLostStoreFake) RetrySnapshotJob(context.Context, store.SnapshotJob, time.Duration, string) error {
	return store.ErrLeaseLost
}

func (f *leaseLostStoreFake) RecordClusterResult(_ context.Context, cluster, failure string, _ int, _ time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.records = append(f.records, cluster+":"+failure)
	return nil
}

func failures(t *testing.T, s *store.Store, cluster string) int {
	t.Helper()
	return countRows(t, s, "SELECT coalesce(sum(failures),0) FROM cluster_status WHERE cluster='"+cluster+"'")
}

func TestRunnerConcurrentStormCollectsOnce(t *testing.T) {
	f := apiFake(2)
	r, s := newRunner(t, map[string]Kube{"a": newSlowKube(f, 300*time.Millisecond)})
	ids := []int64{
		upsertAlert(t, s, podAlert("a", "f0", apiPod(0))),
		upsertAlert(t, s, podAlert("a", "f1", apiPod(1))),
	}
	ctx := context.Background()
	var jobs []store.SnapshotJob
	for range 2 {
		j, ok, err := s.ClaimSnapshotJob(ctx, store.ClaimOptions{ClusterLimit: 2, Lease: time.Minute})
		if err != nil || !ok {
			t.Fatalf("ClaimSnapshotJob() = %v, %v", ok, err)
		}
		jobs = append(jobs, j)
	}
	var wg sync.WaitGroup
	for _, j := range jobs {
		wg.Go(func() {
			if err := r.process(ctx, j); err != nil {
				t.Errorf("process() = %v", err)
			}
		})
		time.Sleep(100 * time.Millisecond)
	}
	wg.Wait()
	// The busy job comes back and shares the snapshot.
	sqlExec(t, s, "UPDATE snapshot_jobs SET not_before = now() - interval '1 minute'")
	drain(t, r)
	if n := countRows(t, s, "SELECT count(*) FROM snapshots"); n != 1 {
		t.Errorf("snapshots = %d, want 1", n)
	}
	a0, a1 := alertOf(t, s, ids[0]), alertOf(t, s, ids[1])
	if a0.SnapshotStatus != store.SnapshotOK || a0.SnapshotID == 0 || a0.SnapshotID != a1.SnapshotID {
		t.Errorf("snapshot ids = %d, %d (status %q), want one shared id", a0.SnapshotID, a1.SnapshotID, a0.SnapshotStatus)
	}
}

func TestRunnerUnavailablePartFeedsBreaker(t *testing.T) {
	f := apiFake(1)
	f.errs = map[string]error{"Revisions": kube.ErrUnavailable}
	r, s := newRunner(t, map[string]Kube{"a": f})
	id := upsertAlert(t, s, podAlert("a", "f1", apiPod(0)))
	drain(t, r)
	if a := alertOf(t, s, id); a.SnapshotStatus == store.SnapshotOK || a.SnapshotStatus == store.SnapshotPending {
		t.Errorf("status = %q, want partial or failed", a.SnapshotStatus)
	}
	if got := failures(t, s, "a"); got != 1 {
		t.Errorf("breaker failures = %d, want 1", got)
	}
}

// Events have no watch cache, so their lists can fail alone: the snapshot is
// still worth taking, and the cluster's other ones too.
func TestRunnerUnavailableEventsStayOffTheBreaker(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want int
	}{
		{err: kube.ErrUnavailable, want: 0},
		{err: kube.ErrUnauthorized, want: 1}, // the token is that of every call
	} {
		f := newKubeFake()
		f.addPod(kube.Pod{Namespace: "shop", Name: "web1", UID: "u1"})
		f.errs = map[string]error{"Events": tc.err}
		r, s := newRunner(t, map[string]Kube{"a": f})
		upsertAlert(t, s, podAlert("a", "f1", "web1"))
		drain(t, r)
		if f.calls["Events"] == 0 {
			t.Fatal("events were not read")
		}
		if got := failures(t, s, "a"); got != tc.want {
			t.Errorf("Events error %v: breaker failures = %d, want %d", tc.err, got, tc.want)
		}
	}
}

func TestRunnerOverrideMovesJob(t *testing.T) {
	fa, fb := newKubeFake(), newKubeFake()
	fb.addPod(kube.Pod{Namespace: "shop", Name: "web1"})
	r, s := newRunnerWith(t, "\nsnapshot:\n  overrides: true\n", map[string]Kube{"a": fa, "b": fb})
	al := podAlert("a", "f1", "web1")
	al.Labels["alertdesk_cluster"] = "b"
	id := upsertAlert(t, s, al)
	if ran, err := r.RunOnce(context.Background()); !ran || err != nil {
		t.Fatalf("RunOnce() = %v, %v", ran, err)
	}
	if fa.total()+fb.total() != 0 {
		t.Errorf("calls after move = %d, want 0", fa.total()+fb.total())
	}
	if n := countRows(t, s, "SELECT count(*) FROM snapshot_jobs WHERE cluster='b'"); n != 1 {
		t.Errorf("jobs filed under b = %d, want 1", n)
	}
	drain(t, r)
	if a := alertOf(t, s, id); a.SnapshotStatus != store.SnapshotOK || fb.total() == 0 || fa.total() != 0 {
		t.Errorf("status = %q, calls a = %d, b = %d; want ok, 0, >0", a.SnapshotStatus, fa.total(), fb.total())
	}
}

func TestRunnerPanicFailsJobNotBreaker(t *testing.T) {
	r, s := newRunner(t, map[string]Kube{"a": panicKube{newKubeFake()}})
	id := upsertAlert(t, s, podAlert("a", "f1", "web1"))
	if ran, err := r.RunOnce(context.Background()); !ran || err != nil {
		t.Fatalf("RunOnce() = %v, %v; want true, nil", ran, err)
	}
	if a := alertOf(t, s, id); a.SnapshotStatus != store.SnapshotFailed {
		t.Errorf("status = %q, want failed", a.SnapshotStatus)
	}
	if d := snapshotDoc(t, s, id); d.Pods.Error != "internal error" {
		t.Errorf("pods error = %q, want internal error", d.Pods.Error)
	}
	if got := testutil.ToFloat64(r.m.snapshots.WithLabelValues("a", "failed")); got != 1 {
		t.Errorf("failed metric = %v, want 1", got)
	}
	if got := failures(t, s, "a"); got != 0 {
		t.Errorf("breaker failures = %d, want 0", got)
	}
	if n := countRows(t, s, "SELECT count(*) FROM snapshot_jobs"); n != 0 {
		t.Errorf("jobs left = %d, want 0", n)
	}
	unlock, ok, err := s.LockTarget(context.Background(), "a", "w:shop/web1")
	if err != nil || !ok {
		t.Fatalf("LockTarget() after panic = %v, %v; want the lock released", ok, err)
	}
	unlock()
}

// Target locks must not take main-pool connections, or workers starve the
// store calls they need to finish.
func TestRunnerLocksDoNotExhaustSmallPool(t *testing.T) {
	f := newKubeFake()
	for i := range 4 {
		f.addPod(kube.Pod{Namespace: "shop", Name: fmt.Sprintf("web%d", i)})
	}
	r, s := newRunner(t, map[string]Kube{"a": newSlowKube(f, 200*time.Millisecond)})
	small, err := store.Open(context.Background(), storetest.URL(t, s)+"&pool_max_conns=2", store.WithLockConns(4))
	if err != nil {
		t.Fatalf("store.Open() = %v", err)
	}
	t.Cleanup(small.Close)
	r.st = small
	for i := range 4 {
		upsertAlert(t, s, podAlert("a", fmt.Sprintf("f%d", i), fmt.Sprintf("web%d", i)))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var jobs []store.SnapshotJob
	for range 4 {
		j, ok, err := small.ClaimSnapshotJob(ctx, store.ClaimOptions{ClusterLimit: 4, Lease: time.Minute})
		if err != nil || !ok {
			t.Fatalf("ClaimSnapshotJob() = %v, %v", ok, err)
		}
		jobs = append(jobs, j)
	}
	var wg sync.WaitGroup
	for _, j := range jobs {
		wg.Go(func() {
			if err := r.process(ctx, j); err != nil {
				t.Errorf("process() = %v", err)
			}
		})
	}
	wg.Wait()
	if n := countRows(t, s, "SELECT count(*) FROM snapshot_jobs"); n != 0 {
		t.Errorf("jobs left = %d, want 0", n)
	}
}

func TestRunnerLeaseLostOnComplete(t *testing.T) {
	f := newKubeFake()
	f.addPod(kube.Pod{Namespace: "shop", Name: "web1"})
	r, s := newRunner(t, map[string]Kube{"a": f})
	fake := &leaseLostStoreFake{Store: s}
	r.st = fake
	upsertAlert(t, s, podAlert("a", "f1", "web1"))
	if ran, err := r.RunOnce(context.Background()); !ran || err != nil {
		t.Fatalf("RunOnce() = %v, %v; want true, nil", ran, err)
	}
	if len(fake.records) != 0 {
		t.Errorf("breaker records = %v, want none", fake.records)
	}
	if got := testutil.CollectAndCount(r.m.snapshots); got != 0 {
		t.Errorf("snapshot metric series = %d, want 0", got)
	}
}

func TestRunnerLeaseLostOnRetry(t *testing.T) {
	f := newKubeFake()
	f.err = kube.ErrUnavailable
	r, s := newRunner(t, map[string]Kube{"a": f})
	fake := &leaseLostStoreFake{Store: s}
	r.st = fake
	upsertAlert(t, s, podAlert("a", "f1", "web1"))
	if ran, err := r.RunOnce(context.Background()); !ran || err != nil {
		t.Fatalf("RunOnce() = %v, %v; want true, nil", ran, err)
	}
	if len(fake.records) != 0 {
		t.Errorf("breaker records = %v, want none", fake.records)
	}
}

func TestRunnerTimeoutCountsAsClusterFailure(t *testing.T) {
	r, s := newRunnerWith(t, "\nsnapshot:\n  timeout: 50ms\n", map[string]Kube{"a": blockKube{newKubeFake()}})
	id := upsertAlert(t, s, podAlert("a", "f1", "web1"))
	drain(t, r)
	if got := failures(t, s, "a"); got != 1 {
		t.Errorf("breaker failures = %d, want 1", got)
	}
	if a := alertOf(t, s, id); a.SnapshotStatus == store.SnapshotPending {
		t.Errorf("status = %q, want a stored result", a.SnapshotStatus)
	}
}

func TestRunnerSharesNoTargetWithinStorm(t *testing.T) {
	f := newKubeFake() // no pods: every alert of the storm is no_target
	r, s := newRunner(t, map[string]Kube{"a": f})
	var ids []int64
	for i := range 5 {
		ids = append(ids, upsertAlert(t, s, podAlert("a", fmt.Sprintf("f%d", i), apiPod(i))))
	}
	drain(t, r)
	if n := countRows(t, s, "SELECT count(*) FROM snapshots"); n != 1 {
		t.Errorf("snapshots = %d, want 1", n)
	}
	for _, id := range ids {
		if a := alertOf(t, s, id); a.SnapshotStatus != store.SnapshotNoTarget {
			t.Errorf("alert %d status = %q, want no_target", id, a.SnapshotStatus)
		}
	}
}

func TestRunnerRequeueTakesFreshSnapshot(t *testing.T) {
	f := newKubeFake()
	f.addPod(kube.Pod{Namespace: "shop", Name: "web1"})
	r, s := newRunner(t, map[string]Kube{"a": f})
	id := upsertAlert(t, s, podAlert("a", "f1", "web1"))
	drain(t, r)
	first := alertOf(t, s, id).SnapshotID
	if err := s.RequeueSnapshot(context.Background(), id); err != nil {
		t.Fatalf("RequeueSnapshot() = %v", err)
	}
	drain(t, r)
	if a := alertOf(t, s, id); a.SnapshotID == first || a.SnapshotStatus != store.SnapshotOK {
		t.Errorf("after requeue: snapshot id = %d (was %d), status = %q; want a new ok snapshot", a.SnapshotID, first, a.SnapshotStatus)
	}
}

func TestRunnerUnauthorizedFeedsBreaker(t *testing.T) {
	f := newKubeFake()
	f.err = fmt.Errorf("%w: token expired", kube.ErrUnauthorized)
	r, s := newRunner(t, map[string]Kube{"a": f})
	id := upsertAlert(t, s, podAlert("a", "f1", "web1"))
	drain(t, r)
	if got := failures(t, s, "a"); got != 1 {
		t.Errorf("breaker failures = %d, want 1", got)
	}
	if n := countRows(t, s, "SELECT count(*) FROM cluster_status WHERE cluster='a' AND last_error='unauthorized'"); n != 1 {
		t.Errorf("cluster_status rows with last_error unauthorized = %d, want 1", n)
	}
	if d := snapshotDoc(t, s, id); d.Pods.Error != "unauthorized" {
		t.Errorf("pods error = %q, want unauthorized", d.Pods.Error)
	}
	if a := alertOf(t, s, id); a.SnapshotStatus != store.SnapshotFailed {
		t.Errorf("status = %q, want failed", a.SnapshotStatus)
	}
	// A failed snapshot is not shared: the next alert on the key looks again.
	id2 := upsertAlert(t, s, podAlert("a", "f2", "web1"))
	drain(t, r)
	if a, a2 := alertOf(t, s, id), alertOf(t, s, id2); a2.SnapshotID == a.SnapshotID {
		t.Errorf("second alert snapshot id = %d, want its own, not %d", a2.SnapshotID, a.SnapshotID)
	}
}

// A job whose worker died twice (its lease ran out twice) fails instead of
// taking down the next replica too; after one death it still runs.
func TestRunnerFailsJobAfterTwoReclaims(t *testing.T) {
	const died = "worker died twice"
	tests := []struct {
		name       string
		reclaims   int // before the claim, which counts the expired lease
		wantFailed bool
	}{
		{name: "one dead worker", reclaims: 0},
		{name: "two dead workers", reclaims: 1, wantFailed: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newKubeFake()
			r, s := newRunner(t, map[string]Kube{"a": f})
			id := upsertAlert(t, s, podAlert("a", "f1", "web1"))
			sqlExec(t, s, fmt.Sprintf("UPDATE snapshot_jobs SET reclaims = %d, attempts = %d, locked_until = now() - interval '1 second'",
				tt.reclaims, tt.reclaims+1))
			drain(t, r)
			d := snapshotDoc(t, s, id)
			if failed := d.Pods.Error == died && d.Target.NoTarget == died; failed != tt.wantFailed {
				t.Errorf("pods error = %q, no_target = %q; failed as %q = %v, want %v", d.Pods.Error, d.Target.NoTarget, died, failed, tt.wantFailed)
			}
			if collected := f.total() > 0; collected == tt.wantFailed {
				t.Errorf("fake calls = %d; snapshot taken = %v, want %v", f.total(), collected, !tt.wantFailed)
			}
			if a := alertOf(t, s, id); tt.wantFailed && a.SnapshotStatus != store.SnapshotFailed {
				t.Errorf("status = %q, want failed", a.SnapshotStatus)
			}
		})
	}
}

// A replica that shuts down mid-collect hands the job back: the next claim is
// not a reclaim, so a rolling deploy never fails a snapshot as a dead worker.
func TestRunnerShutdownReleasesJob(t *testing.T) {
	r, s := newRunner(t, map[string]Kube{"a": blockKube{newKubeFake()}})
	upsertAlert(t, s, podAlert("a", "f1", "web1"))
	sqlExec(t, s, "UPDATE snapshot_jobs SET last_error = 'boom'")
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel) // while blockKube holds the collect
	if ran, err := r.RunOnce(ctx); !ran || !errors.Is(err, context.Canceled) {
		t.Fatalf("RunOnce(cancelled mid-collect) = %v, %v; want true, context.Canceled", ran, err)
	}
	sqlExec(t, s, "UPDATE snapshot_jobs SET not_before = now()") // skip the release delay
	j, ok, err := s.ClaimSnapshotJob(context.Background(), store.ClaimOptions{ClusterLimit: 10, Lease: time.Minute})
	if err != nil || !ok {
		t.Fatalf("ClaimSnapshotJob() after shutdown = %v, %v; want the job", ok, err)
	}
	if j.Reclaims != 0 || j.LastError != "boom" {
		t.Errorf("claim after shutdown: Reclaims = %d, LastError = %q; want 0, boom", j.Reclaims, j.LastError)
	}
}

func TestRunnerExpiredWithoutErrorSaysBacklog(t *testing.T) {
	r, s := newRunner(t, map[string]Kube{"a": newKubeFake()})
	id := upsertAlert(t, s, podAlert("a", "f1", "web1"))
	sqlExec(t, s, "UPDATE snapshot_jobs SET deadline = now() - interval '1 minute'")
	drain(t, r)
	const want = "not taken before the deadline (queue backlog)"
	if d := snapshotDoc(t, s, id); d.Pods.Error != want || d.Target.NoTarget != want {
		t.Errorf("pods error = %q, no_target = %q; want %q", d.Pods.Error, d.Target.NoTarget, want)
	}
}

// alertErrStoreFake fails every alert read.
type alertErrStoreFake struct{ Store }

func (alertErrStoreFake) Alert(context.Context, int64) (store.Alert, error) {
	return store.Alert{}, errors.New("alert row unreadable")
}

func TestRunnerExpiresJobWithUnreadableAlert(t *testing.T) {
	r, s := newRunner(t, map[string]Kube{"a": newKubeFake()})
	r.st = alertErrStoreFake{s}
	id := upsertAlert(t, s, podAlert("a", "f1", "web1"))
	sqlExec(t, s, "UPDATE snapshot_jobs SET deadline = now() - interval '1 minute'")
	if ran, err := r.RunOnce(context.Background()); !ran || err != nil {
		t.Fatalf("RunOnce() = %v, %v; want true, nil", ran, err)
	}
	if a := alertOf(t, s, id); a.SnapshotStatus != store.SnapshotFailed {
		t.Errorf("status = %q, want failed", a.SnapshotStatus)
	}
}

// Postgres jsonb rejects \u0000, and Kubernetes text (event and termination
// messages, annotations, reasons) may carry a NUL byte.
func TestRunnerStoresTextWithNUL(t *testing.T) {
	f := newKubeFake()
	f.addPod(kube.Pod{
		Namespace: "shop", Name: "web1", UID: "u1",
		Annotations: map[string]string{"team": "pay\x00ments"},
		Containers: []kube.Container{{
			Name: "web", StateMessage: "panic: \x00\x01 bad",
			LastTerminated: &kube.Terminated{Reason: "Err\x00or"},
		}},
	})
	f.events["u1"] = []kube.Event{{
		Object: "Pod/web1", Type: "Warning", Reason: "Unhealthy",
		Message: "Liveness probe failed: \x00\x01bin", Count: 1, Last: time.Now(),
	}}
	f.logs["shop/web1/web"] = "started"
	r, s := newRunner(t, map[string]Kube{"a": f})
	id := upsertAlert(t, s, podAlert("a", "f1", "web1"))
	if ran, err := r.RunOnce(context.Background()); !ran || err != nil {
		t.Fatalf("RunOnce() = %v, %v; want true, nil", ran, err)
	}
	if a := alertOf(t, s, id); a.SnapshotStatus != store.SnapshotOK {
		t.Errorf("status = %q, want ok", a.SnapshotStatus)
	}
	d := snapshotDoc(t, s, id)
	if ev := d.Events.Data; len(ev) != 1 || ev[0].Message != "Liveness probe failed: \x01bin" {
		t.Errorf("events = %+v, want the message without NUL", ev)
	}
	if p := d.Pods.Data.Pods; len(p) != 1 || p[0].Annotations["team"] != "payments" || p[0].Containers[0].StateMessage != "panic: \x01 bad" {
		t.Errorf("pods = %+v, want annotation and state message without NUL", p)
	}
	var hint Summary
	if err := json.Unmarshal(alertOf(t, s, id).Hint, &hint); err != nil || hint.Reasons["Error"] != 1 {
		t.Errorf("hint = %+v (%v), want reason Error without NUL", hint, err)
	}
}

// completeErrStoreFake fails every CompleteSnapshotJob with an error that is
// not a lost lease, and records breaker updates. When cancel is set, the
// write calls it first: a shutdown while the result is being stored.
type completeErrStoreFake struct {
	Store
	cancel  context.CancelFunc
	records []string
}

func (f *completeErrStoreFake) CompleteSnapshotJob(context.Context, store.SnapshotJob, store.SnapshotRecord) (int64, error) {
	if f.cancel != nil {
		f.cancel()
	}
	return 0, errors.New("inserting snapshot: rejected")
}

func (f *completeErrStoreFake) RecordClusterResult(_ context.Context, cluster, failure string, _ int, _ time.Duration) error {
	f.records = append(f.records, cluster+":"+failure)
	return nil
}

// A result the database rejects must not keep the job's cluster slot until
// the lease runs out, and it is not a cluster failure.
func TestRunnerReleasesJobWhenStoreRejectsResult(t *testing.T) {
	f := newKubeFake()
	f.addPod(kube.Pod{Namespace: "shop", Name: "web1"})
	r, s := newRunner(t, map[string]Kube{"a": f})
	fake := &completeErrStoreFake{Store: s}
	r.st = fake
	upsertAlert(t, s, podAlert("a", "f1", "web1"))
	if ran, err := r.RunOnce(context.Background()); !ran || err == nil {
		t.Fatalf("RunOnce() = %v, %v; want true and the store error", ran, err)
	}
	if n := countRows(t, s, "SELECT count(*) FROM snapshot_jobs WHERE locked_until IS NULL AND not_before > now() AND last_error <> ''"); n != 1 {
		t.Errorf("released jobs with last_error = %d, want 1", n)
	}
	if len(fake.records) != 0 {
		t.Errorf("breaker records = %v, want none", fake.records)
	}
}

// A shutdown while the result is being stored must not stop the hand-back:
// left to its lease, the job would count as one whose worker died.
func TestRunnerShutdownDuringRejectedResultReleasesJob(t *testing.T) {
	f := newKubeFake()
	f.addPod(kube.Pod{Namespace: "shop", Name: "web1"})
	r, s := newRunner(t, map[string]Kube{"a": f})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.st = &completeErrStoreFake{Store: s, cancel: cancel}
	upsertAlert(t, s, podAlert("a", "f1", "web1"))
	if ran, err := r.RunOnce(ctx); !ran || err == nil {
		t.Fatalf("RunOnce(cancelled while storing) = %v, %v; want true and the store error", ran, err)
	}
	// Skip the retry delay, and end a lease the hand-back left in place.
	sqlExec(t, s, "UPDATE snapshot_jobs SET not_before = now(), locked_until = locked_until - interval '1 day'")
	j, ok, err := s.ClaimSnapshotJob(context.Background(), store.ClaimOptions{ClusterLimit: 10, Lease: time.Minute})
	if err != nil || !ok {
		t.Fatalf("ClaimSnapshotJob() after shutdown = %v, %v; want the job", ok, err)
	}
	if j.Reclaims != 0 {
		t.Errorf("claim after shutdown: Reclaims = %d, want 0", j.Reclaims)
	}
}

func TestEncodeDropsNULOnly(t *testing.T) {
	in := map[string]any{"a\x00": "x\x00y", "lit": `\u0000 stays`, "n": int64(1) << 60}
	got, err := encode(in)
	if err != nil {
		t.Fatalf("encode() = %v", err)
	}
	if want := `{"a":"xy","lit":"\\u0000 stays","n":1152921504606846976}`; string(got) != want {
		t.Errorf("encode(%q) = %s, want %s", in, got, want)
	}
}

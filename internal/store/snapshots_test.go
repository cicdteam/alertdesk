// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/jackc/pgx/v5"

	"github.com/cicdteam/alertdesk/internal/store"
	"github.com/cicdteam/alertdesk/internal/store/storetest"
)

// queryInt runs a single-value query on a dedicated connection.
func queryInt(t *testing.T, s *store.Store, q string, args ...any) int {
	t.Helper()
	ctx := context.Background()
	c, err := pgx.ConnectConfig(ctx, s.ConnConfig())
	if err != nil {
		t.Fatalf("connecting: %v", err)
	}
	defer func() { _ = c.Close(ctx) }()
	var n int
	if err := c.QueryRow(ctx, q, args...).Scan(&n); err != nil {
		t.Fatalf("query %q: %v", q, err)
	}
	return n
}

// queue upserts a firing alert of the cluster, which enqueues its job.
func queue(t *testing.T, s *store.Store, fp, cluster string, priority int) int64 {
	t.Helper()
	a := firing(fp, t0)
	a.Cluster = cluster
	a.SnapshotPriority = priority
	return upsert(t, s, a, web).ID
}

func claim(t *testing.T, s *store.Store, limit int) (store.SnapshotJob, bool) {
	t.Helper()
	j, ok, err := s.ClaimSnapshotJob(context.Background(), store.ClaimOptions{ClusterLimit: limit, Lease: time.Minute})
	if err != nil {
		t.Fatalf("ClaimSnapshotJob() = %v", err)
	}
	return j, ok
}

func TestUpsertEnqueuesActiveFiring(t *testing.T) {
	s := storetest.New(t)
	a := firing("f1", t0)
	a.SnapshotPriority = 3
	r := upsert(t, s, a, web)
	upsert(t, s, a, web)
	if got := queryInt(t, s, "SELECT count(*) FROM snapshot_jobs WHERE alert_id=$1 AND priority=3", r.ID); got != 1 {
		t.Errorf("jobs = %d, want 1", got)
	}
	if got := queryInt(t, s, "SELECT count(*) FROM snapshot_jobs"); got != 1 {
		t.Errorf("total jobs = %d, want 1", got)
	}
}

func TestUpsertSuppressedNotEnqueued(t *testing.T) {
	s := storetest.New(t)
	poll := store.UpsertOptions{Origin: store.OriginPoll, PollStart: time.Now()}
	a := firing("f1", t0)
	a.State = "suppressed"
	r := upsert(t, s, a, poll)
	if got := get(t, s, r.ID).SnapshotStatus; got != store.SnapshotSuppressed {
		t.Errorf("SnapshotStatus = %q, want suppressed", got)
	}
	if got := queryInt(t, s, "SELECT count(*) FROM snapshot_jobs"); got != 0 {
		t.Errorf("jobs = %d, want 0", got)
	}
	a.State = "active"
	upsert(t, s, a, poll)
	if got := get(t, s, r.ID).SnapshotStatus; got != store.SnapshotPending {
		t.Errorf("SnapshotStatus = %q, want pending", got)
	}
	if got := queryInt(t, s, "SELECT count(*) FROM snapshot_jobs"); got != 1 {
		t.Errorf("jobs = %d, want 1", got)
	}
}

func TestUpsertRecentlyResolvedEnqueued(t *testing.T) {
	s := storetest.New(t)
	recent := upsert(t, s, resolved("f1", t0, time.Now().Add(-2*time.Minute)), web)
	old := upsert(t, s, resolved("f2", t0, time.Now().Add(-30*time.Minute)), web)
	if got := get(t, s, recent.ID).SnapshotStatus; got != store.SnapshotPending {
		t.Errorf("recent SnapshotStatus = %q, want pending", got)
	}
	if got := get(t, s, old.ID).SnapshotStatus; got != store.SnapshotReceivedResolved {
		t.Errorf("old SnapshotStatus = %q, want received_resolved", got)
	}
	if got := queryInt(t, s, "SELECT count(*) FROM snapshot_jobs WHERE alert_id=$1", recent.ID); got != 1 {
		t.Errorf("recent jobs = %d, want 1", got)
	}
	if got := queryInt(t, s, "SELECT count(*) FROM snapshot_jobs WHERE alert_id=$1", old.ID); got != 0 {
		t.Errorf("old jobs = %d, want 0", got)
	}
}

func TestClaimOrderAndLease(t *testing.T) {
	s := storetest.New(t)
	queue(t, s, "f1", "a", 1)
	best := queue(t, s, "f2", "a", 0)
	queue(t, s, "f3", "a", 1)
	first, ok := claim(t, s, 10)
	if !ok || first.AlertID != best {
		t.Fatalf("first claim = %+v, %v, want alert %d", first, ok, best)
	}
	if first.Attempts != 1 {
		t.Errorf("Attempts = %d, want 1", first.Attempts)
	}
	for range 2 {
		if _, ok := claim(t, s, 10); !ok {
			t.Fatal("claim = none, want a job")
		}
	}
	if j, ok := claim(t, s, 10); ok {
		t.Errorf("claim of leased jobs = %+v, want none", j)
	}
	sqlExec(t, s, "UPDATE snapshot_jobs SET locked_until = now() - interval '1 second'")
	again, ok := claim(t, s, 10)
	if !ok || again.AlertID != best || again.Attempts != 2 {
		t.Errorf("claim after lease expiry = %+v, %v, want alert %d attempt 2", again, ok, best)
	}
}

func TestClaimClusterLimit(t *testing.T) {
	s := storetest.New(t)
	queue(t, s, "f1", "a", 1)
	queue(t, s, "f2", "a", 1)
	queue(t, s, "f3", "a", 1)
	queue(t, s, "f4", "b", 1)
	var got []string
	for range 4 {
		if j, ok := claim(t, s, 2); ok {
			got = append(got, j.Cluster)
		}
	}
	if diff := cmp.Diff([]string{"a", "a", "b"}, got); diff != "" {
		t.Errorf("claimed clusters mismatch (-want +got):\n%s", diff)
	}
}

func TestClaimConcurrentRespectsLimit(t *testing.T) {
	s := storetest.New(t)
	for i := range 10 {
		queue(t, s, fmt.Sprintf("f%d", i), "a", 1)
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	won := 0
	for range 8 {
		wg.Go(func() {
			_, ok, err := s.ClaimSnapshotJob(context.Background(), store.ClaimOptions{ClusterLimit: 2, Lease: time.Minute})
			if err != nil {
				t.Errorf("ClaimSnapshotJob() = %v", err)
				return
			}
			if ok {
				mu.Lock()
				won++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if won != 2 {
		t.Errorf("successful claims = %d, want 2", won)
	}
}

func TestClaimSkipsOpenBreaker(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	queue(t, s, "f1", "a", 1)
	queue(t, s, "f2", "b", 1)
	for range 3 {
		if err := s.RecordClusterResult(ctx, "a", "timeout", 3, time.Minute); err != nil {
			t.Fatalf("RecordClusterResult() = %v", err)
		}
	}
	j, ok := claim(t, s, 10)
	if !ok || j.Cluster != "b" {
		t.Fatalf("claim = %+v, %v, want cluster b", j, ok)
	}
	if j, ok := claim(t, s, 10); ok {
		t.Errorf("second claim = %+v, want none (breaker open for a)", j)
	}
	st, err := s.ClusterStatuses(ctx)
	if err != nil || len(st) != 1 {
		t.Fatalf("ClusterStatuses() = %v, %v, want one row", st, err)
	}
	if st[0].Failures != 3 || st[0].OpenUntil == nil || st[0].LastError != "timeout" || st[0].LastErrorAt == nil {
		t.Errorf("status = %+v, want 3 failures, open, last error timeout", st[0])
	}
	if err := s.RecordClusterResult(ctx, "a", "", 3, time.Minute); err != nil {
		t.Fatalf("RecordClusterResult(ok) = %v", err)
	}
	st, _ = s.ClusterStatuses(ctx)
	if st[0].Failures != 0 || st[0].OpenUntil != nil || st[0].LastOKAt == nil {
		t.Errorf("status after success = %+v, want reset", st[0])
	}
	if j, ok := claim(t, s, 10); !ok || j.Cluster != "a" {
		t.Errorf("claim after reset = %+v, %v, want cluster a", j, ok)
	}
}

func TestClaimMarksExpired(t *testing.T) {
	s := storetest.New(t)
	queue(t, s, "f1", "a", 1)
	sqlExec(t, s, "UPDATE snapshot_jobs SET deadline = now() - interval '1 minute'")
	j, ok := claim(t, s, 10)
	if !ok || !j.Expired {
		t.Errorf("claim = %+v, %v, want Expired", j, ok)
	}
}

func okRecord(app string) store.SnapshotRecord {
	return store.SnapshotRecord{
		Cluster: "a", TargetKey: "ns/pod", Status: store.SnapshotOK, App: app,
		Data: []byte(`{"version":1}`),
	}
}

func TestCompleteLinksAndRefinesApp(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	x := queue(t, s, "f1", "a", 1)
	y := queue(t, s, "f2", "a", 1)
	j1, _ := claim(t, s, 10)
	id, err := s.CompleteSnapshotJob(ctx, j1, okRecord("checkout"))
	if err != nil {
		t.Fatalf("CompleteSnapshotJob() = %v", err)
	}
	got := get(t, s, x)
	if got.SnapshotStatus != store.SnapshotOK || got.SnapshotID != id || id == 0 || got.App != "checkout" {
		t.Errorf("alert = status %q id %d app %q, want ok %d checkout", got.SnapshotStatus, got.SnapshotID, got.App, id)
	}
	if n := queryInt(t, s, "SELECT count(*) FROM snapshot_jobs WHERE alert_id=$1", x); n != 0 {
		t.Errorf("jobs left = %d, want 0", n)
	}
	j2, _ := claim(t, s, 10)
	rec := okRecord("")
	rec.ID = id
	id2, err := s.CompleteSnapshotJob(ctx, j2, rec)
	if err != nil {
		t.Fatalf("CompleteSnapshotJob(reuse) = %v", err)
	}
	if id2 != id || get(t, s, y).SnapshotID != id || get(t, s, y).App != "web" {
		t.Errorf("reuse: id %d, alert %+v, want id %d and app web kept", id2, get(t, s, y), id)
	}
	if n := queryInt(t, s, "SELECT count(*) FROM snapshots"); n != 1 {
		t.Errorf("snapshots = %d, want 1", n)
	}
}

// An upsert refreshing an alert while its job completes locks the alert, then
// the job (enqueue). CompleteSnapshotJob must take them in the same order.
func TestCompleteDoesNotDeadlockWithUpsert(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	a := firing("aaaaaaaaaaaaaaaa", t0)
	upsert(t, s, a, web)
	job, ok := claim(t, s, 10)
	if !ok {
		t.Fatal("ClaimSnapshotJob() = no job, want one")
	}

	// hold stops CompleteSnapshotJob at its snapshot INSERT.
	hold := dial(t, s)
	tx, err := hold.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin() = %v", err)
	}
	if _, err := tx.Exec(ctx, `LOCK TABLE snapshots IN EXCLUSIVE MODE`); err != nil {
		t.Fatalf("locking snapshots: %v", err)
	}
	cerr := make(chan error, 1)
	go func() {
		_, err := s.CompleteSnapshotJob(ctx, job, store.SnapshotRecord{Cluster: "c1", TargetKey: "k", Status: store.SnapshotOK, Data: []byte(`{}`)})
		cerr <- err
	}()
	mon := dial(t, s)
	var c int64
	eventually(t, "CompleteSnapshotJob to wait at its INSERT", func() bool {
		var ok bool
		c, ok = blocked(t, mon, int64(hold.PgConn().PID()))
		return ok
	})

	uerr := make(chan error, 1)
	go func() {
		_, err := s.UpsertAlerts(ctx, []store.Alert{a}, web)
		uerr <- err
	}()
	eventually(t, "the upsert to wait for CompleteSnapshotJob", func() bool {
		_, ok := blocked(t, mon, c)
		return ok
	})
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("Rollback() = %v", err)
	}
	if err := <-cerr; err != nil {
		t.Errorf("CompleteSnapshotJob() = %v, want nil", err)
	}
	if err := <-uerr; err != nil {
		t.Errorf("UpsertAlerts() = %v, want nil", err)
	}
	// The upsert waited with the row as it was before.
	if got := get(t, s, job.AlertID).SnapshotStatus; got != store.SnapshotOK {
		t.Errorf("SnapshotStatus = %q, want ok kept", got)
	}
}

func TestCompleteSnapshotSetsSummaryAndNode(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	x := queue(t, s, "f1", "a", 1)
	labelled := firing("f2", t0)
	labelled.Cluster, labelled.Node, labelled.SnapshotPriority = "a", "worker-1", 1
	y := upsert(t, s, labelled, web).ID
	z := queue(t, s, "f3", "a", 1)

	rec := okRecord("checkout")
	rec.Summary, rec.Node = []byte(`{"restarts":4}`), "worker-3"
	j1, _ := claim(t, s, 10)
	id, err := s.CompleteSnapshotJob(ctx, j1, rec)
	if err != nil {
		t.Fatalf("CompleteSnapshotJob() = %v", err)
	}
	j2, _ := claim(t, s, 10)
	rec.ID, rec.App = id, "" // shared: inserts nothing, keeps the stored summary
	if _, err := s.CompleteSnapshotJob(ctx, j2, rec); err != nil {
		t.Fatalf("CompleteSnapshotJob(reuse) = %v", err)
	}

	hint := func(a store.Alert) map[string]int {
		t.Helper()
		if a.Hint == nil {
			return nil
		}
		var h map[string]int
		if err := json.Unmarshal(a.Hint, &h); err != nil {
			t.Fatalf("alert %d hint %s: %v", a.ID, a.Hint, err)
		}
		return h
	}
	want := map[string]int{"restarts": 4}
	for _, tt := range []struct {
		id       int64
		wantNode string
		wantHint map[string]int
	}{
		{id: x, wantNode: "worker-3", wantHint: want},
		{id: y, wantNode: "worker-1", wantHint: want}, // the label wins
		{id: z, wantNode: "", wantHint: nil},          // no snapshot yet
	} {
		got := get(t, s, tt.id)
		if got.Node != tt.wantNode {
			t.Errorf("Alert(%d).Node = %q, want %q", tt.id, got.Node, tt.wantNode)
		}
		if diff := cmp.Diff(tt.wantHint, hint(got)); diff != "" {
			t.Errorf("Alert(%d).Hint mismatch (-want +got):\n%s", tt.id, diff)
		}
	}

	page, err := s.Alerts(ctx, store.Filter{Cluster: "a", App: "checkout"})
	if err != nil {
		t.Fatalf("Alerts() = %v", err)
	}
	if len(page.Items) != 1 || page.Items[0].ID != x || page.Items[0].Node != "worker-3" || hint(page.Items[0])["restarts"] != 4 {
		t.Errorf("Alerts() = %+v, want alert %d with node worker-3 and its hint", page.Items, x)
	}
}

func TestRetrySnapshotJob(t *testing.T) {
	s := storetest.New(t)
	queue(t, s, "f1", "a", 1)
	j, _ := claim(t, s, 10)
	if err := s.RetrySnapshotJob(context.Background(), j, time.Minute, "boom"); err != nil {
		t.Fatalf("RetrySnapshotJob() = %v", err)
	}
	if again, ok := claim(t, s, 10); ok {
		t.Errorf("claim during backoff = %+v, want none", again)
	}
	if n := queryInt(t, s, "SELECT count(*) FROM snapshot_jobs WHERE last_error='boom' AND locked_until IS NULL"); n != 1 {
		t.Errorf("retried jobs = %d, want 1", n)
	}
	sqlExec(t, s, "UPDATE snapshot_jobs SET not_before = now()")
	again, ok := claim(t, s, 10)
	if !ok {
		t.Fatal("claim after backoff = none, want the job")
	}
	if again.LastError != "boom" {
		t.Errorf("claimed LastError = %q, want boom", again.LastError)
	}
}

// TestClaimCountsExpiredLeaseOnly checks that a claim counts a reclaim only
// when the previous lease ran out, not after an ordinary retry.
func TestClaimCountsExpiredLeaseOnly(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	queue(t, s, "f1", "a", 1)
	short := store.ClaimOptions{ClusterLimit: 10, Lease: time.Millisecond}
	if _, ok, err := s.ClaimSnapshotJob(ctx, short); !ok || err != nil {
		t.Fatalf("ClaimSnapshotJob() = %v, %v; want a job", ok, err)
	}
	time.Sleep(20 * time.Millisecond) // the lease runs out: the worker died
	j, ok := claim(t, s, 10)
	if !ok || j.Reclaims != 1 {
		t.Errorf("claim after an expired lease = %+v, %v; want Reclaims 1", j, ok)
	}

	queue(t, s, "f2", "b", 1)
	j, _ = claim(t, s, 10)
	if err := s.RetrySnapshotJob(ctx, j, 0, "boom"); err != nil {
		t.Fatalf("RetrySnapshotJob() = %v", err)
	}
	j, ok = claim(t, s, 10)
	if !ok || j.Cluster != "b" || j.Reclaims != 0 {
		t.Errorf("claim after a retry = %+v, %v; want the job of cluster b with Reclaims 0", j, ok)
	}
}

func TestRecentSnapshot(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	queue(t, s, "f1", "a", 1)
	queue(t, s, "f2", "a", 1)
	queue(t, s, "f3", "a", 1)
	rec := okRecord("")
	rec.TakenAt = time.Now().Add(-5 * time.Minute)
	j1, _ := claim(t, s, 10)
	id, err := s.CompleteSnapshotJob(ctx, j1, rec)
	if err != nil {
		t.Fatalf("CompleteSnapshotJob() = %v", err)
	}
	failed := okRecord("")
	failed.TargetKey, failed.Status = "ns/other", store.SnapshotFailed
	j2, _ := claim(t, s, 10)
	if _, err := s.CompleteSnapshotJob(ctx, j2, failed); err != nil {
		t.Fatalf("CompleteSnapshotJob(failed) = %v", err)
	}
	none := okRecord("")
	none.TargetKey, none.Status = "n:host.example", store.SnapshotNoTarget
	j3, _ := claim(t, s, 10)
	if _, err := s.CompleteSnapshotJob(ctx, j3, none); err != nil {
		t.Fatalf("CompleteSnapshotJob(no_target) = %v", err)
	}
	if got, ok, err := s.RecentSnapshot(ctx, "a", "n:host.example", time.Hour); err != nil || !ok || got.Status != store.SnapshotNoTarget {
		t.Errorf("RecentSnapshot(no_target) = %+v, %v, %v; want it shared", got, ok, err)
	}
	got, ok, err := s.RecentSnapshot(ctx, "a", "ns/pod", 10*time.Minute)
	if err != nil || !ok || got.ID != id || got.Status != store.SnapshotOK || string(got.Data) != `{"version": 1}` {
		t.Errorf("RecentSnapshot(10m) = %+v, %v, %v, want id %d ok", got, ok, err, id)
	}
	if _, ok, _ := s.RecentSnapshot(ctx, "a", "ns/pod", time.Minute); ok {
		t.Error("RecentSnapshot(1m) found, want none")
	}
	if _, ok, _ := s.RecentSnapshot(ctx, "a", "ns/other", time.Hour); ok {
		t.Error("RecentSnapshot(failed) found, want none")
	}
}

func TestSnapshotOfPromotes(t *testing.T) {
	s := storetest.New(t)
	queue(t, s, "f1", "a", 1)
	queue(t, s, "f2", "a", 1)
	last := queue(t, s, "f3", "a", 1)
	v, err := s.SnapshotOf(context.Background(), last)
	if err != nil {
		t.Fatalf("SnapshotOf() = %v", err)
	}
	if v.Status != store.SnapshotPending || v.QueuePosition != 2 || v.Snapshot != nil {
		t.Errorf("SnapshotOf() = %+v, want pending position 2 without snapshot", v)
	}
	if n := queryInt(t, s, "SELECT priority FROM snapshot_jobs WHERE alert_id=$1", last); n != -1 {
		t.Errorf("priority = %d, want -1", n)
	}
	if j, _ := claim(t, s, 10); j.AlertID != last {
		t.Errorf("claimed alert %d, want promoted %d", j.AlertID, last)
	}
}

func TestSnapshotOfReturnsRecord(t *testing.T) {
	s := storetest.New(t)
	id := queue(t, s, "f1", "a", 1)
	j, _ := claim(t, s, 10)
	if _, err := s.CompleteSnapshotJob(context.Background(), j, okRecord("")); err != nil {
		t.Fatalf("CompleteSnapshotJob() = %v", err)
	}
	v, err := s.SnapshotOf(context.Background(), id)
	if err != nil || v.Status != store.SnapshotOK || v.Snapshot == nil || v.Snapshot.TargetKey != "ns/pod" {
		t.Errorf("SnapshotOf() = %+v, %v, want ok with record", v, err)
	}
	if _, err := s.SnapshotOf(context.Background(), 999999); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("SnapshotOf(unknown) = %v, want ErrNotFound", err)
	}
}

func TestRequeueSnapshot(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	id := queue(t, s, "f1", "a", 1)
	j, _ := claim(t, s, 10)
	if _, err := s.CompleteSnapshotJob(ctx, j, okRecord("")); err != nil {
		t.Fatalf("CompleteSnapshotJob() = %v", err)
	}
	if err := s.RequeueSnapshot(ctx, id); err != nil {
		t.Fatalf("RequeueSnapshot() = %v", err)
	}
	if got := get(t, s, id).SnapshotStatus; got != store.SnapshotPending {
		t.Errorf("SnapshotStatus = %q, want pending", got)
	}
	if n := queryInt(t, s, "SELECT count(*) FROM snapshot_jobs WHERE alert_id=$1 AND priority=-1", id); n != 1 {
		t.Errorf("jobs = %d, want 1 with priority -1", n)
	}
	if err := s.RequeueSnapshot(ctx, id); !errors.Is(err, store.ErrConflict) {
		t.Errorf("second RequeueSnapshot() = %v, want ErrConflict", err)
	}
	if err := s.RequeueSnapshot(ctx, 999999); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("RequeueSnapshot(unknown) = %v, want ErrNotFound", err)
	}
	if n, err := s.SnapshotQueueLength(ctx); err != nil || n != 1 {
		t.Errorf("SnapshotQueueLength() = %d, %v, want 1", n, err)
	}
}

// TestCompleteKeepsGoodSnapshot: a new try that brings nothing does not take
// what an earlier one read, and that cannot be read again, off the alert.
func TestCompleteKeepsGoodSnapshot(t *testing.T) {
	tests := []struct {
		had, got store.SnapshotStatus
		keep     bool
	}{
		{had: store.SnapshotOK, got: store.SnapshotFailed, keep: true},
		{had: store.SnapshotPartial, got: store.SnapshotFailed, keep: true},
		{had: store.SnapshotPartial, got: store.SnapshotNoTarget, keep: true},
		{had: store.SnapshotPartial, got: store.SnapshotOK},
		{had: store.SnapshotPartial, got: store.SnapshotSkipped},
		{had: store.SnapshotFailed, got: store.SnapshotFailed},
		{had: store.SnapshotNoTarget, got: store.SnapshotFailed},
	}
	for _, tc := range tests {
		t.Run(fmt.Sprintf("%s then %s", tc.had, tc.got), func(t *testing.T) {
			s := storetest.New(t)
			ctx := context.Background()
			id := queue(t, s, "f1", "a", 1)
			j, _ := claim(t, s, 10)
			had := okRecord("checkout")
			had.Status = tc.had
			first, err := s.CompleteSnapshotJob(ctx, j, had)
			if err != nil {
				t.Fatalf("CompleteSnapshotJob(%s) = %v", tc.had, err)
			}
			if err := s.RequeueSnapshot(ctx, id); err != nil {
				t.Fatalf("RequeueSnapshot() = %v", err)
			}
			j, _ = claim(t, s, 10)
			second, err := s.CompleteSnapshotJob(ctx, j, store.SnapshotRecord{Cluster: "a", Status: tc.got, Data: []byte(`{}`)})
			if err != nil {
				t.Fatalf("CompleteSnapshotJob(%s) = %v", tc.got, err)
			}

			wantStatus, wantRows := tc.got, 2
			if tc.keep {
				wantStatus, wantRows = tc.had, 1
			}
			a := get(t, s, id)
			if a.SnapshotStatus != wantStatus || a.SnapshotID != second || (second == first) != tc.keep {
				t.Errorf("alert has %s snapshot %d, want %s, kept = %v (first %d, returned %d)",
					a.SnapshotStatus, a.SnapshotID, wantStatus, tc.keep, first, second)
			}
			if n := queryInt(t, s, "SELECT count(*) FROM snapshots"); n != wantRows {
				t.Errorf("snapshots = %d, want %d", n, wantRows)
			}
			if n := queryInt(t, s, "SELECT count(*) FROM snapshot_jobs"); n != 0 {
				t.Errorf("jobs = %d, want 0", n)
			}
		})
	}
}

func TestRetentionDeletesOrphanSnapshots(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	a := queue(t, s, "f1", "a", 1)
	queue(t, s, "f2", "a", 1)
	c := queue(t, s, "f3", "a", 1)
	old := okRecord("")
	old.TakenAt = t0
	j, _ := claim(t, s, 10)
	shared, err := s.CompleteSnapshotJob(ctx, j, old)
	if err != nil {
		t.Fatalf("CompleteSnapshotJob() = %v", err)
	}
	j, _ = claim(t, s, 10)
	old.ID = shared
	if _, err := s.CompleteSnapshotJob(ctx, j, old); err != nil {
		t.Fatalf("CompleteSnapshotJob(shared) = %v", err)
	}
	j, _ = claim(t, s, 10)
	old.ID, old.TargetKey = 0, "ns/lonely"
	if _, err := s.CompleteSnapshotJob(ctx, j, old); err != nil {
		t.Fatalf("CompleteSnapshotJob(lonely) = %v", err)
	}
	// a and c resolve long ago; b stays firing and keeps the shared snapshot.
	sqlExec(t, s, "UPDATE alerts SET status='resolved', ends_at=$2, resolved_by='poll' WHERE id=ANY($1)", []int64{a, c}, t0.Add(time.Minute))
	sqlExec(t, s, `INSERT INTO snapshots (cluster, target_key, status, taken_at, data)
		VALUES ('a', 'ns/fresh', 'ok', $1, '{}')`, t0.Add(2*time.Hour))
	if _, err := s.DeleteResolvedBefore(ctx, t0.Add(time.Hour)); err != nil {
		t.Fatalf("DeleteResolvedBefore() = %v", err)
	}
	if n := queryInt(t, s, "SELECT count(*) FROM snapshots"); n != 3 {
		t.Errorf("snapshots after DeleteResolvedBefore() = %d, want all 3", n)
	}
	n, err := s.DeleteOrphanSnapshots(ctx, t0.Add(time.Hour))
	if err != nil || n != 1 {
		t.Errorf("DeleteOrphanSnapshots() = %d, %v, want 1, nil", n, err)
	}
	if n := queryInt(t, s, "SELECT count(*) FROM snapshots"); n != 2 {
		t.Errorf("snapshots left = %d, want 2 (the shared and the fresh one)", n)
	}
	if n := queryInt(t, s, "SELECT count(*) FROM snapshots WHERE id=$1", shared); n != 1 {
		t.Error("shared snapshot was deleted")
	}
}

func TestDeleteOrphanSnapshotsMoreThanOneBatch(t *testing.T) {
	s := storetest.New(t)
	sqlExec(t, s, `INSERT INTO snapshots (cluster, target_key, status, taken_at, data)
		SELECT 'a', 'ns/' || g, 'ok', $1, '{}' FROM generate_series(1, 5001) g`, t0)
	n, err := s.DeleteOrphanSnapshots(context.Background(), t0.Add(time.Hour))
	if err != nil || n != 5001 {
		t.Errorf("DeleteOrphanSnapshots() = %d, %v, want 5001, nil", n, err)
	}
	if left := queryInt(t, s, "SELECT count(*) FROM snapshots"); left != 0 {
		t.Errorf("snapshots left = %d, want 0", left)
	}
}

// TestCompleteKeepsSharedSnapshotFromOrphanSweep: the sweep reads an old
// snapshot as an orphan, then a job links it before the sweep reaches it. The
// sweep must see the link and keep it.
func TestCompleteKeepsSharedSnapshotFromOrphanSweep(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	x := queue(t, s, "f1", "a", 1)
	job, ok := claim(t, s, 10)
	if !ok {
		t.Fatal("ClaimSnapshotJob() = no job, want one")
	}
	shared := int64(queryInt(t, s, `INSERT INTO snapshots (cluster, target_key, status, taken_at, data)
		VALUES ('a', 'ns/pod', 'ok', $1, '{}') RETURNING id`, t0))

	// hold stops the sweep at the shared snapshot without blocking the
	// key-share lock of the link.
	hold := dial(t, s)
	tx, err := hold.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin() = %v", err)
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM snapshots WHERE id=$1 FOR NO KEY UPDATE`, shared); err != nil {
		t.Fatalf("locking the snapshot: %v", err)
	}
	derr := make(chan error, 1)
	go func() {
		n, err := s.DeleteOrphanSnapshots(ctx, t0.Add(time.Hour))
		if n != 0 {
			t.Errorf("DeleteOrphanSnapshots() = %d, want 0", n)
		}
		derr <- err
	}()
	mon := dial(t, s)
	eventually(t, "the sweep to wait for the snapshot", func() bool {
		_, ok := blocked(t, mon, int64(hold.PgConn().PID()))
		return ok
	})
	rec := okRecord("")
	rec.ID = shared
	if _, err := s.CompleteSnapshotJob(ctx, job, rec); err != nil {
		t.Errorf("CompleteSnapshotJob(shared) = %v, want nil", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("Rollback() = %v", err)
	}
	if err := <-derr; err != nil {
		t.Errorf("DeleteOrphanSnapshots() = %v, want nil", err)
	}
	if got := get(t, s, x).SnapshotID; got != shared {
		t.Errorf("alert snapshot_id = %d, want %d", got, shared)
	}
	if n := queryInt(t, s, "SELECT count(*) FROM snapshots WHERE id=$1", shared); n != 1 {
		t.Error("shared snapshot was deleted")
	}
}

// TestCompleteWithDeletedSnapshot: a snapshot to share that the sweep has
// already deleted fails the completion cleanly, and the job stays.
func TestCompleteWithDeletedSnapshot(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	queue(t, s, "f1", "a", 1)
	job, _ := claim(t, s, 10)
	gone := int64(queryInt(t, s, `INSERT INTO snapshots (cluster, target_key, status, data)
		VALUES ('a', 'ns/pod', 'ok', '{}') RETURNING id`))
	sqlExec(t, s, "DELETE FROM snapshots WHERE id=$1", gone)
	rec := okRecord("")
	rec.ID = gone
	if _, err := s.CompleteSnapshotJob(ctx, job, rec); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("CompleteSnapshotJob(deleted) = %v, want ErrNotFound", err)
	}
	if n := queryInt(t, s, "SELECT count(*) FROM snapshot_jobs WHERE id=$1", job.ID); n != 1 {
		t.Errorf("jobs = %d, want 1 (kept for a retry)", n)
	}
}

func TestStaleHolderLosesLease(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	id := queue(t, s, "f1", "a", 1)
	stale, _ := claim(t, s, 10)
	sqlExec(t, s, "UPDATE snapshot_jobs SET locked_until = now() - interval '1 second'")
	fresh, ok := claim(t, s, 10)
	if !ok || fresh.Attempts != 2 {
		t.Fatalf("reclaim = %+v, %v, want attempt 2", fresh, ok)
	}
	if err := s.RetrySnapshotJob(ctx, stale, time.Minute, "late"); !errors.Is(err, store.ErrLeaseLost) {
		t.Errorf("stale RetrySnapshotJob() = %v, want ErrLeaseLost", err)
	}
	if _, err := s.CompleteSnapshotJob(ctx, stale, okRecord("x")); !errors.Is(err, store.ErrLeaseLost) {
		t.Errorf("stale CompleteSnapshotJob() = %v, want ErrLeaseLost", err)
	}
	if n := queryInt(t, s, "SELECT count(*) FROM snapshot_jobs WHERE locked_until > now()"); n != 1 {
		t.Errorf("leased jobs = %d, want 1", n)
	}
	if n := queryInt(t, s, "SELECT count(*) FROM snapshots"); n != 0 {
		t.Errorf("snapshots = %d, want 0", n)
	}
	if got := get(t, s, id); got.SnapshotID != 0 || got.App != "web" {
		t.Errorf("alert changed by stale holder: %+v", got)
	}
}

func TestLockTarget(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	unlock, ok, err := s.LockTarget(ctx, "a", "w:shop/api")
	if err != nil || !ok {
		t.Fatalf("LockTarget() = %v, %v; want acquired", ok, err)
	}
	if _, ok, err := s.LockTarget(ctx, "a", "w:shop/api"); err != nil || ok {
		t.Errorf("second LockTarget(same) = %v, %v; want busy", ok, err)
	}
	other, ok, err := s.LockTarget(ctx, "a", "w:shop/other")
	if err != nil || !ok {
		t.Errorf("LockTarget(other key) = %v, %v; want acquired", ok, err)
	}
	other()
	unlock()
	again, ok, err := s.LockTarget(ctx, "a", "w:shop/api")
	if err != nil || !ok {
		t.Fatalf("LockTarget() after unlock = %v, %v; want acquired", ok, err)
	}
	again()
}

func TestMoveSnapshotJob(t *testing.T) {
	s := storetest.New(t)
	queue(t, s, "f1", "a", 1)
	j, _ := claim(t, s, 10)
	if err := s.MoveSnapshotJob(context.Background(), j, "b"); err != nil {
		t.Fatalf("MoveSnapshotJob() = %v", err)
	}
	moved, ok := claim(t, s, 10)
	if !ok || moved.Cluster != "b" {
		t.Errorf("claim after move = %+v, %v; want the job in cluster b", moved, ok)
	}
	if err := s.MoveSnapshotJob(context.Background(), j, "c"); !errors.Is(err, store.ErrLeaseLost) {
		t.Errorf("MoveSnapshotJob(stale holder) = %v, want ErrLeaseLost", err)
	}
}

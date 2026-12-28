// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/jackc/pgx/v5"

	"github.com/cicdteam/alertdesk/internal/api"
	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/screens"
	"github.com/cicdteam/alertdesk/internal/store"
	"github.com/cicdteam/alertdesk/internal/store/storetest"
)

var t0 = time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)

func firing(fp string, starts time.Time) store.Alert {
	return store.Alert{
		Source:       "src",
		Cluster:      "c1",
		Fingerprint:  fp,
		Alertname:    "HighCPU",
		Severity:     "critical",
		App:          "web",
		Status:       store.StatusFiring,
		StartsAt:     starts,
		Labels:       map[string]string{"alertname": "HighCPU", "app": "web"},
		Annotations:  map[string]string{"summary": "cpu"},
		GeneratorURL: "http://prom/graph",
	}
}

func resolved(fp string, starts, ends time.Time) store.Alert {
	a := firing(fp, starts)
	a.Status = store.StatusResolved
	a.EndsAt = ends
	return a
}

var web = store.UpsertOptions{Origin: store.OriginWebhook}

func upsert(t *testing.T, s *store.Store, a store.Alert, o store.UpsertOptions) store.UpsertResult {
	t.Helper()
	r, err := s.UpsertAlerts(context.Background(), []store.Alert{a}, o)
	if err != nil {
		t.Fatalf("UpsertAlerts() = %v", err)
	}
	if len(r) != 1 {
		t.Fatalf("UpsertAlerts() returned %d results, want 1", len(r))
	}
	return r[0]
}

func get(t *testing.T, s *store.Store, id int64) store.Alert {
	t.Helper()
	a, err := s.Alert(context.Background(), id)
	if err != nil {
		t.Fatalf("Alert(%d) = %v", id, err)
	}
	return a
}

// sqlExec runs a statement on a dedicated connection in the test schema.
func sqlExec(t *testing.T, s *store.Store, q string, args ...any) {
	t.Helper()
	ctx := context.Background()
	c, err := pgx.ConnectConfig(ctx, s.ConnConfig())
	if err != nil {
		t.Fatalf("connecting: %v", err)
	}
	defer func() { _ = c.Close(ctx) }()
	if _, err := c.Exec(ctx, q, args...); err != nil {
		t.Fatalf("exec %q: %v", q, err)
	}
}

func count(t *testing.T, s *store.Store, where string) int {
	t.Helper()
	ctx := context.Background()
	c, err := pgx.ConnectConfig(ctx, s.ConnConfig())
	if err != nil {
		t.Fatalf("connecting: %v", err)
	}
	defer func() { _ = c.Close(ctx) }()
	var n int
	if err := c.QueryRow(ctx, "SELECT count(*) FROM alerts WHERE "+where).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

func pollResolve(t *testing.T, s *store.Store, id int64) {
	t.Helper()
	sqlExec(t, s, "UPDATE alerts SET status='resolved', ends_at=now(), resolved_by='poll', updated_at=now() WHERE id=$1", id)
}

func TestUpsertInsertsFiring(t *testing.T) {
	s := storetest.New(t)
	in := firing("f1", t0)
	in.SilencedBy = []string{"s1"}
	r := upsert(t, s, in, store.UpsertOptions{Origin: store.OriginPoll, PollStart: t0})
	if !r.Inserted {
		t.Error("Inserted = false, want true")
	}
	got := get(t, s, r.ID)
	in.ID = r.ID
	opts := cmp.Options{
		cmpopts.IgnoreFields(store.Alert{}, "ID", "LastSeenAt", "ReceivedAt", "UpdatedAt", "SnapshotStatus", "State"),
		cmpopts.EquateEmpty(),
	}
	if d := cmp.Diff(in, got, opts); d != "" {
		t.Errorf("Alert() mismatch (-want +got):\n%s", d)
	}
	if got.SnapshotStatus != store.SnapshotPending {
		t.Errorf("SnapshotStatus = %q, want %q", got.SnapshotStatus, store.SnapshotPending)
	}
	if got.State != "active" {
		t.Errorf("State = %q, want active", got.State)
	}
	if !got.EndsAt.IsZero() {
		t.Errorf("EndsAt = %v, want zero", got.EndsAt)
	}
}

// Polls of one source overlap: a re-poll after a silence change does not wait
// for a scheduled one still fetching. What the later one read stays, whichever
// is stored last, and a webhook, which has no poll to compare, still applies.
func TestUpsertOverlappingPolls(t *testing.T) {
	before := firing("f1", t0)
	after := before
	after.State, after.SilencedBy = "suppressed", []string{"s1"}
	type write struct {
		a store.Alert
		o store.UpsertOptions
	}
	poll := func(a store.Alert, start time.Time) write {
		return write{a, store.UpsertOptions{Origin: store.OriginPoll, PollStart: start}}
	}
	// Both began long before either is stored.
	earlier, later, hook := poll(before, t0), poll(after, t0.Add(time.Second)), write{before, web}
	// Stored before a failover to a database whose clock is an hour behind.
	ahead := poll(after, time.Now().Add(time.Hour))
	for _, tc := range []struct {
		name   string
		writes []write
		want   string
	}{
		{"later stored last", []write{earlier, later}, "suppressed"},
		{"earlier stored last", []write{later, earlier}, "suppressed"},
		{"earlier stored last, alert known", []write{hook, later, earlier}, "suppressed"},
		{"webhook after both", []write{earlier, later, hook}, "active"},
		// A removed silence: Alertmanager notifies again at once.
		{"webhook, then earlier", []write{poll(before, t0.Add(time.Second)), hook, poll(after, t0)}, "active"},
		{"clock stepped back", []write{ahead, earlier}, "active"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := storetest.New(t)
			var id int64
			for _, w := range tc.writes {
				id = upsert(t, s, w.a, w.o).ID
			}
			got := get(t, s, id)
			if got.State != tc.want || (len(got.SilencedBy) > 0) != (tc.want == "suppressed") {
				t.Errorf("State, SilencedBy = %q, %q, want %s", got.State, got.SilencedBy, tc.want)
			}
		})
	}
}

func TestUpsertFirstSeenResolved(t *testing.T) {
	s := storetest.New(t)
	r := upsert(t, s, resolved("f1", t0, t0.Add(time.Minute)), web)
	got := get(t, s, r.ID)
	if got.SnapshotStatus != store.SnapshotReceivedResolved {
		t.Errorf("SnapshotStatus = %q, want %q", got.SnapshotStatus, store.SnapshotReceivedResolved)
	}
	if got.ResolvedBy != "am" {
		t.Errorf("ResolvedBy = %q, want am", got.ResolvedBy)
	}
}

func TestUpsertResolvedZeroEndsAtUsesNow(t *testing.T) {
	s := storetest.New(t)
	r := upsert(t, s, resolved("f1", t0, time.Time{}), web)
	if got := get(t, s, r.ID); got.EndsAt.IsZero() {
		t.Error("EndsAt is zero, want database now()")
	}
}

func TestUpsertResolvesFiring(t *testing.T) {
	s := storetest.New(t)
	a := upsert(t, s, firing("f1", t0), web)
	end := t0.Add(time.Minute)
	b := upsert(t, s, resolved("f1", t0, end), web)
	if b.Inserted || b.ID != a.ID {
		t.Errorf("second upsert = %+v, want same ID %d, not inserted", b, a.ID)
	}
	got := get(t, s, a.ID)
	if got.Status != store.StatusResolved || !got.EndsAt.Equal(end) || got.ResolvedBy != "am" {
		t.Errorf("got status=%q ends=%v by=%q, want resolved %v am", got.Status, got.EndsAt, got.ResolvedBy, end)
	}
}

func TestUpsertIgnoresStaleWebhookFiring(t *testing.T) {
	s := storetest.New(t)
	a := upsert(t, s, resolved("f1", t0, t0.Add(time.Minute)), web)
	b := upsert(t, s, firing("f1", t0), web)
	if b.ID != a.ID || b.Inserted {
		t.Errorf("second upsert = %+v, want same ID %d, not inserted", b, a.ID)
	}
	if got := get(t, s, a.ID); got.Status != store.StatusResolved {
		t.Errorf("Status = %q, want resolved", got.Status)
	}
}

func TestUpsertReopensPollResolved(t *testing.T) {
	s := storetest.New(t)
	a := upsert(t, s, firing("f1", t0), web)
	pollResolve(t, s, a.ID)
	upsert(t, s, firing("f1", t0), web)
	got := get(t, s, a.ID)
	if got.Status != store.StatusFiring || got.ResolvedBy != "" || !got.EndsAt.IsZero() {
		t.Errorf("got status=%q by=%q ends=%v, want firing, empty, zero", got.Status, got.ResolvedBy, got.EndsAt)
	}
}

func TestUpsertReopensSourceRemoved(t *testing.T) {
	s := storetest.New(t)
	a := upsert(t, s, firing("f1", t0), web)
	sqlExec(t, s, "UPDATE alerts SET status='resolved', ends_at=now(), resolved_by='source_removed' WHERE id=$1", a.ID)
	upsert(t, s, firing("f1", t0), web)
	if got := get(t, s, a.ID); got.Status != store.StatusFiring {
		t.Errorf("Status = %q, want firing", got.Status)
	}
}

// TestUpsertReopensRulesResolved: a close by rules is inferred from absence,
// so the alert sent again or listed by a poll that began after the close (an
// evaluator not in rules.urls) reopens it; a poll that began before the close
// may have fetched the alert before it left, and leaves it closed.
func TestUpsertReopensRulesResolved(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	for _, tc := range []struct {
		fp     string
		origin store.Origin
		offset time.Duration // of the poll start from the close
		want   store.Status
	}{
		{"webhook", store.OriginWebhook, 0, store.StatusFiring},
		{"poll after", store.OriginPoll, time.Second, store.StatusFiring},
		{"poll before", store.OriginPoll, -time.Second, store.StatusResolved},
	} {
		a := upsert(t, s, firing(tc.fp, t0), web)
		sqlExec(t, s, "UPDATE alerts SET status='resolved', ends_at=now(), resolved_by='rules', updated_at=now() WHERE id=$1", a.ID)
		closed, err := s.Now(ctx)
		if err != nil {
			t.Fatalf("Now() = %v", err)
		}
		o := store.UpsertOptions{Origin: tc.origin}
		if tc.origin == store.OriginPoll {
			o.PollStart = closed.Add(tc.offset)
		}
		upsert(t, s, firing(tc.fp, t0), o)
		if got := get(t, s, a.ID); got.Status != tc.want {
			t.Errorf("%s: Status = %q, want %q", tc.fp, got.Status, tc.want)
		}
	}
}

func TestUpsertPollReopensAMResolved(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	for _, tc := range []struct {
		fp     string
		offset time.Duration
		want   store.Status
	}{
		{"after", time.Second, store.StatusFiring},
		{"before", -time.Hour, store.StatusResolved},
	} {
		a := upsert(t, s, resolved(tc.fp, t0, t0.Add(time.Minute)), web)
		now, err := s.Now(ctx)
		if err != nil {
			t.Fatalf("Now() = %v", err)
		}
		upsert(t, s, firing(tc.fp, t0), store.UpsertOptions{Origin: store.OriginPoll, PollStart: now.Add(tc.offset)})
		if got := get(t, s, a.ID); got.Status != tc.want {
			t.Errorf("%s: Status = %q, want %q", tc.fp, got.Status, tc.want)
		}
	}
}

func TestUpsertReopenedReceivedResolvedGetsSnapshot(t *testing.T) {
	s := storetest.New(t)
	a := upsert(t, s, resolved("f1", t0, t0.Add(time.Minute)), web)
	now, _ := s.Now(context.Background())
	upsert(t, s, firing("f1", t0), store.UpsertOptions{Origin: store.OriginPoll, PollStart: now.Add(time.Second)})
	got := get(t, s, a.ID)
	if got.Status != store.StatusFiring || got.SnapshotStatus != store.SnapshotPending {
		t.Errorf("got status=%q snapshot=%q, want firing pending", got.Status, got.SnapshotStatus)
	}
}

func TestUpsertRefinesPollResolvedEnd(t *testing.T) {
	s := storetest.New(t)
	a := upsert(t, s, firing("f1", t0), web)
	pollResolve(t, s, a.ID)
	end := t0.Add(5 * time.Minute)
	upsert(t, s, resolved("f1", t0, end), web)
	got := get(t, s, a.ID)
	if !got.EndsAt.Equal(end) || got.ResolvedBy != "am" {
		t.Errorf("got ends=%v by=%q, want %v am", got.EndsAt, got.ResolvedBy, end)
	}
}

func TestUpsertAttachesEarlierStart(t *testing.T) {
	s := storetest.New(t)
	a := upsert(t, s, firing("f1", t0.Add(5*time.Second)), web)
	b := upsert(t, s, firing("f1", t0), web)
	if b.ID != a.ID || b.Inserted {
		t.Errorf("second upsert = %+v, want same ID %d", b, a.ID)
	}
	if got := get(t, s, a.ID); !got.StartsAt.Equal(t0) {
		t.Errorf("StartsAt = %v, want %v", got.StartsAt, t0)
	}
	if n := count(t, s, "true"); n != 1 {
		t.Errorf("rows = %d, want 1", n)
	}
}

func TestUpsertSupersedesLaterStart(t *testing.T) {
	s := storetest.New(t)
	a := upsert(t, s, firing("f1", t0), web)
	seen := t0.Add(5 * time.Minute)
	sqlExec(t, s, "UPDATE alerts SET last_seen_at=$1 WHERE id=$2", seen, a.ID)
	b := upsert(t, s, firing("f1", t0.Add(20*time.Minute)), web)
	if !b.Inserted || b.ID == a.ID {
		t.Errorf("second upsert = %+v, want new row", b)
	}
	old := get(t, s, a.ID)
	if old.Status != store.StatusResolved || old.ResolvedBy != "superseded" || !old.EndsAt.Equal(seen) {
		t.Errorf("old = status %q by %q ends %v, want resolved superseded %v", old.Status, old.ResolvedBy, old.EndsAt, seen)
	}
}

func TestUpsertResolvedAttachesToOpen(t *testing.T) {
	s := storetest.New(t)
	a := upsert(t, s, firing("f1", t0.Add(5*time.Second)), web)
	sqlExec(t, s, "UPDATE alerts SET last_seen_at=$1 WHERE id=$2", t0.Add(3*time.Minute), a.ID)
	end := t0.Add(3 * time.Minute)
	b := upsert(t, s, resolved("f1", t0, end), web)
	if b.ID != a.ID || b.Inserted {
		t.Errorf("second upsert = %+v, want same ID %d", b, a.ID)
	}
	if got := get(t, s, a.ID); got.Status != store.StatusResolved || !got.EndsAt.Equal(end) {
		t.Errorf("got status=%q ends=%v, want resolved %v", got.Status, got.EndsAt, end)
	}
	if n := count(t, s, "true"); n != 1 {
		t.Errorf("rows = %d, want 1", n)
	}
}

func TestUpsertNewStartsAtAfterResolvedIsNewRow(t *testing.T) {
	s := storetest.New(t)
	a := upsert(t, s, resolved("f1", t0, t0.Add(time.Minute)), web)
	b := upsert(t, s, firing("f1", t0.Add(time.Hour)), web)
	if !b.Inserted || b.ID == a.ID {
		t.Errorf("second upsert = %+v, want new row", b)
	}
}

func TestUpsertNoReopenWhileAnotherOpen(t *testing.T) {
	s := storetest.New(t)
	e := upsert(t, s, firing("f1", t0), web)
	sqlExec(t, s, "UPDATE alerts SET status='resolved', ends_at=$2, resolved_by='poll' WHERE id=$1", e.ID, t0.Add(5*time.Minute))
	o := upsert(t, s, firing("f1", t0.Add(20*time.Minute)), web)
	if !o.Inserted {
		t.Fatalf("newer row not inserted: %+v", o)
	}
	r := upsert(t, s, firing("f1", t0), web)
	if r.ID != e.ID || r.Inserted {
		t.Errorf("stale upsert = %+v, want ID %d, not inserted", r, e.ID)
	}
	if got := get(t, s, e.ID); got.Status != store.StatusResolved {
		t.Errorf("Status = %q, want resolved", got.Status)
	}
	if n := count(t, s, "status='firing'"); n != 1 {
		t.Errorf("open rows = %d, want 1", n)
	}
}

func TestUpsertConcurrentDuplicates(t *testing.T) {
	s := storetest.New(t)
	const n = 10
	res := make([]store.UpsertResult, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			r, err := s.UpsertAlerts(context.Background(), []store.Alert{firing("f1", t0)}, web)
			if err != nil {
				t.Errorf("UpsertAlerts() = %v", err)
				return
			}
			res[i] = r[0]
		})
	}
	wg.Wait()
	inserted := 0
	for _, r := range res {
		if r.Inserted {
			inserted++
		}
		if r.ID != res[0].ID {
			t.Errorf("ID = %d, want %d", r.ID, res[0].ID)
		}
	}
	if inserted != 1 {
		t.Errorf("inserted = %d, want 1", inserted)
	}
	if c := count(t, s, "true"); c != 1 {
		t.Errorf("rows = %d, want 1", c)
	}
}

func TestUpsertConcurrentMixedOrder(t *testing.T) {
	s := storetest.New(t)
	const n = 50
	fwd := make([]store.Alert, n)
	for i := range n {
		fwd[i] = firing(fmt.Sprintf("fp%02d", i), t0)
	}
	rev := slices.Clone(fwd)
	slices.Reverse(rev)

	deadline := time.Now().Add(2 * time.Second)
	var wg sync.WaitGroup
	// The other writers of these rows and their snapshot jobs.
	wg.Go(func() {
		ctx := context.Background()
		for time.Now().Before(deadline) {
			if _, err := s.EnqueueMetrics(ctx); err != nil {
				t.Errorf("EnqueueMetrics() = %v", err)
			}
			job, ok, err := s.ClaimSnapshotJob(ctx, store.ClaimOptions{ClusterLimit: 10, Lease: time.Minute})
			if err != nil {
				t.Errorf("ClaimSnapshotJob() = %v", err)
			}
			if !ok {
				continue
			}
			if _, err := s.CompleteSnapshotJob(ctx, job, okRecord("")); err != nil {
				t.Errorf("CompleteSnapshotJob() = %v", err)
			}
			if err := s.RequeueSnapshot(ctx, job.AlertID); err != nil {
				t.Errorf("RequeueSnapshot() = %v", err)
			}
		}
	})
	for _, batch := range [][]store.Alert{fwd, rev} {
		wg.Go(func() {
			for time.Now().Before(deadline) {
				if _, err := s.UpsertAlerts(context.Background(), batch, web); err != nil {
					t.Errorf("UpsertAlerts() = %v", err)
					return
				}
			}
		})
	}
	wg.Wait()
	if c := count(t, s, "true"); c != n {
		t.Errorf("rows = %d, want %d", c, n)
	}
}

// dial opens a dedicated connection to s's schema, closed on cleanup.
func dial(t *testing.T, s *store.Store) *pgx.Conn {
	t.Helper()
	ctx := context.Background()
	c, err := pgx.ConnectConfig(ctx, s.ConnConfig())
	if err != nil {
		t.Fatalf("connecting: %v", err)
	}
	t.Cleanup(func() { _ = c.Close(ctx) })
	return c
}

// blocked returns a backend that waits on a lock held by pid.
func blocked(t *testing.T, mon *pgx.Conn, pid int64) (int64, bool) {
	t.Helper()
	var got int64
	err := mon.QueryRow(context.Background(),
		`SELECT pid FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)) LIMIT 1`, pid).Scan(&got)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false
	}
	if err != nil {
		t.Fatalf("reading lock waits: %v", err)
	}
	return got, true
}

// eventually polls cond for up to 10 s.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !cond(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// EnqueueMetrics key-share-locks alerts through the alert_metrics foreign key
// in scan order, while an upsert chunk locks them in another. The upsert's row
// locks must not conflict with key-share locks, or the two deadlock.
func TestUpsertDoesNotWaitForKeyShareLocks(t *testing.T) {
	a := firing("aaaaaaaaaaaaaaaa", t0)
	attached := a
	attached.StartsAt = t0.Add(time.Second)
	for _, tc := range []struct {
		name  string
		batch []store.Alert
	}{
		{"batch", []store.Alert{a}},
		{"one by one", []store.Alert{a, a}},
		{"later start", []store.Alert{attached}},
		{"later start one by one", []store.Alert{attached, attached}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := storetest.New(t)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			upsert(t, s, a, web)
			tx, err := dial(t, s).Begin(ctx)
			if err != nil {
				t.Fatalf("Begin() = %v", err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			if _, err := tx.Exec(ctx, `SELECT 1 FROM alerts FOR KEY SHARE`); err != nil {
				t.Fatalf("locking: %v", err)
			}
			if _, err := s.UpsertAlerts(ctx, tc.batch, store.UpsertOptions{Origin: store.OriginPoll, PollStart: time.Now()}); err != nil {
				t.Errorf("UpsertAlerts() beside a key-share lock = %v, want nil", err)
			}
		})
	}
}

// statementSpy counts the statements of a store.
type statementSpy struct{ n atomic.Int64 }

func (s *statementSpy) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	s.n.Add(1)
	return ctx
}

func (*statementSpy) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// A poll of alerts that already fire costs five statements per transaction
// (begin, lock, refresh, enqueue, commit), however many alerts are in it.
func TestUpsertRefreshesKnownInBatches(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	batch := make([]store.Alert, 250)
	for i := range batch {
		batch[i] = firing(fmt.Sprintf("%016x", len(batch)-i), t0)
	}
	first, err := s.UpsertAlerts(ctx, batch, web)
	if err != nil {
		t.Fatalf("UpsertAlerts() = %v", err)
	}
	// A peer or a restarted evaluator may give a later start for good.
	for i := range batch {
		batch[i].StartsAt = t0.Add([]time.Duration{0, time.Minute, 999 * time.Nanosecond}[i%3])
	}
	var spy statementSpy
	if err := s.Trace(ctx, &spy); err != nil {
		t.Fatalf("Trace() = %v", err)
	}
	again, err := s.UpsertAlerts(ctx, batch, store.UpsertOptions{Origin: store.OriginPoll, PollStart: time.Now()})
	if err != nil {
		t.Fatalf("UpsertAlerts() again = %v", err)
	}
	if got, want := spy.n.Load(), int64(3*5); got != want {
		t.Errorf("statements for %d known alerts = %d, want %d", len(batch), got, want)
	}
	for i := range first {
		first[i].Inserted = false
	}
	if d := cmp.Diff(first, again); d != "" {
		t.Errorf("UpsertAlerts() again mismatch (-want +got):\n%s", d)
	}
}

// The batch must leave the same rows and jobs as writing one by one.
func TestUpsertBatchEqualsOneByOne(t *testing.T) {
	const fp = "aaaaaaaaaaaaaaaa"
	start := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
	poll := func(d time.Duration) store.UpsertOptions {
		return store.UpsertOptions{Origin: store.OriginPoll, PollStart: start.Add(d)}
	}
	known := firing(fp, t0)
	known.SnapshotPriority = 3
	changed := known
	changed.Annotations = map[string]string{"summary": `cpu "90%" <\> é`}
	changed.GeneratorURL = "http://prom/other"
	changed.Cluster = "c2"
	changed.Labels = map[string]string{"alertname": "Other"} // a refresh keeps the stored ones
	changed.SnapshotPriority = 1
	bare := known
	bare.Annotations = nil
	silenced := changed
	silenced.State, silenced.SilencedBy, silenced.InhibitedBy = "suppressed", []string{"s1", `s,"2"`}, []string{"i1"}
	inhibited := known
	inhibited.State, inhibited.InhibitedBy = "suppressed", []string{"i1", "i2", "i3"}
	unprocessed := known
	unprocessed.State = "unprocessed"
	later, earlier, ended := changed, changed, changed
	later.StartsAt = t0.Add(time.Minute)
	laterFine, knownFine := later, changed // finer than Postgres stores
	laterFine.StartsAt = later.StartsAt.Add(999 * time.Nanosecond)
	knownFine.StartsAt = t0.Add(999 * time.Nanosecond)
	const laterResolved = `INSERT INTO alerts (source, cluster, fingerprint, status, starts_at, ends_at, resolved_by, labels, annotations, snapshot_status)
		SELECT source, cluster, fingerprint, 'resolved', starts_at + interval '1 minute', starts_at + interval '2 minutes', 'poll', '{}', '{}', 'ok' FROM alerts`
	earlier.StartsAt = t0.Add(-time.Minute)
	ended.Status, ended.EndsAt = store.StatusResolved, t0.Add(time.Hour)

	for _, tc := range []struct {
		name   string
		stored store.Alert
		by     store.UpsertOptions
		sql    string // changes the stored row
		in     []store.Alert
		o      store.UpsertOptions
	}{
		{name: "poll", stored: known, by: web, in: []store.Alert{changed}, o: poll(0)},
		{name: "webhook", stored: known, by: poll(0), in: []store.Alert{changed}, o: web},
		{name: "no annotations", stored: known, by: web, in: []store.Alert{bare}, o: poll(0)},
		{name: "silenced", stored: known, by: poll(0), in: []store.Alert{silenced}, o: poll(time.Second)},
		{name: "silence removed", stored: silenced, by: poll(0), in: []store.Alert{changed}, o: poll(time.Second)},
		{name: "silence removed, webhook", stored: silenced, by: poll(0), in: []store.Alert{silenced}, o: web},
		{name: "still suppressed", stored: silenced, by: poll(0), in: []store.Alert{inhibited}, o: poll(time.Second)},
		{name: "suppressed to unprocessed", stored: silenced, by: poll(0), in: []store.Alert{unprocessed}, o: poll(time.Second)},
		{name: "received_resolved", stored: known, by: web, sql: "UPDATE alerts SET snapshot_status='received_resolved'", in: []store.Alert{changed}, o: poll(0)},
		{name: "received_resolved, silenced", stored: known, by: web, sql: "UPDATE alerts SET snapshot_status='received_resolved'", in: []store.Alert{silenced}, o: poll(0)},
		{name: "snapshot taken", stored: known, by: web, sql: "UPDATE alerts SET snapshot_status='ok', app='refined', node='n1'", in: []store.Alert{changed}, o: poll(0)},
		{name: "later poll wrote", stored: silenced, by: poll(time.Second), in: []store.Alert{changed}, o: poll(0)},
		{name: "same poll wrote", stored: silenced, by: poll(0), in: []store.Alert{changed}, o: poll(0)},
		{name: "polled ahead of the clock", stored: silenced, by: poll(48 * time.Hour), in: []store.Alert{changed}, o: poll(0)},
		{name: "resolved row", stored: known, by: web, sql: "UPDATE alerts SET status='resolved', ends_at=now(), resolved_by='poll'", in: []store.Alert{changed}, o: poll(0)},
		{name: "later start in the episode", stored: known, by: web, in: []store.Alert{later}, o: poll(0)},
		{name: "later start in the episode, silenced before", stored: silenced, by: poll(0), in: []store.Alert{later}, o: poll(time.Second)},
		{name: "later start in the episode, later poll wrote", stored: silenced, by: poll(time.Second), in: []store.Alert{later}, o: poll(0)},
		// Every last_seen_at goes back by an hour below.
		{name: "later start at the last sighting", stored: known, by: web, sql: "UPDATE alerts SET last_seen_at=starts_at + interval '61 minutes'", in: []store.Alert{later}, o: poll(0)},
		{name: "later start after the episode", stored: known, by: web, sql: "UPDATE alerts SET last_seen_at=starts_at + interval '60 minutes'", in: []store.Alert{later}, o: poll(0)},
		{name: "later start with a resolved row", stored: known, by: web, sql: laterResolved, in: []store.Alert{later}, o: poll(0)},
		{name: "later start with a resolved row, nanoseconds", stored: known, by: web, sql: laterResolved, in: []store.Alert{laterFine}, o: poll(0)},
		{name: "nanoseconds", stored: known, by: web, in: []store.Alert{knownFine}, o: poll(0)},
		{name: "earlier start", stored: known, by: web, in: []store.Alert{earlier}, o: poll(0)},
		{name: "ended", stored: known, by: web, in: []store.Alert{ended}, o: web},
		{name: "repeated", stored: known, by: web, in: []store.Alert{silenced, changed}, o: poll(0)},
		{name: "repeated, another start", stored: known, by: web, in: []store.Alert{later, known, earlier}, o: poll(0)},
		{name: "repeated, ended", stored: known, by: web, in: []store.Alert{changed, ended}, o: web},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Around it are two known alerts and a new one.
			b1, b2, fresh := changed, silenced, changed
			b1.Fingerprint, b2.Fingerprint, fresh.Fingerprint = "0000000000000001", "cccccccccccccccc", "bbbbbbbbbbbbbbbb"
			run := func(write func(*store.Store, []store.Alert) error) (rows, jobs []string) {
				s := storetest.New(t)
				upsert(t, s, tc.stored, tc.by)
				if tc.sql != "" {
					sqlExec(t, s, tc.sql)
				}
				upsert(t, s, b1, web)
				upsert(t, s, b2, web)
				sqlExec(t, s, "DELETE FROM snapshot_jobs")
				sqlExec(t, s, "UPDATE alerts SET updated_at = updated_at - interval '1 hour', last_seen_at = last_seen_at - interval '1 hour'")
				if err := write(s, append([]store.Alert{b1, fresh, b2}, tc.in...)); err != nil {
					t.Fatalf("writing: %v", err)
				}
				// Of the clock's times only whether they were just set.
				rows = queryText(t, s, `SELECT (to_jsonb(a) - '{id,received_at,updated_at,last_seen_at,ends_at}'::text[] || jsonb_build_object(
						'updated', updated_at > now() - interval '10 minutes', 'seen', last_seen_at > now() - interval '10 minutes',
						'ends', CASE WHEN ends_at > now() - interval '10 minutes' THEN 'now' ELSE ends_at::text END))::text
					FROM alerts a ORDER BY fingerprint, starts_at`)
				jobs = queryText(t, s, `SELECT a.fingerprint || ' ' || a.starts_at || ' ' || j.cluster || ' ' || j.priority
					FROM snapshot_jobs j JOIN alerts a ON a.id = j.alert_id ORDER BY 1`)
				return rows, jobs
			}
			wantRows, wantJobs := run(func(s *store.Store, in []store.Alert) error {
				slices.SortStableFunc(in, func(a, b store.Alert) int {
					if a.Fingerprint != b.Fingerprint {
						return strings.Compare(a.Fingerprint, b.Fingerprint)
					}
					return a.StartsAt.Compare(b.StartsAt)
				})
				return s.UpsertOneByOne(context.Background(), in, tc.o)
			})
			rows, jobs := run(func(s *store.Store, in []store.Alert) error {
				res, err := s.UpsertAlerts(context.Background(), in, tc.o)
				for i, r := range res {
					if got := get(t, s, r.ID).Fingerprint; got != in[i].Fingerprint {
						t.Errorf("result %d is of %s, want %s", i, got, in[i].Fingerprint)
					}
				}
				return err
			})
			if d := cmp.Diff(wantRows, rows); d != "" {
				t.Errorf("alerts mismatch (-one by one +batch):\n%s", d)
			}
			if d := cmp.Diff(wantJobs, jobs); d != "" {
				t.Errorf("snapshot jobs mismatch (-one by one +batch):\n%s", d)
			}
		})
	}
}

// queryText returns the one text column q selects.
func queryText(t *testing.T, s *store.Store, q string) []string {
	t.Helper()
	rows, err := dial(t, s).Query(context.Background(), q)
	if err != nil {
		t.Fatalf("querying: %v", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("reading: %v", err)
	}
	return out
}

func TestUpsertResultsInInputOrder(t *testing.T) {
	s := storetest.New(t)
	in := []store.Alert{firing("zz", t0), firing("aa", t0)}
	r, err := s.UpsertAlerts(context.Background(), in, web)
	if err != nil {
		t.Fatalf("UpsertAlerts() = %v", err)
	}
	for i, a := range in {
		if got := get(t, s, r[i].ID); got.Fingerprint != a.Fingerprint {
			t.Errorf("result %d fingerprint = %q, want %q", i, got.Fingerprint, a.Fingerprint)
		}
	}
}

func TestAlertNotFound(t *testing.T) {
	s := storetest.New(t)
	if _, err := s.Alert(context.Background(), 42); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Alert(42) error = %v, want ErrNotFound", err)
	}
}

func TestUpsertPeerStartAfterResolveIsSameEpisode(t *testing.T) {
	s := storetest.New(t)
	s2 := t0.Add(5 * time.Second)
	end := t0.Add(5 * time.Minute)
	a := upsert(t, s, firing("f1", t0), web)
	upsert(t, s, firing("f1", s2), web)
	upsert(t, s, resolved("f1", t0, end), web)
	b := upsert(t, s, resolved("f1", s2, end), web)
	if b.ID != a.ID || b.Inserted {
		t.Errorf("resolved S2 = %+v, want ID %d, not inserted", b, a.ID)
	}
	c := upsert(t, s, firing("f1", s2), web)
	if c.ID != a.ID || c.Inserted {
		t.Errorf("firing S2 = %+v, want ID %d, not inserted", c, a.ID)
	}
	if got := get(t, s, a.ID); got.Status != store.StatusResolved {
		t.Errorf("Status = %q, want resolved", got.Status)
	}
	if n := count(t, s, "true"); n != 1 {
		t.Errorf("rows = %d, want 1", n)
	}
}

func TestUpsertPeerStartReopensPollResolved(t *testing.T) {
	s := storetest.New(t)
	s2 := t0.Add(5 * time.Second)
	a := upsert(t, s, firing("f1", t0), web)
	upsert(t, s, firing("f1", s2), web)
	sqlExec(t, s, "UPDATE alerts SET status='resolved', ends_at=$2, resolved_by='poll' WHERE id=$1", a.ID, t0.Add(5*time.Minute))
	b := upsert(t, s, firing("f1", s2), web)
	if b.ID != a.ID || b.Inserted {
		t.Errorf("firing S2 = %+v, want ID %d, not inserted", b, a.ID)
	}
	if got := get(t, s, a.ID); got.Status != store.StatusFiring {
		t.Errorf("Status = %q, want firing", got.Status)
	}
	if n := count(t, s, "true"); n != 1 {
		t.Errorf("rows = %d, want 1", n)
	}
}

func TestUpsertRefireAfterEndIsNewRow(t *testing.T) {
	s := storetest.New(t)
	a := upsert(t, s, resolved("f1", t0, t0.Add(5*time.Minute)), web)
	b := upsert(t, s, firing("f1", t0.Add(6*time.Minute)), web)
	if !b.Inserted || b.ID == a.ID {
		t.Errorf("refire = %+v, want new row", b)
	}
}

func TestResolveStale(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	silenced := firing("aaaaaaaaaaaaaaa1", t0)
	silenced.State, silenced.SilencedBy = "suppressed", []string{"s1"}
	old := upsert(t, s, silenced, store.UpsertOptions{Origin: store.OriginPoll, PollStart: t0})
	fresh := upsert(t, s, firing("aaaaaaaaaaaaaaa2", t0), web)
	other := firing("aaaaaaaaaaaaaaa3", t0)
	other.Source = "other"
	otherRes := upsert(t, s, other, web)
	done := upsert(t, s, resolved("aaaaaaaaaaaaaaa4", t0, t0.Add(time.Minute)), web)
	sqlExec(t, s, "UPDATE alerts SET last_seen_at = now() - interval '1 hour' WHERE id = ANY($1)",
		[]int64{old.ID, otherRes.ID, done.ID})
	before := get(t, s, old.ID)

	n, err := s.ResolveStale(ctx, "src", time.Now().Add(-time.Minute))
	if err != nil {
		t.Fatalf("ResolveStale() = %v", err)
	}
	if n != 1 {
		t.Errorf("ResolveStale() = %d rows, want 1", n)
	}
	got := get(t, s, old.ID)
	if got.Status != store.StatusResolved || got.ResolvedBy != "poll" || !got.EndsAt.Equal(before.LastSeenAt) {
		t.Errorf("old row = %s/%s ends %v, want resolved/poll ends %v", got.Status, got.ResolvedBy, got.EndsAt, before.LastSeenAt)
	}
	if g := get(t, s, fresh.ID); g.Status != store.StatusFiring {
		t.Errorf("fresh row status = %s, want firing", g.Status)
	}
	if g := get(t, s, otherRes.ID); g.Status != store.StatusFiring {
		t.Errorf("other source status = %s, want firing", g.Status)
	}
	if g := get(t, s, done.ID); g.ResolvedBy != "am" {
		t.Errorf("resolved row resolved_by = %s, want am", g.ResolvedBy)
	}
}

func TestResolveStaleSkipsRowRefreshedAfterCutoff(t *testing.T) {
	s := storetest.New(t)
	r := upsert(t, s, firing("aaaaaaaaaaaaaaa1", t0), web)
	sqlExec(t, s, "UPDATE alerts SET last_seen_at = now() - interval '1 hour'")
	cutoff := time.Now().Add(-time.Minute)
	// A poll saw the alert after the candidate was chosen.
	upsert(t, s, firing("aaaaaaaaaaaaaaa1", t0), store.UpsertOptions{Origin: store.OriginPoll})
	n, err := s.ResolveStale(context.Background(), "src", cutoff)
	if err != nil {
		t.Fatalf("ResolveStale() = %v", err)
	}
	if n != 0 {
		t.Errorf("ResolveStale() = %d rows, want 0", n)
	}
	if g := get(t, s, r.ID); g.Status != store.StatusFiring {
		t.Errorf("status = %s, want firing", g.Status)
	}
}

// ruleRow is a row of rules for the ResolveByRules tests.
type ruleRow struct {
	cluster   string
	origin    int
	name      string
	active    int
	evaluated bool // last_evaluation set, else NULL (not evaluated since its evaluator started)
}

// ruleOriginRow is a row of rule_sources for the ResolveByRules tests.
type ruleOriginRow struct {
	cluster     string
	origin      int
	okAt, errAt *time.Time
}

func insertRules(t *testing.T, s *store.Store, rules []ruleRow, origins []ruleOriginRow) {
	t.Helper()
	for _, r := range rules {
		sqlExec(t, s, `INSERT INTO rules (cluster, origin, group_name, name, expr, labels, annotations, active_count, last_evaluation)
			VALUES ($1, $2, 'g', $3, 'vector(1)', '{}', '{}', $4, CASE WHEN $5 THEN now() END)`,
			r.cluster, r.origin, r.name, r.active, r.evaluated)
	}
	for _, o := range origins {
		sqlExec(t, s, "INSERT INTO rule_sources (cluster, origin, last_ok_at, last_error_at) VALUES ($1, $2, $3, $4)",
			o.cluster, o.origin, o.okAt, o.errAt)
	}
}

// downAlert is a firing alert Down of source in cluster prod-1.
func downAlert(source string) store.Alert {
	a := firing("aaaaaaaaaaaaaaa1", t0)
	a.Source, a.Cluster, a.Alertname = source, "prod-1", "Down"
	a.Labels = map[string]string{"alertname": "Down"}
	return a
}

func TestResolveByRules(t *testing.T) {
	pollStart := t0.Add(time.Hour)
	ok := pollStart.Add(-10 * time.Second)
	idle := []ruleRow{{"prod-1", 0, "Down", 0, true}}
	fresh := []ruleOriginRow{{"prod-1", 0, new(ok), nil}}
	tests := []struct {
		name    string
		source  string        // of the alert
		seen    time.Duration // its last_seen_at - pollStart
		rules   []ruleRow
		origins []ruleOriginRow
		want    int64
	}{
		{"rule idle", "src", -time.Minute, idle, fresh, 1},
		{"rule active", "src", -time.Minute, []ruleRow{{"prod-1", 0, "Down", 2, true}}, fresh, 0},
		// A restarted evaluator lists every rule idle until its group first runs.
		{"rule idle, never evaluated", "src", -time.Minute, []ruleRow{{"prod-1", 0, "Down", 0, false}}, fresh, 0},
		{
			"one rule of that name never evaluated", "src", -time.Minute,
			[]ruleRow{{"prod-1", 0, "Down", 0, true}, {"prod-1", 1, "Down", 0, false}},
			[]ruleOriginRow{{"prod-1", 0, new(ok), nil}, {"prod-1", 1, new(ok), nil}},
			0,
		},
		{
			"error older than last read ok", "src", -time.Minute, idle,
			[]ruleOriginRow{{"prod-1", 0, new(ok), new(ok.Add(-time.Second))}},
			1,
		},
		{
			"one origin failed its latest read", "src", -time.Minute,
			[]ruleRow{{"prod-1", 0, "Down", 0, true}, {"prod-1", 1, "Down", 0, true}},
			[]ruleOriginRow{{"prod-1", 0, new(ok), nil}, {"prod-1", 1, new(ok), new(ok.Add(time.Second))}},
			0,
		},
		{
			"origin never read ok", "src", -time.Minute, idle,
			[]ruleOriginRow{{"prod-1", 0, new(ok), nil}, {"prod-1", 1, nil, new(ok)}},
			0,
		},
		{
			"rules read before the alert was last seen", "src", -time.Minute, idle,
			[]ruleOriginRow{{"prod-1", 0, new(pollStart.Add(-2 * time.Minute)), nil}},
			0,
		},
		{"no rule of that name", "src", -time.Minute, []ruleRow{{"prod-1", 0, "Other", 0, true}}, fresh, 0},
		{"no rule origin in the cluster", "src", -time.Minute, idle, []ruleOriginRow{{"prod-2", 0, new(ok), nil}}, 0},
		{
			"rule idle in another cluster only", "src", -time.Minute,
			[]ruleRow{{"prod-2", 0, "Down", 0, true}},
			[]ruleOriginRow{{"prod-1", 0, new(ok), nil}, {"prod-2", 0, new(ok), nil}},
			0,
		},
		{"listed by this poll", "src", time.Second, idle, fresh, 0},
		{"another source", "other", -time.Minute, idle, fresh, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := storetest.New(t)
			id := upsert(t, s, downAlert(tt.source), web).ID
			seen := pollStart.Add(tt.seen)
			sqlExec(t, s, "UPDATE alerts SET last_seen_at=$1 WHERE id=$2", seen, id)
			insertRules(t, s, tt.rules, tt.origins)

			n, err := s.ResolveByRules(context.Background(), "src", pollStart)
			if err != nil {
				t.Fatalf("ResolveByRules() = %v", err)
			}
			if n != tt.want {
				t.Errorf("ResolveByRules() = %d rows, want %d", n, tt.want)
			}
			got := get(t, s, id)
			if tt.want == 0 {
				if got.Status != store.StatusFiring {
					t.Errorf("row = %s/%s, want firing", got.Status, got.ResolvedBy)
				}
				return
			}
			if got.Status != store.StatusResolved || got.ResolvedBy != "rules" || !got.EndsAt.Equal(seen) {
				t.Errorf("row = %s/%s ends %v, want resolved/rules ends %v", got.Status, got.ResolvedBy, got.EndsAt, seen)
			}
		})
	}
}

// podLabels are the labels of an alert Down of a pod, with more names and
// values in pairs.
func podLabels(pod string, more ...string) map[string]string {
	l := map[string]string{"alertname": "Down", "pod": pod}
	for i := 0; i < len(more); i += 2 {
		l[more[i]] = more[i+1]
	}
	return l
}

// podAlert is a firing alert of source src in cluster prod-1 with the labels
// that its evaluator lists and the external label it adds for Alertmanager.
func podAlert(fp string, labels map[string]string) store.Alert {
	a := downAlert("src")
	a.Fingerprint, a.Labels = fp, maps.Clone(labels)
	a.Labels["prometheus"] = "k8s"
	return a
}

// activeRule is the rule Down of an origin of cluster prod-1 with alerts of
// these labels, as the rules poller stores it.
func activeRule(origin int, firing, pending []map[string]string) store.Rule {
	return store.Rule{
		Cluster: "prod-1", Origin: origin, Group: "g", Name: "Down", Health: "ok", LastEvaluation: t0,
		ActiveCount: len(firing) + len(pending), FiringCount: len(firing), Active: slices.Concat(firing, pending),
	}
}

func TestResolveByRulesOfActiveRule(t *testing.T) {
	type sets = []map[string]string
	pollStart := t0.Add(time.Hour)
	p1, p2, p3 := podLabels("p1"), podLabels("p2"), podLabels("p3")
	others := func(n int) sets {
		var out sets
		for i := range n {
			out = append(out, podLabels(fmt.Sprintf("other-%d", i)))
		}
		return out
	}
	failed := func(r store.Rule) store.Rule {
		r.Health, r.LastError = "err", "connection refused"
		return r
	}
	inSource := func(source, cluster string, a store.Alert) store.Alert {
		a.Source, a.Cluster = source, cluster
		return a
	}
	long := strings.Repeat("x", 3000)
	tests := []struct {
		name   string
		gone   map[string]string // labels of the alert that the poll did not list
		listed []store.Alert     // by this poll
		rules  []store.Rule
		sql    string // run before the check
		want   int64
	}{
		{
			name: "one of three siblings ended", gone: p1,
			listed: []store.Alert{podAlert("2", p2), podAlert("3", p3)},
			rules:  []store.Rule{activeRule(0, sets{p2, p3}, nil)}, want: 1,
		},
		{
			// The listed alert of the other replica has the labels of the rule too.
			name: "still firing", gone: podLabels("p1", "replica", "a"),
			listed: []store.Alert{podAlert("2", podLabels("p1", "replica", "b"))},
			rules:  []store.Rule{activeRule(0, sets{p1}, nil)}, want: 0,
		},
		{
			name: "pending again", gone: p1,
			listed: []store.Alert{podAlert("2", p2)},
			rules:  []store.Rule{activeRule(0, sets{p2}, sets{p1})}, want: 0,
		},
		{
			name: "another one pending, which Alertmanager never lists", gone: p1,
			listed: []store.Alert{podAlert("2", p2)},
			rules:  []store.Rule{activeRule(0, sets{p2}, sets{p3})}, want: 1,
		},
		{
			name: "Alertmanager restarted and lists none", gone: p1,
			rules: []store.Rule{activeRule(0, sets{p2}, nil)}, want: 0,
		},
		{
			name: "Alertmanager restarted and lists one of two", gone: p1,
			listed: []store.Alert{podAlert("2", p2)},
			rules:  []store.Rule{activeRule(0, sets{p2, p3}, nil)}, want: 0,
		},
		{
			name: "a label is rewritten on the way to Alertmanager", gone: podLabels("p1", "severity", "page"),
			listed: []store.Alert{podAlert("2", podLabels("p2", "severity", "page"))},
			rules:  []store.Rule{activeRule(0, sets{podLabels("p1", "severity", "critical"), podLabels("p2", "severity", "critical")}, nil)}, want: 0,
		},
		{
			// Without a firing one nothing shows that labels do not compare.
			name: "restarted with its evaluator, a label is rewritten", gone: podLabels("p1", "severity", "page"),
			rules: []store.Rule{activeRule(0, nil, sets{podLabels("p1", "severity", "critical")})}, want: 0,
		},
		{
			name: "restarted with the second evaluator, which rewrites a label", gone: podLabels("p1", "severity", "page"),
			listed: []store.Alert{podAlert("2", p2)},
			rules:  []store.Rule{activeRule(0, sets{p2}, nil), activeRule(1, nil, sets{podLabels("p1", "severity", "critical")})}, want: 0,
		},
		{name: "only another one pending", gone: p1, rules: []store.Rule{activeRule(0, nil, sets{p2})}, want: 0},
		{name: "idle, last evaluation failed", gone: p1, rules: []store.Rule{failed(activeRule(0, nil, nil))}, want: 0},
		{
			name: "active, last evaluation failed", gone: p1,
			listed: []store.Alert{podAlert("2", p2)},
			rules:  []store.Rule{failed(activeRule(0, sets{p2}, nil))}, want: 0,
		},
		{
			name: "last evaluation failed in the second origin", gone: p1,
			rules: []store.Rule{activeRule(0, nil, nil), failed(activeRule(1, nil, nil))}, want: 0,
		},
		{
			name: "200 active", gone: p1,
			listed: []store.Alert{podAlert("2", p2)},
			rules:  []store.Rule{activeRule(0, sets{p2}, others(199))}, want: 1,
		},
		{
			name: "201 active, one of them not stored", gone: p1,
			listed: []store.Alert{podAlert("2", p2)},
			rules:  []store.Rule{activeRule(0, sets{p2}, others(200))}, want: 0,
		},
		{
			name: "firing_count unknown", gone: p1,
			listed: []store.Alert{podAlert("2", p2)},
			rules:  []store.Rule{activeRule(0, sets{p2}, nil)}, sql: "UPDATE rules SET firing_count = NULL", want: 0,
		},
		{
			name: "firing_count unknown in the second origin", gone: p1,
			listed: []store.Alert{podAlert("2", p2), podAlert("3", p3)},
			rules:  []store.Rule{activeRule(0, sets{p2}, nil), activeRule(1, sets{p3}, nil)},
			sql:    "UPDATE rules SET firing_count = NULL WHERE origin = 1", want: 0,
		},
		{
			name: "active in two origins", gone: p1,
			listed: []store.Alert{podAlert("2", p2), podAlert("3", p3)},
			rules:  []store.Rule{activeRule(0, sets{p2}, nil), activeRule(1, sets{p3}, nil)}, want: 1,
		},
		{
			name: "pending in the second origin", gone: p1,
			listed: []store.Alert{podAlert("2", p2), podAlert("3", p3)},
			rules:  []store.Rule{activeRule(0, sets{p2}, nil), activeRule(1, sets{p3}, sets{p1})}, want: 0,
		},
		{
			name: "the second origin fires one that is not listed", gone: p1,
			listed: []store.Alert{podAlert("2", p2)},
			rules:  []store.Rule{activeRule(0, sets{p2}, nil), activeRule(1, sets{p3}, nil)}, want: 0,
		},
		{
			name: "201 active in the second origin", gone: p1,
			listed: []store.Alert{podAlert("2", p2), podAlert("3", p3)},
			rules:  []store.Rule{activeRule(0, sets{p2}, nil), activeRule(1, sets{p3}, others(200))}, want: 0,
		},
		{
			name: "sibling listed by another source only", gone: p1,
			listed: []store.Alert{inSource("other", "prod-1", podAlert("2", p2))},
			rules:  []store.Rule{activeRule(0, sets{p2}, nil)}, want: 0,
		},
		{
			name: "sibling listed in another cluster only", gone: p1,
			listed: []store.Alert{inSource("src", "prod-2", podAlert("2", p2))},
			rules:  []store.Rule{activeRule(0, sets{p2}, nil)}, want: 0,
		},
		{
			name: "sibling listed by an earlier poll only", gone: p1,
			listed: []store.Alert{podAlert("2", p2)},
			rules:  []store.Rule{activeRule(0, sets{p2}, nil)},
			sql:    "UPDATE alerts SET last_seen_at = last_seen_at - interval '1 minute' WHERE fingerprint = '2'", want: 0,
		},
		{
			name: "sibling resolved since the poll", gone: p1,
			listed: []store.Alert{podAlert("2", p2)},
			rules:  []store.Rule{activeRule(0, sets{p2}, nil)},
			sql:    "UPDATE alerts SET status = 'resolved', ends_at = last_seen_at WHERE fingerprint = '2'", want: 0,
		},
		{
			name: "labels of the alert trimmed, still firing", gone: podLabels("p1", store.TrimmedLabel, "true"),
			listed: []store.Alert{podAlert("2", p2)},
			rules:  []store.Rule{activeRule(0, sets{podLabels("p1", "long", long), p2}, nil)}, want: 0,
		},
		{
			name: "labels of a listed sibling trimmed", gone: p1,
			listed: []store.Alert{podAlert("2", podLabels("p2", store.TrimmedLabel, "true"))},
			rules:  []store.Rule{activeRule(0, sets{podLabels("p2", "long", long)}, nil)}, want: 0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := storetest.New(t)
			ctx := context.Background()
			for _, a := range tt.listed {
				upsert(t, s, a, web)
			}
			sqlExec(t, s, "UPDATE alerts SET last_seen_at=$1", pollStart)
			id := upsert(t, s, podAlert("1", tt.gone), web).ID
			sqlExec(t, s, "UPDATE alerts SET last_seen_at=$1 WHERE id=$2", pollStart.Add(-time.Minute), id)
			for _, r := range tt.rules {
				o := store.RuleOrigin{Cluster: r.Cluster, Origin: r.Origin}
				if err := s.ReplaceRules(ctx, o, pollStart.Add(-10*time.Second), []store.Rule{r}); err != nil {
					t.Fatalf("ReplaceRules() = %v", err)
				}
			}
			if tt.sql != "" {
				sqlExec(t, s, tt.sql)
			}

			n, err := s.ResolveByRules(ctx, "src", pollStart)
			if err != nil {
				t.Fatalf("ResolveByRules() = %v", err)
			}
			if n != tt.want {
				t.Errorf("ResolveByRules() = %d rows, want %d", n, tt.want)
			}
			if got, closed := get(t, s, id), tt.want == 1; (got.ResolvedBy == "rules") != closed {
				t.Errorf("row = %s/%s, want closed by rules = %v", got.Status, got.ResolvedBy, closed)
			}
		})
	}
}

// Rules of one name tell nothing about those of another name or cluster.
func TestResolveByRulesJudgesEachNameByItself(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	alert := func(cluster, name string) store.Alert {
		a := podAlert(cluster+name, map[string]string{"alertname": name})
		a.Cluster, a.Alertname = cluster, name
		return a
	}
	for _, a := range []store.Alert{alert("prod-1", "Down"), alert("prod-1", "Slow"), alert("prod-2", "Down")} {
		upsert(t, s, a, web)
	}
	for _, r := range []struct {
		cluster string
		rules   []store.Rule
	}{
		{"prod-1", []store.Rule{activeRule(0, nil, nil), {Name: "Slow", LastEvaluation: t0, ActiveCount: 1, FiringCount: 1, Active: []map[string]string{{"alertname": "Slow"}}}}},
		{"prod-2", []store.Rule{activeRule(0, []map[string]string{podLabels("p2")}, nil)}},
	} {
		if err := s.ReplaceRules(ctx, store.RuleOrigin{Cluster: r.cluster}, dbNow(t, s), r.rules); err != nil {
			t.Fatalf("ReplaceRules() = %v", err)
		}
	}
	if n, err := s.ResolveByRules(ctx, "src", dbNow(t, s)); err != nil || n != 1 {
		t.Errorf("ResolveByRules() = %d, %v, want 1 row", n, err)
	}
	if n := count(t, s, "fingerprint = 'prod-1Down' AND resolved_by = 'rules'"); n != 1 {
		t.Errorf("closed alerts of the idle rule = %d, want 1", n)
	}
}

func TestResolveByRulesMoreThanOneBatch(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	batch := make([]store.Alert, 250)
	for i := range batch {
		batch[i] = podAlert(fmt.Sprintf("%016x", i), podLabels(fmt.Sprintf("p%d", i)))
	}
	if _, err := s.UpsertAlerts(ctx, batch, web); err != nil {
		t.Fatalf("UpsertAlerts() = %v", err)
	}
	if err := s.ReplaceRules(ctx, store.RuleOrigin{Cluster: "prod-1"}, dbNow(t, s), []store.Rule{activeRule(0, nil, nil)}); err != nil {
		t.Fatalf("ReplaceRules() = %v", err)
	}
	pollStart := dbNow(t, s)
	var n int64
	if held := heldLocks(t, s, batch[150].Fingerprint, func() (err error) {
		n, err = s.ResolveByRules(ctx, "src", pollStart)
		return err
	}); held > 100 {
		t.Errorf("ResolveByRules held %d advisory locks, want at most 100", held)
	}
	if n != 250 {
		t.Errorf("ResolveByRules() = %d rows, want 250", n)
	}
}

// Concurrent resolvers and upserts lock alerts in one order, the byte order
// of the fingerprints, or they deadlock. The names sort the other way.
func TestResolveByRulesClosesInByteOrder(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	want := []string{"a-b", "a-c", "aa", "ab", "b-a", "ba"}
	var rules []store.Rule
	for i, fp := range want {
		a := podAlert(fp, map[string]string{"alertname": fmt.Sprintf("Down%d", len(want)-i)})
		upsert(t, s, a, web)
		r := activeRule(0, nil, nil)
		r.Name = a.Labels["alertname"]
		rules = append(rules, r)
	}
	if err := s.ReplaceRules(ctx, store.RuleOrigin{Cluster: "prod-1"}, dbNow(t, s), rules); err != nil {
		t.Fatalf("ReplaceRules() = %v", err)
	}
	if n, err := s.ResolveByRules(ctx, "src", dbNow(t, s)); err != nil || int(n) != len(want) {
		t.Fatalf("ResolveByRules() = %d, %v, want %d rows", n, err, len(want))
	}
	if diff := cmp.Diff(want, queryText(t, s, "SELECT fingerprint FROM alerts ORDER BY updated_at")); diff != "" {
		t.Errorf("order of closing mismatch (-want +got):\n%s", diff)
	}
}

func TestResolveByRulesSkipsRowChangedAfterCandidate(t *testing.T) {
	for _, tt := range []struct {
		name, change   string
		wantStatus     store.Status
		wantResolvedBy string
	}{
		{"refreshed", "UPDATE alerts SET last_seen_at = clock_timestamp() WHERE status = 'firing'", store.StatusFiring, ""},
		{"resolved by the webhook", "UPDATE alerts SET status = 'resolved', ends_at = last_seen_at, resolved_by = 'am' WHERE status = 'firing'", store.StatusResolved, "am"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := storetest.New(t)
			ctx := context.Background()
			alert := downAlert("src")
			earlier := alert
			earlier.Status, earlier.StartsAt, earlier.EndsAt = store.StatusResolved, t0.Add(-2*time.Hour), t0.Add(-time.Hour)
			earlierID := upsert(t, s, earlier, web).ID
			id := upsert(t, s, alert, web).ID
			sqlExec(t, s, "UPDATE alerts SET last_seen_at = now() - interval '1 hour'")
			insertRules(t, s, []ruleRow{{"prod-1", 0, "Down", 0, true}},
				[]ruleOriginRow{{"prod-1", 0, new(time.Now().Add(time.Hour)), nil}})
			pollStart := dbNow(t, s)

			// The change comes after the alert was chosen, before it is closed.
			hold := dial(t, s)
			tx, err := hold.Begin(ctx)
			if err != nil {
				t.Fatalf("Begin() = %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('src/' || $1, 0))`, alert.Fingerprint); err != nil {
				t.Fatalf("locking: %v", err)
			}
			type result struct {
				n   int64
				err error
			}
			done := make(chan result, 1)
			go func() {
				n, err := s.ResolveByRules(ctx, "src", pollStart)
				done <- result{n, err}
			}()
			mon := dial(t, s)
			eventually(t, "the resolve to wait for the alert", func() bool {
				_, ok := blocked(t, mon, int64(hold.PgConn().PID()))
				return ok
			})
			if _, err := tx.Exec(ctx, tt.change); err != nil {
				t.Fatalf("changing: %v", err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("Commit() = %v", err)
			}
			if got := <-done; got.err != nil || got.n != 0 {
				t.Errorf("ResolveByRules() = %d, %v, want 0 rows", got.n, got.err)
			}
			if g := get(t, s, id); g.Status != tt.wantStatus || g.ResolvedBy != tt.wantResolvedBy {
				t.Errorf("row = %s/%s, want %s/%s", g.Status, g.ResolvedBy, tt.wantStatus, tt.wantResolvedBy)
			}
			if g := get(t, s, earlierID); g.ResolvedBy != "am" {
				t.Errorf("earlier episode resolved_by = %q, want am", g.ResolvedBy)
			}
		})
	}
}

func TestResolveRemovedSources(t *testing.T) {
	s := storetest.New(t)
	keep := upsert(t, s, firing("aaaaaaaaaaaaaaa1", t0), web)
	gone := firing("aaaaaaaaaaaaaaa2", t0)
	gone.Source = "old"
	goneRes := upsert(t, s, gone, web)
	n, err := s.ResolveRemovedSources(context.Background(), []string{"src"}, time.Now().Add(time.Minute))
	if err != nil {
		t.Fatalf("ResolveRemovedSources() = %v", err)
	}
	if n != 1 {
		t.Errorf("ResolveRemovedSources() = %d rows, want 1", n)
	}
	if g := get(t, s, keep.ID); g.Status != store.StatusFiring {
		t.Errorf("kept status = %s, want firing", g.Status)
	}
	g := get(t, s, goneRes.ID)
	if g.Status != store.StatusResolved || g.ResolvedBy != "source_removed" || g.EndsAt.IsZero() {
		t.Errorf("removed row = %s/%s ends %v, want resolved/source_removed/set", g.Status, g.ResolvedBy, g.EndsAt)
	}
}

func TestResolveStaleMoreThanOneBatch(t *testing.T) {
	s := storetest.New(t)
	const n = 1250
	var batch []store.Alert
	for i := range n {
		batch = append(batch, firing(fmt.Sprintf("%016x", i), t0))
	}
	if _, err := s.UpsertAlerts(context.Background(), batch[:500], web); err != nil {
		t.Fatalf("UpsertAlerts() = %v", err)
	}
	if _, err := s.UpsertAlerts(context.Background(), batch[500:1000], web); err != nil {
		t.Fatalf("UpsertAlerts() = %v", err)
	}
	if _, err := s.UpsertAlerts(context.Background(), batch[1000:], web); err != nil {
		t.Fatalf("UpsertAlerts() = %v", err)
	}
	sqlExec(t, s, "UPDATE alerts SET last_seen_at = now() - interval '1 hour'")
	got, err := s.ResolveStale(context.Background(), "src", time.Now().Add(-time.Minute))
	if err != nil {
		t.Fatalf("ResolveStale() = %v", err)
	}
	if got != n {
		t.Errorf("ResolveStale() = %d, want %d", got, n)
	}
	if left := count(t, s, "status='firing'"); left != 0 {
		t.Errorf("firing rows left = %d, want 0", left)
	}
	gone, err := s.ResolveRemovedSources(context.Background(), []string{"other"}, time.Now())
	if err != nil || gone != 0 {
		t.Errorf("ResolveRemovedSources() = %d, %v, want 0, nil", gone, err)
	}
}

func TestAlertsFilter(t *testing.T) {
	s := storetest.New(t)
	other := firing("o", t0)
	other.Source, other.Cluster, other.Alertname, other.App = "src2", "c2", "Disk", "db"
	for _, a := range []store.Alert{
		firing("old", t0.Add(-48*time.Hour)),                           // firing since before From
		resolved("gone", t0.Add(-48*time.Hour), t0.Add(-24*time.Hour)), // resolved before From
		other,
	} {
		upsert(t, s, a, web)
	}
	from, to := t0.Add(-time.Hour), t0.Add(time.Hour)
	checkFilters(t, s, []filterCase{
		{"all", store.Filter{}, []string{"gone", "o", "old"}},
		{"source", store.Filter{Source: "src2"}, []string{"o"}},
		{"cluster", store.Filter{Cluster: "c1"}, []string{"gone", "old"}},
		{"status", store.Filter{Status: store.StatusResolved}, []string{"gone"}},
		{"firing", store.Filter{Status: store.StatusFiring}, []string{"o", "old"}},
		{"alertname", store.Filter{Alertname: "Disk"}, []string{"o"}},
		{"app", store.Filter{App: "db"}, []string{"o"}},
		{"active window", store.Filter{From: from, To: to}, []string{"o", "old"}},
		{"started window", store.Filter{StartedFrom: from, StartedTo: to}, []string{"o"}},
		{"fingerprint", store.Filter{Fingerprint: "o"}, []string{"o"}},
	})
}

// With no time parameter the feed lists every alert, also a firing one that
// starts ahead of alertdesk's clock and one that ended long ago; an explicit
// to still bounds the firing ones.
func TestFeedDefaultShowsEveryAlert(t *testing.T) {
	s := storetest.New(t)
	now := time.Now()
	for _, a := range []store.Alert{
		firing("ahead", now.Add(5*time.Minute)),
		firing("behind", now.Add(-time.Minute)),
		resolved("recent", now.Add(-2*time.Hour), now.Add(-time.Hour)),
		resolved("old", now.Add(-48*time.Hour), now.Add(-25*time.Hour)),
	} {
		upsert(t, s, a, web)
	}
	mux := http.NewServeMux()
	api.Register(mux, &config.Config{SeverityOrder: []string{"critical"}}, s, api.Deps{})
	for _, tc := range []struct {
		query string
		want  []string
	}{
		{query: "", want: []string{"ahead", "behind", "old", "recent"}},
		// No from: every row that started by to, so neither firing alert.
		{query: "?to=" + now.Add(-10*time.Minute).UTC().Format(time.RFC3339), want: []string{"old", "recent"}},
	} {
		target := "/api/v1/alerts" + tc.query
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", target, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s = %d %s, want 200", target, w.Code, w.Body)
		}
		var page store.Page
		if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
			t.Fatalf("decoding GET %s: %v", target, err)
		}
		var got []string
		for _, a := range page.Items {
			got = append(got, a.Fingerprint)
		}
		slices.Sort(got)
		if diff := cmp.Diff(tc.want, got); diff != "" {
			t.Errorf("GET %s fingerprints mismatch (-want +got):\n%s", target, diff)
		}
	}
}

// fingerprints returns the sorted fingerprints of the first page of Alerts(f).
func fingerprints(t *testing.T, s *store.Store, f store.Filter) []string {
	t.Helper()
	p, err := s.Alerts(context.Background(), f)
	if err != nil {
		t.Fatalf("Alerts(%+v) = %v", f, err)
	}
	var out []string
	for _, a := range p.Items {
		out = append(out, a.Fingerprint)
	}
	slices.Sort(out)
	return out
}

// filterCase is one Alerts filter and the fingerprints it should return.
type filterCase struct {
	name string
	f    store.Filter
	want []string
}

func checkFilters(t *testing.T, s *store.Store, tests []filterCase) {
	t.Helper()
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if diff := cmp.Diff(tc.want, fingerprints(t, s, tc.f)); diff != "" {
				t.Errorf("Alerts() fingerprints mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestAlertsSeverityBuckets(t *testing.T) {
	s := storetest.New(t)
	for fp, sev := range map[string]string{"crit": "critical", "warn": "warning", "empty": "", "typo": "warninig"} {
		a := firing(fp, t0)
		a.Severity = sev
		upsert(t, s, a, web)
	}
	known := []string{"critical", "warning", "info"}
	checkFilters(t, s, []filterCase{
		{"unknown", store.Filter{Severities: []string{"?"}, KnownSeverities: known}, []string{"empty", "typo"}},
		{"critical and unknown", store.Filter{Severities: []string{"critical", "?"}, KnownSeverities: known}, []string{"crit", "empty", "typo"}},
		{"warning", store.Filter{Severities: []string{"warning"}, KnownSeverities: known}, []string{"warn"}},
		{"no known severities", store.Filter{Severities: []string{"?"}}, []string{"crit", "empty", "typo", "warn"}},
	})
}

func TestAlertsNodeAndLabels(t *testing.T) {
	s := storetest.New(t)
	for _, r := range []struct {
		fp, node string
		labels   map[string]string
	}{
		{"a", "worker-1", map[string]string{"namespace": "shop", "pod": "api-1"}},
		{"b", "worker-2", map[string]string{"namespace": "shop", "pod": "api-2"}},
		{"c", "", map[string]string{"namespace": "prod-1", "pod": "api-1"}},
	} {
		a := firing(r.fp, t0)
		a.Node, a.Labels = r.node, r.labels
		upsert(t, s, a, web)
	}
	checkFilters(t, s, []filterCase{
		{"node", store.Filter{Node: "worker-1"}, []string{"a"}},
		{"both labels", store.Filter{Labels: map[string]string{"namespace": "shop", "pod": "api-1"}}, []string{"a"}},
		{"one label", store.Filter{Labels: map[string]string{"namespace": "shop"}}, []string{"a", "b"}},
	})
}

func TestAlertsQueryEscapesLike(t *testing.T) {
	s := storetest.New(t)
	for _, r := range []struct {
		fp, alertname, app, node, summary string
		labels                            map[string]string
	}{
		{fp: "http", alertname: "Http5xx"},
		{fp: "pct", summary: "50%_err rate"},
		{fp: "pctdecoy", summary: "50 x_err"}, // matches 50%_err if % were a wildcard
		{fp: "usdecoy", summary: "50%-err"},   // matches 50%_err if _ were a wildcard
		{fp: "bs", alertname: `Disk\Full`},
		{fp: "nobs", alertname: "DiskFull"}, // matches k\F if \ were not escaped
		{fp: "app", app: "checkout-zz"},
		{fp: "node", node: "worker-zz9"},
		{fp: "label", labels: map[string]string{"team": "zzlabel"}},
	} {
		a := firing(r.fp, t0)
		if r.alertname != "" {
			a.Alertname = r.alertname
		}
		if r.summary != "" {
			a.Annotations = map[string]string{"summary": r.summary}
		}
		if r.labels != nil {
			a.Labels = r.labels
		}
		if r.app != "" {
			a.App = r.app
		}
		a.Node = r.node
		upsert(t, s, a, web)
	}
	checkFilters(t, s, []filterCase{
		{"percent and underscore in annotations", store.Filter{Query: "50%_err"}, []string{"pct"}},
		{"alertname any case", store.Filter{Query: "5XX"}, []string{"http"}},
		{"backslash", store.Filter{Query: `k\F`}, []string{"bs"}},
		{"app", store.Filter{Query: "Checkout"}, []string{"app"}},
		{"node", store.Filter{Query: "worker-zz"}, []string{"node"}},
		{"labels", store.Filter{Query: "zzlabel"}, []string{"label"}},
	})
}

func TestAlertsHidesInhibited(t *testing.T) {
	s := storetest.New(t)
	poll := store.UpsertOptions{Origin: store.OriginPoll, PollStart: t0}
	inhibited := func(fp string) store.Alert {
		a := firing(fp, t0)
		a.State, a.InhibitedBy = "suppressed", []string{"x"}
		return a
	}
	upsert(t, s, inhibited("inh"), poll)
	silenced := firing("sil", t0)
	silenced.State, silenced.SilencedBy = "suppressed", []string{"s1"}
	upsert(t, s, silenced, poll)
	upsert(t, s, firing("act", t0), web)
	pollResolve(t, s, upsert(t, s, inhibited("rinh"), poll).ID) // resolved while inhibited
	checkFilters(t, s, []filterCase{
		{"default", store.Filter{}, []string{"act", "rinh", "sil"}},
		{"include", store.Filter{IncludeInhibited: true}, []string{"act", "inh", "rinh", "sil"}},
	})
}

func TestAlertsHideSilenced(t *testing.T) {
	s := storetest.New(t)
	poll := store.UpsertOptions{Origin: store.OriginPoll, PollStart: t0}
	silenced := func(fp string) store.Alert {
		a := firing(fp, t0)
		a.State, a.SilencedBy = "suppressed", []string{"s1"}
		return a
	}
	upsert(t, s, silenced("sil"), poll)
	upsert(t, s, firing("act", t0), web)
	pollResolve(t, s, upsert(t, s, silenced("rsil"), poll).ID) // resolved while silenced
	for _, tc := range []struct {
		name       string
		f          store.Filter
		want       []string
		wantHidden int
	}{
		{"hide", store.Filter{HideSilenced: true}, []string{"act", "rsil"}, 1},
		{"show", store.Filter{}, []string{"act", "rsil", "sil"}, 0},
		{"hide resolved only", store.Filter{HideSilenced: true, Status: store.StatusResolved}, []string{"rsil"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := s.Alerts(context.Background(), tc.f)
			if err != nil {
				t.Fatalf("Alerts() = %v", err)
			}
			if diff := cmp.Diff(tc.want, fingerprints(t, s, tc.f)); diff != "" {
				t.Errorf("Alerts() fingerprints mismatch (-want +got):\n%s", diff)
			}
			if p.SilencedHidden != tc.wantHidden {
				t.Errorf("Alerts().SilencedHidden = %d, want %d", p.SilencedHidden, tc.wantHidden)
			}
		})
	}
}

// TestMutedAlerts checks that the feed of a silence lists the alerts it is
// counted for: whatever else suppresses them and however old they are.
func TestMutedAlerts(t *testing.T) {
	const s1, s2 = "11111111-2222-3333-4444-555555555555", "66666666-2222-3333-4444-555555555555"
	s := storetest.New(t)
	poll := store.UpsertOptions{Origin: store.OriginPoll, PollStart: t0}
	silenced := func(fp string, by ...string) store.Alert {
		a := firing(fp, t0) // long ago
		a.State, a.SilencedBy = "suppressed", by
		return a
	}
	inhibited := silenced("one", s1)
	inhibited.InhibitedBy = []string{"x"}
	other := silenced("other", s1)
	other.Source = "src-2"
	for _, a := range []store.Alert{inhibited, silenced("both", s1, s2), silenced("two", s2), other, firing("loud", t0)} {
		upsert(t, s, a, poll)
	}
	pollResolve(t, s, upsert(t, s, silenced("gone", s1), poll).ID)

	got, err := s.MutedCounts(context.Background())
	if err != nil {
		t.Fatalf("MutedCounts() = %v", err)
	}
	want := []store.MutedCount{
		{Source: "src", SilencedBy: []string{s1}, N: 1},
		{Source: "src", SilencedBy: []string{s1, s2}, N: 1},
		{Source: "src", SilencedBy: []string{s2}, N: 1},
		{Source: "src-2", SilencedBy: []string{s1}, N: 1},
	}
	sorted := cmpopts.SortSlices(func(x, y store.MutedCount) bool { return fmt.Sprint(x) < fmt.Sprint(y) })
	if diff := cmp.Diff(want, got, sorted); diff != "" {
		t.Errorf("MutedCounts() mismatch (-want +got):\n%s", diff)
	}

	mux := http.NewServeMux()
	api.Register(mux, &config.Config{}, s, api.Deps{})
	for query, want := range map[string][]string{
		"source=src&silence=" + s1:                    {"both", "one"},
		"source=src&silence=" + s1 + "&silence=" + s2: {"both", "one", "two"},
		"silence=" + s1 + "&status=resolved":          nil,
	} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/alerts?"+query, nil))
		var page store.Page
		if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || w.Code != http.StatusOK {
			t.Fatalf("GET ?%s = %d %s", query, w.Code, w.Body)
		}
		var got []string
		for _, a := range page.Items {
			got = append(got, a.Fingerprint)
		}
		slices.Sort(got)
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("GET ?%s fingerprints mismatch (-want +got):\n%s", query, diff)
		}
	}
}

// The totals are of every alert the filter matches, not of the page: past the
// cap on firing rows and past the page of resolved ones.
func TestAlertsTotals(t *testing.T) {
	s := storetest.New(t)
	t.Cleanup(store.SetFiringCap(2))
	poll := store.UpsertOptions{Origin: store.OriginPoll, PollStart: t0}
	suppressed := func(fp string, by ...string) store.Alert {
		a := firing(fp, t0)
		a.State, a.SilencedBy, a.InhibitedBy = "suppressed", by, []string{"x"}
		return a
	}
	for _, a := range []store.Alert{firing("f1", t0), firing("f2", t0), firing("f3", t0), suppressed("sil", "s1"), suppressed("inh")} {
		upsert(t, s, a, poll)
	}
	db := firing("db", t0)
	db.App = "db"
	for _, a := range []store.Alert{firing("r1", t0), firing("r2", t0), suppressed("rsil", "s1"), suppressed("rinh"), db} {
		pollResolve(t, s, upsert(t, s, a, poll).ID)
	}
	for _, tc := range []struct {
		name                     string
		f                        store.Filter
		wantFiring, wantResolved int
	}{
		{"feed", store.Filter{HideSilenced: true}, 3, 5},
		{"a page of 2", store.Filter{HideSilenced: true, Limit: 2}, 3, 5},
		{"silenced and inhibited too", store.Filter{IncludeInhibited: true, Limit: 2}, 5, 5},
		{"app", store.Filter{HideSilenced: true, App: "web", Limit: 2}, 3, 4},
		{"firing", store.Filter{HideSilenced: true, Status: store.StatusFiring}, 3, 0},
		{"resolved", store.Filter{HideSilenced: true, Status: store.StatusResolved, Limit: 2}, 0, 5},
		{"none", store.Filter{App: "no"}, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := s.Alerts(context.Background(), tc.f)
			if err != nil {
				t.Fatalf("Alerts() = %v", err)
			}
			if p.Firing != tc.wantFiring || p.Resolved != tc.wantResolved {
				t.Errorf("Alerts() firing, resolved = %d, %d, want %d, %d", p.Firing, p.Resolved, tc.wantFiring, tc.wantResolved)
			}
			if p.NextCursor == "" {
				return
			}
			tc.f.Cursor = p.NextCursor
			if p, err = s.Alerts(context.Background(), tc.f); err != nil {
				t.Fatalf("Alerts() of the next page = %v", err)
			}
			if p.Firing != 0 || p.Resolved != 0 {
				t.Errorf("Alerts() of the next page: firing, resolved = %d, %d, want 0, 0", p.Firing, p.Resolved)
			}
		})
	}
}

func TestAlertsSilencedHiddenFollowsFilter(t *testing.T) {
	s := storetest.New(t)
	poll := store.UpsertOptions{Origin: store.OriginPoll, PollStart: t0}
	for fp, app := range map[string]string{"web1": "web", "db1": "db"} {
		a := firing(fp, t0)
		a.App, a.State, a.SilencedBy = app, "suppressed", []string{"s1"}
		upsert(t, s, a, poll)
	}
	p, err := s.Alerts(context.Background(), store.Filter{HideSilenced: true, App: "db"})
	if err != nil {
		t.Fatalf("Alerts(app db) = %v", err)
	}
	if len(p.Items) != 0 || p.SilencedHidden != 1 {
		t.Errorf("Alerts(app db) = %d items, SilencedHidden %d; want 0, 1", len(p.Items), p.SilencedHidden)
	}
}

func TestAlertsTruncated(t *testing.T) {
	s := storetest.New(t)
	t.Cleanup(store.SetFiringCap(2))
	ctx := context.Background()
	upsert(t, s, firing("f1", t0), web)
	upsert(t, s, firing("f2", t0.Add(time.Minute)), web)
	upsert(t, s, resolved("r1", t0, t0.Add(time.Second)), web)
	p, err := s.Alerts(ctx, store.Filter{})
	if err != nil {
		t.Fatalf("Alerts() = %v", err)
	}
	if p.Truncated || len(p.Items) != 3 {
		t.Errorf("at the cap: Truncated = %v, %d items; want false, 3", p.Truncated, len(p.Items))
	}
	upsert(t, s, firing("f3", t0.Add(2*time.Minute)), web)
	if p, err = s.Alerts(ctx, store.Filter{}); err != nil {
		t.Fatalf("Alerts() = %v", err)
	}
	var got []string
	for _, a := range p.Items {
		got = append(got, a.Fingerprint)
	}
	if want := []string{"f3", "f2", "r1"}; !p.Truncated || !slices.Equal(got, want) {
		t.Errorf("over the cap: Truncated = %v, items %v; want true, %v", p.Truncated, got, want)
	}
}

func TestFiringCounts(t *testing.T) {
	s := storetest.New(t)
	poll := store.UpsertOptions{Origin: store.OriginPoll, PollStart: t0}
	for i := range 3 {
		upsert(t, s, firingIn("prod-1", fmt.Sprintf("c%d", i), "critical", t0), poll)
	}
	silenced := firingIn("prod-1", "w", "warning", t0)
	silenced.State, silenced.SilencedBy = "suppressed", []string{"s1"}
	upsert(t, s, silenced, poll)
	inhibited := firingIn("prod-2", "i", "critical", t0)
	inhibited.State, inhibited.InhibitedBy = "suppressed", []string{"fp"}
	upsert(t, s, inhibited, poll)
	gone := resolved("r", t0, t0.Add(time.Minute))
	gone.Cluster = "prod-2"
	upsert(t, s, gone, web)

	got, err := s.FiringCounts(context.Background())
	if err != nil {
		t.Fatalf("FiringCounts() = %v", err)
	}
	want := []store.FiringCount{
		{Cluster: "prod-1", Severity: "critical", N: 3},
		{Cluster: "prod-1", Severity: "warning", Silenced: true, N: 1},
		{Cluster: "prod-2", Severity: "critical", Inhibited: true, N: 1},
	}
	sorted := cmpopts.SortSlices(func(x, y store.FiringCount) bool { return x.Cluster+x.Severity < y.Cluster+y.Severity })
	if diff := cmp.Diff(want, got, sorted); diff != "" {
		t.Errorf("FiringCounts() mismatch (-want +got):\n%s", diff)
	}
}

// Silenced and inhibited alerts are only counted, never listed.
func TestDashboardAlertsSkipsSuppressed(t *testing.T) {
	s := storetest.New(t)
	poll := store.UpsertOptions{Origin: store.OriginPoll, PollStart: t0}
	for _, starts := range []time.Time{t0, t0.Add(-48 * time.Hour)} {
		fp := starts.Format("0102")
		upsert(t, s, firingIn("prod-1", "plain"+fp, "critical", starts), poll)
		silenced := firingIn("prod-1", "silenced"+fp, "critical", starts)
		silenced.State, silenced.SilencedBy = "suppressed", []string{"s1"}
		upsert(t, s, silenced, poll)
		inhibited := firingIn("prod-1", "inhibited"+fp, "critical", starts)
		inhibited.State, inhibited.InhibitedBy = "suppressed", []string{"fp"}
		upsert(t, s, inhibited, poll)
	}

	fresh, chronic, truncated, err := s.DashboardAlerts(context.Background(), []string{"critical"}, t0.Add(-24*time.Hour))
	if err != nil {
		t.Fatalf("DashboardAlerts() = %v", err)
	}
	var got []string
	for _, a := range append(fresh, chronic...) {
		got = append(got, a.Fingerprint)
	}
	if want := []string{"plain0101", "plain1230"}; !slices.Equal(got, want) || truncated {
		t.Errorf("DashboardAlerts() = %q, truncated %v; want %q, false", got, truncated, want)
	}
}

// dashboard serves GET /api/v1/dashboard from s for the clusters a and b,
// both freshly polled, and decodes the answer.
func dashboard(t *testing.T, s *store.Store) screens.Dashboard {
	t.Helper()
	cfg := &config.Config{
		PollInterval:  time.Minute,
		SeverityOrder: []string{"critical", "warning", "info"},
		Sources:       []config.Source{{Name: "a", Cluster: "a"}, {Name: "b", Cluster: "b"}},
	}
	for _, src := range []string{"a", "b"} {
		if err := s.RecordPoll(context.Background(), src, ""); err != nil {
			t.Fatalf("RecordPoll(%s) = %v", src, err)
		}
	}
	mux := http.NewServeMux()
	api.Register(mux, cfg, s, api.Deps{})
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/dashboard", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/dashboard = %d %s, want 200", w.Code, w.Body)
	}
	var d screens.Dashboard
	if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil {
		t.Fatalf("decoding the dashboard: %v", err)
	}
	return d
}

// firingIn is a firing alert of cluster c with its own app.
func firingIn(c, fp, severity string, starts time.Time) store.Alert {
	a := firing(fp, starts)
	a.Source, a.Cluster, a.App, a.Severity = c, c, fp, severity
	return a
}

// A storm in one cluster fills the row lists, yet every tile still counts
// all of its alerts and the chronic list keeps the other cluster's alert.
func TestDashboardStormKeepsOtherClusters(t *testing.T) {
	s := storetest.New(t)
	t.Cleanup(store.SetFiringCap(10))
	now := time.Now()
	for i := range 11 {
		upsert(t, s, firingIn("a", fmt.Sprintf("a%d", i), "critical", now.Add(-time.Duration(i+1)*time.Minute)), web)
	}
	upsert(t, s, firingIn("b", "b0", "critical", now.Add(-48*time.Hour)), web)

	d := dashboard(t, s)

	var got []string
	for _, c := range d.Clusters {
		got = append(got, fmt.Sprintf("%s %s %v", c.Name, c.State, c.Counts))
	}
	if want := []string{"a firing map[critical:11]", "b firing map[critical:1]"}; !slices.Equal(got, want) {
		t.Errorf("clusters = %q, want %q", got, want)
	}
	if len(d.Chronic) != 1 || d.Chronic[0].Cluster != "b" {
		t.Errorf("Chronic = %+v, want the row of b", d.Chronic)
	}
	if !d.Truncated {
		t.Error("Truncated = false, want true")
	}
}

// Over the cap, the row lists keep the most severe alerts, not the newest.
func TestDashboardListsMostSevereFirst(t *testing.T) {
	s := storetest.New(t)
	t.Cleanup(store.SetFiringCap(2))
	now := time.Now()
	for i, sev := range []string{"critical", "warning", "info"} {
		upsert(t, s, firingIn("a", sev, sev, now.Add(-time.Duration(3-i)*time.Minute)), web)
	}

	d := dashboard(t, s)

	var got []string
	for _, r := range append(d.Apps, d.Infra...) {
		got = append(got, r.Severity)
	}
	if want := []string{"critical", "warning"}; !slices.Equal(got, want) {
		t.Errorf("row severities = %q, want %q", got, want)
	}
	if !d.Truncated {
		t.Error("Truncated = false, want true")
	}
}

func TestAlertsFiringNeverTruncated(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	for i := range 3 {
		upsert(t, s, firing(fmt.Sprintf("f%d", i), t0.Add(-time.Duration(i)*time.Hour)), web)
	}
	for i := range 10 {
		st := t0.Add(-time.Duration(i) * time.Minute)
		upsert(t, s, resolved(fmt.Sprintf("r%d", i), st, st.Add(time.Second)), web)
	}
	p, err := s.Alerts(ctx, store.Filter{Limit: 2})
	if err != nil {
		t.Fatalf("Alerts() = %v", err)
	}
	var nf int
	for _, a := range p.Items {
		if a.Status == store.StatusFiring {
			nf++
		}
	}
	if len(p.Items) != 5 || nf != 3 || p.NextCursor == "" {
		t.Fatalf("first page: %d items, %d firing, cursor %q; want 5, 3, non-empty", len(p.Items), nf, p.NextCursor)
	}
	seen := map[int64]bool{}
	for _, a := range p.Items {
		seen[a.ID] = true
	}
	prev := p.Items[len(p.Items)-1].StartsAt
	for pages := 0; p.NextCursor != ""; pages++ {
		if pages > 10 {
			t.Fatal("paging does not terminate")
		}
		if p, err = s.Alerts(ctx, store.Filter{Limit: 2, Cursor: p.NextCursor}); err != nil {
			t.Fatalf("Alerts(cursor) = %v", err)
		}
		for _, a := range p.Items {
			if a.Status != store.StatusResolved || seen[a.ID] || a.StartsAt.After(prev) {
				t.Errorf("bad item on later page: %+v (seen=%v, prev=%v)", a, seen[a.ID], prev)
			}
			seen[a.ID], prev = true, a.StartsAt
		}
	}
	if len(seen) != 13 {
		t.Errorf("saw %d rows, want 13", len(seen))
	}
}

func TestAlertsBadCursor(t *testing.T) {
	s := storetest.New(t)
	for _, c := range []string{"!!!", "bm90LWEtY3Vyc29y", "YWJjOjE"} {
		if _, err := s.Alerts(context.Background(), store.Filter{Cursor: c}); !errors.Is(err, store.ErrBadCursor) {
			t.Errorf("Alerts(cursor %q) error = %v, want ErrBadCursor", c, err)
		}
	}
}

func TestDeleteResolvedBefore(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	upsert(t, s, resolved("oldres", t0.Add(-72*time.Hour), t0.Add(-48*time.Hour)), web)
	upsert(t, s, resolved("newres", t0.Add(-2*time.Hour), t0.Add(-time.Hour)), web)
	upsert(t, s, firing("oldfire", t0.Add(-72*time.Hour)), web)
	n, err := s.DeleteResolvedBefore(ctx, t0.Add(-24*time.Hour))
	if err != nil {
		t.Fatalf("DeleteResolvedBefore() = %v", err)
	}
	if n != 1 {
		t.Errorf("DeleteResolvedBefore() = %d, want 1", n)
	}
	p, err := s.Alerts(ctx, store.Filter{})
	if err != nil {
		t.Fatalf("Alerts() = %v", err)
	}
	var got []string
	for _, a := range p.Items {
		got = append(got, a.Fingerprint)
	}
	slices.Sort(got)
	if diff := cmp.Diff([]string{"newres", "oldfire"}, got); diff != "" {
		t.Errorf("remaining rows mismatch (-want +got):\n%s", diff)
	}
}

func TestDeleteResolvedBeforeMoreThanOneBatch(t *testing.T) {
	s := storetest.New(t)
	start := t0.Add(-72 * time.Hour)
	var batch []store.Alert
	for i := range 250 {
		batch = append(batch, resolved(fmt.Sprintf("%016x", i), start, start.Add(time.Hour)))
	}
	// A second old episode of one fingerprint: one pair, two rows.
	batch = append(batch, resolved(fmt.Sprintf("%016x", 7), start.Add(2*time.Hour), start.Add(3*time.Hour)))
	if _, err := s.UpsertAlerts(context.Background(), batch, web); err != nil {
		t.Fatalf("UpsertAlerts() = %v", err)
	}
	n, err := s.DeleteResolvedBefore(context.Background(), t0)
	if err != nil || n != 251 {
		t.Errorf("DeleteResolvedBefore() = %d, %v, want 251, nil", n, err)
	}
	if left := count(t, s, "true"); left != 0 {
		t.Errorf("rows left = %d, want 0", left)
	}
}

// An upsert chunk locks old resolved rows in fingerprint order. Retention
// deletes them, so it must take them in the same order, or the two deadlock.
func TestRetentionDoesNotDeadlockWithUpsert(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	start := t0.Add(-48 * time.Hour)
	r1 := resolved("aaaaaaaaaaaaaaaa", start, start.Add(2*time.Hour))
	r2 := resolved("bbbbbbbbbbbbbbbb", start, start.Add(time.Hour))
	upsert(t, s, r2, web) // scan and ends_at order r2, r1; upsert order r1, r2
	upsert(t, s, r1, web)

	// hold stops the upsert after it locked r1, before r2: at a new alert
	// between them, whose key hold has inserted and not committed.
	between := firing("aaaaaaaaaaaaaaab", t0)
	hold := dial(t, s)
	tx, err := hold.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin() = %v", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO alerts (source, cluster, fingerprint, status, starts_at, labels, annotations, snapshot_status)
		VALUES ($1, '', $2, 'firing', $3, '{}', '{}', 'ok')`, between.Source, between.Fingerprint, between.StartsAt); err != nil {
		t.Fatalf("inserting the alert between: %v", err)
	}
	uerr := make(chan error, 1)
	go func() {
		_, err := s.UpsertAlerts(ctx, []store.Alert{r1, between, r2}, web)
		uerr <- err
	}()
	mon := dial(t, s)
	var u int64
	eventually(t, "the upsert to wait between r1 and r2", func() bool {
		var ok bool
		u, ok = blocked(t, mon, int64(hold.PgConn().PID()))
		return ok
	})

	derr := make(chan error, 1)
	go func() {
		_, err := s.DeleteResolvedBefore(ctx, t0)
		derr <- err
	}()
	eventually(t, "retention to finish or wait for the upsert", func() bool {
		_, ok := blocked(t, mon, u)
		return ok || len(derr) == 1
	})
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("Rollback() = %v", err)
	}
	if err := <-uerr; err != nil {
		t.Errorf("UpsertAlerts() = %v, want nil", err)
	}
	if err := <-derr; err != nil {
		t.Errorf("DeleteResolvedBefore() = %v, want nil", err)
	}
	if n := count(t, s, "status='resolved'"); n != 0 {
		t.Errorf("resolved rows left = %d, want 0", n)
	}
}

// Upserts take the alerts' advisory locks in Go byte order. The resolvers
// must too: in a locale such as en_US "aa" sorts before "a-b", in bytes after,
// and the two orders deadlock.
func TestResolveDoesNotDeadlockWithUpsertAcrossCollations(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	if queryInt(t, s, `SELECT count(*) FROM (VALUES ('aa'), ('a-b')) v(x) WHERE x < 'a-b'`) == 0 {
		t.Skip("the database collation sorts like bytes here")
	}
	var batch []store.Alert // byte order a-b, a-c, aa
	for _, src := range []string{"a-b", "a-c", "aa"} {
		a := firing("aaaaaaaaaaaaaaaa", t0)
		a.Source = src
		upsert(t, s, a, web)
		batch = append(batch, a)
	}
	sqlExec(t, s, "UPDATE alerts SET last_seen_at = now() - interval '1 hour'")

	// hold stops the upsert after it locked a-b, before a-c.
	hold := dial(t, s)
	tx, err := hold.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin() = %v", err)
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1 || '/' || $2, 0))`, "a-c", batch[1].Fingerprint); err != nil {
		t.Fatalf("locking a-c: %v", err)
	}
	uerr := make(chan error, 1)
	go func() {
		_, err := s.UpsertAlerts(ctx, batch, web)
		uerr <- err
	}()
	mon := dial(t, s)
	var u int64
	eventually(t, "the upsert to wait for a-c", func() bool {
		var ok bool
		u, ok = blocked(t, mon, int64(hold.PgConn().PID()))
		return ok
	})

	// The removed sources are a-b and aa; a-c is kept.
	rerr := make(chan error, 1)
	go func() {
		_, err := s.ResolveRemovedSources(ctx, []string{"a-c"}, time.Now().Add(-time.Minute))
		rerr <- err
	}()
	eventually(t, "the resolve to finish or wait for the upsert", func() bool {
		_, ok := blocked(t, mon, u)
		return ok || len(rerr) == 1
	})
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("Rollback() = %v", err)
	}
	if err := <-uerr; err != nil {
		t.Errorf("UpsertAlerts() = %v, want nil", err)
	}
	if err := <-rerr; err != nil {
		t.Errorf("ResolveRemovedSources() = %v, want nil", err)
	}
}

func TestResolveRemovedSourcesSkipsRecentlySeen(t *testing.T) {
	s := storetest.New(t)
	a := firing("aaaaaaaaaaaaaaa3", t0)
	a.Source = "new"
	r := upsert(t, s, a, web)
	n, err := s.ResolveRemovedSources(context.Background(), []string{"src"}, time.Now().Add(-time.Minute))
	if err != nil || n != 0 {
		t.Fatalf("ResolveRemovedSources() = %d, %v, want 0, nil", n, err)
	}
	if g := get(t, s, r.ID); g.Status != store.StatusFiring {
		t.Errorf("recently seen row status = %s, want firing", g.Status)
	}
}

func TestUpsertMoreThanOneChunk(t *testing.T) {
	s := storetest.New(t)
	const n = 250 // three chunks
	var batch []store.Alert
	for i := range n {
		batch = append(batch, firing(fmt.Sprintf("%016x", n-i), t0))
	}
	res, err := s.UpsertAlerts(context.Background(), batch, web)
	if err != nil {
		t.Fatalf("UpsertAlerts() = %v", err)
	}
	if len(res) != n {
		t.Fatalf("UpsertAlerts() returned %d results, want %d", len(res), n)
	}
	for i := range batch {
		if g := get(t, s, res[i].ID); g.Fingerprint != batch[i].Fingerprint {
			t.Errorf("result %d fingerprint = %s, want %s", i, g.Fingerprint, batch[i].Fingerprint)
		}
	}
	if got := count(t, s, "true"); got != n {
		t.Errorf("rows = %d, want %d", got, n)
	}
}

// heldLocks runs f, which must block on the advisory lock of src/fp, and
// returns how many advisory locks f holds while it waits.
func heldLocks(t *testing.T, s *store.Store, fp string, f func() error) int {
	t.Helper()
	ctx := context.Background()
	hold := dial(t, s)
	tx, err := hold.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin() = %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('src/' || $1, 0))`, fp); err != nil {
		t.Fatalf("locking %s: %v", fp, err)
	}
	ferr := make(chan error, 1)
	go func() { ferr <- f() }()
	mon := dial(t, s)
	var pid int64
	eventually(t, "a wait for "+fp, func() bool {
		var ok bool
		pid, ok = blocked(t, mon, int64(hold.PgConn().PID()))
		return ok
	})
	var n int
	if err := mon.QueryRow(ctx, `SELECT count(*) FROM pg_locks WHERE pid=$1 AND locktype='advisory' AND granted`, pid).Scan(&n); err != nil {
		t.Fatalf("counting locks: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("Rollback() = %v", err)
	}
	if err := <-ferr; err != nil {
		t.Fatalf("blocked call = %v", err)
	}
	return n
}

// The lock table is shared by every connection of every replica, so one
// transaction holds at most 100 alert locks.
func TestBatchesHoldAtMost100Locks(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	batch := make([]store.Alert, 200)
	for i := range batch {
		batch[i] = firing(fmt.Sprintf("%016x", i), t0)
	}
	fp := batch[150].Fingerprint
	if n := heldLocks(t, s, fp, func() error {
		_, err := s.UpsertAlerts(ctx, batch, web)
		return err
	}); n > 100 {
		t.Errorf("UpsertAlerts held %d advisory locks, want at most 100", n)
	}
	sqlExec(t, s, "UPDATE alerts SET last_seen_at = now() - interval '1 hour'")
	if n := heldLocks(t, s, fp, func() error {
		_, err := s.ResolveStale(ctx, "src", time.Now().Add(-time.Minute))
		return err
	}); n > 100 {
		t.Errorf("ResolveStale held %d advisory locks, want at most 100", n)
	}
	if left := count(t, s, "status='firing'"); left != 0 {
		t.Errorf("firing rows left = %d, want 0", left)
	}
}

func TestResolvedCounts(t *testing.T) {
	s := storetest.New(t)
	for fp, r := range map[string]struct {
		severity string
		ends     time.Time // zero: still firing
	}{
		"crit1":    {"critical", t0.Add(time.Hour)},
		"crit2":    {"critical", t0.Add(2 * time.Hour)},
		"warn":     {"warning", t0.Add(30 * time.Minute)},
		"empty":    {"", t0.Add(time.Minute)},
		"before":   {"warning", t0.Add(-time.Hour)},
		"at since": {"info", t0},
		"firing":   {"critical", time.Time{}},
		"typo":     {"warninig", t0.Add(time.Minute)},
		"typo2":    {"warninig", t0.Add(2 * time.Minute)},
		"info":     {"info", t0.Add(3 * time.Hour)},
	} {
		a := resolved(fp, t0.Add(-2*time.Hour), r.ends)
		if r.ends.IsZero() {
			a = firing(fp, t0.Add(-2*time.Hour))
		}
		a.Severity = r.severity
		upsert(t, s, a, web)
	}
	got, err := s.ResolvedCounts(context.Background(), t0)
	if err != nil {
		t.Fatalf("ResolvedCounts() = %v", err)
	}
	want := map[string]int{"critical": 2, "warning": 1, "": 1, "warninig": 2, "info": 1}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("ResolvedCounts() mismatch (-want +got):\n%s", diff)
	}
}

func TestNoisy(t *testing.T) {
	s := storetest.New(t)
	var batch []store.Alert
	add := func(n int, cluster, namespace, app, alertname string, starts time.Time) {
		for i := range n {
			fp := fmt.Sprintf("%s-%s-%s-%s-%d-%d", cluster, namespace, app, alertname, starts.Unix(), i)
			a := firing(fp, starts)
			if i%2 == 1 { // status does not matter
				a = resolved(a.Fingerprint, starts, starts.Add(time.Minute))
			}
			a.Cluster, a.App, a.Alertname = cluster, app, alertname
			a.Labels = map[string]string{"namespace": namespace}
			batch = append(batch, a)
		}
	}
	add(14, "c1", "shop", "checkout", "HighErrorRate", t0.Add(time.Hour))
	add(5, "c1", "shop", "checkout", "HighErrorRate", t0.Add(-time.Hour)) // before since
	add(2, "c1", "shop", "batch", "JobFailed", t0.Add(time.Hour))
	add(4, "c2", "shop", "checkout", "HighErrorRate", t0.Add(time.Hour))
	// The same app name in another namespace is another app.
	add(3, "c1", "shop2", "checkout", "HighErrorRate", t0.Add(time.Hour))
	// An alertname row is one whatever the namespaces of its alerts.
	add(2, "c1", "kube-system", "", "NodeDown", t0.Add(time.Hour))
	add(1, "c1", "monitoring", "", "NodeDown", t0.Add(time.Hour))
	if _, err := s.UpsertAlerts(context.Background(), batch, web); err != nil {
		t.Fatalf("UpsertAlerts() = %v", err)
	}
	got, err := s.Noisy(context.Background(), t0, 5)
	if err != nil {
		t.Fatalf("Noisy() = %v", err)
	}
	want := []store.NoisyRow{
		{Cluster: "c1", Namespace: "shop", App: "checkout", Count: 14},
		{Cluster: "c2", Namespace: "shop", App: "checkout", Count: 4},
		{Cluster: "c1", Alertname: "NodeDown", Count: 3},
		{Cluster: "c1", Namespace: "shop2", App: "checkout", Count: 3},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Noisy(limit 5) mismatch (-want +got):\n%s", diff)
	}
	got, err = s.Noisy(context.Background(), t0, 1)
	if err != nil {
		t.Fatalf("Noisy() = %v", err)
	}
	if diff := cmp.Diff(want[:1], got); diff != "" {
		t.Errorf("Noisy(limit 1) mismatch (-want +got):\n%s", diff)
	}
}

func TestNearby(t *testing.T) {
	s := storetest.New(t)
	poll := store.UpsertOptions{Origin: store.OriginPoll, PollStart: t0}
	self := firing("self", t0)
	upsert(t, s, self, web)
	upsert(t, s, resolved("resolved", t0.Add(-10*time.Minute), t0.Add(-5*time.Minute)), web)
	suppressed := firing("suppressed", t0.Add(5*time.Minute))
	suppressed.State, suppressed.InhibitedBy = "suppressed", []string{"x"}
	upsert(t, s, suppressed, poll)
	upsert(t, s, firing("chronic", t0.Add(-2*time.Hour)), web)
	upsert(t, s, firing("late", t0.Add(16*time.Minute)), web)
	for fp, starts := range map[string]time.Time{"other": t0.Add(15 * time.Minute), "other-old": t0.Add(-time.Hour)} {
		a := firing(fp, starts)
		a.Cluster = "c2"
		upsert(t, s, a, web)
	}
	// Elsewhere a silenced alert counts, an inhibited one does not.
	for fp, by := range map[string][2][]string{"other-silenced": {{"s1"}, nil}, "other-inhibited": {nil, {"x"}}} {
		a := firing(fp, t0)
		a.Cluster, a.State, a.SilencedBy, a.InhibitedBy = "c2", "suppressed", by[0], by[1]
		upsert(t, s, a, poll)
	}
	ctx, from, to := context.Background(), t0.Add(-15*time.Minute), t0.Add(15*time.Minute)

	got, err := s.Nearby(ctx, self, from, to, 10)
	if err != nil {
		t.Fatalf("Nearby() = %v", err)
	}
	var fps []string
	for _, a := range got {
		fps = append(fps, a.Fingerprint)
	}
	if diff := cmp.Diff([]string{"resolved", "self", "suppressed"}, fps); diff != "" {
		t.Errorf("Nearby() fingerprints mismatch (-want +got):\n%s", diff)
	}
	if got, err := s.Nearby(ctx, self, from, to, 2); err != nil || len(got) != 2 || got[1].Fingerprint != "self" {
		t.Errorf("Nearby(limit 2) = %d rows, %v; want the 2 oldest", len(got), err)
	}
	// In c1 every state counts: self, resolved and suppressed.
	counts, err := s.StartedByCluster(ctx, "c1", from, to)
	if err != nil {
		t.Fatalf("StartedByCluster() = %v", err)
	}
	if diff := cmp.Diff(map[string]int{"c1": 3, "c2": 2}, counts); diff != "" {
		t.Errorf("StartedByCluster(c1) mismatch (-want +got):\n%s", diff)
	}
}

func TestNearbyInfo(t *testing.T) {
	s := storetest.New(t)
	add := func(fp, cluster, namespace, severity string, starts, ends time.Time) store.Alert {
		a := firing(fp, starts)
		if !ends.IsZero() {
			a = resolved(fp, starts, ends)
		}
		a.Cluster, a.Severity, a.Labels = cluster, severity, map[string]string{"alertname": "HighCPU", "namespace": namespace}
		upsert(t, s, a, web)
		return a
	}
	self := add("self", "c1", "shop", "critical", t0, time.Time{})
	add("info-active", "c1", "shop", "info", t0.Add(-2*time.Hour), time.Time{})
	add("info-ends-after", "c1", "shop", "info", t0.Add(-3*time.Hour), t0.Add(time.Minute))
	add("info-ends-at", "c1", "shop", "info", t0.Add(-4*time.Hour), t0)
	add("info-ended", "c1", "shop", "info", t0.Add(-3*time.Hour), t0.Add(-time.Minute))
	add("info-later", "c1", "shop", "info", t0.Add(time.Hour), time.Time{})
	add("info-other-namespace", "c1", "api", "info", t0.Add(-2*time.Hour), time.Time{})
	add("info-other-cluster", "c2", "shop", "info", t0.Add(-2*time.Hour), time.Time{})
	add("warning-active", "c1", "shop", "warning", t0.Add(-2*time.Hour), time.Time{})
	info := add("info-in-window", "c1", "shop", "info", t0.Add(time.Minute), time.Time{})
	ctx, from, to := context.Background(), t0.Add(-15*time.Minute), t0.Add(15*time.Minute)
	nearby := func(a store.Alert) []string {
		t.Helper()
		got, err := s.Nearby(ctx, a, from, to, 10)
		if err != nil {
			t.Fatalf("Nearby(%s) = %v", a.Fingerprint, err)
		}
		var fps []string
		for _, n := range got {
			fps = append(fps, n.Fingerprint)
		}
		return fps
	}

	// Info alerts of the namespace active at the alert's start, oldest first.
	want := []string{"info-ends-at", "info-ends-after", "info-active", "self", "info-in-window"}
	if diff := cmp.Diff(want, nearby(self)); diff != "" {
		t.Errorf("Nearby(critical in shop) mismatch (-want +got):\n%s", diff)
	}
	// An info alert, or one without a namespace, gets the window only.
	noNamespace := self
	noNamespace.Labels = map[string]string{}
	for _, a := range []store.Alert{info, noNamespace} {
		if diff := cmp.Diff([]string{"self", "info-in-window"}, nearby(a)); diff != "" {
			t.Errorf("Nearby(%s, labels %v) mismatch (-want +got):\n%s", a.Severity, a.Labels, diff)
		}
	}
}

func TestEarlier(t *testing.T) {
	s := storetest.New(t)
	add := func(fp, alertname, app, node string, startsAgo time.Duration) store.Alert {
		a := resolved(fp, t0.Add(-startsAgo), t0.Add(-startsAgo+time.Minute))
		a.Alertname, a.App, a.Node = alertname, app, node
		a.ID = upsert(t, s, a, web).ID
		return a
	}
	earlier := func(a store.Alert) []string {
		t.Helper()
		got, err := s.Earlier(context.Background(), a, 10)
		if err != nil {
			t.Fatalf("Earlier(%s) = %v", a.Fingerprint, err)
		}
		var fps []string
		for _, e := range got {
			fps = append(fps, e.Fingerprint)
		}
		return fps
	}
	// app match: any fingerprint of the app, newest first, not a later one.
	add("app-1", "HighCPU", "web", "", 3*time.Hour)
	add("app-2", "HighCPU", "web", "", 2*time.Hour)
	add("app-other-name", "Disk", "web", "", 2*time.Hour)
	add("app-other-app", "HighCPU", "db", "", 2*time.Hour)
	add("app-later", "HighCPU", "web", "", 0)
	self := add("app-self", "HighCPU", "web", "", time.Hour)
	if diff := cmp.Diff([]string{"app-2", "app-1"}, earlier(self)); diff != "" {
		t.Errorf("Earlier(app) mismatch (-want +got):\n%s", diff)
	}
	if got, err := s.Earlier(context.Background(), self, 1); err != nil || len(got) != 1 {
		t.Errorf("Earlier(limit 1) = %d rows, %v; want 1", len(got), err)
	}

	// node fallback: same node, whatever the fingerprint.
	add("node-1", "NodeDown", "", "worker-1", 2*time.Hour)
	add("node-other", "NodeDown", "", "worker-2", 2*time.Hour)
	self = add("node-self", "NodeDown", "", "worker-1", time.Hour)
	if diff := cmp.Diff([]string{"node-1"}, earlier(self)); diff != "" {
		t.Errorf("Earlier(node) mismatch (-want +got):\n%s", diff)
	}

	// fingerprint fallback: neither app nor node.
	add("fp", "Probe", "", "", 3*time.Hour)
	add("fp-other", "Probe", "", "", 2*time.Hour)
	self = firing("fp", t0)
	self.Alertname, self.App = "Probe", ""
	upsert(t, s, self, web)
	if diff := cmp.Diff([]string{"fp"}, earlier(self)); diff != "" {
		t.Errorf("Earlier(fingerprint) mismatch (-want +got):\n%s", diff)
	}
}

// The same app name in another namespace is another app: its alerts are
// neither listed nor counted as earlier ones.
func TestEarlierInNamespace(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	add := func(fp, namespace string, startsAgo time.Duration) store.Alert {
		a := resolved(fp, t0.Add(-startsAgo), t0.Add(-startsAgo+time.Minute))
		a.Labels = map[string]string{"alertname": "HighCPU", "app": "web", "namespace": namespace}
		a.ID = upsert(t, s, a, web).ID
		return a
	}
	earlier := func(a store.Alert) []string {
		t.Helper()
		got, err := s.Earlier(ctx, a, 10)
		if err != nil {
			t.Fatalf("Earlier(%s) = %v", a.Fingerprint, err)
		}
		var fps []string
		for _, e := range got {
			fps = append(fps, e.Fingerprint)
		}
		return fps
	}
	add("shop-1", "shop", 3*time.Hour)
	add("shop2-1", "shop2", 2*time.Hour)
	self := add("shop-self", "shop", time.Hour)
	if diff := cmp.Diff([]string{"shop-1"}, earlier(self)); diff != "" {
		t.Errorf("Earlier(namespace shop) mismatch (-want +got):\n%s", diff)
	}
	st, err := s.EarlierStats(ctx, self)
	if err != nil {
		t.Fatalf("EarlierStats() = %v", err)
	}
	if st.Count != 1 {
		t.Errorf("EarlierStats(namespace shop).Count = %d, want 1", st.Count)
	}

	// Without a namespace label the app is matched in every namespace.
	self.Labels = map[string]string{"alertname": "HighCPU", "app": "web"}
	if diff := cmp.Diff([]string{"shop2-1", "shop-1"}, earlier(self)); diff != "" {
		t.Errorf("Earlier(no namespace) mismatch (-want +got):\n%s", diff)
	}
}

func TestEarlierStats(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	self := firing("self", t0)
	add := func(fp string, startsAgo, d time.Duration, app string) int64 {
		a := resolved(fp, t0.Add(-startsAgo), t0.Add(-startsAgo+d))
		a.App = app
		return upsert(t, s, a, web).ID
	}
	stats := func() store.EarlierStats {
		t.Helper()
		got, err := s.EarlierStats(ctx, self)
		if err != nil {
			t.Fatalf("EarlierStats() = %v", err)
		}
		return got
	}
	add("2m", 3*time.Hour, 2*time.Minute, "web")
	const closed = "UPDATE alerts SET resolved_by=$2, updated_at=ends_at + $3 * interval '1 minute' WHERE id=$1"
	sqlExec(t, s, closed, add("6m", 2*time.Hour, 6*time.Minute, "web"), "poll", 6)
	sqlExec(t, s, closed, add("10m", time.Hour, 10*time.Minute, "web"), "superseded", 1)
	add("other-app", time.Hour, time.Minute, "db")
	add("later", -time.Hour, time.Minute, "web")
	// When it ended is unknown: it counts, but tells nothing about the usual duration.
	sqlExec(t, s, closed, add("9h", 10*time.Hour, 9*time.Hour, "web"), "source_removed", 1)
	// So is it of one closed long after it was last seen, though that did end.
	sqlExec(t, s, closed, add("8h", 11*time.Hour, 8*time.Hour, "web"), "poll", 180)
	if diff := cmp.Diff(store.EarlierStats{Count: 5, Resolved: 4, MedianSeconds: 360}, stats()); diff != "" {
		t.Errorf("EarlierStats(2, 6, 10 min, source removed, closed late) mismatch (-want +got):\n%s", diff)
	}

	// More than the 5 listed: the sums still cover every row.
	for i := range 3 {
		add(fmt.Sprintf("1m-%d", i), time.Duration(4+i)*time.Hour, time.Minute, "web")
	}
	upsert(t, s, firing("firing", t0.Add(-30*time.Minute)), web)
	// Known durations 1, 1, 1, 2, 6, 10 min: the median is 1.5 min.
	if diff := cmp.Diff(store.EarlierStats{Count: 9, Resolved: 7, MedianSeconds: 90}, stats()); diff != "" {
		t.Errorf("EarlierStats(9 rows) mismatch (-want +got):\n%s", diff)
	}
	last, err := s.Earlier(ctx, self, 5)
	if err != nil {
		t.Fatalf("Earlier() = %v", err)
	}
	var fps []string
	for _, a := range last {
		fps = append(fps, a.Fingerprint)
	}
	if diff := cmp.Diff([]string{"firing", "10m", "6m", "2m", "1m-0"}, fps); diff != "" {
		t.Errorf("Earlier(limit 5) mismatch (-want +got):\n%s", diff)
	}
}

// Starts24h counts the rows of the same alert, whatever the filter of the
// page lists: a firing alert knows how often it fired before.
func TestStarts24h(t *testing.T) {
	s := storetest.New(t)
	now := time.Now().UTC().Truncate(time.Second)
	for _, ago := range []time.Duration{25 * time.Hour, 20 * time.Hour, 2 * time.Hour} {
		upsert(t, s, resolved("flaps", now.Add(-ago), now.Add(-ago+time.Minute)), web)
	}
	id := upsert(t, s, firing("flaps", now.Add(-time.Hour)), web).ID
	upsert(t, s, firing("once", now.Add(-time.Hour)), web)
	elsewhere := firing("flaps", now.Add(-time.Hour))
	elsewhere.Source = "am-2"
	upsert(t, s, elsewhere, web)
	upsert(t, s, firing("old", now.Add(-48*time.Hour)), web)

	page, err := s.Alerts(context.Background(), store.Filter{Status: store.StatusFiring})
	if err != nil {
		t.Fatalf("Alerts(firing) = %v", err)
	}
	got := map[string]int{}
	for _, a := range page.Items {
		got[a.Source+"/"+a.Fingerprint] = a.Starts24h
	}
	src := elsewhere.Source
	home := firing("flaps", now).Source
	want := map[string]int{home + "/flaps": 3, home + "/once": 1, src + "/flaps": 1, home + "/old": 0}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Alerts(firing) starts in 24 h mismatch (-want +got):\n%s", diff)
	}
	if a := get(t, s, id); a.Starts24h != 3 {
		t.Errorf("Alert(%d).Starts24h = %d, want 3", id, a.Starts24h)
	}
}

func TestStartsOf(t *testing.T) {
	s := storetest.New(t)
	from, to := t0.Add(-7*24*time.Hour), t0
	for fp, starts := range map[string]time.Time{
		"from": from, "in": t0.Add(-time.Hour), "to": to, "after": t0.Add(24 * time.Hour), "before": from.Add(-time.Second),
	} {
		upsert(t, s, firing(fp, starts), web)
	}
	other := firing("other-name", t0.Add(-time.Hour))
	other.Alertname = "Disk"
	upsert(t, s, other, web)

	got, err := s.StartsOf(context.Background(), "c1", "HighCPU", from, to)
	if err != nil {
		t.Fatalf("StartsOf() = %v", err)
	}
	slices.SortFunc(got, time.Time.Compare)
	want := []time.Time{from, t0.Add(-time.Hour)}
	if diff := cmp.Diff(want, got, cmpopts.EquateApproxTime(0)); diff != "" {
		t.Errorf("StartsOf([from, to)) mismatch (-want +got):\n%s", diff)
	}
}

func TestFirings(t *testing.T) {
	s := storetest.New(t)
	old := upsert(t, s, resolved("a", t0.Add(-2*time.Hour), t0.Add(-time.Hour)), web).ID
	open := upsert(t, s, firing("a", t0), web).ID
	inhibited := firing("a", t0.Add(time.Hour))
	inhibited.Source, inhibited.State, inhibited.InhibitedBy = "src2", "suppressed", []string{"x"}
	other := upsert(t, s, inhibited, store.UpsertOptions{Origin: store.OriginPoll, PollStart: t0}).ID
	upsert(t, s, firing("b", t0), web)
	for _, tc := range []struct {
		source string
		want   []int64
	}{
		{source: "src", want: []int64{open, old}},
		{source: "", want: []int64{other, open, old}},
		{source: "none", want: nil},
	} {
		got, err := s.Firings(context.Background(), tc.source, "a", time.Time{})
		if err != nil {
			t.Fatalf("Firings(%q, a) = %v", tc.source, err)
		}
		var ids []int64
		for _, a := range got {
			ids = append(ids, a.ID)
		}
		if diff := cmp.Diff(tc.want, ids); diff != "" {
			t.Errorf("Firings(%q, a) ids mismatch (-want +got):\n%s", tc.source, diff)
		}
	}
}

func TestFiringsBefore(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	var batch []store.Alert
	for i := range 102 {
		starts := t0.Add(time.Duration(i) * 10 * time.Minute)
		batch = append(batch, resolved("a", starts, starts.Add(time.Minute)))
	}
	other := firing("a", t0)
	other.Source = "src2"
	batch = append(batch, other)
	res, err := s.UpsertAlerts(ctx, batch, web)
	if err != nil {
		t.Fatalf("UpsertAlerts() = %v", err)
	}
	oldest := res[0].ID // older than the newest 100

	got, err := s.Firings(ctx, "src", "a", t0.Add(time.Second))
	if err != nil || len(got) != 1 || got[0].ID != oldest {
		t.Errorf("Firings(src, a, before t0+1s) = %d rows, %v; want the oldest row (%d) only", len(got), err, oldest)
	}
	got, err = s.Firings(ctx, "src", "a", time.Time{})
	if err != nil || len(got) != 100 || !got[0].StartsAt.Equal(batch[101].StartsAt) {
		t.Errorf("Firings(src, a, no bound) = %d rows, %v; want the newest 100", len(got), err)
	}
	for source, want := range map[string]int{"src": 102, "": 103, "none": 0} {
		if n, err := s.CountFirings(ctx, source, "a"); n != want || err != nil {
			t.Errorf("CountFirings(%q, a) = %d, %v; want %d, nil", source, n, err, want)
		}
	}
}

func TestValidFingerprint(t *testing.T) {
	for in, want := range map[string]bool{
		"0123456789abcdef": true, "0123456789ABCDEF": false, "0123456789abcde": false, "xyz": false, "": false,
	} {
		if got := store.ValidFingerprint(in); got != want {
			t.Errorf("ValidFingerprint(%q) = %v, want %v", in, got, want)
		}
	}
}

// TestUpsertUpdatesCluster: a cluster mapped or renamed in the config takes its
// firing alerts along, on both paths that refresh a known alert.
func TestUpsertUpdatesCluster(t *testing.T) {
	for _, tc := range []struct {
		name  string
		start time.Time
	}{
		{name: "same start", start: t0},
		{name: "earlier start", start: t0.Add(-time.Minute)}, // written one by one
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := storetest.New(t)
			old := firing("f1", t0)
			old.Cluster = "old"
			id := upsert(t, s, old, web).ID
			now := firing("f1", tc.start)
			now.Cluster = "new"
			if got := upsert(t, s, now, web).ID; got != id {
				t.Fatalf("upsert() = row %d, want %d", got, id)
			}
			if got := get(t, s, id).Cluster; got != "new" {
				t.Errorf("Cluster = %q, want new", got)
			}
		})
	}
}

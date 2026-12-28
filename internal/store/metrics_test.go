// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cicdteam/alertdesk/internal/store"
	"github.com/cicdteam/alertdesk/internal/store/storetest"
)

func enqueueMetrics(t *testing.T, s *store.Store) int {
	t.Helper()
	n, err := s.EnqueueMetrics(context.Background())
	if err != nil {
		t.Fatalf("EnqueueMetrics() = %v", err)
	}
	return n
}

func dueMetrics(t *testing.T, s *store.Store) []store.MetricsTask {
	t.Helper()
	got, err := s.DueMetrics(context.Background(), "c1", 100)
	if err != nil {
		t.Fatalf("DueMetrics() = %v", err)
	}
	return got
}

func TestEnqueueMetrics(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	active := upsert(t, s, firing("f1", t0), web).ID
	supp := upsert(t, s, firing("f2", t0), web).ID
	sqlExec(t, s, "UPDATE alerts SET state='suppressed' WHERE id=$1", supp)
	recent := upsert(t, s, firing("f3", t0), web).ID
	sqlExec(t, s, "UPDATE alerts SET status='resolved', ends_at=now() - interval '5 minutes' WHERE id=$1", recent)
	old := upsert(t, s, firing("f4", t0), web).ID
	sqlExec(t, s, "UPDATE alerts SET status='resolved', ends_at=now() - interval '1 hour' WHERE id=$1", old)

	if got := enqueueMetrics(t, s); got != 2 {
		t.Errorf("EnqueueMetrics() = %d, want 2", got)
	}
	for id, want := range map[int64]bool{active: true, supp: false, recent: true, old: false} {
		_, err := s.AlertMetricsOf(ctx, id)
		if (err == nil) != want {
			t.Errorf("AlertMetricsOf(%d) err = %v, want row = %v", id, err, want)
		}
	}
	if got := enqueueMetrics(t, s); got != 0 {
		t.Errorf("second EnqueueMetrics() = %d, want 0", got)
	}
}

func TestDueMetricsTail(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	id := upsert(t, s, firing("f1", t0), web).ID
	enqueueMetrics(t, s)
	tasks := dueMetrics(t, s)
	if len(tasks) != 1 || tasks[0].Alert.ID != id || tasks[0].Metrics.Status != "pending" || tasks[0].Now.IsZero() {
		t.Fatalf("DueMetrics() = %+v, want the pending row with Now", tasks)
	}
	if err := s.SaveMetrics(ctx, id, store.MetricsUpdate{Status: "ok", Rule: json.RawMessage(`{"a":1}`)}); err != nil {
		t.Fatalf("SaveMetrics() = %v", err)
	}
	if got := dueMetrics(t, s); len(got) != 0 {
		t.Errorf("DueMetrics() while firing = %d rows, want 0", len(got))
	}
	sqlExec(t, s, "UPDATE alerts SET status='resolved', ends_at=now() - interval '16 minutes' WHERE id=$1", id)
	if got := dueMetrics(t, s); len(got) != 1 {
		t.Fatalf("DueMetrics() after 16m = %d rows, want 1", len(got))
	}
	if err := s.SaveMetrics(ctx, id, store.MetricsUpdate{Status: "ok", Tail: json.RawMessage(`{}`), TailDone: true}); err != nil {
		t.Fatalf("SaveMetrics() = %v", err)
	}
	if got := dueMetrics(t, s); len(got) != 0 {
		t.Errorf("DueMetrics() after tail done = %d rows, want 0", len(got))
	}
}

// Each cluster has a queue of its own: what waits in one takes no place in the
// batch of another.
func TestDueMetricsByCluster(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	ids := map[string][]int64{}
	for _, cluster := range []string{"c1", "c1", "c1", "c2", "c3", "c4"} { // in the order they are due
		a := firing(fmt.Sprintf("f%d", len(ids["c1"])+len(ids)), t0)
		a.Cluster = cluster
		ids[cluster] = append(ids[cluster], upsert(t, s, a, web).ID)
		enqueueMetrics(t, s)
	}
	for _, tc := range []struct {
		name string
		due  func() ([]store.MetricsTask, error)
		want []int64
	}{
		{"c1", func() ([]store.MetricsTask, error) { return s.DueMetrics(ctx, "c1", 2) }, ids["c1"][:2]},
		{"c2", func() ([]store.MetricsTask, error) { return s.DueMetrics(ctx, "c2", 2) }, ids["c2"]},
		{"unknown", func() ([]store.MetricsTask, error) { return s.DueMetrics(ctx, "c5", 2) }, nil},
		{"beside c1 and c2", func() ([]store.MetricsTask, error) { return s.DueMetricsBeside(ctx, []string{"c1", "c2"}, 2) }, []int64{ids["c3"][0], ids["c4"][0]}},
		{"beside none", func() ([]store.MetricsTask, error) { return s.DueMetricsBeside(ctx, nil, 2) }, ids["c1"][:2]},
	} {
		tasks, err := tc.due()
		if err != nil {
			t.Fatalf("%s: due metrics = %v", tc.name, err)
		}
		var got []int64
		for _, x := range tasks {
			got = append(got, x.Alert.ID)
		}
		if d := cmp.Diff(tc.want, got); d != "" {
			t.Errorf("%s: due alerts (-want +got):\n%s", tc.name, d)
		}
	}
}

func TestSaveMetricsRetry(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	for _, tc := range []struct {
		name         string
		u            store.MetricsUpdate
		wantAttempts int
		wantDue      bool
	}{
		{"retry", store.MetricsUpdate{Status: "pending", RetryAfter: time.Minute}, 1, false},
		{"wait", store.MetricsUpdate{Status: "pending", RetryAfter: time.Minute, Wait: true}, 0, false},
		{"plain", store.MetricsUpdate{Status: "pending"}, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := upsert(t, s, firing(tc.name, t0), web).ID
			enqueueMetrics(t, s)
			if err := s.SaveMetrics(ctx, id, store.MetricsUpdate{Status: "pending", Rule: json.RawMessage(`{"r":1}`)}); err != nil {
				t.Fatalf("SaveMetrics() = %v", err)
			}
			if err := s.SaveMetrics(ctx, id, tc.u); err != nil {
				t.Fatalf("SaveMetrics() = %v", err)
			}
			m, err := s.AlertMetricsOf(ctx, id)
			if err != nil {
				t.Fatalf("AlertMetricsOf() = %v", err)
			}
			if m.Attempts != tc.wantAttempts {
				t.Errorf("Attempts = %d, want %d", m.Attempts, tc.wantAttempts)
			}
			if string(m.Rule) != `{"r": 1}` {
				t.Errorf("Rule = %s, want the stored rule kept", m.Rule)
			}
			due := false
			for _, x := range dueMetrics(t, s) {
				due = due || x.Alert.ID == id
			}
			if due != tc.wantDue {
				t.Errorf("due = %v, want %v", due, tc.wantDue)
			}
		})
	}
}

func TestAlertMetricsOfNotFound(t *testing.T) {
	s := storetest.New(t)
	if _, err := s.AlertMetricsOf(context.Background(), 42); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("AlertMetricsOf() err = %v, want ErrNotFound", err)
	}
}

func TestAlertMetricsCascade(t *testing.T) {
	s := storetest.New(t)
	id := upsert(t, s, resolved("f1", t0, t0.Add(time.Minute)), web).ID
	sqlExec(t, s, "INSERT INTO alert_metrics (alert_id, status) VALUES ($1, 'pending')", id)
	if _, err := s.DeleteResolvedBefore(context.Background(), t0.Add(time.Hour)); err != nil {
		t.Fatalf("DeleteResolvedBefore() = %v", err)
	}
	if got := queryInt(t, s, "SELECT count(*) FROM alert_metrics"); got != 0 {
		t.Errorf("alert_metrics rows = %d, want 0", got)
	}
}

func TestSaveMetricsCleansReason(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	id := upsert(t, s, firing("f1", t0), web).ID
	enqueueMetrics(t, s)
	if err := s.SaveMetrics(ctx, id, store.MetricsUpdate{Status: "pending", Reason: "403 \xff\x00body"}); err != nil {
		t.Fatalf("SaveMetrics() = %v, want a short invalid reason cleaned", err)
	}
	m, err := s.AlertMetricsOf(ctx, id)
	if err != nil {
		t.Fatalf("AlertMetricsOf() = %v", err)
	}
	if want := "403 body"; m.Reason != want {
		t.Errorf("Reason = %q, want %q", m.Reason, want)
	}
}

// The capturer asks every 15 s: what is due must not cost a count of the
// starts of every alert kept.
func TestDueMetricsLongHistory(t *testing.T) {
	s := storetest.New(t)
	id := upsert(t, s, firing("f1", t0), web).ID
	enqueueMetrics(t, s)
	sqlExec(t, s, `INSERT INTO alerts (source, cluster, fingerprint, alertname, status, state, starts_at, ends_at, last_seen_at, labels, annotations, snapshot_status)
		SELECT source, cluster, 'flaps', alertname, 'resolved', state, now() - n * interval '1 minute', now(), now(), labels, annotations, snapshot_status
		FROM alerts, generate_series(1, 10000) n WHERE id=$1`, id)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	got, err := s.DueMetrics(ctx, "c1", 100)
	if err != nil {
		t.Fatalf("DueMetrics() beside 10000 other alerts = %v, want an answer within 2 s", err)
	}
	if len(got) != 1 || got[0].Alert.ID != id {
		t.Errorf("DueMetrics() = %+v, want the row of alert %d", got, id)
	}
}

func TestDueMetricsRulesRead(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	upsert(t, s, firing("f1", t0), web)
	// A source read before the row exists does not count.
	if err := s.ReplaceRules(ctx, store.RuleOrigin{Cluster: "c1", Origin: 0}, dbNow(t, s), nil); err != nil {
		t.Fatalf("ReplaceRules() = %v", err)
	}
	enqueueMetrics(t, s)
	if got := dueMetrics(t, s); len(got) != 1 || got[0].RulesRead != 0 {
		t.Fatalf("DueMetrics() = %+v, want one row with RulesRead 0", got)
	}
	for _, o := range []store.RuleOrigin{{Cluster: "c1", Origin: 0}, {Cluster: "c1", Origin: 1}, {Cluster: "c2", Origin: 0}} {
		if err := s.ReplaceRules(ctx, o, dbNow(t, s), nil); err != nil {
			t.Fatalf("ReplaceRules(%v) = %v", o, err)
		}
	}
	if got := dueMetrics(t, s); len(got) != 1 || got[0].RulesRead != 2 {
		t.Errorf("DueMetrics() = %+v, want RulesRead 2 (both origins of c1)", got)
	}
}

func TestDueMetricsTailAfterFailedFire(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	id := upsert(t, s, firing("f1", t0), web).ID
	enqueueMetrics(t, s)
	if err := s.SaveMetrics(ctx, id, store.MetricsUpdate{Status: "failed", Rule: json.RawMessage(`{"a":1}`)}); err != nil {
		t.Fatalf("SaveMetrics() = %v", err)
	}
	sqlExec(t, s, "UPDATE alerts SET status='resolved', ends_at=now() - interval '16 minutes' WHERE id=$1", id)
	if got := dueMetrics(t, s); len(got) != 1 {
		t.Errorf("DueMetrics() = %d rows, want the failed row's tail", len(got))
	}
}

// TestSaveMetricsBadData: a value that Postgres never takes is told from a
// database that fails.
func TestSaveMetricsBadData(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	id := upsert(t, s, firing("f1", t0), web).ID
	enqueueMetrics(t, s)
	bad := store.MetricsUpdate{Status: store.MetricsOK, Fire: json.RawMessage(`{"a":"\u0000"}`)}
	deep := store.MetricsUpdate{Status: store.MetricsOK, Fire: json.RawMessage(strings.Repeat("[", 200_000) + strings.Repeat("]", 200_000))}
	for class, u := range map[string]store.MetricsUpdate{"22": bad, "54": deep} {
		err := s.SaveMetrics(ctx, id, u)
		var pg *pgconn.PgError
		if !errors.Is(err, store.ErrBadData) || !errors.As(err, &pg) || !strings.HasPrefix(pg.Code, class) {
			t.Errorf("SaveMetrics() = %.200v, want ErrBadData of SQLSTATE class %s", err, class)
		}
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := s.SaveMetrics(cancelled, id, bad); err == nil || errors.Is(err, store.ErrBadData) {
		t.Errorf("SaveMetrics(cancelled) = %v, want an error other than ErrBadData", err)
	}
}

// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

const testRetention = 720 * time.Hour

// dbAhead is how far the fake database clock is ahead of the local one, so a
// cutoff by the wrong clock shows.
const dbAhead = time.Hour

var allCalls = []string{"Now", "DeleteResolvedBefore", "DeleteOrphanSnapshots", "DeleteExpiredAuth", "DatabaseSize"}

// retentionStoreFake records its calls and returns what the test set.
type retentionStoreFake struct {
	calls []string
	runs  []time.Time // when Now was called
	left  map[string]time.Duration

	alerts, snapshots, sessions, failures, size       int64
	nowErr, alertsErr, snapshotsErr, authErr, sizeErr error

	onAlerts func(context.Context) error // when set, decides the error of DeleteResolvedBefore
	cutoffs  []time.Time
}

func (f *retentionStoreFake) call(ctx context.Context, name string) {
	f.calls = append(f.calls, name)
	if f.left == nil {
		f.left = make(map[string]time.Duration)
	}
	if d, ok := ctx.Deadline(); ok {
		f.left[name] = time.Until(d)
	}
}

func (f *retentionStoreFake) Now(ctx context.Context) (time.Time, error) {
	f.call(ctx, "Now")
	f.runs = append(f.runs, time.Now())
	if f.nowErr != nil {
		return time.Time{}, f.nowErr
	}
	return time.Now().Add(dbAhead), nil
}

func (f *retentionStoreFake) DeleteResolvedBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	f.call(ctx, "DeleteResolvedBefore")
	f.cutoffs = append(f.cutoffs, cutoff)
	if f.onAlerts != nil {
		return f.alerts, f.onAlerts(ctx)
	}
	return f.alerts, f.alertsErr
}

func (f *retentionStoreFake) DeleteOrphanSnapshots(ctx context.Context, cutoff time.Time) (int64, error) {
	f.call(ctx, "DeleteOrphanSnapshots")
	f.cutoffs = append(f.cutoffs, cutoff)
	return f.snapshots, f.snapshotsErr
}

func (f *retentionStoreFake) DeleteExpiredAuth(ctx context.Context) (sessions, failures int64, err error) {
	f.call(ctx, "DeleteExpiredAuth")
	return f.sessions, f.failures, f.authErr
}

func (f *retentionStoreFake) DatabaseSize(ctx context.Context) (int64, error) {
	f.call(ctx, "DatabaseSize")
	return f.size, f.sizeErr
}

// captureLog sends the default logger to a buffer until the test ends and
// returns a function that parses the lines of a level.
func captureLog(t *testing.T) func(level string) []map[string]any {
	t.Helper()
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return func(level string) []map[string]any {
		t.Helper()
		var lines []map[string]any
		for l := range bytes.Lines(buf.Bytes()) {
			var m map[string]any
			if err := json.Unmarshal(l, &m); err != nil {
				t.Fatalf("log line %q: %v", l, err)
			}
			if m["level"] == level {
				lines = append(lines, m)
			}
		}
		return lines
	}
}

// checkFinished checks the one INFO line of a single run.
func checkFinished(t *testing.T, lines []map[string]any, ok bool, alerts, snapshots, sessions, failures float64) {
	t.Helper()
	if len(lines) != 1 {
		t.Fatalf("INFO lines = %v, want one", lines)
	}
	got := map[string]any{}
	for _, k := range []string{"msg", "ok", "alerts", "snapshots", "sessions", "login_failures"} {
		got[k] = lines[0][k]
	}
	want := map[string]any{
		"msg": "cleanup finished", "ok": ok,
		"alerts": alerts, "snapshots": snapshots, "sessions": sessions, "login_failures": failures,
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("INFO line mismatch (-want +got):\n%s", diff)
	}
}

func checkDeleted(t *testing.T, m *retentionMetrics, want map[string]float64) {
	t.Helper()
	got := map[string]float64{}
	for k := range want {
		got[k] = testutil.ToFloat64(m.deleted.WithLabelValues(k))
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("alertdesk_cleanup_deleted_total mismatch (-want +got):\n%s", diff)
	}
}

func TestRetentionRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		logged := captureLog(t)
		m := newRetentionMetrics(prometheus.NewRegistry())
		if n := testutil.CollectAndCount(m.deleted); n != 4 {
			t.Errorf("alertdesk_cleanup_deleted_total series before the first run = %d, want 4", n)
		}
		f := &retentionStoreFake{alerts: 3, snapshots: 2, sessions: 4, failures: 5, size: 1000}
		runRetention(t.Context(), f, m, testRetention)
		if diff := cmp.Diff(allCalls, f.calls); diff != "" {
			t.Errorf("calls mismatch (-want +got):\n%s", diff)
		}
		cutoff := time.Now().Add(dbAhead - testRetention)
		if diff := cmp.Diff([]time.Time{cutoff, cutoff}, f.cutoffs); diff != "" {
			t.Errorf("cutoffs mismatch (-want +got):\n%s", diff)
		}
		checkDeleted(t, m, map[string]float64{"alerts": 3, "snapshots": 2, "sessions": 4, "login_failures": 5})
		if got, want := testutil.ToFloat64(m.lastSuccess), float64(time.Now().Unix()); got != want {
			t.Errorf("last success = %v, want %v", got, want)
		}
		if got := testutil.ToFloat64(m.dbSize); got != 1000 {
			t.Errorf("database size = %v, want 1000", got)
		}
		checkFinished(t, logged("INFO"), true, 3, 2, 4, 5)
		if l := logged("ERROR"); len(l) != 0 {
			t.Errorf("ERROR lines = %v, want none", l)
		}
	})
}

// A run that deletes nothing still says so: silence would look like no cleanup.
func TestRetentionRunNothingToDelete(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		logged := captureLog(t)
		runRetention(t.Context(), &retentionStoreFake{}, newRetentionMetrics(prometheus.NewRegistry()), testRetention)
		checkFinished(t, logged("INFO"), true, 0, 0, 0, 0)
	})
}

func TestRetentionStepsAreIndependent(t *testing.T) {
	errDB := errors.New("db is unhappy")
	tests := []struct {
		step string
		fake retentionStoreFake
	}{
		{step: "alerts", fake: retentionStoreFake{alertsErr: errDB}},
		{step: "snapshots", fake: retentionStoreFake{snapshotsErr: errDB}},
		{step: "auth", fake: retentionStoreFake{authErr: errDB}},
	}
	for _, tt := range tests {
		t.Run(tt.step, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				logged := captureLog(t)
				m := newRetentionMetrics(prometheus.NewRegistry())
				runRetention(t.Context(), &tt.fake, m, testRetention)
				if diff := cmp.Diff(allCalls, tt.fake.calls); diff != "" {
					t.Errorf("calls mismatch (-want +got):\n%s", diff)
				}
				if got := testutil.ToFloat64(m.lastSuccess); got != 0 {
					t.Errorf("last success = %v, want 0", got)
				}
				if l := logged("ERROR"); len(l) != 1 || l[0]["step"] != tt.step {
					t.Errorf("ERROR lines = %v, want one of step %q", l, tt.step)
				}
				checkFinished(t, logged("INFO"), false, 0, 0, 0, 0)
			})
		})
	}
}

// A backlog that takes the alerts their whole time leaves the others theirs.
func TestRetentionStepTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		logged := captureLog(t)
		m := newRetentionMetrics(prometheus.NewRegistry())
		f := &retentionStoreFake{alerts: 300, onAlerts: func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		}}
		start := time.Now()
		runRetention(t.Context(), f, m, testRetention)
		if got := time.Since(start); got != 5*time.Minute {
			t.Errorf("the run took %v, want 5m", got)
		}
		for _, name := range []string{"DeleteOrphanSnapshots", "DeleteExpiredAuth"} {
			if got := f.left[name]; got != 5*time.Minute {
				t.Errorf("time left for %s = %v, want 5m", name, got)
			}
		}
		checkDeleted(t, m, map[string]float64{"alerts": 300})
		if l := logged("ERROR"); len(l) != 1 || l[0]["step"] != "alerts" || l[0]["deleted"] != 300.0 {
			t.Errorf("ERROR lines = %v, want one of step alerts with deleted=300", l)
		}
		checkFinished(t, logged("INFO"), false, 300, 0, 0, 0)
	})
}

// Without the database clock there is no cutoff, so nothing it decides on is deleted.
func TestRetentionNoClock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		logged := captureLog(t)
		m := newRetentionMetrics(prometheus.NewRegistry())
		f := &retentionStoreFake{nowErr: errors.New("no clock")}
		runRetention(t.Context(), f, m, testRetention)
		if diff := cmp.Diff([]string{"Now", "DeleteExpiredAuth", "DatabaseSize"}, f.calls); diff != "" {
			t.Errorf("calls mismatch (-want +got):\n%s", diff)
		}
		if got := testutil.ToFloat64(m.lastSuccess); got != 0 {
			t.Errorf("last success = %v, want 0", got)
		}
		if l := logged("ERROR"); len(l) != 1 {
			t.Errorf("ERROR lines = %v, want one", l)
		}
		checkFinished(t, logged("INFO"), false, 0, 0, 0, 0)
		if c, ok := logged("INFO")[0]["cutoff"]; ok {
			t.Errorf("INFO line has cutoff %v, want none", c)
		}
	})
}

// The size is only for monitoring: a role that may not read it still cleans up.
func TestRetentionSizeErrorIsNotFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		logged := captureLog(t)
		m := newRetentionMetrics(prometheus.NewRegistry())
		runRetention(t.Context(), &retentionStoreFake{sizeErr: errors.New("permission denied")}, m, testRetention)
		if got := testutil.ToFloat64(m.lastSuccess); got == 0 {
			t.Error("last success = 0, want the time of the run")
		}
		if l := logged("ERROR"); len(l) != 1 || l[0]["step"] != "size" {
			t.Errorf("ERROR lines = %v, want one of step size", l)
		}
		checkFinished(t, logged("INFO"), true, 0, 0, 0, 0)
	})
}

// A replica that loses the leadership in mid-run stops there and reports no
// failure, no success and no size any more.
func TestRetentionStopsWithLeadership(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		logged := captureLog(t)
		m := newRetentionMetrics(prometheus.NewRegistry())
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		f := &retentionStoreFake{size: 1000}
		f.onAlerts = func(ctx context.Context) error {
			if len(f.runs) < 2 {
				return nil
			}
			cancel()
			return ctx.Err()
		}
		first := float64(time.Now().Add(time.Second).Unix())
		retentionLoop(ctx, f, m, testRetention, time.Second)
		want := append(append([]string{}, allCalls...), "Now", "DeleteResolvedBefore")
		if diff := cmp.Diff(want, f.calls); diff != "" {
			t.Errorf("calls mismatch (-want +got):\n%s", diff)
		}
		if l := logged("ERROR"); len(l) != 0 {
			t.Errorf("ERROR lines = %v, want none", l)
		}
		if got := testutil.ToFloat64(m.lastSuccess); got != first {
			t.Errorf("last success = %v, want %v of the first run", got, first)
		}
		if got := testutil.ToFloat64(m.dbSize); got != 0 {
			t.Errorf("database size of a former leader = %v, want 0", got)
		}
	})
}

func TestRetentionLoopSchedule(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		captureLog(t)
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Hour+time.Minute)
		defer cancel()
		f := &retentionStoreFake{}
		start := time.Now()
		retentionLoop(ctx, f, newRetentionMetrics(prometheus.NewRegistry()), testRetention, 30*time.Second)
		var got []time.Duration
		for _, r := range f.runs {
			got = append(got, r.Sub(start))
		}
		want := []time.Duration{30 * time.Second, time.Hour + 30*time.Second, 2*time.Hour + 30*time.Second}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("runs mismatch (-want +got):\n%s", diff)
		}
	})
}

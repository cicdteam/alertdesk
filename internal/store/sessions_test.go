// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package store_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cicdteam/alertdesk/internal/store"
	"github.com/cicdteam/alertdesk/internal/store/storetest"
)

const (
	testTTL    = 168 * time.Hour
	testMaxAge = 720 * time.Hour
)

func execSQL(t *testing.T, s *store.Store, sql string, args ...any) {
	t.Helper()
	ctx := context.Background()
	c, err := pgx.ConnectConfig(ctx, s.ConnConfig())
	if err != nil {
		t.Fatalf("connecting: %v", err)
	}
	defer func() { _ = c.Close(ctx) }()
	if _, err := c.Exec(ctx, sql, args...); err != nil {
		t.Fatalf("exec %q: %v", sql, err)
	}
}

func failureCount(t *testing.T, s *store.Store, key string) int {
	t.Helper()
	ctx := context.Background()
	c, err := pgx.ConnectConfig(ctx, s.ConnConfig())
	if err != nil {
		t.Fatalf("connecting: %v", err)
	}
	defer func() { _ = c.Close(ctx) }()
	var n int
	if err := c.QueryRow(ctx, "SELECT count FROM login_failures WHERE key=$1", key).Scan(&n); err != nil {
		t.Fatalf("reading count of %q: %v", key, err)
	}
	return n
}

func TestSessionLifecycle(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	id := []byte("hash-1")
	created, err := s.CreateSession(ctx, id, "alice", "Alice A", true, testTTL, testMaxAge)
	if err != nil {
		t.Fatalf("CreateSession() = %v", err)
	}
	if created.Login != "alice" || created.Name != "Alice A" || !created.CanSilence {
		t.Errorf("CreateSession() = %+v, want alice / Alice A, CanSilence", created)
	}
	got, slid, err := s.Session(ctx, id, testTTL)
	if err != nil || slid {
		t.Fatalf("Session() = (%+v, %v, %v), want found, slid=false", got, slid, err)
	}
	if !got.CanSilence {
		t.Errorf("Session().CanSilence = false, want true as created")
	}
	if !got.ExpiresAt.Equal(created.ExpiresAt) {
		t.Errorf("ExpiresAt = %v, want %v", got.ExpiresAt, created.ExpiresAt)
	}

	execSQL(t, s, "UPDATE sessions SET last_seen_at = now() - interval '2 hours'")
	got, slid, err = s.Session(ctx, id, testTTL)
	if err != nil || !slid {
		t.Fatalf("Session() after 2h = (%+v, %v, %v), want slid=true", got, slid, err)
	}
	if !got.ExpiresAt.After(created.ExpiresAt) {
		t.Errorf("ExpiresAt = %v, want after %v", got.ExpiresAt, created.ExpiresAt)
	}
	if !got.CanSilence {
		t.Errorf("slid Session().CanSilence = false, want true as created")
	}
	if _, slid, err = s.Session(ctx, id, testTTL); err != nil || slid {
		t.Errorf("Session() right after slide = (_, %v, %v), want slid=false", slid, err)
	}

	if err := s.DeleteSession(ctx, id); err != nil {
		t.Fatalf("DeleteSession() = %v", err)
	}
	if _, _, err := s.Session(ctx, id, testTTL); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Session() after delete = %v, want ErrNotFound", err)
	}
}

// TestSessionWithoutRights reads a session stored before sessions had
// rights: it may not silence until its user logs in again.
func TestSessionWithoutRights(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	id := []byte("hash-1")
	execSQL(t, s, `INSERT INTO sessions (id_hash, login, name, expires_at, max_expires_at)
VALUES ($1, 'alice', 'Alice', now() + interval '1 hour', now() + interval '2 hours')`, id)
	got, _, err := s.Session(ctx, id, testTTL)
	if err != nil {
		t.Fatalf("Session() = %v", err)
	}
	if got.CanSilence {
		t.Error("Session().CanSilence = true for a row without the column value, want false")
	}
}

// A database that takes no writes, as one with a nearly full disk may, still
// holds the alerts: its sessions must stay good for reading them.
func TestSessionOnReadOnlyDatabase(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	fresh, due := []byte("fresh"), []byte("due")
	for _, id := range [][]byte{fresh, due} {
		if _, err := s.CreateSession(ctx, id, "alice", "Alice", true, testTTL, testMaxAge); err != nil {
			t.Fatalf("CreateSession() = %v", err)
		}
	}
	execSQL(t, s, "UPDATE sessions SET last_seen_at = now() - interval '2 hours' WHERE id_hash = $1", due)
	ro := openReadOnly(t, s)
	for _, id := range [][]byte{fresh, due} {
		got, slid, err := ro.Session(ctx, id, testTTL)
		if err != nil || slid || got.Login != "alice" || !got.CanSilence {
			t.Errorf("Session(%s) = (%+v, %v, %v), want that of alice, slid=false", id, got, slid, err)
		}
	}
	if _, _, err := ro.Session(ctx, []byte("other"), testTTL); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Session() of an unknown id = %v, want ErrNotFound", err)
	}
}

func TestSessionExpired(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	id := []byte("hash-1")
	if _, err := s.CreateSession(ctx, id, "alice", "Alice", false, testTTL, testMaxAge); err != nil {
		t.Fatalf("CreateSession() = %v", err)
	}
	execSQL(t, s, "UPDATE sessions SET expires_at = now() - interval '1 second'")
	if _, _, err := s.Session(ctx, id, testTTL); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Session() = %v, want ErrNotFound", err)
	}
	sessions, _, err := s.DeleteExpiredAuth(ctx)
	if err != nil || sessions != 1 {
		t.Errorf("DeleteExpiredAuth() = (%d, _, %v), want 1 session", sessions, err)
	}
}

func TestSessionExpiredNeverSlides(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	id := []byte("hash-1")
	if _, err := s.CreateSession(ctx, id, "alice", "Alice", false, testTTL, testMaxAge); err != nil {
		t.Fatalf("CreateSession() = %v", err)
	}
	execSQL(t, s, "UPDATE sessions SET expires_at = now() - interval '1 second', last_seen_at = now() - interval '2 hours'")
	if _, _, err := s.Session(ctx, id, testTTL); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Session() = %v, want ErrNotFound", err)
	}
}

func TestSessionMaxAge(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	id := []byte("hash-1")
	if _, err := s.CreateSession(ctx, id, "alice", "Alice", false, testTTL, 170*time.Hour); err != nil {
		t.Fatalf("CreateSession() = %v", err)
	}
	execSQL(t, s, "UPDATE sessions SET last_seen_at = now() - interval '2 hours'")
	got, slid, err := s.Session(ctx, id, testTTL)
	if err != nil || !slid {
		t.Fatalf("Session() = (%+v, %v, %v), want slid=true", got, slid, err)
	}
	// ttl 168h from now is before the 170h cap only if less than 2h passed; the cap must hold either way.
	if got.ExpiresAt.After(got.MaxExpiresAt) {
		t.Errorf("ExpiresAt %v after MaxExpiresAt %v", got.ExpiresAt, got.MaxExpiresAt)
	}

	execSQL(t, s, "UPDATE sessions SET max_expires_at = now() + interval '1 hour', last_seen_at = now() - interval '2 hours'")
	got, slid, err = s.Session(ctx, id, testTTL)
	if err != nil || !slid {
		t.Fatalf("Session() = (%+v, %v, %v), want slid=true", got, slid, err)
	}
	if !got.ExpiresAt.Equal(got.MaxExpiresAt) {
		t.Errorf("ExpiresAt = %v, want MaxExpiresAt %v", got.ExpiresAt, got.MaxExpiresAt)
	}
	if left := time.Until(got.ExpiresAt); left > time.Hour+time.Minute {
		t.Errorf("ExpiresAt is %v away, want about 1h", left)
	}
}

func TestLoginLimits(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	limits := []store.LoginLimit{{Key: "k", Max: 5}}
	window := 15 * time.Minute
	for i := range 5 {
		if d, err := s.TakeLoginAttempt(ctx, limits, window); err != nil || d != 0 {
			t.Fatalf("take %d = (%v, %v), want (0, nil)", i+1, d, err)
		}
	}
	d, err := s.TakeLoginAttempt(ctx, limits, window)
	if err != nil || d <= 0 || d > window {
		t.Fatalf("6th take = (%v, %v), want 0 < d <= 15m", d, err)
	}
	if n := failureCount(t, s, "k"); n != 5 {
		t.Errorf("count after refusal = %d, want 5", n)
	}
	if err := s.ReleaseLoginAttempt(ctx, []string{"k"}); err != nil {
		t.Fatalf("ReleaseLoginAttempt() = %v", err)
	}
	if d, err := s.TakeLoginAttempt(ctx, limits, window); err != nil || d != 0 {
		t.Fatalf("take after release = (%v, %v), want (0, nil)", d, err)
	}
	execSQL(t, s, "UPDATE login_failures SET window_end = now() - interval '1 second'")
	if d, err := s.TakeLoginAttempt(ctx, limits, window); err != nil || d != 0 {
		t.Fatalf("take after window = (%v, %v), want (0, nil)", d, err)
	}
	if n := failureCount(t, s, "k"); n != 1 {
		t.Errorf("count after new window = %d, want 1", n)
	}
}

func TestReleaseLoginAttemptFloor(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	if _, err := s.TakeLoginAttempt(ctx, []store.LoginLimit{{Key: "k", Max: 5}}, time.Minute); err != nil {
		t.Fatalf("TakeLoginAttempt() = %v", err)
	}
	for range 2 {
		if err := s.ReleaseLoginAttempt(ctx, []string{"k", "missing"}); err != nil {
			t.Fatalf("ReleaseLoginAttempt() = %v", err)
		}
	}
	if n := failureCount(t, s, "k"); n != 0 {
		t.Errorf("count = %d, want 0", n)
	}
}

func TestLoginLimitsConcurrent(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	limits := []store.LoginLimit{{Key: "k", Max: 5}}
	var (
		wg sync.WaitGroup
		mu sync.Mutex
		ok int
	)
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d, err := s.TakeLoginAttempt(ctx, limits, 15*time.Minute)
			if err != nil {
				t.Errorf("TakeLoginAttempt() = %v", err)
				return
			}
			if d == 0 {
				mu.Lock()
				ok++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if ok != 5 {
		t.Errorf("%d takes passed, want 5", ok)
	}
}

func TestLoginLimitsAllOrNothing(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	if d, err := s.TakeLoginAttempt(ctx, []store.LoginLimit{{Key: "b", Max: 1}}, 15*time.Minute); err != nil || d != 0 {
		t.Fatalf("priming take = (%v, %v)", d, err)
	}
	d, err := s.TakeLoginAttempt(ctx, []store.LoginLimit{{Key: "a", Max: 5}, {Key: "b", Max: 1}}, 15*time.Minute)
	if err != nil || d <= 0 {
		t.Fatalf("take = (%v, %v), want refused", d, err)
	}
	var n int
	ctxc := context.Background()
	c, err := pgx.ConnectConfig(ctxc, s.ConnConfig())
	if err != nil {
		t.Fatalf("connecting: %v", err)
	}
	defer func() { _ = c.Close(ctxc) }()
	if err := c.QueryRow(ctxc, "SELECT count(*) FROM login_failures WHERE key='a' AND count<>0").Scan(&n); err != nil {
		t.Fatalf("query: %v", err)
	}
	if n != 0 {
		t.Errorf("key a was changed by a refused take")
	}
}

func TestDeleteExpiredAuthFailures(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	for _, k := range []string{"old", "live"} {
		if _, err := s.TakeLoginAttempt(ctx, []store.LoginLimit{{Key: k, Max: 5}}, time.Hour); err != nil {
			t.Fatalf("TakeLoginAttempt() = %v", err)
		}
	}
	execSQL(t, s, "UPDATE login_failures SET window_end = now() - interval '1 second' WHERE key='old'")
	sessions, failures, err := s.DeleteExpiredAuth(ctx)
	if err != nil || sessions != 0 || failures != 1 {
		t.Errorf("DeleteExpiredAuth() = (%d, %d, %v), want (0, 1, nil)", sessions, failures, err)
	}
}

func TestTakeLoginAttemptRetriesVanishedKey(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	limits := []store.LoginLimit{{Key: "k", Max: 1}}
	if _, err := s.TakeLoginAttempt(ctx, limits, time.Minute); err != nil {
		t.Fatalf("TakeLoginAttempt() = %v", err)
	}
	execSQL(t, s, "UPDATE login_failures SET window_end = now() - interval '1 second'")
	calls := 0
	defer store.SetTakeHook(func() {
		if calls++; calls == 1 {
			execSQL(t, s, "DELETE FROM login_failures") // what DeleteExpiredAuth does
		}
	})()
	if d, err := s.TakeLoginAttempt(ctx, limits, time.Minute); err != nil || d != 0 {
		t.Fatalf("TakeLoginAttempt() = (%v, %v), want (0, nil)", d, err)
	}
	if n := failureCount(t, s, "k"); n != 1 {
		t.Errorf("count = %d, want 1 (reservation recorded)", n)
	}
	if calls != 2 {
		t.Errorf("attempts = %d, want 2", calls)
	}
}

// A refused attempt waits for no lock: a transaction that holds the row of its
// key does not delay it.
func TestLoginRefusedWithoutLock(t *testing.T) {
	s := storetest.New(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	limits := []store.LoginLimit{{Key: "a", Max: 5}, {Key: "k", Max: 1}}
	if d, err := s.TakeLoginAttempt(ctx, limits, time.Minute); err != nil || d != 0 {
		t.Fatalf("TakeLoginAttempt() = (%v, %v), want (0, nil)", d, err)
	}
	tx, err := dial(t, s).Begin(ctx)
	if err != nil {
		t.Fatalf("Begin() = %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, "SELECT 1 FROM login_failures FOR UPDATE"); err != nil {
		t.Fatalf("locking: %v", err)
	}
	if d, err := s.TakeLoginAttempt(ctx, limits, time.Minute); err != nil || d <= 0 || d > time.Minute {
		t.Errorf("TakeLoginAttempt() over the limit beside a lock = (%v, %v), want what is left of the minute", d, err)
	}
}

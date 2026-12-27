// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Session is a login session; all times are Postgres times. CanSilence is
// decided at login and kept for the session's life.
type Session struct {
	Login, Name                                    string
	CanSilence                                     bool
	CreatedAt, LastSeenAt, ExpiresAt, MaxExpiresAt time.Time
}

const sessionCols = "login, name, can_silence, created_at, last_seen_at, expires_at, max_expires_at"

// scanSession reads the sessionCols of row, then more.
func scanSession(row pgx.Row, more ...any) (Session, error) {
	var x Session
	err := row.Scan(append([]any{&x.Login, &x.Name, &x.CanSilence, &x.CreatedAt, &x.LastSeenAt, &x.ExpiresAt, &x.MaxExpiresAt}, more...)...)
	return x, err
}

// CreateSession stores a session with expires_at = now() + ttl and
// max_expires_at = now() + maxAge, and returns it as stored. idHash is the
// hash of the session id; the id itself is never stored.
func (s *Store) CreateSession(ctx context.Context, idHash []byte, login, name string, canSilence bool, ttl, maxAge time.Duration) (Session, error) {
	x, err := scanSession(s.pool.QueryRow(ctx, `INSERT INTO sessions (id_hash, login, name, can_silence, expires_at, max_expires_at)
VALUES ($1, $2, $3, $4, now() + $5 * interval '1 microsecond', now() + $6 * interval '1 microsecond')
RETURNING `+sessionCols, idHash, login, name, canSilence, ttl.Microseconds(), maxAge.Microseconds()))
	if err != nil {
		return Session{}, fmt.Errorf("creating session: %w", err)
	}
	return x, nil
}

// Session returns the live session (expires_at > now()). When last_seen_at is
// older than 1 h it also slides the session: last_seen_at = now(),
// expires_at = least(now() + ttl, max_expires_at), and slid is true. A session
// that cannot be slid, as on a read-only database, is returned as it is. A
// missing or expired session is ErrNotFound.
func (s *Store) Session(ctx context.Context, idHash []byte, ttl time.Duration) (sess Session, slid bool, err error) {
	var due bool
	sess, err = scanSession(s.pool.QueryRow(ctx, "SELECT "+sessionCols+`, last_seen_at < now() - interval '1 hour'
FROM sessions WHERE id_hash = $1 AND expires_at > now()`, idHash), &due)
	if errors.Is(err, pgx.ErrNoRows) {
		return Session{}, false, ErrNotFound
	}
	if err != nil {
		return Session{}, false, fmt.Errorf("reading session: %w", err)
	}
	if !due {
		return sess, false, nil
	}
	next, err := scanSession(s.pool.QueryRow(ctx, `UPDATE sessions
SET last_seen_at = now(), expires_at = least(now() + $2 * interval '1 microsecond', max_expires_at)
WHERE id_hash = $1 AND expires_at > now() AND last_seen_at < now() - interval '1 hour'
RETURNING `+sessionCols, idHash, ttl.Microseconds()))
	if err == nil {
		return next, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		slog.Warn("sliding session", "err", err)
	}
	return sess, false, nil
}

// DeleteSession removes a session; a missing one is not an error.
func (s *Store) DeleteSession(ctx context.Context, idHash []byte) error {
	if _, err := s.pool.Exec(ctx, "DELETE FROM sessions WHERE id_hash = $1", idHash); err != nil {
		return fmt.Errorf("deleting session: %w", err)
	}
	return nil
}

// takeHook runs between reserving and locking keys; tests set it.
var takeHook func()

// LoginLimit caps the attempts on Key within one window.
type LoginLimit struct {
	Key string
	Max int
}

// TakeLoginAttempt reserves one attempt on every key in one transaction (rows
// locked in key order). A key whose window ended restarts at 0 with
// window_end = now() + window. If any key would go over its Max, nothing
// changes and it returns how long until that key's window ends (> 0).
func (s *Store) TakeLoginAttempt(ctx context.Context, limits []LoginLimit, window time.Duration) (retryAfter time.Duration, err error) {
	limits = slices.Clone(limits)
	slices.SortFunc(limits, func(a, b LoginLimit) int {
		return strings.Compare(a.Key, b.Key)
	})
	keys := make([]string, len(limits))
	for i, l := range limits {
		keys[i] = l.Key
	}
	keys = slices.Compact(keys)
	// A key over its limit is refused by a plain read: no transaction, no lock.
	states, err := readLoginStates(ctx, s.pool, keys)
	if err != nil {
		return 0, err
	}
	for _, l := range limits {
		if st := states[l.Key]; st.count >= l.Max && st.left > 0 {
			return st.left, nil
		}
	}
	// A concurrent DeleteExpiredAuth can remove an expired row between the insert and the
	// lock; the reservation would then be lost, so retry the whole transaction.
	for range 3 {
		retryAfter, locked, err := s.takeLoginAttempt(ctx, limits, keys, window)
		if err != nil || locked {
			return retryAfter, err
		}
	}
	return 0, errors.New("taking login attempt: login keys keep disappearing")
}

// takeLoginAttempt reports locked=false when a key vanished before it was locked.
func (s *Store) takeLoginAttempt(ctx context.Context, limits []LoginLimit, keys []string, window time.Duration) (retryAfter time.Duration, locked bool, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("beginning login attempt: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	// Inserted already ended, so the reset below gives every new key a fresh window.
	// Keys go in sorted order so concurrent takers cannot deadlock.
	for _, k := range keys {
		if _, err := tx.Exec(ctx, `INSERT INTO login_failures (key, count, window_end)
VALUES ($1, 0, now()) ON CONFLICT DO NOTHING`, k); err != nil {
			return 0, false, fmt.Errorf("reserving login key: %w", err)
		}
	}
	if takeHook != nil {
		takeHook()
	}
	lockedRows, err := tx.Query(ctx, "SELECT key FROM login_failures WHERE key = ANY($1) ORDER BY key FOR UPDATE", keys)
	if err != nil {
		return 0, false, fmt.Errorf("locking login keys: %w", err)
	}
	n := 0
	for lockedRows.Next() {
		n++
	}
	lockedRows.Close()
	if err := lockedRows.Err(); err != nil {
		return 0, false, fmt.Errorf("locking login keys: %w", err)
	}
	if n != len(keys) {
		return 0, false, nil
	}
	if _, err := tx.Exec(ctx, `UPDATE login_failures SET count = 0, window_end = now() + $2 * interval '1 microsecond'
WHERE key = ANY($1) AND window_end <= now()`, keys, window.Microseconds()); err != nil {
		return 0, false, fmt.Errorf("restarting login windows: %w", err)
	}
	states, err := readLoginStates(ctx, tx, keys)
	if err != nil {
		return 0, false, err
	}
	for _, l := range limits {
		if st := states[l.Key]; st.count+1 > l.Max {
			// Rolling back also drops the window restarts, so nothing changes.
			return max(st.left, time.Microsecond), true, nil
		}
	}
	if _, err := tx.Exec(ctx, "UPDATE login_failures SET count = count + 1 WHERE key = ANY($1)", keys); err != nil {
		return 0, false, fmt.Errorf("taking login attempt: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, false, fmt.Errorf("committing login attempt: %w", err)
	}
	return 0, true, nil
}

type loginState struct {
	count int
	left  time.Duration
}

// readLoginStates reads the counts of keys through db, the pool or a pgx.Tx.
func readLoginStates(ctx context.Context, db interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}, keys []string,
) (map[string]loginState, error) {
	rows, err := db.Query(ctx, `SELECT key, count, (extract(epoch FROM window_end - now()) * 1000000)::bigint
FROM login_failures WHERE key = ANY($1)`, keys)
	if err != nil {
		return nil, fmt.Errorf("reading login counts: %w", err)
	}
	defer rows.Close()
	states := make(map[string]loginState, len(keys))
	for rows.Next() {
		var (
			k  string
			st loginState
			us int64
		)
		if err := rows.Scan(&k, &st.count, &us); err != nil {
			return nil, fmt.Errorf("scanning login counts: %w", err)
		}
		st.left = time.Duration(us) * time.Microsecond
		states[k] = st
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading login counts: %w", err)
	}
	return states, nil
}

// ReleaseLoginAttempt gives back one reserved attempt per key (never below 0).
func (s *Store) ReleaseLoginAttempt(ctx context.Context, keys []string) error {
	if _, err := s.pool.Exec(ctx,
		"UPDATE login_failures SET count = greatest(count - 1, 0) WHERE key = ANY($1)", keys); err != nil {
		return fmt.Errorf("releasing login attempt: %w", err)
	}
	return nil
}

// DeleteExpiredAuth deletes sessions with expires_at <= now() and login_failures
// rows with window_end <= now(), and returns how many of each.
func (s *Store) DeleteExpiredAuth(ctx context.Context) (sessions, failures int64, err error) {
	tag, err := s.pool.Exec(ctx, "DELETE FROM sessions WHERE expires_at <= now()")
	if err != nil {
		return 0, 0, fmt.Errorf("deleting expired sessions: %w", err)
	}
	sessions = tag.RowsAffected()
	tag, err = s.pool.Exec(ctx, "DELETE FROM login_failures WHERE window_end <= now()")
	if err != nil {
		return sessions, 0, fmt.Errorf("deleting expired login failures: %w", err)
	}
	return sessions, tag.RowsAffected(), nil
}

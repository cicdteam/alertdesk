// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

// Package leader elects one replica to run background work, using a Postgres
// session-level advisory lock held on a dedicated connection.
package leader

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
)

// testConnHook, if set, is called with the leader's connection once the lock
// is held. Tests only.
var testConnHook func(*pgx.Conn)

// Run blocks until ctx is done. It opens its own connection, derives the lock
// key from current_schema() and name, sets idle_session_timeout to 3*check on
// that session, and polls pg_try_advisory_lock every check.
// While the lock is held, lead runs with a context cancelled as soon as a
// ping (deadline = check) fails or ctx ends; Run waits for lead to return.
// Run does not modify cc.
func Run(ctx context.Context, cc *pgx.ConnConfig, name string, check time.Duration, lead func(ctx context.Context)) error {
	for ctx.Err() == nil {
		if err := session(ctx, cc, name, check, lead); err != nil && ctx.Err() == nil {
			slog.Warn("leader session ended", "err", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(check):
		}
	}
	return nil
}

// session runs one connection's lifetime: connect, compete, lead while the
// connection is healthy. It always closes the connection.
func session(ctx context.Context, cc *pgx.ConnConfig, name string, check time.Duration, lead func(context.Context)) error {
	conn, err := pgx.ConnectConfig(ctx, cc)
	if err != nil {
		return fmt.Errorf("connecting: %w", err)
	}
	defer func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), check)
		defer cancel()
		_ = conn.Close(cctx)
	}()
	// SET, not a startup parameter, which PgBouncer would refuse.
	if _, err := conn.Exec(ctx, fmt.Sprintf("SET idle_session_timeout = %d", (3*check).Milliseconds())); err != nil {
		return fmt.Errorf("setting idle_session_timeout: %w", err)
	}

	var key int64
	if err := conn.QueryRow(ctx, "SELECT hashtextextended(current_schema() || ':' || $1::text, 0)", name).Scan(&key); err != nil {
		return fmt.Errorf("deriving lock key: %w", err)
	}
	for {
		var held bool
		// Behind a proxy the socket does not tell of a dead database host.
		lctx, cancel := context.WithTimeout(ctx, check)
		err := conn.QueryRow(lctx, "SELECT pg_try_advisory_lock($1)", key).Scan(&held)
		cancel()
		if err != nil {
			return fmt.Errorf("locking: %w", err)
		}
		if held {
			return hold(ctx, conn, key, check, lead)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(check):
		}
	}
}

// hold runs lead while pings succeed. It returns after lead has returned.
func hold(ctx context.Context, conn *pgx.Conn, key int64, check time.Duration, lead func(context.Context)) error {
	if testConnHook != nil {
		testConnHook(conn)
	}
	lctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		lead(lctx)
	}()

	tick := time.NewTicker(check)
	defer tick.Stop()
	for {
		select {
		case <-done:
			// lead returned on its own: give the lock up and compete again.
			return unlock(ctx, conn, key, check)
		case <-ctx.Done():
			cancel()
			<-done
			return unlock(ctx, conn, key, check)
		case <-tick.C:
			pctx, pcancel := context.WithTimeout(ctx, check)
			err := conn.Ping(pctx)
			pcancel()
			if err != nil {
				cancel()
				<-done
				return fmt.Errorf("pinging: %w", err)
			}
		}
	}
}

// unlock releases the lock with its own short timeout; closing the connection
// releases it anyway if this fails.
func unlock(ctx context.Context, conn *pgx.Conn, key int64, check time.Duration) error {
	uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), check)
	defer cancel()
	if _, err := conn.Exec(uctx, "SELECT pg_advisory_unlock($1)", key); err != nil {
		return fmt.Errorf("unlocking: %w", err)
	}
	return nil
}

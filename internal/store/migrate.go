// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package store

import (
	"context"
	"embed"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// Migrate applies pending migrations under a schema-scoped advisory lock, so
// replicas can start concurrently. It waits for the lock until ctx is done.
func (s *Store) Migrate(ctx context.Context) error {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquiring connection: %w", err)
	}
	defer conn.Release()

	key, err := lock(ctx, conn)
	if err != nil {
		return err
	}
	defer func() {
		// Session lock: if unlock fails, drop the connection so the lock dies with it.
		if _, err := conn.Exec(context.WithoutCancel(ctx), "SELECT pg_advisory_unlock($1)", key); err != nil {
			_ = conn.Conn().Close(context.WithoutCancel(ctx))
		}
	}()

	// Not CREATE TABLE IF NOT EXISTS: a read-only database refuses that even
	// when the table exists, and with nothing pending it must do.
	var exists bool
	if err := conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_tables
		WHERE schemaname = current_schema() AND tablename = 'schema_migrations')`).Scan(&exists); err != nil {
		return fmt.Errorf("looking for schema_migrations: %w", err)
	}
	if !exists {
		if _, err := conn.Exec(ctx, `CREATE TABLE schema_migrations (
			version    TEXT PRIMARY KEY,
			applied_at TIMESTAMPTZ NOT NULL DEFAULT now())`); err != nil {
			return fmt.Errorf("creating schema_migrations: %w", err)
		}
	}
	files, err := migrationFS.ReadDir("migrations")
	if err != nil {
		return fmt.Errorf("listing migrations: %w", err)
	}
	names := make([]string, 0, len(files))
	for _, f := range files {
		names = append(names, f.Name())
	}
	sort.Strings(names)
	for _, name := range names {
		if err := applyOne(ctx, conn, name); err != nil {
			return err
		}
	}
	return nil
}

// lock polls for the migration advisory lock until it is taken or ctx is done.
func lock(ctx context.Context, conn *pgxpool.Conn) (int64, error) {
	var key int64
	if err := conn.QueryRow(ctx, "SELECT hashtextextended(current_schema() || ':migrate', 0)").Scan(&key); err != nil {
		return 0, fmt.Errorf("computing lock key: %w", err)
	}
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		var ok bool
		if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", key).Scan(&ok); err != nil {
			return 0, fmt.Errorf("taking migration lock: %w", err)
		}
		if ok {
			return key, nil
		}
		select {
		case <-ctx.Done():
			return 0, fmt.Errorf("waiting for migration lock: %w", ctx.Err())
		case <-tick.C:
		}
	}
}

// applyOne runs one migration file and records it, in a single transaction.
func applyOne(ctx context.Context, conn *pgxpool.Conn, name string) error {
	var done bool
	if err := conn.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE version = $1)", name).Scan(&done); err != nil {
		return fmt.Errorf("checking migration %s: %w", name, err)
	}
	if done {
		return nil
	}
	sql, err := migrationFS.ReadFile("migrations/" + name)
	if err != nil {
		return fmt.Errorf("reading migration %s: %w", name, err)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("beginning migration %s: %w", name, err)
	}
	_, err = tx.Exec(ctx, string(sql))
	if err == nil {
		_, err = tx.Exec(ctx, "INSERT INTO schema_migrations (version) VALUES ($1)", name)
	}
	if err != nil {
		_ = tx.Rollback(context.WithoutCancel(ctx))
		return fmt.Errorf("applying migration %s: %w", name, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("committing migration %s: %w", name, err)
	}
	return nil
}

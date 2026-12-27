// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// SetTakeHook installs f to run between the reservation and the lock in
// TakeLoginAttempt; it returns a restore func.
func SetTakeHook(f func()) (restore func()) {
	takeHook = f
	return func() { takeHook = nil }
}

// SetFiringCap lowers the cap on firing rows of the first Alerts page and of
// each DashboardAlerts list to n; it returns a restore func.
func SetFiringCap(n int) (restore func()) {
	prev := firingCap
	firingCap = n
	return func() { firingCap = prev }
}

// PoolSetting returns a setting as a connection of the main pool sees it.
func (s *Store) PoolSetting(ctx context.Context, name string) (string, error) {
	var v string
	err := s.pool.QueryRow(ctx, "SELECT current_setting($1)", name).Scan(&v)
	return v, err
}

// PoolPingTimeout returns how long the main pool waits for a ping.
func (s *Store) PoolPingTimeout() time.Duration { return s.pool.Config().PingTimeout }

// TCPUserTimeout is the socket option dialDatabase sets.
const TCPUserTimeout = tcpUserTimeout

// Trace reopens the main pool with q told of every statement.
func (s *Store) Trace(ctx context.Context, q pgx.QueryTracer) error {
	cfg := s.pool.Config()
	cfg.ConnConfig.Tracer = q
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return err
	}
	s.pool.Close()
	s.pool = pool
	return nil
}

// UpsertOneByOne writes alerts as UpsertAlerts does those it cannot refresh
// in a batch.
func (s *Store) UpsertOneByOne(ctx context.Context, alerts []Alert, o UpsertOptions) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for i := range alerts {
		if err := lockAlerts(ctx, tx, alerts, []int{i}); err != nil {
			return err
		}
		if _, err := upsertOne(ctx, tx, &alerts[i], o); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

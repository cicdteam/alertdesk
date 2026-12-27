// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package store

import (
	"context"
	"time"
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

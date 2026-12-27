// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

// Package store persists alerts in Postgres.
package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// safetyDefaults are session settings applied with SET after connecting when
// the URL does not set them. As startup parameters PgBouncer would refuse them.
// They act on the server's side; for this side see dialDatabase.
var safetyDefaults = [...][2]string{
	{"idle_in_transaction_session_timeout", "60000"},
	{"tcp_user_timeout", "30000"},
	{"tcp_keepalives_idle", "30"},
	{"tcp_keepalives_interval", "10"},
	{"tcp_keepalives_count", "3"},
}

// restarting are the SQLSTATEs of a server that shuts down, crashed or starts up.
var restarting = []string{"57P01", "57P02", "57P03"}

const (
	// deadPeerTimeout is how long sent data may stay unacknowledged.
	deadPeerTimeout = 30 * time.Second
	// tcpUserTimeout is Linux's TCP_USER_TIMEOUT, which package syscall lacks.
	tcpUserTimeout = 0x12
	// minServerVersion is the first with idle_session_timeout, which package
	// leader needs.
	minServerVersion = 140000
)

// dialDatabase connects like the default dialer of pgx, and on Linux gives a
// connection up once the peer has not acknowledged for deadPeerTimeout. A
// database host that dies closes no connection, and the kernel alone would let
// a query wait for about 16 minutes.
func dialDatabase(ctx context.Context, network, addr string) (net.Conn, error) {
	d := net.Dialer{Control: func(_, _ string, c syscall.RawConn) error {
		if runtime.GOOS != "linux" || !strings.HasPrefix(network, "tcp") {
			return nil
		}
		return c.Control(func(fd uintptr) {
			// Without the option the connection still works.
			_ = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_TCP, tcpUserTimeout, int(deadPeerTimeout.Milliseconds()))
		})
	}}
	return d.DialContext(ctx, network, addr)
}

// Store is a Postgres-backed alert store. It is safe for concurrent use.
type Store struct {
	pool       *pgxpool.Pool
	locks      *pgxpool.Pool // advisory target locks, apart from pool so holders cannot starve it
	connConfig *pgx.ConnConfig
}

// Option tunes Open.
type Option func(*options)

type options struct{ lockConns int }

// WithLockConns sets how many target locks may be held at once (default 4).
// Size it to the number of snapshot workers.
func WithLockConns(n int) Option {
	return func(o *options) { o.lockConns = min(max(n, 1), 1024) }
}

// Open parses databaseURL, applies connection safety defaults and waits until the
// database answers or ctx ends. The caller must Close the Store.
func Open(ctx context.Context, databaseURL string, opts ...Option) (*Store, error) {
	o := options{lockConns: 4}
	for _, f := range opts {
		f(&o)
	}
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		// The parse error can echo the URL, which may hold a password.
		return nil, errors.New("parsing database url: invalid connection string")
	}
	cc := cfg.ConnConfig
	var set strings.Builder
	for _, kv := range safetyDefaults {
		if _, ok := cc.RuntimeParams[kv[0]]; !ok {
			fmt.Fprintf(&set, "SET %s = '%s';", kv[0], kv[1])
		}
	}
	if stmts := set.String(); stmts != "" {
		// On the pgconn config, so both pools and every ConnConfig copy run it.
		cc.AfterConnect = func(ctx context.Context, c *pgconn.PgConn) error {
			_, err := c.Exec(ctx, stmts).ReadAll()
			return err
		}
	}
	cc.DialFunc = dialDatabase
	if cc.ValidateConnect == nil {
		// After a failover the address may still lead to the old primary, now a
		// standby, which answers pings and grants advisory locks but takes no
		// writes. A primary that is only read-only is let in: it still has the
		// alerts to show.
		cc.ValidateConnect = pgconn.ValidateConnectTargetSessionAttrsPrimary
	}
	if cfg.PingTimeout == 0 {
		cfg.PingTimeout = 5 * time.Second
	}
	if cc.ConnectTimeout == 0 {
		cc.ConnectTimeout = 10 * time.Second
	}
	if cc.TLSConfig == nil || cc.TLSConfig.InsecureSkipVerify {
		slog.Warn("database connection does not verify the server certificate; use sslmode=verify-full")
	}

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("creating pool: %w", err)
	}
	lcfg := cfg.Copy()
	lcfg.MaxConns, lcfg.MinConns = int32(o.lockConns), 0 //nolint:gosec // clamped to 1..1024 in WithLockConns; no idle cost until a lock is taken
	locks, err := pgxpool.NewWithConfig(ctx, lcfg)
	if err != nil {
		pool.Close()
		return nil, fmt.Errorf("creating lock pool: %w", err)
	}
	s := &Store{pool: pool, locks: locks, connConfig: cc}
	if err := s.waitReady(ctx); err != nil {
		s.Close()
		return nil, fmt.Errorf("connecting to database: %w", err)
	}
	if err := s.checkVersion(ctx); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

// checkVersion refuses a server on which no replica could become the leader.
func (s *Store) checkVersion(ctx context.Context) error {
	var v string
	if err := s.pool.QueryRow(ctx, "SHOW server_version_num", pgx.QueryExecModeSimpleProtocol).Scan(&v); err != nil {
		return fmt.Errorf("reading the version of the database: %w", err)
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return fmt.Errorf("reading the version of the database: %w", err)
	}
	if n < minServerVersion {
		return fmt.Errorf("the database is Postgres %d; alertdesk needs Postgres 14 or newer", n/10000)
	}
	return nil
}

// waitReady returns nil once the database answers. Installed or restarted
// together with alertdesk it may come up later, so it is asked again until ctx
// ends. What it refuses for another reason than a restart, such as a wrong
// password, is an error at once.
func (s *Store) waitReady(ctx context.Context) error {
	cc := s.connConfig
	for {
		// Longer than a connect, so a silent first host does not hide the next one.
		pctx, cancel := context.WithTimeout(ctx, cc.ConnectTimeout+5*time.Second)
		err := s.Ping(pctx)
		cancel()
		var refused *pgconn.PgError
		if err == nil || errors.As(err, &refused) && !slices.Contains(restarting, refused.Code) {
			return err
		}
		if errors.Is(err, context.DeadlineExceeded) {
			// The pool returns the bare error of the context.
			err = fmt.Errorf("no answer from %s: %w", net.JoinHostPort(cc.Host, strconv.Itoa(int(cc.Port))), err)
		}
		slog.Warn("waiting for the database", "err", err)
		select {
		case <-ctx.Done():
			return err
		case <-time.After(time.Second):
		}
	}
}

// Ping checks that the database is reachable.
func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// Now returns the database clock; use it instead of the local clock for reconciliation.
func (s *Store) Now(ctx context.Context) (time.Time, error) {
	var t time.Time
	err := s.pool.QueryRow(ctx, "SELECT now()").Scan(&t)
	return t, err
}

// DatabaseSize returns the size of the database in bytes, without the WAL.
func (s *Store) DatabaseSize(ctx context.Context) (int64, error) {
	var n int64
	err := s.pool.QueryRow(ctx, "SELECT pg_database_size(current_database())").Scan(&n)
	return n, err
}

// ConnConfig returns a copy of the connection config, with the same session
// settings as the pool, for a dedicated connection via pgx.ConnectConfig.
func (s *Store) ConnConfig() *pgx.ConnConfig { return s.connConfig.Copy() }

// Close releases all pooled connections.
func (s *Store) Close() {
	s.locks.Close()
	s.pool.Close()
}

// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package store_test

import (
	"context"
	"errors"
	"io"
	"maps"
	"net"
	"net/url"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/cicdteam/alertdesk/internal/store"
	"github.com/cicdteam/alertdesk/internal/store/storetest"
)

func TestMigrateIdempotent(t *testing.T) {
	s := storetest.New(t)
	if err := s.Migrate(context.Background()); err != nil {
		t.Errorf("second Migrate() = %v, want nil", err)
	}
}

// A replica that restarts while the database takes no writes must come up: with
// no migration pending there is nothing to write.
func TestMigrateOnReadOnlyDatabase(t *testing.T) {
	if err := openReadOnly(t, storetest.New(t)).Migrate(context.Background()); err != nil {
		t.Errorf("Migrate() of a migrated read-only database = %v, want nil", err)
	}
}

// openReadOnly opens the database of s as one that takes no writes.
func openReadOnly(t *testing.T, s *store.Store) *store.Store {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ro, err := store.Open(ctx, storetest.URL(t, s)+"&default_transaction_read_only=on")
	if err != nil {
		t.Fatalf("Open() of a read-only database = %v, want nil", err)
	}
	t.Cleanup(ro.Close)
	return ro
}

func TestDatabaseSize(t *testing.T) {
	s := storetest.New(t)
	if n, err := s.DatabaseSize(context.Background()); err != nil || n <= 0 {
		t.Errorf("DatabaseSize() = %d, %v, want > 0, nil", n, err)
	}
}

func TestMigrateConcurrent(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	a, err := store.Open(ctx, storetest.URL(t, s))
	if err != nil {
		t.Fatalf("Open() = %v", err)
	}
	defer a.Close()
	b, err := store.Open(ctx, storetest.URL(t, s))
	if err != nil {
		t.Fatalf("Open() = %v", err)
	}
	defer b.Close()

	var wg sync.WaitGroup
	for _, x := range []*store.Store{a, b} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := x.Migrate(ctx); err != nil {
				t.Errorf("Migrate() = %v, want nil", err)
			}
		}()
	}
	wg.Wait()
}

func TestMigrateWaitsWithDeadline(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	conn, err := pgx.ConnectConfig(ctx, s.ConnConfig())
	if err != nil {
		t.Fatalf("ConnectConfig() = %v", err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock(hashtextextended(current_schema() || ':migrate', 0))"); err != nil {
		t.Fatalf("lock = %v", err)
	}

	cctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	if err := s.Migrate(cctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Migrate() = %v, want error wrapping context.DeadlineExceeded", err)
	}
}

func TestOpenAppliesSafetyDefaults(t *testing.T) {
	base := storetest.New(t)
	ctx := context.Background()
	show := func(t *testing.T, u, param string) string {
		t.Helper()
		s, err := store.Open(ctx, u)
		if err != nil {
			t.Fatalf("Open() = %v", err)
		}
		defer s.Close()
		conn, err := pgx.ConnectConfig(ctx, s.ConnConfig())
		if err != nil {
			t.Fatalf("ConnectConfig() = %v", err)
		}
		defer conn.Close(ctx)
		var v string
		if err := conn.QueryRow(ctx, "SHOW "+param).Scan(&v); err != nil {
			t.Fatalf("SHOW %s = %v", param, err)
		}
		return v
	}

	u := storetest.URL(t, base)
	for param, want := range map[string]string{"idle_in_transaction_session_timeout": "1min", "tcp_user_timeout": "30000"} {
		if got, err := base.PoolSetting(ctx, param); got != want || err != nil {
			t.Errorf("pool %s = %q, %v, want %q", param, got, err, want)
		}
	}
	if got, want := show(t, u, "idle_in_transaction_session_timeout"), "1min"; got != want {
		t.Errorf("idle_in_transaction_session_timeout = %q, want %q", got, want)
	}
	if got, want := show(t, u, "tcp_keepalives_idle"), "30"; got != want {
		t.Errorf("tcp_keepalives_idle = %q, want %q", got, want)
	}

	pu, err := url.Parse(u)
	if err != nil {
		t.Fatal(err)
	}
	q := pu.Query()
	q.Set("idle_in_transaction_session_timeout", "5000")
	pu.RawQuery = q.Encode()
	if got, want := show(t, pu.String(), "idle_in_transaction_session_timeout"), "5s"; got != want {
		t.Errorf("explicit idle_in_transaction_session_timeout = %q, want %q", got, want)
	}
}

// PgBouncer refuses startup parameters it does not track, so the safety
// settings must not travel in the startup packet.
func TestOpenSendsNoExtraStartupParams(t *testing.T) {
	u, got := storetest.StartupParams(t)
	if _, err := store.Open(context.Background(), u); err == nil {
		t.Fatal("Open() = nil, want the test server's refusal")
	}
	select {
	case p := <-got:
		if diff := cmp.Diff([]string{"database", "user"}, slices.Sorted(maps.Keys(p))); diff != "" {
			t.Errorf("startup parameters mismatch (-want +got):\n%s", diff)
		}
	default:
		t.Fatal("no connection reached the test server")
	}
}

func TestNow(t *testing.T) {
	s := storetest.New(t)
	got, err := s.Now(context.Background())
	if err != nil {
		t.Fatalf("Now() = %v", err)
	}
	if d := time.Since(got).Abs(); d > 5*time.Second {
		t.Errorf("Now() = %v, differs from local time by %v", got, d)
	}
}

// Snapshots taken before 0011 get their deployment from their document.
func TestMigrateNamesDeployments(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	conn, err := pgx.ConnectConfig(ctx, s.ConnConfig())
	if err != nil {
		t.Fatalf("ConnectConfig() = %v", err)
	}
	defer conn.Close(ctx)
	owner := func(kind, name string) string {
		return `{"owner": {"data": {"workload": {"kind": "` + kind + `", "name": "` + name + `"}}}}`
	}
	tests := []struct{ key, data, summary, want string }{
		{"deployment", owner("Deployment", "api"), `{"pods": 1}`, `{"pods": 1, "deployment": "api"}`},
		{"other kind", owner("StatefulSet", "db"), `{"pods": 1}`, `{"pods": 1}`},
		{"no owner", `{}`, `{"pods": 1}`, `{"pods": 1}`},
	}
	for _, tt := range tests {
		if _, err := conn.Exec(ctx, `INSERT INTO snapshots (cluster, target_key, status, data, summary)
			VALUES ('c', $1, 'ok', $2::text::jsonb, $3::text::jsonb)`, tt.key, tt.data, tt.summary); err != nil {
			t.Fatalf("inserting %s: %v", tt.key, err)
		}
	}
	q, err := os.ReadFile("migrations/0011_summary_deployment.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, string(q)); err != nil {
		t.Fatalf("0011 = %v", err)
	}
	for _, tt := range tests {
		var ok bool
		if err := conn.QueryRow(ctx, `SELECT summary = $2::text::jsonb FROM snapshots WHERE target_key = $1`, tt.key, tt.want).Scan(&ok); err != nil {
			t.Fatalf("reading %s: %v", tt.key, err)
		}
		if !ok {
			t.Errorf("%s: summary differs from %s", tt.key, tt.want)
		}
	}
}

// Installed together with its database, alertdesk starts first.
func TestOpenWaitsForTheDatabase(t *testing.T) {
	base := storetest.URL(t, storetest.New(t))
	for _, tt := range []struct{ name, code string }{
		{name: "no answer yet"},
		{name: "starting up", code: "57P03"},
		{name: "shut down by an administrator", code: "57P01"},
		{name: "shut down by a crash", code: "57P02"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			s, err := store.Open(ctx, lateDatabase(t, base, tt.code))
			if err != nil {
				t.Fatalf("Open() = %v, want nil once the server is up", err)
			}
			s.Close()
		})
	}
}

// The pool gives up with the bare error of the context.
func TestOpenNamesTheSilentServer(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listening: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	addr := ln.Addr().String()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	s, err := store.Open(ctx, "postgres://alertdesk:secret@"+addr+"/alertdesk?sslmode=disable")
	if err == nil {
		s.Close()
		t.Fatal("Open() = nil, want an error once the context ends")
	}
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), addr) {
		t.Errorf("Open() = %v, want context.DeadlineExceeded with the address %s", err, addr)
	}
}

// A standby accepts connections, answers pings and grants advisory locks, but
// refuses every write, so it must not pass for the database.
func TestOpenRefusesStandby(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	s, err := store.Open(ctx, fakeDatabase(t, map[string]string{"select pg_is_in_recovery()": "t", "SHOW server_version_num": "180000"}))
	if err == nil {
		s.Close()
		t.Fatal("Open() of a standby = nil, want an error")
	}
	if !strings.Contains(err.Error(), "standby") {
		t.Errorf("Open() of a standby = %v, want an error that says so", err)
	}
}

func TestOpenChecksServerVersion(t *testing.T) {
	for _, tt := range []struct {
		version string
		wantErr bool
	}{
		{version: "130022", wantErr: true},
		{version: "140000"},
	} {
		t.Run(tt.version, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			s, err := store.Open(ctx, fakeDatabase(t, map[string]string{"select pg_is_in_recovery()": "f", "SHOW server_version_num": tt.version}))
			if err == nil {
				s.Close()
			}
			if (err != nil) != tt.wantErr || err != nil && !strings.Contains(err.Error(), "Postgres 14") {
				t.Errorf("Open() = %v, want an error that names Postgres 14: %v", err, tt.wantErr)
			}
		})
	}
}

// A database host that dies closes no connection: without a limit on the
// socket a query waits about 16 minutes for the kernel to give up.
func TestConnectionsGiveUpOnDeadPeer(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the socket option exists on Linux only")
	}
	s := storetest.New(t)
	ctx := context.Background()
	conn, err := pgx.ConnectConfig(ctx, s.ConnConfig())
	if err != nil {
		t.Fatalf("ConnectConfig() = %v", err)
	}
	defer conn.Close(ctx)
	raw, err := conn.PgConn().Conn().(*net.TCPConn).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var got int
	var optErr error
	if err := raw.Control(func(fd uintptr) {
		got, optErr = syscall.GetsockoptInt(int(fd), syscall.IPPROTO_TCP, store.TCPUserTimeout)
	}); err != nil || optErr != nil {
		t.Fatalf("reading TCP_USER_TIMEOUT: %v, %v", err, optErr)
	}
	if got != 30000 {
		t.Errorf("TCP_USER_TIMEOUT = %d ms, want 30000", got)
	}
	// The ping of an idle connection finds out sooner, and also behind a proxy.
	if got, want := s.PoolPingTimeout(), 5*time.Second; got != want {
		t.Errorf("PingTimeout of the pool = %v, want %v", got, want)
	}
}

// fakeDatabase starts a server that lets everyone in and answers each query of
// answers with one row of one column, every other one with nothing. It returns
// its URL.
func fakeDatabase(t *testing.T, answers map[string]string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listening: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				b := pgproto3.NewBackend(c, c)
				if _, err := b.ReceiveStartupMessage(); err != nil {
					return
				}
				b.Send(&pgproto3.AuthenticationOk{})
				b.Send(&pgproto3.ParameterStatus{Name: "standard_conforming_strings", Value: "on"})
				b.Send(&pgproto3.ParameterStatus{Name: "client_encoding", Value: "UTF8"})
				b.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
				for b.Flush() == nil {
					m, err := b.Receive()
					if err != nil {
						return
					}
					q, ok := m.(*pgproto3.Query)
					if !ok {
						return
					}
					if v, ok := answers[q.String]; ok {
						b.Send(&pgproto3.RowDescription{Fields: []pgproto3.FieldDescription{{Name: []byte("v"), DataTypeOID: 25, DataTypeSize: -1, TypeModifier: -1}}})
						b.Send(&pgproto3.DataRow{Values: [][]byte{[]byte(v)}})
					}
					b.Send(&pgproto3.CommandComplete{CommandTag: []byte("OK")})
					b.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
				}
			}()
		}
	}()
	return "postgres://alertdesk@" + ln.Addr().String() + "/alertdesk?sslmode=disable"
}

// lateDatabase returns databaseURL behind a proxy that drops the first
// connection, with an error of that SQLSTATE unless code is empty. It keeps its
// port all the time: one freed and bound again may be taken in between.
func lateDatabase(t *testing.T, databaseURL, code string) string {
	t.Helper()
	u, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatalf("parsing the test URL: %v", err)
	}
	db := u.Host
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listening: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	u.Host = ln.Addr().String()
	go func() {
		for first := true; ; first = false {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			if !first {
				go proxy(c, db)
				continue
			}
			if code != "" {
				b := pgproto3.NewBackend(c, c)
				_, _ = b.ReceiveStartupMessage()
				b.Send(&pgproto3.ErrorResponse{Severity: "FATAL", Code: code, Message: "refused by the test server"})
				_ = b.Flush()
			}
			_ = c.Close()
		}
	}()
	return u.String()
}

// proxy copies between c and addr until either side closes.
func proxy(c net.Conn, addr string) {
	defer func() { _ = c.Close() }()
	d, err := net.Dial("tcp", addr)
	if err != nil {
		return
	}
	go func() {
		_, _ = io.Copy(d, c)
		_ = d.Close()
	}()
	_, _ = io.Copy(c, d)
}

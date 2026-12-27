// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package leader

import (
	"context"
	"io"
	"maps"
	"net"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/jackc/pgx/v5"

	"github.com/cicdteam/alertdesk/internal/store"
	"github.com/cicdteam/alertdesk/internal/store/storetest"
)

const (
	check = 100 * time.Millisecond
	wait  = 10 * time.Second // upper bound of polling loops, not a sleep
	// failoverBound is the required failover latency, measured from the
	// cancel or the kill.
	failoverBound = time.Second
)

// runner is one Run in a goroutine whose lead calls are observable.
type runner struct {
	cancel  context.CancelFunc
	done    chan struct{}
	leading atomic.Int32
	ctxs    chan context.Context // every ctx passed to lead
}

func start(t *testing.T, s *store.Store, name string, concurrent *atomic.Int32, maxSeen *atomic.Int32) *runner {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r := &runner{cancel: cancel, done: make(chan struct{}), ctxs: make(chan context.Context, 100)}
	go func() {
		defer close(r.done)
		_ = Run(ctx, s.ConnConfig(), name, check, func(lctx context.Context) {
			r.leading.Add(1)
			defer r.leading.Add(-1)
			if concurrent != nil {
				n := concurrent.Add(1)
				defer concurrent.Add(-1)
				for {
					m := maxSeen.Load()
					if n <= m || maxSeen.CompareAndSwap(m, n) {
						break
					}
				}
			}
			r.ctxs <- lctx
			<-lctx.Done()
		})
	}()
	t.Cleanup(func() {
		cancel()
		<-r.done
	})
	return r
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	eventuallyWithin(t, wait, what, cond)
}

func eventuallyWithin(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (r *runner) isLeading() bool { return r.leading.Load() == 1 }

func TestRunSingleLeader(t *testing.T) {
	s := storetest.New(t)
	var cur, maxSeen atomic.Int32
	a := start(t, s, "test", &cur, &maxSeen)
	b := start(t, s, "test", &cur, &maxSeen)
	eventually(t, "a leader", func() bool { return a.isLeading() || b.isLeading() })
	time.Sleep(10 * check) // soak: a second leader must not appear
	if got := maxSeen.Load(); got != 1 {
		t.Errorf("max concurrent leaders = %d, want 1", got)
	}
	if a.isLeading() == b.isLeading() {
		t.Errorf("leading a=%v b=%v, want exactly one", a.isLeading(), b.isLeading())
	}
}

func TestRunFailover(t *testing.T) {
	s := storetest.New(t)
	a := start(t, s, "test", nil, nil)
	eventually(t, "a to lead", a.isLeading)
	b := start(t, s, "test", nil, nil)
	a.cancel()
	eventuallyWithin(t, failoverBound, "b to lead after cancel", b.isLeading)
}

func TestRunFailoverOnTerminatedBackend(t *testing.T) {
	s := storetest.New(t)
	var mu sync.Mutex
	var pids []int
	testConnHook = func(c *pgx.Conn) {
		mu.Lock()
		defer mu.Unlock()
		pids = append(pids, int(c.PgConn().PID()))
	}
	t.Cleanup(func() { testConnHook = nil })

	a := start(t, s, "test", nil, nil)
	b := start(t, s, "test", nil, nil)
	eventually(t, "a leader", func() bool { return a.isLeading() || b.isLeading() })
	first, second := a, b
	if !a.isLeading() {
		first, second = b, a
	}
	firstCtx := <-first.ctxs
	mu.Lock()
	if len(pids) != 1 {
		mu.Unlock()
		t.Fatalf("hook calls = %d, want 1", len(pids))
	}
	pid := pids[0]
	mu.Unlock()

	conn, err := pgx.ConnectConfig(context.Background(), s.ConnConfig())
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(context.Background(), "SELECT pg_terminate_backend($1)", pid); err != nil {
		t.Fatalf("pg_terminate_backend(%d) = %v", pid, err)
	}
	killed := time.Now()
	select {
	case <-firstCtx.Done():
	case <-time.After(failoverBound):
		t.Fatalf("first lead ctx not cancelled within %v", failoverBound)
	}
	eventuallyWithin(t, failoverBound-time.Since(killed), "second to lead after kill", second.isLeading)
}

func TestRunSetsIdleSessionTimeout(t *testing.T) {
	s := storetest.New(t)
	got := make(chan string, 1)
	testConnHook = func(c *pgx.Conn) {
		var v string
		if err := c.QueryRow(context.Background(), "SHOW idle_session_timeout").Scan(&v); err != nil {
			v = err.Error()
		}
		select {
		case got <- v:
		default:
		}
	}
	t.Cleanup(func() { testConnHook = nil })
	start(t, s, "test", nil, nil)
	select {
	case v := <-got:
		if v != "300ms" {
			t.Errorf("idle_session_timeout = %q, want %q", v, "300ms")
		}
	case <-time.After(wait):
		t.Fatal("hook not called")
	}
}

// PgBouncer refuses startup parameters it does not track, so
// idle_session_timeout must not travel in the startup packet.
func TestRunSendsNoExtraStartupParams(t *testing.T) {
	u, got := storetest.StartupParams(t)
	cc, err := pgx.ParseConfig(u)
	if err != nil {
		t.Fatalf("ParseConfig() = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = Run(ctx, cc, "test", check, func(context.Context) {})
	}()
	defer func() {
		cancel()
		<-done
	}()
	select {
	case p := <-got:
		if diff := cmp.Diff([]string{"database", "user"}, slices.Sorted(maps.Keys(p))); diff != "" {
			t.Errorf("startup parameters mismatch (-want +got):\n%s", diff)
		}
	case <-time.After(wait):
		t.Fatal("no connection reached the test server")
	}
}

func TestRunSchemasDoNotShareLeader(t *testing.T) {
	a := start(t, storetest.New(t), "test", nil, nil)
	b := start(t, storetest.New(t), "test", nil, nil)
	eventually(t, "both to lead", func() bool { return a.isLeading() && b.isLeading() })
}

func TestRunReleasesOnReturn(t *testing.T) {
	s := storetest.New(t)
	a := start(t, s, "test", nil, nil)
	eventually(t, "a to lead", a.isLeading)
	a.cancel()
	<-a.done

	ctx := context.Background()
	conn, err := pgx.ConnectConfig(ctx, s.ConnConfig())
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer conn.Close(ctx)
	var ok bool
	err = conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtextextended(current_schema() || ':' || $1::text, 0))`, "test").Scan(&ok)
	if err != nil {
		t.Fatalf("pg_try_advisory_lock = %v", err)
	}
	if !ok {
		t.Error("pg_try_advisory_lock = false after Run returned, want true")
	}
}

// A proxy between the replica and a database host that died acknowledges the
// query itself, so the socket never gives up: the candidate has to.
func TestCandidateGivesUpOnSilentQuery(t *testing.T) {
	s := storetest.New(t)
	holder := start(t, s, "silent", nil, nil)
	defer holder.cancel()
	<-holder.ctxs

	cc := s.ConnConfig()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listening: %v", err)
	}
	defer ln.Close()
	db := net.JoinHostPort(cc.Host, strconv.Itoa(int(cc.Port)))
	conns := make(chan struct{}, 100)
	silent := make(chan struct{})
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			d, err := net.Dial("tcp", db)
			if err != nil {
				_ = c.Close()
				continue
			}
			conns <- struct{}{}
			go func() {
				_, _ = io.Copy(d, c)
				_ = d.Close()
			}()
			go func() {
				b := make([]byte, 4096)
				for {
					n, err := d.Read(b)
					select {
					case <-silent:
						return // a dead host answers nothing and closes nothing
					default:
					}
					if err != nil {
						_ = c.Close()
						return
					}
					_, _ = c.Write(b[:n])
				}
			}()
		}
	}()
	addr := ln.Addr().(*net.TCPAddr)
	cc.Host, cc.Port, cc.Fallbacks = addr.IP.String(), uint16(addr.Port), nil //nolint:gosec // a port

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = Run(ctx, cc, "silent", check, func(context.Context) {})
	}()
	defer func() {
		cancel()
		<-done
	}()
	<-conns
	time.Sleep(2 * check) // competing by now
	close(silent)
	select {
	case <-conns:
	case <-time.After(5 * time.Second):
		t.Error("the candidate still waits for the answer to its lock query after 5 s")
	}
}

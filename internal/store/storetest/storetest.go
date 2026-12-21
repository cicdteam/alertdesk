// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

// Package storetest provides Postgres-backed stores for tests.
package storetest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net"
	"net/url"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/cicdteam/alertdesk/internal/store"
)

const envURL = "ALERTDESK_TEST_DATABASE_URL"

// New returns a migrated Store in a fresh schema, dropped on cleanup.
func New(t *testing.T) *store.Store {
	t.Helper()
	base := os.Getenv(envURL)
	if base == "" {
		t.Skip(envURL + " not set; run make db-up")
	}
	ctx := context.Background()
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatalf("rand.Read() = %v", err)
	}
	schema := "t_" + hex.EncodeToString(b[:])

	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatalf("connecting to test database: %v", err)
	}
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		_ = admin.Close(ctx)
		t.Fatalf("creating schema: %v", err)
	}
	t.Cleanup(func() {
		defer func() { _ = admin.Close(ctx) }()
		if _, err := admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Errorf("dropping schema %s: %v", schema, err)
		}
	})

	u, err := url.Parse(base)
	if err != nil {
		t.Fatalf("parsing %s: %v", envURL, err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()

	s, err := store.Open(ctx, u.String())
	if err != nil {
		t.Fatalf("store.Open() = %v", err)
	}
	t.Cleanup(s.Close)
	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("Migrate() = %v", err)
	}
	return s
}

// URL returns the test database URL with search_path set to s's schema, for
// tests that need a second Store on the same schema.
func URL(t *testing.T, s *store.Store) string {
	t.Helper()
	u, err := url.Parse(os.Getenv(envURL))
	if err != nil {
		t.Fatalf("parsing %s: %v", envURL, err)
	}
	q := u.Query()
	q.Set("search_path", s.ConnConfig().RuntimeParams["search_path"])
	u.RawQuery = q.Encode()
	return u.String()
}

// StartupParams starts a server that records the startup parameters of the
// first connection and refuses every connection, as PgBouncer refuses one
// with a parameter it does not track. It returns a URL of that server.
func StartupParams(t *testing.T) (string, <-chan map[string]string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listening: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	got := make(chan map[string]string, 1)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			b := pgproto3.NewBackend(c, c)
			if m, err := b.ReceiveStartupMessage(); err == nil {
				if sm, ok := m.(*pgproto3.StartupMessage); ok {
					select {
					case got <- sm.Parameters:
					default:
					}
				}
			}
			b.Send(&pgproto3.ErrorResponse{Severity: "FATAL", Code: "08P01", Message: "refused by the test server"})
			_ = b.Flush()
			_ = c.Close()
		}
	}()
	return "postgres://alertdesk@" + ln.Addr().String() + "/alertdesk?sslmode=disable", got
}

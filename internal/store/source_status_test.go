// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cicdteam/alertdesk/internal/store"
	"github.com/cicdteam/alertdesk/internal/store/storetest"
)

func webhookAt(t *testing.T, s *store.Store, source string) *time.Time {
	t.Helper()
	ctx := context.Background()
	c, err := pgx.ConnectConfig(ctx, s.ConnConfig())
	if err != nil {
		t.Fatalf("connecting: %v", err)
	}
	defer func() { _ = c.Close(ctx) }()
	var webhook *time.Time
	err = c.QueryRow(ctx, "SELECT last_webhook_at FROM source_status WHERE source=$1", source).Scan(&webhook)
	if err != nil {
		t.Fatalf("reading source_status: %v", err)
	}
	return webhook
}

func TestRecordWebhook(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	if err := s.RecordWebhook(ctx, "prod-1"); err != nil {
		t.Fatalf("RecordWebhook() = %v", err)
	}
	w1 := webhookAt(t, s, "prod-1")
	if w1 == nil {
		t.Fatal("after first call last_webhook_at = nil, want set")
	}
	if err := s.RecordWebhook(ctx, "prod-1"); err != nil {
		t.Fatalf("second RecordWebhook() = %v", err)
	}
	if w2 := webhookAt(t, s, "prod-1"); !w2.After(*w1) {
		t.Errorf("last_webhook_at %v not after %v", w2, w1)
	}
}

// heartbeats returns the heartbeats SourceStatuses reports for source.
func heartbeats(t *testing.T, s *store.Store, source string) map[string]time.Time {
	t.Helper()
	sts, err := s.SourceStatuses(context.Background())
	if err != nil {
		t.Fatalf("SourceStatuses() = %v", err)
	}
	for _, st := range sts {
		if st.Source == source {
			return st.Heartbeats
		}
	}
	t.Fatalf("SourceStatuses() = %+v, want source %q", sts, source)
	return nil
}

func TestRecordHeartbeat(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	if err := s.RecordHeartbeat(ctx, "central", []string{"prod-1"}); err != nil {
		t.Fatalf("RecordHeartbeat(prod-1) = %v", err)
	}
	hb := heartbeats(t, s, "central")
	first, ok := hb["prod-1"]
	if !ok || first.IsZero() || len(hb) != 1 {
		t.Fatalf("heartbeats = %v, want prod-1 only", hb)
	}
	if err := s.RecordHeartbeat(ctx, "central", []string{"prod-1", "prod-2", "prod-2"}); err != nil {
		t.Fatalf("RecordHeartbeat(prod-1, prod-2, prod-2) = %v", err)
	}
	hb = heartbeats(t, s, "central")
	if !hb["prod-1"].After(first) || hb["prod-2"].IsZero() || len(hb) != 2 {
		t.Errorf("heartbeats = %v, want prod-1 after %v and prod-2 set", hb, first)
	}
	if err := s.RecordHeartbeat(ctx, "central", nil); err != nil {
		t.Errorf("RecordHeartbeat(nil) = %v", err)
	}
}

func TestRecordPoll(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	read := func() (ok, errAt *time.Time, text string) {
		t.Helper()
		c, err := pgx.ConnectConfig(ctx, s.ConnConfig())
		if err != nil {
			t.Fatalf("connecting: %v", err)
		}
		defer func() { _ = c.Close(ctx) }()
		err = c.QueryRow(ctx, "SELECT last_poll_ok_at, last_poll_error_at, last_poll_error FROM source_status WHERE source='p'").Scan(&ok, &errAt, &text)
		if err != nil {
			t.Fatalf("reading source_status: %v", err)
		}
		return ok, errAt, text
	}
	if err := s.RecordPoll(ctx, "p", ""); err != nil {
		t.Fatalf("RecordPoll(ok) = %v", err)
	}
	ok1, errAt, text := read()
	if ok1 == nil || errAt != nil || text != "" {
		t.Fatalf("after success ok=%v err=%v text=%q", ok1, errAt, text)
	}
	if err := s.RecordPoll(ctx, "p", "boom"); err != nil {
		t.Fatalf("RecordPoll(err) = %v", err)
	}
	ok2, errAt, text := read()
	if errAt == nil || text != "boom" || !ok2.Equal(*ok1) {
		t.Fatalf("after failure ok=%v err=%v text=%q", ok2, errAt, text)
	}
	if err := s.RecordPoll(ctx, "p", ""); err != nil {
		t.Fatalf("RecordPoll(ok) = %v", err)
	}
	ok3, _, text2 := read()
	if text2 != "boom" || !ok3.After(*ok1) {
		t.Errorf("later success: ok=%v (first %v) text=%q, want newer ok and kept text", ok3, ok1, text2)
	}
}

func TestSourceStatuses(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	if err := s.RecordWebhook(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordPoll(ctx, "a", "boom"); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordHeartbeat(ctx, "b", []string{"prod-1"}); err != nil {
		t.Fatal(err)
	}
	got, err := s.SourceStatuses(ctx)
	if err != nil {
		t.Fatalf("SourceStatuses() = %v", err)
	}
	if len(got) != 2 || got[0].Source != "a" || got[1].Source != "b" {
		t.Fatalf("SourceStatuses() = %+v, want a then b", got)
	}
	if got[0].LastPollError != "boom" || got[0].LastPollErrorAt.IsZero() || !got[0].LastWebhookAt.IsZero() {
		t.Errorf("source a = %+v, want poll error set, webhook zero", got[0])
	}
	if got[1].LastWebhookAt.IsZero() || !got[1].LastPollOKAt.IsZero() || got[1].Heartbeats["prod-1"].IsZero() {
		t.Errorf("source b = %+v, want webhook and heartbeat of prod-1 set, poll ok zero", got[1])
	}
	if len(got[0].Heartbeats) != 0 {
		t.Errorf("source a heartbeats = %v, want none", got[0].Heartbeats)
	}
}

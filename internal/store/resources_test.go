// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/cicdteam/alertdesk/internal/store"
	"github.com/cicdteam/alertdesk/internal/store/storetest"
)

func saveResources(t *testing.T, s *store.Store, id int64, r store.AlertResources) {
	t.Helper()
	if err := s.SaveAlertResources(context.Background(), id, r); err != nil {
		t.Fatalf("SaveAlertResources(%d, %v) = %v", id, r.Until, err)
	}
}

func checkResources(t *testing.T, s *store.Store, id int64, want store.AlertResources) {
	t.Helper()
	got, err := s.AlertResourcesOf(context.Background(), id)
	if err != nil {
		t.Fatalf("AlertResourcesOf(%d) = %v", id, err)
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("AlertResourcesOf(%d) mismatch (-want +got):\n%s", id, diff)
	}
}

func TestSaveAlertResources(t *testing.T) {
	s := storetest.New(t)
	id := upsert(t, s, firing("f1", t0), web).ID
	other := upsert(t, s, firing("f2", t0), web).ID
	// JSONB would reorder the keys and rewrite the number and the spaces.
	first := store.AlertResources{Until: t0, Data: json.RawMessage(`{"memory":[1.5e3,  2], "cpu":null}`)}
	saveResources(t, s, id, first)
	saveResources(t, s, other, first)
	checkResources(t, s, id, first)

	later := store.AlertResources{Until: t0.Add(time.Minute), Data: json.RawMessage(`{"memory":[3]}`)}
	saveResources(t, s, id, later)
	checkResources(t, s, id, later)
	checkResources(t, s, other, first)
}

func TestSaveAlertResourcesKeepsLater(t *testing.T) {
	s := storetest.New(t)
	id := upsert(t, s, firing("f1", t0), web).ID
	stored := store.AlertResources{Until: t0, Data: json.RawMessage(`{"memory":[1]}`)}
	saveResources(t, s, id, stored)
	for _, tc := range []struct {
		name  string
		until time.Time
	}{
		{name: "earlier", until: t0.Add(-time.Minute)},
		{name: "same", until: t0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			saveResources(t, s, id, store.AlertResources{Until: tc.until, Data: json.RawMessage(`{"memory":[2]}`)})
			checkResources(t, s, id, stored)
		})
	}
}

func TestAlertResourcesOfNotFound(t *testing.T) {
	s := storetest.New(t)
	if _, err := s.AlertResourcesOf(context.Background(), 42); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("AlertResourcesOf() err = %v, want ErrNotFound", err)
	}
}

func TestAlertResourcesCascade(t *testing.T) {
	s := storetest.New(t)
	id := upsert(t, s, resolved("f1", t0, t0.Add(time.Minute)), web).ID
	saveResources(t, s, id, store.AlertResources{Until: t0, Data: json.RawMessage(`{}`)})
	if _, err := s.DeleteResolvedBefore(context.Background(), t0.Add(time.Hour)); err != nil {
		t.Fatalf("DeleteResolvedBefore() = %v", err)
	}
	if got := queryInt(t, s, "SELECT count(*) FROM alert_resources"); got != 0 {
		t.Errorf("alert_resources rows = %d, want 0", got)
	}
}

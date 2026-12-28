// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package rules

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/prom"
	"github.com/cicdteam/alertdesk/internal/store"
)

type fetcherStub struct {
	groups []prom.RuleGroup
	err    error
}

func (f fetcherStub) Rules(context.Context) ([]prom.RuleGroup, error) { return f.groups, f.err }

// fetcherFunc adapts a func to Fetcher.
type fetcherFunc func(context.Context) ([]prom.RuleGroup, error)

func (f fetcherFunc) Rules(ctx context.Context) ([]prom.RuleGroup, error) { return f(ctx) }

type storeFake struct {
	mu         sync.Mutex
	now        time.Time // what Now returns
	nowErr     error
	replaceErr error
	replaced   map[store.RuleOrigin][]store.Rule
	readStarts map[store.RuleOrigin]time.Time
	errs       map[store.RuleOrigin]string
	added      []store.RuleOrigin
	pruned     []store.RuleOrigin
	prunes     int
}

func (s *storeFake) AddRuleSources(_ context.Context, origins []store.RuleOrigin) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.added = append(s.added, origins...)
	return nil
}

func (s *storeFake) addedOrigins() []store.RuleOrigin {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.added)
}

func (s *storeFake) Now(context.Context) (time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.now, s.nowErr
}

func (s *storeFake) setNow(t time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.now = t
}

func (s *storeFake) ReplaceRules(_ context.Context, o store.RuleOrigin, readStart time.Time, r []store.Rule) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.replaced == nil {
		s.replaced = map[store.RuleOrigin][]store.Rule{}
		s.readStarts = map[store.RuleOrigin]time.Time{}
	}
	if s.replaceErr != nil {
		return s.replaceErr
	}
	s.replaced[o] = r
	s.readStarts[o] = readStart
	return nil
}

func (s *storeFake) RecordRulesError(_ context.Context, o store.RuleOrigin, e string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.errs == nil {
		s.errs = map[store.RuleOrigin]string{}
	}
	s.errs[o] = e
	return nil
}

func (s *storeFake) PruneRules(_ context.Context, keep []store.RuleOrigin) error {
	s.pruned = keep
	s.prunes++
	return nil
}

func newTestPoller(st Store, f map[store.RuleOrigin]Fetcher) *Poller {
	return NewPoller(&config.Config{RulesInterval: time.Minute}, st, f, NewMetrics(prometheus.NewRegistry()), slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func TestPollerReplacesAndKeepsOnError(t *testing.T) {
	ok := store.RuleOrigin{Cluster: "prod-1", Origin: 0}
	bad := store.RuleOrigin{Cluster: "prod-2", Origin: 0}
	evalAt := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	f := map[store.RuleOrigin]Fetcher{
		ok: fetcherStub{groups: []prom.RuleGroup{{Name: "g", File: "f.yml", Rules: []prom.APIRule{
			{
				Type: "alerting", Name: "A", Query: "up == 0", Duration: 5 * time.Minute, Labels: lbl("severity", "page"),
				State: "firing", Health: "ok", LastEvaluation: evalAt, Alerts: []prom.APIAlert{
					{Labels: lbl("alertname", "A", "pod", "p2"), State: "pending"},
					{Labels: lbl("alertname", "A", "pod", "p1"), State: "firing"},
					{Labels: lbl("alertname", "A", "pod", "p3"), State: "inactive"},
				},
			},
			{Type: "recording", Name: "r", Query: "sum(up)"},
		}}}},
		bad: fetcherStub{err: errors.New("boom")},
	}
	st := &storeFake{}
	newTestPoller(st, f).PollOnce(context.Background())

	if len(st.replaced) != 1 {
		t.Fatalf("ReplaceRules called for %d origins, want 1", len(st.replaced))
	}
	want := []store.Rule{{
		Cluster: "prod-1", Origin: 0, Group: "g", File: "f.yml", Name: "A", Expr: "up == 0",
		For: 5 * time.Minute, Labels: lbl("severity", "page"), State: "firing", Health: "ok", LastEvaluation: evalAt,
		// The firing ones come first.
		ActiveCount: 2, FiringCount: 1, Active: []map[string]string{lbl("alertname", "A", "pod", "p1"), lbl("alertname", "A", "pod", "p2")},
	}}
	if diff := cmp.Diff(want, st.replaced[ok]); diff != "" {
		t.Errorf("replaced rules mismatch (-want +got):\n%s", diff)
	}
	if st.errs[bad] != "boom" || len(st.errs) != 1 {
		t.Errorf("recorded errors = %v, want only prod-2: boom", st.errs)
	}
	if len(st.pruned) != 2 {
		t.Errorf("PruneRules keep = %v, want both origins", st.pruned)
	}
}

func TestPollerCapsActive(t *testing.T) {
	o := store.RuleOrigin{Cluster: "prod-1"}
	alerts := []prom.APIAlert{{Labels: lbl("alertname", "A"), State: "pending"}}
	for i := range 249 {
		alerts = append(alerts, prom.APIAlert{Labels: lbl("alertname", "A", "n", string(rune('a'+i%26))), State: "firing"})
	}
	f := map[store.RuleOrigin]Fetcher{o: fetcherStub{groups: []prom.RuleGroup{{Name: "g", Rules: []prom.APIRule{
		{Type: "alerting", Name: "A", LastError: strings.Repeat("x", 1000), Alerts: alerts},
	}}}}}
	st := &storeFake{}
	newTestPoller(st, f).PollOnce(context.Background())
	r := st.replaced[o][0]
	if len(r.Active) != 200 || r.ActiveCount != 250 || r.FiringCount != 249 {
		t.Errorf("len(Active) = %d, ActiveCount = %d, FiringCount = %d, want 200, 250, 249", len(r.Active), r.ActiveCount, r.FiringCount)
	}
	if len(r.LastError) != 512 {
		t.Errorf("len(LastError) = %d, want 512", len(r.LastError))
	}
}

func TestPollerCutsErrorText(t *testing.T) {
	o := store.RuleOrigin{Cluster: "prod-1"}
	st := &storeFake{}
	newTestPoller(st, map[store.RuleOrigin]Fetcher{o: fetcherStub{err: errors.New(strings.Repeat("e", 1000))}}).PollOnce(context.Background())
	if got := len(st.errs[o]); got != 512 {
		t.Errorf("len(recorded error) = %d, want 512", got)
	}
}

func TestPollerSkipsPruneWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	st := &storeFake{}
	newTestPoller(st, map[store.RuleOrigin]Fetcher{{Cluster: "prod-1"}: fetcherStub{}}).PollOnce(ctx)
	if st.prunes != 0 {
		t.Errorf("PruneRules calls = %d, want 0 after cancel", st.prunes)
	}
}

// TestPollerDatesTheReadByItsStart: the rules are stored as of the database
// time read before the fetch, not after it.
func TestPollerDatesTheReadByItsStart(t *testing.T) {
	o := store.RuleOrigin{Cluster: "prod-1"}
	start := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	st := &storeFake{now: start}
	slow := fetcherFunc(func(context.Context) ([]prom.RuleGroup, error) {
		st.setNow(start.Add(time.Minute)) // the database clock moves on while the read runs
		return nil, nil
	})
	newTestPoller(st, map[store.RuleOrigin]Fetcher{o: slow}).PollOnce(context.Background())
	if got := st.readStarts[o]; !got.Equal(start) {
		t.Errorf("ReplaceRules read start = %v, want %v", got, start)
	}
}

func TestPollerSkipsReadWithoutDatabaseTime(t *testing.T) {
	o := store.RuleOrigin{Cluster: "prod-1"}
	st := &storeFake{nowErr: errors.New("db down")}
	fetched := false
	f := fetcherFunc(func(context.Context) ([]prom.RuleGroup, error) {
		fetched = true
		return nil, nil
	})
	newTestPoller(st, map[store.RuleOrigin]Fetcher{o: f}).PollOnce(context.Background())
	if fetched || len(st.replaced) != 0 {
		t.Errorf("fetched = %v, replaced = %v, want no read without the database time", fetched, st.replaced)
	}
	if want := "rules not stored: database error"; st.errs[o] != want {
		t.Errorf("recorded error = %q, want %q", st.errs[o], want)
	}
}

// TestPollerAddsOriginsBeforeReading: every configured origin has its row
// before any read finishes, so one that has not answered yet holds back the
// rule check of its cluster instead of being left out of it.
func TestPollerAddsOriginsBeforeReading(t *testing.T) {
	o0, o1 := store.RuleOrigin{Cluster: "prod-1"}, store.RuleOrigin{Cluster: "prod-1", Origin: 1}
	st := &storeFake{}
	f := fetcherFunc(func(context.Context) ([]prom.RuleGroup, error) {
		got := st.addedOrigins()
		if !slices.Contains(got, o0) || !slices.Contains(got, o1) {
			t.Errorf("rule sources added before a fetch = %v, want %v and %v", got, o0, o1)
		}
		return nil, nil
	})
	newTestPoller(st, map[store.RuleOrigin]Fetcher{o0: f, o1: f}).PollOnce(context.Background())
	if len(st.replaced) != 2 {
		t.Errorf("ReplaceRules called for %d origins, want 2", len(st.replaced))
	}
}

// TestPollerRecordsFailedStore: rules that could not be stored leave the old
// ones in place, so the source must say that they are not current.
func TestPollerRecordsFailedStore(t *testing.T) {
	o := store.RuleOrigin{Cluster: "prod-1"}
	st := &storeFake{replaceErr: errors.New("inserting rules: SQLSTATE 22P05")}
	var log strings.Builder
	NewPoller(&config.Config{RulesInterval: time.Minute}, st, map[store.RuleOrigin]Fetcher{o: fetcherStub{}}, nil,
		slog.New(slog.NewTextHandler(&log, nil))).PollOnce(context.Background())
	if want := "rules not stored: database error"; st.errs[o] != want {
		t.Errorf("recorded error = %q, want %q", st.errs[o], want)
	}
	if !strings.Contains(log.String(), "SQLSTATE 22P05") {
		t.Errorf("log = %q, want the error of the database in it", log.String())
	}
}

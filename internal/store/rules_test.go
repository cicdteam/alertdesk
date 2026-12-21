// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package store_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/cicdteam/alertdesk/internal/store"
	"github.com/cicdteam/alertdesk/internal/store/storetest"
)

func rule(cluster string, origin int, group, name string) store.Rule {
	return store.Rule{
		Cluster: cluster, Origin: origin, Group: group, File: "f.yml", Name: name, Expr: "up == 0",
		For: 5 * time.Minute, Labels: map[string]string{"severity": "critical"},
		Annotations: map[string]string{"summary": "s"}, State: "firing", Health: "ok",
		LastEvaluation: t0, ActiveCount: 1,
	}
}

func names(rs []store.Rule) []string {
	var out []string
	for _, r := range rs {
		out = append(out, r.Name)
	}
	return out
}

func TestReplaceRulesSwapsOneOrigin(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	o0, o1 := store.RuleOrigin{Cluster: "c1", Origin: 0}, store.RuleOrigin{Cluster: "c1", Origin: 1}
	if err := s.ReplaceRules(ctx, o0, dbNow(t, s), []store.Rule{rule("c1", 0, "g", "A"), rule("c1", 0, "g", "B")}); err != nil {
		t.Fatalf("ReplaceRules() = %v", err)
	}
	if err := s.ReplaceRules(ctx, o1, dbNow(t, s), []store.Rule{rule("c1", 1, "g", "C")}); err != nil {
		t.Fatalf("ReplaceRules() = %v", err)
	}
	if err := s.ReplaceRules(ctx, o0, dbNow(t, s), []store.Rule{rule("c1", 0, "g", "A")}); err != nil {
		t.Fatalf("ReplaceRules() = %v", err)
	}
	got, err := s.Rules(ctx, "c1")
	if err != nil {
		t.Fatalf("Rules() = %v", err)
	}
	if diff := cmp.Diff([]string{"A", "C"}, names(got)); diff != "" {
		t.Errorf("Rules() names mismatch (-want +got):\n%s", diff)
	}
	want := rule("c1", 0, "g", "A")
	if diff := cmp.Diff(want, got[0], cmpopts.EquateApproxTime(time.Second)); diff != "" {
		t.Errorf("Rules()[0] mismatch (-want +got):\n%s", diff)
	}
	src, err := s.RuleSources(ctx)
	if err != nil {
		t.Fatalf("RuleSources() = %v", err)
	}
	if len(src) != 2 || src[0].Origin != 0 || src[1].Origin != 1 {
		t.Fatalf("RuleSources() = %+v, want origins 0 and 1", src)
	}
	for _, x := range src {
		if x.LastOKAt.IsZero() {
			t.Errorf("RuleSources() origin %d LastOKAt is zero", x.Origin)
		}
	}
}

func TestRecordRulesErrorKeepsRules(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	o := store.RuleOrigin{Cluster: "c1", Origin: 0}
	if err := s.ReplaceRules(ctx, o, dbNow(t, s), []store.Rule{rule("c1", 0, "g", "A")}); err != nil {
		t.Fatalf("ReplaceRules() = %v", err)
	}
	before, err := s.RuleSources(ctx)
	if err != nil || len(before) != 1 {
		t.Fatalf("RuleSources() = %v, %v, want one source", before, err)
	}
	if err := s.RecordRulesError(ctx, o, "boom"); err != nil {
		t.Fatalf("RecordRulesError() = %v", err)
	}
	got, err := s.Rules(ctx, "c1")
	if err != nil || len(got) != 1 {
		t.Fatalf("Rules() = %v, %v, want one rule", got, err)
	}
	src, err := s.RuleSources(ctx)
	if err != nil || len(src) != 1 {
		t.Fatalf("RuleSources() = %v, %v, want one source", src, err)
	}
	if src[0].LastError != "boom" || src[0].LastErrorAt.IsZero() {
		t.Errorf("RuleSources()[0] = %+v, want error set", src[0])
	}
	if !src[0].LastOKAt.Equal(before[0].LastOKAt) {
		t.Errorf("LastOKAt = %v, want %v", src[0].LastOKAt, before[0].LastOKAt)
	}
}

func TestRecordRulesErrorWithoutSource(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	if err := s.RecordRulesError(ctx, store.RuleOrigin{Cluster: "c1"}, "boom"); err != nil {
		t.Fatalf("RecordRulesError() = %v", err)
	}
	src, err := s.RuleSources(ctx)
	if err != nil || len(src) != 1 || !src[0].LastOKAt.IsZero() {
		t.Errorf("RuleSources() = %+v, want one source without LastOKAt", src)
	}
}

func TestPruneRules(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	for _, o := range []store.RuleOrigin{{Cluster: "c1"}, {Cluster: "c1", Origin: 1}, {Cluster: "c2"}} {
		if err := s.ReplaceRules(ctx, o, dbNow(t, s), []store.Rule{rule(o.Cluster, o.Origin, "g", "A")}); err != nil {
			t.Fatalf("ReplaceRules() = %v", err)
		}
	}
	if err := s.PruneRules(ctx, []store.RuleOrigin{{Cluster: "c1", Origin: 1}}); err != nil {
		t.Fatalf("PruneRules() = %v", err)
	}
	got, err := s.Rules(ctx, "")
	if err != nil || len(got) != 1 || got[0].Cluster != "c1" || got[0].Origin != 1 {
		t.Errorf("Rules() = %+v, want only (c1,1)", got)
	}
	src, err := s.RuleSources(ctx)
	if err != nil || len(src) != 1 || src[0].Origin != 1 {
		t.Errorf("RuleSources() = %+v, want only (c1,1)", src)
	}
	if err := s.PruneRules(ctx, nil); err != nil {
		t.Fatalf("PruneRules(nil) = %v", err)
	}
	if got, err := s.Rules(ctx, ""); err != nil || len(got) != 0 {
		t.Errorf("Rules() after prune all = %d, want 0", len(got))
	}
}

func TestRulesNamedReturnsActive(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	r := rule("c1", 0, "g", "A")
	r.Active = []map[string]string{{"pod": "p1"}, {"pod": "p2"}}
	r.ActiveCount = 2
	if err := s.ReplaceRules(ctx, store.RuleOrigin{Cluster: "c1"}, dbNow(t, s), []store.Rule{r, rule("c1", 0, "g", "B")}); err != nil {
		t.Fatalf("ReplaceRules() = %v", err)
	}
	got, err := s.RulesNamed(ctx, "c1", "A")
	if err != nil {
		t.Fatalf("RulesNamed() = %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("RulesNamed() returned %d rules, want 1", len(got))
	}
	if diff := cmp.Diff(r.Active, got[0].Active); diff != "" {
		t.Errorf("Active mismatch (-want +got):\n%s", diff)
	}
	all, err := s.Rules(ctx, "")
	if err != nil {
		t.Fatalf("Rules() = %v", err)
	}
	for _, x := range all {
		if x.Active != nil {
			t.Errorf("Rules() %s Active = %v, want nil", x.Name, x.Active)
		}
	}
}

func TestReplaceRulesConcurrentSameOrigin(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	o := store.RuleOrigin{Cluster: "c1"}
	start := dbNow(t, s)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 5 {
				if err := s.ReplaceRules(ctx, o, start, []store.Rule{rule("c1", 0, "g", "A"), rule("c1", 0, "g", "B")}); err != nil {
					t.Errorf("ReplaceRules() = %v", err)
				}
			}
		})
	}
	wg.Wait()
	got, err := s.Rules(ctx, "c1")
	if err != nil {
		t.Fatalf("Rules() = %v", err)
	}
	if diff := cmp.Diff([]string{"A", "B"}, names(got)); diff != "" {
		t.Errorf("Rules() names mismatch (-want +got):\n%s", diff)
	}
}

func TestBrokenRuleCount(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	failed := rule("c1", 0, "g", "B")
	failed.Health = "err"
	erred := rule("c2", 0, "g", "C")
	erred.LastError = "bad_data: parse error"
	if err := s.ReplaceRules(ctx, store.RuleOrigin{Cluster: "c1"}, dbNow(t, s), []store.Rule{rule("c1", 0, "g", "A"), failed}); err != nil {
		t.Fatalf("ReplaceRules() = %v", err)
	}
	if err := s.ReplaceRules(ctx, store.RuleOrigin{Cluster: "c2"}, dbNow(t, s), []store.Rule{erred}); err != nil {
		t.Fatalf("ReplaceRules() = %v", err)
	}
	got, err := s.BrokenRuleCount(ctx)
	if err != nil {
		t.Fatalf("BrokenRuleCount() = %v", err)
	}
	if got != 2 {
		t.Errorf("BrokenRuleCount() = %d, want 2", got)
	}
}

// dbNow returns the database time.
func dbNow(t *testing.T, s *store.Store) time.Time {
	t.Helper()
	now, err := s.Now(context.Background())
	if err != nil {
		t.Fatalf("Now() = %v", err)
	}
	return now
}

// TestReplaceRulesDatesTheReadByItsStart: a rules read vouches only for
// alerts last seen before it began, however late its rows are written.
func TestReplaceRulesDatesTheReadByItsStart(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	o := store.RuleOrigin{Cluster: "prod-1"}
	idle := rule("prod-1", 0, "g", "Down")
	idle.ActiveCount = 0
	slowStart := dbNow(t, s)
	id := upsert(t, s, downAlert("src"), web).ID // seen while the slow read runs
	if err := s.ReplaceRules(ctx, o, slowStart, []store.Rule{idle}); err != nil {
		t.Fatalf("ReplaceRules() = %v", err)
	}
	n, err := s.ResolveByRules(ctx, "src", dbNow(t, s))
	if err != nil {
		t.Fatalf("ResolveByRules() = %v", err)
	}
	if n != 0 {
		t.Errorf("after a read that began before the alert was seen: ResolveByRules() = %d rows, want 0", n)
	}

	if err := s.ReplaceRules(ctx, o, dbNow(t, s), []store.Rule{idle}); err != nil {
		t.Fatalf("ReplaceRules() = %v", err)
	}
	if n, err := s.ResolveByRules(ctx, "src", dbNow(t, s)); err != nil || n != 1 {
		t.Errorf("after a read that began later: ResolveByRules() = %d, %v, want 1 row", n, err)
	}
	if got := get(t, s, id); got.ResolvedBy != "rules" {
		t.Errorf("resolved_by = %q, want rules", got.ResolvedBy)
	}
}

// TestAddRuleSources: a configured origin not read yet gets a row that holds
// back the rule check of its cluster; a known origin keeps its row.
func TestAddRuleSources(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	read, added := store.RuleOrigin{Cluster: "prod-1"}, store.RuleOrigin{Cluster: "prod-1", Origin: 1}
	idle := rule("prod-1", 0, "g", "Down")
	idle.ActiveCount = 0
	upsert(t, s, downAlert("src"), web)
	if err := s.ReplaceRules(ctx, read, dbNow(t, s), []store.Rule{idle}); err != nil {
		t.Fatalf("ReplaceRules() = %v", err)
	}
	before, err := s.RuleSources(ctx)
	if err != nil || len(before) != 1 {
		t.Fatalf("RuleSources() = %v, %v, want one source", before, err)
	}
	if err := s.AddRuleSources(ctx, []store.RuleOrigin{read, added}); err != nil {
		t.Fatalf("AddRuleSources() = %v", err)
	}
	got, err := s.RuleSources(ctx)
	if err != nil {
		t.Fatalf("RuleSources() = %v", err)
	}
	want := []store.RuleSource{before[0], {Cluster: "prod-1", Origin: 1}}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("RuleSources() mismatch (-want +got):\n%s", diff)
	}
	if n, err := s.ResolveByRules(ctx, "src", dbNow(t, s)); err != nil || n != 0 {
		t.Errorf("ResolveByRules() = %d, %v, want 0 rows while origin 1 has not been read", n, err)
	}
}

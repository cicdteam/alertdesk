// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package rules

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/cicdteam/alertdesk/internal/store"
)

func lbl(kv ...string) map[string]string {
	m := map[string]string{}
	for i := 0; i < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return m
}

func crashRules() []store.Rule {
	return []store.Rule{
		{
			Cluster: "prod-1", Group: "g1", Name: "KubePodCrashLooping", Labels: lbl("severity", "warning"),
			Active: []map[string]string{lbl("alertname", "KubePodCrashLooping", "namespace", "a", "pod", "p1", "severity", "warning")},
		},
		{
			Cluster: "prod-1", Group: "g2", Name: "KubePodCrashLooping", Labels: lbl("severity", "critical"),
			Active: []map[string]string{lbl("alertname", "KubePodCrashLooping", "namespace", "b", "pod", "p2", "severity", "critical")},
		},
	}
}

func TestFindPrefersActiveAlertLabels(t *testing.T) {
	alert := lbl("alertname", "KubePodCrashLooping", "namespace", "b", "pod", "p2", "severity", "critical", "cluster", "prod-1")
	for _, rs := range [][]store.Rule{crashRules(), reversed(crashRules())} {
		m, ok, reason := Find(rs, alert, nil)
		if !ok {
			t.Fatalf("Find ok = false (%s), want true", reason)
		}
		if m.Rule.Group != "g2" || m.By != "labels" {
			t.Errorf("Find = group %s by %s, want g2 by labels", m.Rule.Group, m.By)
		}
		if diff := cmp.Diff(lbl("namespace", "b", "pod", "p2"), m.SeriesLabels); diff != "" {
			t.Errorf("SeriesLabels mismatch (-want +got):\n%s", diff)
		}
	}
}

func reversed(rs []store.Rule) []store.Rule {
	out := slices.Clone(rs)
	slices.Reverse(out)
	return out
}

func TestFindTieBreaksByTuple(t *testing.T) {
	act := []map[string]string{lbl("alertname", "A", "pod", "p")}
	rs := []store.Rule{
		{Cluster: "prod-1", Origin: 1, Group: "g", Name: "A", Active: act},
		{Cluster: "prod-1", Origin: 0, Group: "z", Name: "A", Active: act},
		{Cluster: "prod-1", Origin: 0, Group: "b", Name: "A", Active: act},
	}
	for _, in := range [][]store.Rule{rs, reversed(rs)} {
		m, ok, _ := Find(in, lbl("alertname", "A", "pod", "p"), nil)
		if !ok || m.Rule.Origin != 0 || m.Rule.Group != "b" {
			t.Errorf("Find = %+v ok=%v, want origin 0 group b", m.Rule, ok)
		}
	}
}

func TestFindByNameOnlyWhenUnique(t *testing.T) {
	r := store.Rule{Cluster: "prod-1", Group: "g1", Name: "HighLatency", Labels: lbl("severity", "page")}
	alert := lbl("alertname", "HighLatency", "severity", "page", "cluster", "prod-1", "job", "api")
	m, ok, reason := Find([]store.Rule{r}, alert, []string{"cluster"})
	if !ok || m.By != "name" {
		t.Fatalf("Find ok=%v by=%q reason=%q, want name match", ok, m.By, reason)
	}
	if diff := cmp.Diff(lbl("job", "api"), m.SeriesLabels); diff != "" {
		t.Errorf("SeriesLabels mismatch (-want +got):\n%s", diff)
	}
	r2 := r
	r2.Group = "g2"
	_, ok, reason = Find([]store.Rule{r, r2}, alert, nil)
	if ok || !strings.Contains(reason, "2 rules") {
		t.Errorf("Find ok=%v reason=%q, want failure mentioning 2 rules", ok, reason)
	}
	_, ok, reason = Find([]store.Rule{r}, lbl("alertname", "Other"), nil)
	if ok || reason != "no rule named Other" {
		t.Errorf("Find ok=%v reason=%q, want no rule named Other", ok, reason)
	}
	_, ok, reason = Find([]store.Rule{r}, lbl("job", "x"), nil)
	if ok || reason != "alert has no alertname" {
		t.Errorf("Find ok=%v reason=%q, want no alertname", ok, reason)
	}
}

func TestFindRuleLabelMismatchExcludes(t *testing.T) {
	r := store.Rule{Name: "A", Labels: lbl("severity", "warning")}
	_, ok, _ := Find([]store.Rule{r}, lbl("alertname", "A", "severity", "critical"), nil)
	if ok {
		t.Error("Find matched a rule whose label differs from the alert")
	}
}

func TestFindTemplatedRuleLabel(t *testing.T) {
	tmpl := lbl("summary_ns", "{{ $labels.namespace }}", "severity", "page")
	alert := lbl("alertname", "A", "namespace", "shop", "severity", "page", "summary_ns", "shop")
	withActive := store.Rule{
		Group: "g1", Name: "A", Labels: tmpl,
		Active: []map[string]string{lbl("alertname", "A", "namespace", "shop", "severity", "page", "summary_ns", "shop")},
	}
	noActive := store.Rule{Group: "g0", Name: "A", Labels: tmpl}
	for _, tc := range []struct {
		name  string
		rules []store.Rule
	}{
		{"single", []store.Rule{withActive}},
		{"two candidates", []store.Rule{noActive, withActive}},
	} {
		m, ok, reason := Find(tc.rules, alert, nil)
		if !ok || m.By != ByLabels || m.Rule.Group != "g1" {
			t.Errorf("%s: Find = group %q by %q ok=%v (%s), want g1 by labels", tc.name, m.Rule.Group, m.By, ok, reason)
		}
		if diff := cmp.Diff(lbl("namespace", "shop"), m.SeriesLabels); diff != "" {
			t.Errorf("%s: SeriesLabels mismatch (-want +got):\n%s", tc.name, diff)
		}
	}
}

func TestFindIgnoresLabelsOnActiveSet(t *testing.T) {
	r := store.Rule{Name: "A", Active: []map[string]string{lbl("alertname", "A", "cluster", "x", "pod", "p")}}
	m, ok, reason := Find([]store.Rule{r}, lbl("alertname", "A", "pod", "p"), []string{"cluster"})
	if !ok || m.By != "labels" {
		t.Fatalf("Find ok=%v by=%q reason=%q, want labels match", ok, m.By, reason)
	}
	if diff := cmp.Diff(lbl("pod", "p"), m.SeriesLabels); diff != "" {
		t.Errorf("SeriesLabels mismatch (-want +got):\n%s", diff)
	}
}

// TestFindDropsRuleSourceLabels covers vmalert, which adds alertgroup to every
// alert it fires; no series has it.
func TestFindDropsRuleSourceLabels(t *testing.T) {
	alert := lbl("alertname", "HighErrors", "alertgroup", "kubernetes-apps", "namespace", "shop", "pod", "api-1",
		"severity", "warning", "cluster", "prod-1")
	r := store.Rule{Cluster: "prod-1", Group: "kubernetes-apps", Name: "HighErrors", Labels: lbl("severity", "warning")}
	withActive := r
	withActive.Active = []map[string]string{lbl("alertname", "HighErrors", "alertgroup", "kubernetes-apps",
		"namespace", "shop", "pod", "api-1", "severity", "warning")}
	for _, tc := range []struct {
		name string
		rule store.Rule
		by   MatchBy
	}{
		{name: "by labels", rule: withActive, by: ByLabels},
		{name: "by name", rule: r, by: ByName},
	} {
		m, ok, reason := Find([]store.Rule{tc.rule}, alert, []string{"prometheus", "cluster"})
		if !ok || m.By != tc.by {
			t.Errorf("%s: Find ok=%v by=%q (%s), want %s", tc.name, ok, m.By, reason, tc.by)
			continue
		}
		if diff := cmp.Diff(lbl("namespace", "shop", "pod", "api-1"), m.SeriesLabels); diff != "" {
			t.Errorf("%s: SeriesLabels mismatch (-want +got):\n%s", tc.name, diff)
		}
	}
}

// TestFindEmptyRuleLabel: in Prometheus a rule label with an empty value
// removes the label from the alert, but the rules API still lists it.
func TestFindEmptyRuleLabel(t *testing.T) {
	r := store.Rule{Name: "TargetDown", Labels: lbl("severity", "warning", "instance", "")}
	alert := lbl("alertname", "TargetDown", "job", "api", "severity", "warning")
	withActive := r
	withActive.Active = []map[string]string{lbl("alertname", "TargetDown", "job", "api", "severity", "warning")}
	for _, rule := range []store.Rule{r, withActive} {
		m, ok, reason := Find([]store.Rule{rule}, alert, nil)
		if !ok {
			t.Errorf("Find (active %d) ok = false (%s), want a match", len(rule.Active), reason)
			continue
		}
		if diff := cmp.Diff(lbl("job", "api"), m.SeriesLabels); diff != "" {
			t.Errorf("Find (active %d) SeriesLabels mismatch (-want +got):\n%s", len(rule.Active), diff)
		}
	}
	if _, ok, _ := Find([]store.Rule{r}, lbl("alertname", "TargetDown", "instance", "x", "severity", "warning"), nil); ok {
		t.Error("Find matched an alert whose label the rule empties")
	}
	// An active set may list the emptied label too; it still fits the alert.
	emptyActive := r
	emptyActive.Active = []map[string]string{lbl("alertname", "TargetDown", "instance", "", "job", "api", "severity", "warning")}
	if m, ok, reason := Find([]store.Rule{emptyActive, r}, alert, nil); !ok || m.By != ByLabels {
		t.Errorf("Find with an empty label in the active set: ok=%v by=%q (%s), want by labels", ok, m.By, reason)
	}
}

// TestFindSameRuleFromTwoOrigins: both replicas of an HA pair in rules.urls
// list every rule twice; the by-name fallback must still work.
func TestFindSameRuleFromTwoOrigins(t *testing.T) {
	r := store.Rule{Cluster: "prod-1", Group: "g", Name: "A", Expr: "x > 1", Labels: lbl("severity", "page")}
	r1 := r
	r1.Origin = 1
	alert := lbl("alertname", "A", "pod", "p", "severity", "page")
	for _, rs := range [][]store.Rule{{r1, r}, {r, r1}} {
		m, ok, reason := Find(rs, alert, nil)
		if !ok || m.By != ByName || m.Rule.Origin != 0 {
			t.Errorf("Find ok=%v by=%q origin=%d (%s), want origin 0 by name", ok, m.By, m.Rule.Origin, reason)
		}
	}
	other := r1
	other.Expr = "x > 2"
	if _, ok, reason := Find([]store.Rule{r, other}, alert, nil); ok || !strings.Contains(reason, "2 rules") {
		t.Errorf("Find ok=%v reason=%q, want two different rules refused", ok, reason)
	}
}

// TestFindEmptyActiveLabelsDoNotCount: empty values fit any alert lacking the
// label, so counting them would let a vague set win and widen the filter.
func TestFindEmptyActiveLabelsDoNotCount(t *testing.T) {
	r := store.Rule{Name: "A", Active: []map[string]string{
		lbl("alertname", "A", "a", "", "b", "", "c", ""),
		lbl("alertname", "A", "pod", "p1"),
	}}
	m, ok, reason := Find([]store.Rule{r}, lbl("alertname", "A", "pod", "p1"), nil)
	if !ok || m.By != ByLabels {
		t.Fatalf("Find ok=%v by=%q (%s), want by labels", ok, m.By, reason)
	}
	if diff := cmp.Diff(lbl("pod", "p1"), m.SeriesLabels); diff != "" {
		t.Errorf("SeriesLabels mismatch (-want +got):\n%s", diff)
	}
	// Alone, the set is the same as {alertname}: no empty-valued filter terms.
	r.Active = r.Active[:1]
	m, _, _ = Find([]store.Rule{r}, lbl("alertname", "A", "pod", "p1"), nil)
	if diff := cmp.Diff(lbl(), m.SeriesLabels); diff != "" {
		t.Errorf("only the empty set: SeriesLabels mismatch (-want +got):\n%s", diff)
	}
}

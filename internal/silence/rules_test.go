// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package silence

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/store"
)

func eq(name, value string) Matcher { return Matcher{Name: name, Value: value, IsEqual: true} }

func TestValidate(t *testing.T) {
	many := make([]Matcher, 31)
	for i := range many {
		many[i] = eq("a", "b")
	}
	tests := []struct {
		name    string
		ms      []Matcher
		wantErr bool
	}{
		{"none", nil, true},
		{"31 matchers", many, true},
		{"only regex", []Matcher{{Name: "a", Value: "b", IsRegex: true, IsEqual: true}}, true},
		{"only negative", []Matcher{{Name: "pod", Value: "x"}}, true},
		{"empty equality", []Matcher{eq("a", "")}, true},
		{"bad name", []Matcher{eq("a-b", "x")}, true},
		{"long value", []Matcher{eq("a", strings.Repeat("x", 1025))}, true},
		{"bad regex", []Matcher{eq("a", "x"), {Name: "b", Value: "(", IsRegex: true, IsEqual: true}}, true},
		{"ok", []Matcher{eq("alertname", "A"), {Name: "pod", Value: "api-.*", IsRegex: true, IsEqual: true}}, false},
	}
	for _, tt := range tests {
		if err := Validate(tt.ms); (err != nil) != tt.wantErr {
			t.Errorf("Validate(%s) error = %v, wantErr %v", tt.name, err, tt.wantErr)
		}
	}
}

func TestValidateRequest(t *testing.T) {
	ms := []Matcher{eq("alertname", "A")}
	max := 168 * time.Hour
	tests := []struct {
		name    string
		comment string
		d       time.Duration
		wantErr bool
	}{
		{"blank comment", "  ", time.Hour, true},
		{"long comment", strings.Repeat("x", 1001), time.Hour, true},
		{"too short", "c", 30 * time.Second, true},
		{"over max", "c", max + time.Second, true},
		{"max", "c", max, false},
		{"min", "c", time.Minute, false},
	}
	for _, tt := range tests {
		if err := ValidateRequest(ms, tt.comment, tt.d, max); (err != nil) != tt.wantErr {
			t.Errorf("ValidateRequest(%s) error = %v, wantErr %v", tt.name, err, tt.wantErr)
		}
	}
	if err := ValidateRequest(nil, "c", time.Hour, max); err == nil {
		t.Error("ValidateRequest(no matchers) = nil, want error")
	}
}

func TestPresets(t *testing.T) {
	labels := map[string]string{
		"alertname": "KubePodCrashLooping", "cluster": "prod-1", "namespace": "shop",
		"pod": "api-1", "container": "api", "app": "api", "node": "n1",
	}
	appLabels := []string{"app_kubernetes_io_name", "app"}
	shared := config.Source{ClusterLabels: []string{"cluster"}}

	got := Presets(labels, shared, appLabels, "")
	want := []Preset{
		{Kind: "alert", Matchers: []Matcher{
			eq("alertname", "KubePodCrashLooping"), eq("app", "api"), eq("cluster", "prod-1"),
			eq("container", "api"), eq("namespace", "shop"), eq("node", "n1"), eq("pod", "api-1"),
		}},
		{Kind: "app", Matchers: []Matcher{
			eq("alertname", "KubePodCrashLooping"), eq("cluster", "prod-1"), eq("namespace", "shop"), eq("app", "api"),
		}},
		{Kind: "node", Matchers: []Matcher{
			eq("alertname", "KubePodCrashLooping"), eq("cluster", "prod-1"), eq("node", "n1"),
		}},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Presets() mismatch (-want +got):\n%s", diff)
	}

	single := Presets(labels, config.Source{}, appLabels, "")
	if diff := cmp.Diff(want[1].Matchers[2:], single[1].Matchers[1:]); diff != "" {
		t.Errorf("single-cluster app preset mismatch:\n%s", diff)
	}
	if len(single[2].Matchers) != 2 {
		t.Errorf("single-cluster node matchers = %v, want alertname and node", single[2].Matchers)
	}

	// The trimmed marker is alertdesk's own; Alertmanager's alert lacks it,
	// so a matcher on it would make the silence match nothing.
	trimmed := map[string]string{"alertname": "A", "namespace": "shop", store.TrimmedLabel: "true"}
	for _, p := range Presets(trimmed, shared, appLabels, "") {
		if slices.ContainsFunc(p.Matchers, func(m Matcher) bool { return m.Name == store.TrimmedLabel }) {
			t.Errorf("Presets(trimmed) %s preset = %v, want no %s matcher", p.Kind, p.Matchers, store.TrimmedLabel)
		}
	}

	noNode := map[string]string{"alertname": "A", "namespace": "shop"}
	for _, p := range Presets(noNode, shared, appLabels, "") {
		if p.Kind != "alert" {
			t.Errorf("Presets(no node, no app) has kind %q, want only alert", p.Kind)
		}
	}
}

// Alerts of a deployment's pods do not name it, so the preset holds a second
// set of matchers for them.
func TestDeploymentPreset(t *testing.T) {
	src := config.Source{ClusterLabels: []string{"cluster"}}
	labels := map[string]string{"alertname": "KubePodNotReady", "cluster": "prod-1", "namespace": "shop", "pod": "api.v1-7b54ff8f8d-tjdmh"}
	find := func(ps []Preset) *Preset {
		for i := range ps {
			if ps[i].Kind == "deployment" {
				return &ps[i]
			}
		}
		return nil
	}
	p := find(Presets(labels, src, nil, "api.v1"))
	if p == nil {
		t.Fatal("Presets(deployment api.v1) has no deployment preset")
	}
	if diff := cmp.Diff([]Matcher{eq("cluster", "prod-1"), eq("namespace", "shop"), eq("deployment", "api.v1")}, p.Matchers); diff != "" {
		t.Errorf("Matchers mismatch (-want +got):\n%s", diff)
	}
	if len(p.PodMatchers) != 3 {
		t.Fatalf("PodMatchers = %v, want cluster, namespace and pod", p.PodMatchers)
	}
	if diff := cmp.Diff(p.Matchers[:2], p.PodMatchers[:2]); diff != "" {
		t.Errorf("PodMatchers scope mismatch (-want +got):\n%s", diff)
	}
	for _, ms := range [][]Matcher{p.Matchers, p.PodMatchers} {
		if err := Validate(ms); err != nil {
			t.Errorf("Validate(%v) = %v, want nil", ms, err)
		}
	}
	pod := p.PodMatchers[2]
	if pod.Name != "pod" || !pod.IsRegex || !pod.IsEqual {
		t.Fatalf("pod matcher = %+v, want pod=~", pod)
	}
	re := regexp.MustCompile("^(?:" + pod.Value + ")$") // as Alertmanager anchors it
	for name, want := range map[string]bool{
		"api.v1-7b54ff8f8d-tjdmh":        true,
		"api.v1-dbbrjb9":                 true,  // a long name cut into its hash
		"apixv1-7b54ff8f8d-tjdmh":        false, // the dot is a dot
		"api.v1-worker-7b54ff8f8d-tjdmh": false, // a neighbor
		"api.v1-worker-tjdmh":            false, // a DaemonSet neighbor
		"api.v1-0":                       false,
		"api.v1":                         false,
	} {
		if got := re.MatchString(name); got != want {
			t.Errorf("%s matches pod %q = %v, want %v", pod.Value, name, got, want)
		}
	}

	if p := find(Presets(labels, src, nil, "")); p != nil {
		t.Errorf("Presets(no deployment) = %+v, want no deployment preset", p)
	}
	if p := find(Presets(map[string]string{"alertname": "A"}, src, nil, "api")); p != nil {
		t.Errorf("Presets(no namespace) = %+v, want no deployment preset", p)
	}
}

// TestAlertPresetValidates checks that the "alert" preset passes Validate
// for labels that ingest stores but a silence may not hold: more labels than
// matchers, long values and names outside the classic charset.
func TestAlertPresetValidates(t *testing.T) {
	src := config.Source{ClusterLabels: []string{"zone"}}
	many := map[string]string{"alertname": "A", "zone": "z1"}
	for i := range 40 {
		many[fmt.Sprintf("a%02d", i)] = "v" // sort before alertname and zone
	}
	tests := []struct {
		name    string
		labels  map[string]string
		wantLen int
		wantNot []string
	}{
		{name: "42 labels", labels: many, wantLen: maxMatchers},
		{
			name:    "long value",
			labels:  map[string]string{"alertname": "A", "zone": "z1", "message": strings.Repeat("x", 1500)},
			wantLen: 2, wantNot: []string{"message"},
		},
		{
			name:    "utf-8 name",
			labels:  map[string]string{"alertname": "A", "zone": "z1", "service.name": "shop"},
			wantLen: 2, wantNot: []string{"service.name"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ps := Presets(tt.labels, src, nil, "")
			i := slices.IndexFunc(ps, func(p Preset) bool { return p.Kind == "alert" })
			if i < 0 {
				t.Fatalf("Presets() = %+v, want an alert preset", ps)
			}
			ms := ps[i].Matchers
			if err := Validate(ms); err != nil {
				t.Errorf("Validate(alert preset) = %v, want nil", err)
			}
			if len(ms) != tt.wantLen {
				t.Errorf("alert preset has %d matchers, want %d", len(ms), tt.wantLen)
			}
			names := make([]string, len(ms))
			for j, m := range ms {
				names[j] = m.Name
			}
			for _, n := range []string{"alertname", "zone"} {
				if !slices.Contains(names, n) {
					t.Errorf("alert preset %v lacks %s", names, n)
				}
			}
			for _, n := range tt.wantNot {
				if slices.Contains(names, n) {
					t.Errorf("alert preset %v has %s", names, n)
				}
			}
			if !slices.IsSorted(names) {
				t.Errorf("alert preset names %v are not sorted", names)
			}
		})
	}
}

func TestConfirmReasons(t *testing.T) {
	shared := config.Source{ClusterLabels: []string{"cluster"}}
	full := []Matcher{eq("alertname", "A"), eq("cluster", "prod-1")}
	tests := []struct {
		name    string
		ms      []Matcher
		matched int
		src     config.Source
		want    []string
	}{
		{"fine", full, 10, shared, nil},
		{"many", full, 11, shared, []string{"matches_many"}},
		{"no alertname", []Matcher{eq("cluster", "prod-1")}, 1, shared, []string{"no_alertname"}},
		{"no cluster", []Matcher{eq("alertname", "A")}, 1, shared, []string{"no_cluster"}},
		{"single cluster", []Matcher{eq("alertname", "A")}, 1, config.Source{}, nil},
		{"regex alertname", []Matcher{{Name: "alertname", Value: "A", IsRegex: true, IsEqual: true}}, 1, config.Source{}, []string{"no_alertname"}},
		{"all", []Matcher{eq("pod", "p")}, 50, shared, []string{"matches_many", "no_alertname", "no_cluster"}},
	}
	for _, tt := range tests {
		got := ConfirmReasons(tt.ms, tt.matched, tt.src)
		if diff := cmp.Diff(tt.want, got); diff != "" {
			t.Errorf("ConfirmReasons(%s) mismatch (-want +got):\n%s", tt.name, diff)
		}
	}
}

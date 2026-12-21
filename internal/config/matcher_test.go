// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package config

import "testing"

func TestPolicyMatches(t *testing.T) {
	tests := []struct {
		name     string
		matchers []string
		labels   map[string]string
		want     bool
	}{
		{"equal", []string{`alertname="A"`}, map[string]string{"alertname": "A"}, true},
		{"equal other", []string{`alertname="A"`}, map[string]string{"alertname": "B"}, false},
		{"not equal missing label", []string{`foo!="x"`}, map[string]string{}, true},
		{"not equal same", []string{`foo!="x"`}, map[string]string{"foo": "x"}, false},
		{"equal empty on missing", []string{`foo=""`}, map[string]string{}, true},
		{"regex match", []string{`a=~"a.*"`}, map[string]string{"a": "ab"}, true},
		{"regex anchored", []string{`a=~"a.*"`}, map[string]string{"a": "xab"}, false},
		{"regex alternation anchored", []string{`a=~"x|y"`}, map[string]string{"a": "xy"}, false},
		{"not regex match", []string{`a!~"a.*"`}, map[string]string{"a": "ab"}, false},
		{"not regex other", []string{`a!~"a.*"`}, map[string]string{"a": "xab"}, true},
		{"not regex missing", []string{`a!~"a.+"`}, map[string]string{}, true},
		{"and both", []string{`a="1"`, `b="2"`}, map[string]string{"a": "1", "b": "2"}, true},
		{"and one fails", []string{`a="1"`, `b="2"`}, map[string]string{"a": "1", "b": "3"}, false},
		{"escaped quote", []string{`a="x\"y"`}, map[string]string{"a": `x"y`}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := Policy{Matchers: tc.matchers, Snapshot: "skip"}
			if err := p.compile(); err != nil {
				t.Fatalf("compile(%q): %v", tc.matchers, err)
			}
			if got := p.Matches(tc.labels); got != tc.want {
				t.Errorf("Policy{%q}.Matches(%v) = %v, want %v", tc.matchers, tc.labels, got, tc.want)
			}
		})
	}
}

func TestPolicyMatchesUncompiledFailsClosed(t *testing.T) {
	p := Policy{Matchers: []string{`a="1"`}, Snapshot: "skip"}
	if p.Matches(map[string]string{"a": "1"}) {
		t.Errorf("uncompiled Policy.Matches = true, want false")
	}
}

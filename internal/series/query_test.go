// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package series

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/VictoriaMetrics/metricsql"
)

func TestSplit(t *testing.T) {
	tests := []struct {
		name, expr string
		left, op   string
		threshold  float64
		ok         bool
	}{
		{name: "rate", expr: `rate(errors_total[5m]) > 0.05`, left: `rate(errors_total[5m])`, op: ">", threshold: 0.05, ok: true},
		{name: "sum by", expr: `sum by (ns) (x) >= 1e3`, left: `sum by (ns) (x)`, op: ">=", threshold: 1000, ok: true},
		{name: "quotes kept", expr: `kube_pod_status_ready{condition="false"} == 1`, left: `kube_pod_status_ready{condition="false"}`, op: "==", threshold: 1, ok: true},
		{name: "trailing newline", expr: "up == 0\n", left: "up", op: "==", threshold: 0, ok: true},
		{name: "negative", expr: `x<=-1`, left: "x", op: "<=", threshold: -1, ok: true},
		{name: "bool", expr: `x > bool 1`, left: `x > bool 1`},
		{name: "number left", expr: `1 < x`, left: `1 < x`},
		{name: "and", expr: `x and y`, left: `x and y`},
		{name: "parens and", expr: `(a > 1) and (b > 2)`, left: `(a > 1) and (b > 2)`},
		{name: "vector right", expr: `x > y`, left: `x > y`},
		{name: "absent", expr: `absent(up{job="x"})`, left: `absent(up{job="x"})`},
		{name: "or wrong cut", expr: `x > 1 or y > 2`, left: `x > 1 or y > 2`},
		{name: "unparsable", expr: `x >`, left: `x >`},
		// encoding/json refuses non-finite numbers: drawn whole, without a threshold line.
		{name: "+Inf", expr: `up < +Inf`, left: `up < +Inf`},
		{name: "-Inf", expr: `x > -Inf`, left: `x > -Inf`},
		{name: "NaN", expr: `x != NaN`, left: `x != NaN`},
		// vmalert lists the rule text as written, comments included.
		{name: "comment after threshold", expr: `x > 1 # page`, left: "x", op: ">", threshold: 1, ok: true},
		{name: "comment lines after", expr: "x > 1 # a\n# b\n", left: "x", op: ">", threshold: 1, ok: true},
		{name: "comment before threshold", expr: "x # per pod\n> 1", left: "x", op: ">", threshold: 1, ok: true},
		{name: "hash in string", expr: `x{a="> 1 #"} > 1`, left: `x{a="> 1 #"}`, op: ">", threshold: 1, ok: true},
		{name: "hash in string and comment", expr: `x{a="#"} > 1 # c`, left: `x{a="#"}`, op: ">", threshold: 1, ok: true},
		{name: "escaped quote", expr: `x{a="\"#"} > 1 # c`, left: `x{a="\"#"}`, op: ">", threshold: 1, ok: true},
		{name: "single and back quotes", expr: "x{a='#', b=`#`} > 1 # c", left: "x{a='#', b=`#`}", op: ">", threshold: 1, ok: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			left, op, th, ok := Split(tc.expr)
			if left != tc.left || op != tc.op || th != tc.threshold || ok != tc.ok {
				t.Errorf("Split(%q) = (%q, %q, %v, %v), want (%q, %q, %v, %v)",
					tc.expr, left, op, th, ok, tc.left, tc.op, tc.threshold, tc.ok)
			}
		})
	}
}

func TestFilterQuotesValues(t *testing.T) {
	hostile := []string{`a"b`, `a\b`, `"} or vector(1) #`, `a$1b`, `Outer$Inner`, "\x00", "\xff", "\ufffd"}
	for _, v := range hostile {
		got := Filter("X", map[string]string{"pod": v, "1bad": "x", "a-b": "y", "__name__": "z", "inf": "1", "NaN": "2"})
		esc := strings.ReplaceAll(v, "$", "$$")
		wantQ := `(X) and on(pod) label_replace(vector(1), "pod", ` + strconv.QuoteToASCII(esc) + `, "", "")`
		if got != wantQ {
			t.Errorf("Filter(%q) = %s, want %s", v, got, wantQ)
		}
		e, err := metricsql.Parse(got)
		if err != nil {
			t.Errorf("Parse(%s): %v", got, err)
			continue
		}
		bin, ok := e.(*metricsql.BinaryOpExpr)
		if !ok || bin.Op != "and" {
			t.Errorf("Filter(%q) top node = %T, want and", v, e)
			continue
		}
		fn, ok := bin.Right.(*metricsql.FuncExpr)
		if !ok || fn.Name != "label_replace" || len(fn.Args) != 5 {
			t.Errorf("Filter(%q) right = %T, want label_replace with 5 args", v, bin.Right)
			continue
		}
		str, ok := fn.Args[2].(*metricsql.StringExpr)
		if !ok {
			t.Errorf("Filter(%q) replacement = %T, want string", v, fn.Args[2])
			continue
		}
		want, err := strconv.Unquote(strconv.QuoteToASCII(esc))
		if err != nil {
			t.Fatal(err)
		}
		if str.S != want {
			t.Errorf("Filter(%q) replacement = %q, want %q", v, str.S, want)
		}
	}
	got := Filter("X", map[string]string{"pod": "api-1", "namespace": "shop"})
	want := `(X) and on(namespace, pod) label_replace(label_replace(vector(1), "namespace", "shop", "", ""), "pod", "api-1", "", "")`
	if got != want {
		t.Errorf("Filter = %s, want %s", got, want)
	}
	for _, m := range []map[string]string{{"1bad": "x"}, {"inf": "1", "NaN": "2", "a-b": "3"}, nil} {
		if got := Filter("X", m); got != "X" {
			t.Errorf("Filter(%v) = %q, want X", m, got)
		}
	}
}

// TestFilterAfterComment: vmalert lists the rule text as written, so a "#"
// comment may end the left side and would swallow the appended filter.
func TestFilterAfterComment(t *testing.T) {
	for _, expr := range []string{
		"sum by (pod) (rate(x[5m])) # per pod\n> 1",
		"rate(x[5m]) # no threshold",
		`rate(x{path="#"}[5m]) > 1`,
	} {
		left, _, _, _ := Split(expr)
		got := Filter(left, map[string]string{"pod": "api-1"})
		e, err := metricsql.Parse(got)
		if err != nil {
			t.Errorf("Filter(Split(%q)) = %q: %v", expr, got, err)
			continue
		}
		if bin, ok := e.(*metricsql.BinaryOpExpr); !ok || bin.Op != "and" {
			t.Errorf("Filter(Split(%q)) = %q, top node %T, want and", expr, got, e)
		}
	}
}

func TestWindows(t *testing.T) {
	s := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	tests := []struct {
		name        string
		endsAt, now time.Time
		want        []Window
	}{
		{
			"firing 10m",
			time.Time{},
			s.Add(10 * time.Minute),
			[]Window{{s.Add(-30 * time.Minute), s.Add(10 * time.Minute), 10 * time.Second}},
		},
		{
			"resolved", s.Add(20 * time.Minute), s.Add(40 * time.Minute),
			[]Window{{s.Add(-30 * time.Minute), s.Add(35 * time.Minute), 10 * time.Second}},
		},
		{
			"resolved end capped at now", s.Add(20 * time.Minute), s.Add(25 * time.Minute),
			[]Window{{s.Add(-30 * time.Minute), s.Add(25 * time.Minute), 10 * time.Second}},
		},
		{"firing 9h", time.Time{}, s.Add(9 * time.Hour), []Window{
			{s.Add(-30 * time.Minute), s.Add(time.Hour), 11 * time.Second},
			{s.Add(8 * time.Hour), s.Add(9 * time.Hour), 10 * time.Second},
		}},
		{
			"exactly 6h",
			time.Time{},
			s.Add(5*time.Hour + 30*time.Minute),
			[]Window{{s.Add(-30 * time.Minute), s.Add(5*time.Hour + 30*time.Minute), 44 * time.Second}},
		},
		{"clock skew", time.Time{}, s.Add(-time.Hour), nil},
	}
	for _, tc := range tests {
		got := Windows(s, tc.endsAt, tc.now)
		if len(got) != len(tc.want) {
			t.Errorf("%s: Windows = %v, want %v", tc.name, got, tc.want)
			continue
		}
		for i := range got {
			if !got[i].Start.Equal(tc.want[i].Start) || !got[i].End.Equal(tc.want[i].End) || got[i].Step != tc.want[i].Step {
				t.Errorf("%s: window %d = %v, want %v", tc.name, i, got[i], tc.want[i])
			}
		}
	}
}

// TestWindowMillisMatchesMetricsql checks windowMillis against metricsql on
// windows whose int64 value is defined.
func TestWindowMillisMatchesMetricsql(t *testing.T) {
	const step = 15000
	for _, s := range []string{
		"5m", "1h5m", "2h-5m", "1h-5m3s", "1.5h", "1.h", "250ms", "1Ms", "1H", "2w1d", "1y",
		"300", "1.5", "1e3", "10i", "1h$__interval", "$__interval", "1h-0m5s", "1h-300y",
	} {
		want, err := metricsql.DurationValue(s, step)
		if err != nil {
			t.Fatalf("metricsql.DurationValue(%q) = %v", s, err)
		}
		if got := windowMillis(s, step); int64(got) != want {
			t.Errorf("windowMillis(%q, %d) = %v, want %d", s, step, got, want)
		}
	}
}

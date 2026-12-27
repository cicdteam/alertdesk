// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package ingest

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/go-cmp/cmp"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/store"
	"github.com/cicdteam/alertdesk/internal/store/storetest"
)

func testConfig() *config.Config {
	return &config.Config{
		SeverityLabel:      "severity",
		IgnoreAlertnames:   []string{"Watchdog", "InfoInhibitor"},
		HeartbeatAlertname: "Watchdog",
		AppLabels:          []string{"app", "deployment"},
		Sources: []config.Source{{
			Name: "prod-1", Cluster: "prod-1", Clusters: map[string]string{"prod-1": "prod-1"},
			WebhookToken: "s3cret",
		}},
	}
}

func validAlert() amAlert {
	return amAlert{
		Status:      "firing",
		Labels:      map[string]string{"alertname": "HighCPU"},
		Annotations: map[string]string{},
		StartsAt:    time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC),
		Fingerprint: "0123456789abcdef",
	}
}

func TestToStoreAlertNormalizes(t *testing.T) {
	cfg := testConfig()
	src := cfg.Sources[0]
	m := NewMetrics(prometheus.NewRegistry(), cfg.Sources)
	startsAt, err := time.Parse(time.RFC3339Nano, "2026-12-17T10:00:00.123456789+03:00")
	if err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(time.Hour)
	tests := []struct {
		name     string
		status   string
		endsAt   time.Time
		wantEnds time.Time
	}{
		{"zero end", "firing", time.Time{}, time.Time{}},
		{"year one", "firing", time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC), time.Time{}},
		{"future end while firing", "firing", future, time.Time{}},
		{"resolved with an end JSON cannot hold", "resolved", time.Date(9999, 12, 31, 23, 0, 0, 0, time.FixedZone("", -12*3600)), time.Time{}},
		{"resolved keeps end", "resolved", time.Date(2026, 12, 17, 8, 0, 0, 999_000_000, time.UTC), time.Date(2026, 12, 17, 8, 0, 0, 999_000_000, time.UTC)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := validAlert()
			a.Status = tt.status
			a.StartsAt = startsAt
			a.EndsAt = tt.endsAt
			a.Labels = map[string]string{"alertname": "HighCPU", "severity": "critical", "app": "web"}
			got := toStoreAlert(cfg, src, a, m)
			wantStart := time.Date(2026, 12, 17, 7, 0, 0, 123_000_000, time.UTC)
			if !got.StartsAt.Equal(wantStart) || got.StartsAt.Location() != time.UTC {
				t.Errorf("StartsAt = %v, want %v in UTC", got.StartsAt, wantStart)
			}
			if !got.EndsAt.Equal(tt.wantEnds) {
				t.Errorf("EndsAt = %v, want %v", got.EndsAt, tt.wantEnds)
			}
			if got.Alertname != "HighCPU" || got.Severity != "critical" || got.App != "web" || got.Source != "prod-1" || got.Cluster != "prod-1" || got.Status != store.Status(tt.status) {
				t.Errorf("toStoreAlert() = %+v", got)
			}
		})
	}
	a := validAlert()
	if got := toStoreAlert(cfg, src, a, m); got.Severity != "" {
		t.Errorf("Severity = %q, want empty", got.Severity)
	}
}

func TestValidateAlert(t *testing.T) {
	many := map[string]string{}
	for i := range 65 {
		many[fmt.Sprintf("l%d", i)] = "v"
	}
	tests := []struct {
		name       string
		mod        func(a *amAlert)
		want       string
		wantLabels bool // labels trimmed
		wantAnnots bool // annotations trimmed
	}{
		{name: "valid", mod: func(*amAlert) {}},
		{name: "status", mod: func(a *amAlert) { a.Status = "unknown" }, want: "status"},
		{name: "state unknown", mod: func(a *amAlert) { a.State = "weird" }},
		{name: "state suppressed", mod: func(a *amAlert) { a.State = "suppressed" }},
		{name: "fingerprint upper", mod: func(a *amAlert) { a.Fingerprint = "ABC" }, want: "fingerprint"},
		{name: "fingerprint 15", mod: func(a *amAlert) { a.Fingerprint = "0123456789abcde" }, want: "fingerprint"},
		{name: "fingerprint 17", mod: func(a *amAlert) { a.Fingerprint = "0123456789abcdef0" }, want: "fingerprint"},
		{name: "starts_at", mod: func(a *amAlert) { a.StartsAt = time.Time{} }, want: "starts_at"},
		{name: "starts_at year 9000", mod: func(a *amAlert) { a.StartsAt = time.Date(9000, 12, 31, 23, 0, 0, 0, time.UTC) }},
		{name: "starts_at year 9001", mod: func(a *amAlert) { a.StartsAt = time.Date(9001, 1, 1, 0, 0, 0, 0, time.UTC) }, want: "starts_at"},
		{name: "starts_at year 9001 in UTC only", mod: func(a *amAlert) {
			a.StartsAt = time.Date(9000, 12, 31, 23, 0, 0, 0, time.FixedZone("", -12*3600))
		}, want: "starts_at"},
		{name: "too many labels", mod: func(a *amAlert) { a.Labels = many }, wantLabels: true},
		{name: "label value too long", mod: func(a *amAlert) { a.Labels["x"] = strings.Repeat("a", 2049) }, wantLabels: true},
		{name: "label value at limit", mod: func(a *amAlert) { a.Labels["x"] = strings.Repeat("a", 2048) }},
		{name: "label name too long", mod: func(a *amAlert) { a.Labels[strings.Repeat("a", 129)] = "v" }, wantLabels: true},
		{name: "annotation too long", mod: func(a *amAlert) { a.Annotations["x"] = strings.Repeat("a", 16385) }, wantAnnots: true},
		{name: "annotation name too long", mod: func(a *amAlert) { a.Annotations[strings.Repeat("a", 129)] = "v" }, wantAnnots: true},
		{name: "too many annotations", mod: func(a *amAlert) {
			for i := range 65 {
				a.Annotations[fmt.Sprintf("a%d", i)] = "v"
			}
		}, wantAnnots: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := validAlert()
			tt.mod(&a)
			got, gotLabels, gotAnnots := validateAlert(&a)
			if got != tt.want || gotLabels != tt.wantLabels || gotAnnots != tt.wantAnnots {
				t.Errorf("validateAlert() = %q, %v, %v, want %q, %v, %v", got, gotLabels, gotAnnots, tt.want, tt.wantLabels, tt.wantAnnots)
			}
		})
	}
}

// fitSize is the total size fitMap bounds: every name and value.
func fitSize(m map[string]string) int {
	n := 0
	for k, v := range m {
		n += len(k) + len(v)
	}
	return n
}

func TestFitMap(t *testing.T) {
	// 70 labels: the three of the priority list, then l00..l66 by name.
	many := map[string]string{"alertname": "HighCPU", "severity": "critical", "namespace": "shop"}
	manyWant := map[string]string{"alertname": "HighCPU", "severity": "critical", "namespace": "shop", "alertdesk_labels_trimmed": "true"}
	for i := range 67 {
		k := fmt.Sprintf("l%02d", i)
		many[k] = "v"
		if i < 60 {
			manyWant[k] = "v"
		}
	}
	// Twenty 2 KiB labels overflow the total from l15 on; zz still fits after them.
	bigLabels := map[string]string{"alertname": "HighCPU", "zz": "small"}
	for i := range 20 {
		bigLabels[fmt.Sprintf("l%02d", i)] = strings.Repeat("v", 2048)
	}
	bigAnnots := map[string]string{"summary": "CPU is high", "description": "The checkout pods use all their CPU."}
	for _, k := range []string{"a", "b", "c"} {
		bigAnnots[k] = strings.Repeat("v", 16384)
	}
	within := map[string]string{"alertname": "HighCPU", "x": strings.Repeat("a", 2048)}
	for i := range 62 {
		within[fmt.Sprintf("l%02d", i)] = "v"
	}
	tests := []struct {
		name        string
		in          map[string]string
		l           mapLimits
		want        map[string]string // nil: check only keep and the limits
		keep        []string          // keys that must come through unchanged
		wantTrimmed bool
	}{
		{name: "too many labels", in: many, l: labelLimits, want: manyWant, wantTrimmed: true},
		{
			name: "label value too long", in: map[string]string{"alertname": "HighCPU", "x": strings.Repeat("v", 5000)}, l: labelLimits,
			want:        map[string]string{"alertname": "HighCPU", "alertdesk_labels_trimmed": "true"},
			wantTrimmed: true,
		},
		{
			name: "label name too long", in: map[string]string{"alertname": "HighCPU", strings.Repeat("n", 200): "v"}, l: labelLimits,
			want:        map[string]string{"alertname": "HighCPU", "alertdesk_labels_trimmed": "true"},
			wantTrimmed: true,
		},
		{name: "labels over total", in: bigLabels, l: labelLimits, keep: []string{"alertname", "l14", "zz"}, wantTrimmed: true},
		{name: "annotations over total", in: bigAnnots, l: annotationLimits, keep: []string{"summary", "description"}, wantTrimmed: true},
		{name: "within limits", in: within, l: labelLimits, want: within},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, trimmed := fitMap(tt.in, tt.l)
			if trimmed != tt.wantTrimmed {
				t.Errorf("fitMap() trimmed = %v, want %v", trimmed, tt.wantTrimmed)
			}
			if tt.want != nil {
				if diff := cmp.Diff(tt.want, got); diff != "" {
					t.Errorf("fitMap() mismatch (-want +got):\n%s", diff)
				}
			}
			for _, k := range tt.keep {
				if got[k] != tt.in[k] {
					t.Errorf("fitMap()[%q] = %q, want %q", k, got[k], tt.in[k])
				}
			}
			if trimmed && tt.l.marker != "" && got[tt.l.marker] != "true" {
				t.Errorf("fitMap()[%q] = %q, want \"true\"", tt.l.marker, got[tt.l.marker])
			}
			if len(got) > tt.l.maxN {
				t.Errorf("fitMap() has %d entries, want at most %d", len(got), tt.l.maxN)
			}
			if n := fitSize(got); n > tt.l.maxTotal {
				t.Errorf("fitMap() total size = %d, want at most %d", n, tt.l.maxTotal)
			}
			for k, v := range got {
				// A cut label would make a silence built from it match nothing.
				if !tt.l.cut && k != tt.l.marker && v != tt.in[k] {
					t.Errorf("fitMap()[%q] is %d bytes, want the %d bytes given or no entry", k, len(v), len(tt.in[k]))
				}
				if len(k) > tt.l.maxName || len(v) > tt.l.maxVal || !utf8.ValidString(k) || !utf8.ValidString(v) {
					t.Errorf("fitMap() kept %d-byte name, %d-byte value (valid UTF-8: %v)", len(k), len(v), utf8.ValidString(k+v))
				}
			}
		})
	}
}

// Map iteration order is random; the result must not be, so webhook and
// poll store the same labels for the same alert.
func TestFitMapIsDeterministic(t *testing.T) {
	in := map[string]string{"alertname": "HighCPU", "a\x00": "nul", "a\xff": "bad"}
	for i := range 80 {
		in[fmt.Sprintf("l%d", i)] = strings.Repeat("v", 1000)
	}
	first, _ := fitMap(in, labelLimits)
	for range 20 {
		got, _ := fitMap(in, labelLimits)
		if diff := cmp.Diff(first, got); diff != "" {
			t.Fatalf("fitMap() differs between calls (-first +got):\n%s", diff)
		}
	}
}

func TestValidateAlertRepairsText(t *testing.T) {
	a := validAlert()
	a.Labels["nul"] = "a\x00b"
	a.Labels["bad"] = "a\xffb"
	a.Annotations["summary"] = "x\x00y\xc3"
	if got, _, _ := validateAlert(&a); got != "" {
		t.Fatalf("validateAlert() = %q, want valid", got)
	}
	want := map[string]string{"alertname": "HighCPU", "nul": "a\uFFFDb", "bad": "a\uFFFDb"}
	if diff := cmp.Diff(want, a.Labels); diff != "" {
		t.Errorf("labels mismatch (-want +got):\n%s", diff)
	}
	if got, want := a.Annotations["summary"], "x\uFFFDy\uFFFD"; got != want {
		t.Errorf("annotation = %q, want %q", got, want)
	}
}

// An annotation is not part of the alert's identity and may grow while the
// alert fires (a templated description), so it is cut, not rejected.
func TestValidateAlertCutsLongAnnotation(t *testing.T) {
	a := validAlert()
	// "\xff" becomes a 3-byte U+FFFD first; the 2-byte runes put the cut
	// inside a rune.
	a.Annotations["description"] = "\xff" + strings.Repeat("\u00e9", annotationLimits.maxVal)
	a.Annotations["summary"] = "short"
	if got, _, _ := validateAlert(&a); got != "" {
		t.Fatalf("validateAlert() = %q, want valid", got)
	}
	got := a.Annotations["description"]
	if len(got) != annotationLimits.maxVal-1 || !utf8.ValidString(got) || !strings.HasPrefix(got, "\uFFFD\u00e9") {
		t.Errorf("description len %d valid=%v, want %d valid bytes starting with U+FFFD", len(got), utf8.ValidString(got), annotationLimits.maxVal-1)
	}
	if got := a.Annotations["summary"]; got != "short" {
		t.Errorf("summary = %q, want %q", got, "short")
	}
}

func TestValidateAlertRepairsStateFields(t *testing.T) {
	a := validAlert()
	a.State = "active"
	a.SilencedBy = []string{"s\x00a", "b\xff"}
	a.InhibitedBy = []string{"i\x00"}
	if got, _, _ := validateAlert(&a); got != "" {
		t.Fatalf("validateAlert() = %q, want valid", got)
	}
	if diff := cmp.Diff([]string{"s\uFFFDa", "b\uFFFD"}, a.SilencedBy); diff != "" {
		t.Errorf("silenced_by mismatch (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff([]string{"i\uFFFD"}, a.InhibitedBy); diff != "" {
		t.Errorf("inhibited_by mismatch (-want +got):\n%s", diff)
	}
}

func TestUpsertSetsNodeFromLabel(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	cfg := testConfig()
	a := validAlert()
	a.Labels["node"] = "worker-1"
	in := toStoreAlert(cfg, cfg.Sources[0], a, NewMetrics(prometheus.NewRegistry(), cfg.Sources))
	r, err := s.UpsertAlerts(ctx, []store.Alert{in}, store.UpsertOptions{Origin: store.OriginWebhook})
	if err != nil {
		t.Fatalf("UpsertAlerts() = %v", err)
	}
	got, err := s.Alert(ctx, r[0].ID)
	if err != nil {
		t.Fatalf("Alert(%d) = %v", r[0].ID, err)
	}
	if got.Node != "worker-1" {
		t.Errorf("Alert(%d).Node = %q, want worker-1", r[0].ID, got.Node)
	}
}

// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package screens_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/screens"
	"github.com/cicdteam/alertdesk/internal/store"
)

var now = time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

func testConfig() *config.Config {
	return &config.Config{
		PollInterval:       time.Minute,
		HeartbeatAlertname: "Watchdog",
		SeverityOrder:      []string{"critical", "warning", "info"},
		// clusters as config.Load defaults it: {cluster: cluster}.
		Sources: []config.Source{
			{Name: "prod-1", Cluster: "prod-1", Clusters: map[string]string{"prod-1": "prod-1"}},
			{Name: "prod-2", Cluster: "prod-2", Clusters: map[string]string{"prod-2": "prod-2"}},
		},
	}
}

// healthy returns fresh poll and heartbeat records for the named sources.
func healthy(names ...string) []store.SourceStatus {
	var out []store.SourceStatus
	for _, n := range names {
		out = append(out, store.SourceStatus{
			Source: n, LastPollOKAt: now.Add(-30 * time.Second), Heartbeats: map[string]time.Time{n: now.Add(-30 * time.Second)},
		})
	}
	return out
}

func fire(id int64, cluster, app, alertname, severity string, starts time.Time) store.Alert {
	return store.Alert{
		ID: id, Cluster: cluster, App: app, Alertname: alertname, Severity: severity,
		Status: store.StatusFiring, State: "active", StartsAt: starts,
	}
}

// build builds the dashboard of firing alerts, none silenced or inhibited,
// counted and split by age the way the store does.
func build(firing []store.Alert, sources []store.SourceStatus) screens.Dashboard {
	in := screens.Input{Now: now, Config: testConfig(), Sources: sources}
	for _, a := range firing {
		in.Counts = append(in.Counts, store.FiringCount{Cluster: a.Cluster, Severity: a.Severity, N: 1})
		if now.Sub(a.StartsAt) >= screens.ChronicAge {
			in.Chronic = append(in.Chronic, a)
		} else {
			in.Firing = append(in.Firing, a)
		}
	}
	return screens.Build(in)
}

func cluster(t *testing.T, d screens.Dashboard, name string) screens.ClusterRow {
	t.Helper()
	for _, c := range d.Clusters {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no cluster %q in %+v", name, d.Clusters)
	return screens.ClusterRow{}
}

func TestDashboardUnknownSeverity(t *testing.T) {
	d := build([]store.Alert{fire(1, "prod-1", "api", "HighErrorRate", "warninig", now.Add(-time.Hour))}, healthy("prod-1", "prod-2"))
	want := screens.ClusterRow{Name: "prod-1", State: "firing", Counts: map[string]int{"?": 1}}
	if diff := cmp.Diff(want, cluster(t, d, "prod-1")); diff != "" {
		t.Errorf("prod-1 mismatch (-want +got):\n%s", diff)
	}
}

func TestClusterStateNoData(t *testing.T) {
	const certErr = "x509: certificate has expired"
	tests := []struct {
		name    string
		cfg     func(*config.Config)
		sources []store.SourceStatus
		want    screens.ClusterRow
	}{
		{
			name: "poll an hour old",
			sources: append(healthy("prod-1"), store.SourceStatus{
				Source: "prod-2", LastPollOKAt: now.Add(-time.Hour), LastPollErrorAt: now, LastPollError: certErr,
				Heartbeats: map[string]time.Time{"prod-2": now.Add(-time.Hour)},
			}),
			want: screens.ClusterRow{Name: "prod-2", State: "no_data", Since: now.Add(-time.Hour), Reason: certErr, Counts: map[string]int{}},
		},
		{
			name:    "never polled",
			sources: healthy("prod-1"),
			want:    screens.ClusterRow{Name: "prod-2", State: "no_data", Counts: map[string]int{}},
		},
		{
			name: "one of two sources stale",
			cfg: func(c *config.Config) {
				c.Sources = append(c.Sources, config.Source{Name: "prod-2-b", Cluster: "prod-1", Clusters: map[string]string{"b": "prod-2"}})
			},
			sources: append(healthy("prod-1", "prod-2"), store.SourceStatus{Source: "prod-2-b", LastPollOKAt: now.Add(-4 * time.Minute), LastPollError: certErr}),
			want:    screens.ClusterRow{Name: "prod-2", State: "no_data", Since: now.Add(-4 * time.Minute), Reason: certErr, Counts: map[string]int{}},
		},
		{
			name:    "configured cluster without a source",
			cfg:     func(c *config.Config) { c.Clusters = []config.Cluster{{Name: "prod-3"}} },
			sources: healthy("prod-1", "prod-2"),
			want:    screens.ClusterRow{Name: "prod-3", State: "no_data", Reason: "no source", Counts: map[string]int{}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig()
			if tc.cfg != nil {
				tc.cfg(cfg)
			}
			d := screens.Build(screens.Input{Now: now, Config: cfg, Sources: tc.sources})
			if diff := cmp.Diff(tc.want, cluster(t, d, tc.want.Name)); diff != "" {
				t.Errorf("%s mismatch (-want +got):\n%s", tc.want.Name, diff)
			}
		})
	}
}

func TestClusterStateNoHeartbeat(t *testing.T) {
	stale := store.SourceStatus{
		Source: "prod-1", LastPollOKAt: now.Add(-30 * time.Second), Heartbeats: map[string]time.Time{"prod-1": now.Add(-10 * time.Minute)},
	}
	missing := store.SourceStatus{Source: "prod-1", LastPollOKAt: now.Add(-30 * time.Second)}
	tests := []struct {
		name      string
		heartbeat string
		source    store.SourceStatus
		want      screens.ClusterRow
	}{
		{"stale", "Watchdog", stale, screens.ClusterRow{Name: "prod-1", State: "no_heartbeat", Since: now.Add(-10 * time.Minute), Counts: map[string]int{}}},
		{"missing", "Watchdog", missing, screens.ClusterRow{Name: "prod-1", State: "no_heartbeat", Counts: map[string]int{}}},
		{"heartbeat off", "", stale, screens.ClusterRow{Name: "prod-1", State: "ok", Counts: map[string]int{}}},
		{"heartbeat off by -", "-", missing, screens.ClusterRow{Name: "prod-1", State: "ok", Counts: map[string]int{}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig()
			cfg.HeartbeatAlertname = tc.heartbeat
			d := screens.Build(screens.Input{Now: now, Config: cfg, Sources: append(healthy("prod-2"), tc.source)})
			if diff := cmp.Diff(tc.want, cluster(t, d, "prod-1")); diff != "" {
				t.Errorf("prod-1 mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

// TestClusterStateNoHeartbeatPerCluster checks that a source serving several
// clusters reports NO HEARTBEAT only for the cluster whose Watchdog stopped.
func TestClusterStateNoHeartbeatPerCluster(t *testing.T) {
	cfg := testConfig()
	cfg.Sources = []config.Source{{Name: "central", Cluster: "prod-1", Clusters: map[string]string{"a": "prod-1", "b": "prod-2"}}}
	sources := []store.SourceStatus{{
		Source: "central", LastPollOKAt: now.Add(-30 * time.Second),
		Heartbeats: map[string]time.Time{"prod-1": now.Add(-30 * time.Second), "prod-2": now.Add(-10 * time.Minute)},
	}}
	d := screens.Build(screens.Input{Now: now, Config: cfg, Sources: sources})
	want := []screens.ClusterRow{
		{Name: "prod-1", State: "ok", Counts: map[string]int{}},
		{Name: "prod-2", State: "no_heartbeat", Since: now.Add(-10 * time.Minute), Counts: map[string]int{}},
	}
	if diff := cmp.Diff(want, d.Clusters); diff != "" {
		t.Errorf("clusters mismatch (-want +got):\n%s", diff)
	}
}

// TestClusterStateNoHeartbeatFallback checks that the fallback cluster of a
// source, which no cluster label value maps to, expects no heartbeat: every
// Watchdog carrying a mapped cluster label lands elsewhere.
func TestClusterStateNoHeartbeatFallback(t *testing.T) {
	cfg := testConfig()
	cfg.Sources = []config.Source{{Name: "central", Cluster: "central", Clusters: map[string]string{"a": "prod-1", "b": "prod-2"}}}
	sources := []store.SourceStatus{{
		Source: "central", LastPollOKAt: now.Add(-30 * time.Second),
		Heartbeats: map[string]time.Time{"prod-1": now.Add(-30 * time.Second), "prod-2": now.Add(-10 * time.Minute)},
	}}
	d := screens.Build(screens.Input{Now: now, Config: cfg, Sources: sources})
	want := []screens.ClusterRow{
		{Name: "central", State: "ok", Counts: map[string]int{}},
		{Name: "prod-1", State: "ok", Counts: map[string]int{}},
		{Name: "prod-2", State: "no_heartbeat", Since: now.Add(-10 * time.Minute), Counts: map[string]int{}},
	}
	if diff := cmp.Diff(want, d.Clusters); diff != "" {
		t.Errorf("clusters mismatch (-want +got):\n%s", diff)
	}
}

func TestClusterStateOK(t *testing.T) {
	d := build(nil, healthy("prod-1", "prod-2"))
	want := []screens.ClusterRow{
		{Name: "prod-1", State: "ok", Counts: map[string]int{}},
		{Name: "prod-2", State: "ok", Counts: map[string]int{}},
	}
	if diff := cmp.Diff(want, d.Clusters); diff != "" {
		t.Errorf("Clusters mismatch (-want +got):\n%s", diff)
	}
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{`"counts":{}`, `"apps":[]`, `"infra":[]`, `"chronic":[]`, `"resolved_12h":{}`, `"noisy_24h":[]`} {
		if !strings.Contains(string(b), s) {
			t.Errorf("json.Marshal(Build()) = %s, want it to contain %s", b, s)
		}
	}
}

func TestDashboardClusterOrder(t *testing.T) {
	cfg := testConfig()
	cfg.Clusters = []config.Cluster{{Name: "prod-2"}}
	cfg.Sources = []config.Source{{Name: "central", Cluster: "central", Clusters: map[string]string{"x": "prod-1", "y": "prod-2"}}}
	sources := []store.SourceStatus{{
		Source: "central", LastPollOKAt: now.Add(-30 * time.Second),
		Heartbeats: map[string]time.Time{"prod-1": now.Add(-30 * time.Second), "prod-2": now.Add(-30 * time.Second)},
	}}
	d := screens.Build(screens.Input{Now: now, Config: cfg, Sources: sources})
	var got []string
	for _, c := range d.Clusters {
		got = append(got, c.Name+" "+c.State)
	}
	want := []string{"prod-2 ok", "central ok", "prod-1 ok"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Clusters mismatch (-want +got):\n%s", diff)
	}
}

// The tiles come from the counts alone: a cluster whose alerts are past the
// row cap still fires and shows all of them.
func TestDashboardCounts(t *testing.T) {
	d := screens.Build(screens.Input{
		Now: now, Config: testConfig(), Sources: healthy("prod-1", "prod-2"),
		Counts: []store.FiringCount{
			{Cluster: "prod-1", Severity: "critical", Silenced: true, N: 2},
			{Cluster: "prod-1", Severity: "info", Inhibited: true, N: 4},
			{Cluster: "prod-2", Severity: "critical", N: 11},
			{Cluster: "prod-2", Severity: "warninig", N: 1},
		},
	})
	want := []screens.ClusterRow{
		{Name: "prod-1", State: "ok", Counts: map[string]int{}, Silenced: 2, Inhibited: 4},
		{Name: "prod-2", State: "firing", Counts: map[string]int{"critical": 11, "?": 1}},
	}
	if diff := cmp.Diff(want, d.Clusters); diff != "" {
		t.Errorf("Clusters mismatch (-want +got):\n%s", diff)
	}
}

func TestDashboardRows(t *testing.T) {
	hint := json.RawMessage(`{"restarts":4}`)
	errRate := fire(1, "prod-1", "api", "HighErrorRate", "critical", now.Add(-30*time.Minute))
	errRate.Hint = hint
	firing := []store.Alert{
		fire(3, "prod-1", "api", "CrashLooping", "warning", now.Add(-40*time.Minute)),
		errRate,
		fire(2, "prod-1", "api", "CrashLooping", "warning", now.Add(-20*time.Minute)),
		fire(4, "prod-1", "shop", "LatencyHigh", "warning", now.Add(-3*time.Hour)),
		fire(5, "prod-2", "shop", "LatencyHigh", "warning", now.Add(-2*time.Hour)),
		fire(7, "prod-2", "shop", "QueueStuck", "warning", now.Add(-90*time.Minute)),
		fire(8, "prod-2", "shop", "QueueStuck", "warning", now.Add(-80*time.Minute)),
		fire(6, "prod-1", "shop", "DiskFull", "warninig", now.Add(-30*time.Hour)),
	}
	for i := range 7 {
		a := fire(int64(10+i), "prod-1", "", "NodeDown", "critical", now.Add(-time.Duration(10-i)*time.Minute))
		a.Node = fmt.Sprintf("worker-%d", i)
		firing = append(firing, a)
	}
	etcd := fire(20, "prod-2", "", "EtcdSlow", "warning", now.Add(-time.Hour))
	etcd.Node = "master-1"
	firing = append(firing, etcd)

	d := build(firing, healthy("prod-1", "prod-2"))

	wantApps := []screens.Row{
		{
			Cluster: "prod-1", App: "api", Alertnames: []screens.NameCount{{Name: "CrashLooping", Count: 2}, {Name: "HighErrorRate", Count: 1}},
			Severity: "critical", Since: now.Add(-30 * time.Minute), AlertID: 1, Hint: hint, Count: 3,
		},
		{
			Cluster: "prod-2", App: "shop", Alertnames: []screens.NameCount{{Name: "QueueStuck", Count: 2}, {Name: "LatencyHigh", Count: 1}},
			Severity: "warning", Since: now.Add(-2 * time.Hour), AlertID: 5, Count: 3,
		},
		{
			Cluster: "prod-1", App: "shop", Alertnames: []screens.NameCount{{Name: "LatencyHigh", Count: 1}},
			Severity: "warning", Since: now.Add(-3 * time.Hour), AlertID: 4, Count: 1,
		},
	}
	if diff := cmp.Diff(wantApps, d.Apps); diff != "" {
		t.Errorf("Apps mismatch (-want +got):\n%s", diff)
	}
	wantInfra := []screens.Row{
		{
			Cluster: "prod-1", Nodes: 7, Alertnames: []screens.NameCount{{Name: "NodeDown", Count: 7}},
			Severity: "critical", Since: now.Add(-10 * time.Minute), AlertID: 10, Count: 7,
		},
		{
			Cluster: "prod-2", Node: "master-1", Alertnames: []screens.NameCount{{Name: "EtcdSlow", Count: 1}},
			Severity: "warning", Since: now.Add(-time.Hour), AlertID: 20, Count: 1,
		},
	}
	if diff := cmp.Diff(wantInfra, d.Infra); diff != "" {
		t.Errorf("Infra mismatch (-want +got):\n%s", diff)
	}
	wantChronic := []screens.Row{{
		Cluster: "prod-1", App: "shop", Alertnames: []screens.NameCount{{Name: "DiskFull", Count: 1}},
		Severity: "?", Since: now.Add(-30 * time.Hour), AlertID: 6, Count: 1,
	}}
	if diff := cmp.Diff(wantChronic, d.Chronic); diff != "" {
		t.Errorf("Chronic mismatch (-want +got):\n%s", diff)
	}
	if got, want := cluster(t, d, "prod-1").Counts, map[string]int{"critical": 8, "warning": 3, "?": 1}; !cmp.Equal(got, want) {
		t.Errorf("prod-1 Counts = %v, want %v", got, want)
	}
}

// An alert without a known severity ranks as warning, yet a warning alert
// names the row: its severity is known.
func TestDashboardRowPrefersKnownSeverity(t *testing.T) {
	d := build([]store.Alert{
		fire(1, "prod-1", "db", "FwNoSeverity", "", now.Add(-2*time.Hour)),
		fire(2, "prod-1", "db", "DiskFull", "warning", now.Add(-time.Hour)),
	}, healthy("prod-1", "prod-2"))
	if len(d.Apps) != 1 {
		t.Fatalf("Apps = %+v, want one row", d.Apps)
	}
	if got := d.Apps[0]; got.Severity != "warning" || got.AlertID != 2 {
		t.Errorf("Apps[0] severity, alert = %q, %d, want %q, 2", got.Severity, got.AlertID, "warning")
	}
}

// A row names the deployment of its worst alert only when the silence of that
// deployment would mute the alert.
func TestDashboardRowDeployment(t *testing.T) {
	row := func(pod string) screens.Row {
		a := fire(1, "prod-1", "api", "CrashLooping", "critical", now.Add(-time.Hour))
		a.Labels = map[string]string{"namespace": "shop", "pod": pod}
		a.Hint = json.RawMessage(`{"deployment":"api"}`)
		return build([]store.Alert{a}, healthy("prod-1", "prod-2")).Apps[0]
	}
	if got := row("api-7b54ff8f8d-tjdmh").Deployment; got != "api" {
		t.Errorf("row of a pod of the deployment: Deployment = %q, want api", got)
	}
	if got := row("api-0").Deployment; got != "" {
		t.Errorf("row of a pod of a StatefulSet: Deployment = %q, want none", got)
	}
}

// The same app name in two namespaces is two apps: two rows, each naming
// its namespace, so the app preset of a silence covers the whole row.
func TestDashboardRowsByNamespace(t *testing.T) {
	in := func(id int64, namespace string, starts time.Time) store.Alert {
		a := fire(id, "prod-1", "payments", "HighErrorRate", "critical", starts)
		a.Labels = map[string]string{"namespace": namespace}
		return a
	}
	d := build([]store.Alert{
		in(1, "shop", now.Add(-time.Hour)),
		in(2, "shop2", now.Add(-30*time.Minute)),
		in(3, "shop", now.Add(-10*time.Minute)),
		in(4, "shop", now.Add(-25*time.Hour)),
		in(5, "shop2", now.Add(-26*time.Hour)),
	}, healthy("prod-1", "prod-2"))

	errRate := func(n int) []screens.NameCount { return []screens.NameCount{{Name: "HighErrorRate", Count: n}} }
	wantApps := []screens.Row{
		{
			Cluster: "prod-1", Namespace: "shop2", App: "payments", Alertnames: errRate(1),
			Severity: "critical", Since: now.Add(-30 * time.Minute), AlertID: 2, Count: 1,
		},
		{
			Cluster: "prod-1", Namespace: "shop", App: "payments", Alertnames: errRate(2),
			Severity: "critical", Since: now.Add(-time.Hour), AlertID: 1, Count: 2,
		},
	}
	if diff := cmp.Diff(wantApps, d.Apps); diff != "" {
		t.Errorf("Apps mismatch (-want +got):\n%s", diff)
	}
	wantChronic := []screens.Row{
		{
			Cluster: "prod-1", Namespace: "shop", App: "payments", Alertnames: errRate(1),
			Severity: "critical", Since: now.Add(-25 * time.Hour), AlertID: 4, Count: 1,
		},
		{
			Cluster: "prod-1", Namespace: "shop2", App: "payments", Alertnames: errRate(1),
			Severity: "critical", Since: now.Add(-26 * time.Hour), AlertID: 5, Count: 1,
		},
	}
	if diff := cmp.Diff(wantChronic, d.Chronic); diff != "" {
		t.Errorf("Chronic mismatch (-want +got):\n%s", diff)
	}
}

func TestBurst(t *testing.T) {
	at := func(hhmm string) time.Time {
		v, err := time.Parse("15:04", hhmm)
		if err != nil {
			t.Fatal(err)
		}
		return time.Date(2026, 12, 18, v.Hour(), v.Minute(), 0, 0, time.UTC)
	}
	alerts := func(starts ...string) []store.Alert {
		var out []store.Alert
		// Reverse input order: Build must sort.
		for i := len(starts) - 1; i >= 0; i-- {
			out = append(out, fire(int64(i+1), "prod-1", "", fmt.Sprintf("Alert%d", i+1), "warning", at(starts[i])))
		}
		return out
	}
	tests := []struct {
		name   string
		firing []store.Alert
		want   *screens.Burst
	}{
		{"one chain", alerts("01:05", "01:09", "01:15", "03:00"), &screens.Burst{Since: at("01:05"), Until: at("01:15"), Count: 3}},
		{"last chain wins", alerts("01:05", "01:09", "03:00", "03:15"), &screens.Burst{Since: at("03:00"), Until: at("03:15"), Count: 2}},
		{"single alert", alerts("01:05"), nil},
		{"gap of exactly 15 min", alerts("01:05", "01:20"), &screens.Burst{Since: at("01:05"), Until: at("01:20"), Count: 2}},
		{"gaps over 15 min", alerts("01:05", "01:21"), nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := build(tc.firing, healthy("prod-1", "prod-2"))
			if diff := cmp.Diff(tc.want, cluster(t, d, "prod-1").Burst); diff != "" {
				t.Errorf("Burst mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

// A truncated fresh list may miss the start of a burst, or all of it: the
// tiles show none rather than a wrong one.
func TestBurstHiddenWhenTruncated(t *testing.T) {
	in := screens.Input{Now: now, Config: testConfig(), Sources: healthy("prod-1", "prod-2"), Truncated: true}
	for i, starts := range []time.Time{now.Add(-10 * time.Minute), now.Add(-5 * time.Minute)} {
		a := fire(int64(i+1), "prod-1", "", "NodeDown", "critical", starts)
		in.Counts = append(in.Counts, store.FiringCount{Cluster: a.Cluster, Severity: a.Severity, N: 1})
		in.Firing = append(in.Firing, a)
	}
	d := screens.Build(in)
	if b := cluster(t, d, "prod-1").Burst; b != nil {
		t.Errorf("Build(truncated).Clusters[prod-1].Burst = %+v, want nil", b)
	}
	if !d.Truncated {
		t.Errorf("Build(truncated).Truncated = false, want true")
	}
}

func TestResolvedBuckets(t *testing.T) {
	d := screens.Build(screens.Input{
		Now: now, Config: testConfig(),
		Resolved: map[string]int{"critical": 4, "warning": 17, "": 1, "warninig": 2},
	})
	want := map[string]int{"critical": 4, "warning": 17, "?": 3}
	if diff := cmp.Diff(want, d.Resolved12h); diff != "" {
		t.Errorf("Resolved12h mismatch (-want +got):\n%s", diff)
	}
}

func TestBuildBrokenRuleSources(t *testing.T) {
	failing := store.RuleSource{
		Cluster: "prod-1", LastOKAt: now.Add(-time.Hour), LastErrorAt: now.Add(-time.Minute), LastError: "connection refused",
	}
	recovered := store.RuleSource{
		Cluster: "prod-1", Origin: 1, LastOKAt: now.Add(-time.Minute), LastErrorAt: now.Add(-time.Hour), LastError: "timeout",
	}
	neverRead := store.RuleSource{Cluster: "prod-2", Origin: 1, LastErrorAt: now.Add(-time.Minute), LastError: "no such host"}
	healthySrc := store.RuleSource{Cluster: "prod-2", LastOKAt: now.Add(-time.Minute)}
	tests := []struct {
		name    string
		sources []store.RuleSource
		want    string // JSON of broken_rule_sources
	}{
		{
			name:    "failing listed",
			sources: []store.RuleSource{failing, recovered, healthySrc, neverRead},
			want: `[{"cluster":"prod-1","origin":0,"last_ok_at":"2026-12-18T11:00:00Z","last_error_at":"2026-12-18T11:59:00Z","last_error":"connection refused"},` +
				`{"cluster":"prod-2","origin":1,"last_error_at":"2026-12-18T11:59:00Z","last_error":"no such host"}]`,
		},
		{name: "none", sources: []store.RuleSource{recovered, healthySrc}, want: `[]`},
		{name: "no sources", want: `[]`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := screens.Build(screens.Input{Now: now, Config: testConfig(), BrokenRules: 3, RuleSources: tc.sources})
			if d.BrokenRules != 3 {
				t.Errorf("BrokenRules = %d, want 3", d.BrokenRules)
			}
			got, err := json.Marshal(d.BrokenRuleSources)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Errorf("BrokenRuleSources = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestBuildBrokenSourceURL(t *testing.T) {
	tests := []struct {
		name   string
		urls   []string // rules.urls of cluster dev; nil: no rules
		origin int
		want   string
	}{
		{name: "credentials and query dropped", urls: []string{"http://u:p@vmalert:8880/x?token=1", "http://vm2:8880"}, want: "http://vmalert:8880/x"},
		{name: "second url", urls: []string{"http://u:p@vmalert:8880/x?token=1", "http://vm2:8880"}, origin: 1, want: "http://vm2:8880"},
		{name: "origin out of range", urls: []string{"http://u:p@vmalert:8880/x?token=1", "http://vm2:8880"}, origin: 5, want: ""},
		{name: "unparseable", urls: []string{"http://vmalert:port"}, want: ""},
		{name: "no rules", want: ""},
		{name: "opaque with credentials", urls: []string{"http:u:p@host/x"}, want: ""},
		{name: "schemeless with credentials", urls: []string{"user:pass@host:8880/x"}, want: ""},
		{name: "no scheme or host", urls: []string{"u@host/x"}, want: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig()
			cfg.Clusters = []config.Cluster{{Name: "dev"}}
			if tc.urls != nil {
				cfg.Clusters[0].Rules = &config.Rules{URLs: tc.urls}
			}
			src := store.RuleSource{Cluster: "dev", Origin: tc.origin, LastErrorAt: now.Add(-time.Minute), LastError: "connection refused"}
			d := screens.Build(screens.Input{Now: now, Config: cfg, RuleSources: []store.RuleSource{src}})
			if len(d.BrokenRuleSources) != 1 {
				t.Fatalf("BrokenRuleSources = %+v, want one", d.BrokenRuleSources)
			}
			if got := d.BrokenRuleSources[0].URL; got != tc.want {
				t.Errorf("BrokenRuleSources[0].URL with urls %q, origin %d = %q, want %q", tc.urls, tc.origin, got, tc.want)
			}
		})
	}
}

// An old warning of an app does not age its new critical alert, nor sink the
// row below what has been critical for longer.
func TestDashboardRowSinceWorstAlert(t *testing.T) {
	d := build([]store.Alert{
		fire(1, "prod-1", "pay", "SlowRequests", "warning", now.Add(-23*time.Hour)),
		fire(2, "prod-1", "pay", "PayDown", "critical", now.Add(-time.Minute)),
		fire(3, "prod-1", "cart", "CartDown", "critical", now.Add(-2*time.Hour)),
	}, healthy("prod-1", "prod-2"))
	if len(d.Apps) != 2 {
		t.Fatalf("Apps = %+v, want two rows", d.Apps)
	}
	if got, want := d.Apps[0], now.Add(-time.Minute); got.App != "pay" || !got.Since.Equal(want) {
		t.Errorf("Apps[0] = %s since %v, want pay since %v", got.App, got.Since, want)
	}
}

// A cluster with several sources is without a heartbeat since the first of
// them lost it, in whatever order the config has them; one that never had it
// has no time to tell.
func TestClusterStateNoHeartbeatOfSources(t *testing.T) {
	heard := func(source string, ago time.Duration) store.SourceStatus {
		st := store.SourceStatus{Source: source, LastPollOKAt: now.Add(-30 * time.Second)}
		if ago > 0 {
			st.Heartbeats = map[string]time.Time{"prod-1": now.Add(-ago)}
		}
		return st
	}
	for _, tc := range []struct {
		name       string
		a, b       time.Duration // since the last heartbeat; 0 for never
		wantSince  time.Time
		wantSilent int // sources that tell it
	}{
		{name: "one never had it", a: 10 * time.Minute, wantSince: now.Add(-10 * time.Minute), wantSilent: 1},
		{name: "stopped at different times", a: 10 * time.Minute, b: time.Hour, wantSince: now.Add(-time.Hour), wantSilent: 2},
		{name: "one still has it", a: 10 * time.Minute, b: time.Second, wantSince: now.Add(-10 * time.Minute), wantSilent: 1},
		{name: "none ever had it"},
	} {
		for _, order := range [][]string{{"a", "b"}, {"b", "a"}} {
			cfg := testConfig()
			cfg.Sources = nil
			for _, name := range order {
				cfg.Sources = append(cfg.Sources, config.Source{Name: name, Cluster: "prod-1", Clusters: map[string]string{"prod-1": "prod-1"}})
			}
			sources := []store.SourceStatus{heard("a", tc.a), heard("b", tc.b)}
			got := cluster(t, screens.Build(screens.Input{Now: now, Config: cfg, Sources: sources}), "prod-1")
			if got.State != "no_heartbeat" || !got.Since.Equal(tc.wantSince) {
				t.Errorf("%s, sources %v: state = %s since %v, want no_heartbeat since %v", tc.name, order, got.State, got.Since, tc.wantSince)
			}
			silent := 0
			for i, name := range order {
				st := sources[slices.Index([]string{"a", "b"}, name)]
				silent += len(screens.Silent(cfg, now, cfg.Sources[i], st))
			}
			if silent != tc.wantSilent {
				t.Errorf("%s, sources %v: %d tell it silent, want %d", tc.name, order, silent, tc.wantSilent)
			}
		}
	}
}

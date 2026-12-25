// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package screens_test

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/cicdteam/alertdesk/internal/screens"
	"github.com/cicdteam/alertdesk/internal/store"
)

func TestContextLinksOnlyHTTP(t *testing.T) {
	tests := []struct {
		name               string
		runbook, generator string
		want               screens.Links
	}{
		{name: "scripts dropped", runbook: "javascript:alert(1)", generator: "data:text/html,x"},
		{name: "relative dropped", runbook: "//evil.example.com/r", generator: "/vmalert"},
		{name: "userinfo dropped", runbook: "https://user:pw@wiki.example.com/r", generator: "http://user@vm.example.com/vmalert"},
		{
			name: "http kept", runbook: "https://wiki.example.com/r", generator: "http://vm.example.com/vmalert",
			want: screens.Links{Runbook: "https://wiki.example.com/r", Generator: "http://vm.example.com/vmalert"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a := store.Alert{Annotations: map[string]string{"runbook_url": tc.runbook}, GeneratorURL: tc.generator}
			got := screens.LinksOf(a, "", now, now)
			if got != tc.want {
				t.Errorf("LinksOf(runbook %q, generator %q) = %+v, want %+v", tc.runbook, tc.generator, got, tc.want)
			}
		})
	}
}

func TestContextLinksGrafana(t *testing.T) {
	a := store.Alert{Cluster: "prod-1"}
	if got := screens.LinksOf(a, "https://grafana.example.com/d/x?var-cluster={cluster}", now, now).Grafana; got != "https://grafana.example.com/d/x?var-cluster=prod-1" {
		t.Errorf("LinksOf().Grafana = %q, want the filled template", got)
	}
	if got := screens.LinksOf(a, "{cluster}:x", now, now).Grafana; got != "" {
		t.Errorf("LinksOf(template that fills to a non-http URL).Grafana = %q, want empty", got)
	}
}

func TestGrafanaEscapes(t *testing.T) {
	from, to := now.Add(-time.Hour), now
	a := store.Alert{Labels: map[string]string{"namespace": "a&b#c", "pod": "p 1", "team": "x/y"}}
	const tpl = "https://grafana.example.com/d/x?var-ns={namespace}&var-pod={pod}&from={from}&to={to}&var-team={label.team}"
	want := "https://grafana.example.com/d/x?var-ns=a%26b%23c&var-pod=p+1&from=" + strconv.FormatInt(from.UnixMilli(), 10) +
		"&to=" + strconv.FormatInt(to.UnixMilli(), 10) + "&var-team=x%2Fy"
	if got := screens.Grafana(tpl, a, from, to); got != want {
		t.Errorf("Grafana(%q) = %q, want %q", tpl, got, want)
	}

	a = store.Alert{Cluster: "prod-1", App: "api", Node: "worker-1", Labels: map[string]string{}}
	const all = "https://grafana.example.com/d/x?c={cluster}&a={app}&n={node}&m={label.missing}&ns={namespace}&keep={other}"
	const wantAll = "https://grafana.example.com/d/x?c=prod-1&a=api&n=worker-1&m=&ns=&keep={other}"
	if got := screens.Grafana(all, a, from, to); got != wantAll {
		t.Errorf("Grafana(%q) = %q, want %q", all, got, wantAll)
	}
	if got := screens.Grafana("", a, from, to); got != "" {
		t.Errorf("Grafana(\"\") = %q, want empty", got)
	}
}

func TestDaily(t *testing.T) {
	today := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	at := func(daysAgo int, hhmm string) time.Time {
		tod, err := time.Parse("15:04", hhmm)
		if err != nil {
			t.Fatal(err)
		}
		return today.AddDate(0, 0, -daysAgo).Add(time.Duration(tod.Hour())*time.Hour + time.Duration(tod.Minute())*time.Minute)
	}
	tests := []struct {
		name   string
		starts []time.Time
		at     time.Time
		want   bool
	}{
		{name: "three days near the time", starts: []time.Time{at(1, "01:10"), at(3, "01:25"), at(6, "00:50"), at(0, "01:15")}, at: at(0, "01:15"), want: true},
		{name: "only two days", starts: []time.Time{at(1, "01:10"), at(3, "01:25"), at(0, "01:15")}, at: at(0, "01:15")},
		{name: "two starts one day", starts: []time.Time{at(1, "01:10"), at(1, "01:20"), at(3, "01:25"), at(0, "01:15")}, at: at(0, "01:15")},
		{name: "other time of day", starts: []time.Time{at(1, "13:00"), at(2, "13:00"), at(3, "13:00")}, at: at(0, "01:15")},
		{name: "today ignored", starts: []time.Time{at(0, "01:00"), at(0, "01:10"), at(0, "01:20"), at(1, "01:15")}, at: at(0, "01:15")},
		{name: "around midnight", starts: []time.Time{at(1, "23:50"), at(2, "00:05"), at(4, "23:55")}, at: at(0, "00:10"), want: true},
		{name: "just outside", starts: []time.Time{at(1, "00:44"), at(2, "01:46"), at(3, "00:40")}, at: at(0, "01:15")},
		{name: "seventh day counts", starts: []time.Time{at(7, "01:15"), at(1, "01:15"), at(2, "01:15")}, at: at(0, "01:15"), want: true},
		{name: "older than 7 days ignored", starts: []time.Time{at(8, "01:15"), at(1, "01:15"), at(2, "01:15")}, at: at(0, "01:15")},
		{name: "later firings ignored", starts: []time.Time{at(-1, "01:15"), at(-2, "01:15"), at(-3, "01:15"), at(1, "01:15")}, at: at(0, "01:15")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := screens.Daily(tc.starts, tc.at); got != tc.want {
				t.Errorf("Daily(%v, %v) = %v, want %v", tc.starts, tc.at, got, tc.want)
			}
		})
	}
}

func TestDailyWindow(t *testing.T) {
	at := time.Date(2026, 12, 18, 1, 15, 0, 0, time.UTC)
	from, to := screens.DailyWindow(at)
	wantFrom, wantTo := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	if !from.Equal(wantFrom) || !to.Equal(wantTo) {
		t.Errorf("DailyWindow(%v) = [%v, %v), want [%v, %v)", at, from, to, wantFrom, wantTo)
	}
}

func TestBriefsTitle(t *testing.T) {
	got := screens.Briefs([]store.Alert{
		{Alertname: "NodeDown", Annotations: map[string]string{"summary": "Node is not ready."}},
		{Alertname: "NodeDown"},
	})
	if got[0].Title != "Node is not ready." || got[1].Title != "NodeDown" {
		t.Errorf("Briefs() titles = %q, %q, want the summary, then the alertname without one", got[0].Title, got[1].Title)
	}
}

func TestBriefsMarkSuppressed(t *testing.T) {
	alerts := []store.Alert{
		{State: "suppressed", SilencedBy: []string{"s1"}},
		{State: "suppressed"}, // inhibited
		{State: "active"},
	}
	b, err := json.Marshal(screens.Briefs(alerts))
	if err != nil {
		t.Fatal(err)
	}
	type mark struct {
		State    string `json:"state"`
		Silenced *bool  `json:"silenced"` // nil when the key is missing
	}
	var got []mark
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	yes, no := true, false
	want := []mark{{"suppressed", &yes}, {"suppressed", &no}, {"active", &no}}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Briefs() state and silenced mismatch (-want +got):\n%s\nJSON %s", diff, b)
	}
}

func TestOtherClusters(t *testing.T) {
	tests := []struct {
		name   string
		counts map[string]int
		want   []screens.ClusterCount
	}{
		{
			name:   "most first, then by name, the cluster aside",
			counts: map[string]int{"prod-1": 4, "prod-2": 2, "prod-3": 5, "a": 2},
			want:   []screens.ClusterCount{{Cluster: "prod-3", Count: 5}, {Cluster: "a", Count: 2}, {Cluster: "prod-2", Count: 2}},
		},
		// cmp.Diff tells an empty slice from nil: none is [] in JSON.
		{name: "none", counts: map[string]int{}, want: []screens.ClusterCount{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := screens.OtherClusters(tc.counts, "prod-1")
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("OtherClusters(%v, prod-1) mismatch (-want +got):\n%s", tc.counts, diff)
			}
		})
	}
}

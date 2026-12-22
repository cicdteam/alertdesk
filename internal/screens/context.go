// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package screens

import (
	"cmp"
	"encoding/json"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/store"
)

const (
	// dailyTolerance is how far from the alert's time of day an earlier start
	// may be and still count as the same daily run, either side of midnight.
	dailyTolerance = 30 * time.Minute
	// dailyDays is the fewest days with such a start that make an alert daily.
	dailyDays = 3
	// dailyLookback is how many UTC days before the alert's own Daily reads.
	dailyLookback = 7
	utcDay        = 24 * time.Hour
)

// Context is what surrounds one alert on its card.
type Context struct {
	ConditionStart time.Time `json:"condition_start"`
	Nearby         []Brief   `json:"nearby"` // oldest first, at most 50, self excluded, suppressed included
	// The window of Nearby: the condition start, give or take 15 minutes.
	NearbyFrom time.Time `json:"nearby_from"`
	NearbyTo   time.Time `json:"nearby_to"`
	// StartedHere counts the alerts of the cluster that started in the
	// window, in any state, the alert itself among them when it did.
	StartedHere   int            `json:"started_here"`
	OtherClusters []ClusterCount `json:"other_clusters"`    // see OtherClusters
	DailyAt       time.Time      `json:"daily_at,omitzero"` // the alert's starts_at when it repeats daily
	Earlier       Earlier        `json:"earlier"`
	Links         Links          `json:"links"`
}

// ClusterCount is how many alerts started in a cluster.
type ClusterCount struct {
	Cluster string `json:"cluster"`
	Count   int    `json:"count"`
}

// OtherClusters returns the counts of the clusters other than cluster, most
// first, then by name; never nil.
func OtherClusters(counts map[string]int, cluster string) []ClusterCount {
	out := []ClusterCount{}
	for c, n := range counts {
		if c != cluster {
			out = append(out, ClusterCount{Cluster: c, Count: n})
		}
	}
	slices.SortFunc(out, func(a, b ClusterCount) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Cluster, b.Cluster))
	})
	return out
}

// Brief is the short form of an alert in a list.
type Brief struct {
	ID        int64           `json:"id"`
	Alertname string          `json:"alertname"`
	Title     string          `json:"title"` // summary annotation, else alertname
	Severity  string          `json:"severity"`
	Status    store.Status    `json:"status"`
	State     string          `json:"state"`    // as stored: active | suppressed | unprocessed
	Silenced  bool            `json:"silenced"` // silenced_by is not empty
	StartsAt  time.Time       `json:"starts_at"`
	EndsAt    time.Time       `json:"ends_at,omitzero"`
	App       string          `json:"app"`
	Node      string          `json:"node"`
	Namespace string          `json:"namespace"`
	Hint      json.RawMessage `json:"hint,omitempty"`
}

// Earlier sums up the earlier firings of an alert (see store.EarlierStats).
type Earlier struct {
	Count         int     `json:"count"`          // over the retention
	Resolved      int     `json:"resolved"`       // see store.EarlierStats
	MedianSeconds int64   `json:"median_seconds"` // over the resolved ones, 0 when none
	Last          []Brief `json:"last"`           // at most 5, newest first
	// StartedTo is the alert's start less a microsecond, the precision of
	// Postgres: as started_to of the feed it means "before the alert".
	StartedTo time.Time `json:"started_to"`
}

// Links lead out of alertdesk; each is "" unless it is an absolute http(s) URL.
type Links struct {
	Runbook   string `json:"runbook"`
	Generator string `json:"generator"`
	Grafana   string `json:"grafana"`
}

// Briefs returns the briefs of alerts, in order; never nil.
func Briefs(alerts []store.Alert) []Brief {
	out := make([]Brief, 0, len(alerts))
	for _, a := range alerts {
		out = append(out, Brief{
			ID: a.ID, Alertname: a.Alertname, Title: title(a), Severity: a.Severity, Status: a.Status,
			State: a.State, Silenced: len(a.SilencedBy) > 0, StartsAt: a.StartsAt, EndsAt: a.EndsAt,
			App: a.App, Node: a.Node, Namespace: a.Labels["namespace"], Hint: a.Hint,
		})
	}
	return out
}

// DailyWindow is the span Daily reads for an alert that started at at: the
// dailyLookback UTC days before at's own.
func DailyWindow(at time.Time) (from, to time.Time) {
	// Truncate counts from the zero time, so a day here is a UTC day.
	to = at.Truncate(utcDay)
	return to.Add(-dailyLookback * utcDay), to
}

// Daily reports whether an alert that started at at repeats daily: on at
// least dailyDays UTC days of DailyWindow(at), starts holds one within
// dailyTolerance of at's time of day. Starts outside the window are ignored.
func Daily(starts []time.Time, at time.Time) bool {
	from, to := DailyWindow(at)
	tod := at.Sub(to)
	days := map[int64]bool{}
	for _, s := range starts {
		if s.Before(from) || !s.Before(to) {
			continue
		}
		d := s.Truncate(utcDay)
		off := (s.Sub(d) - tod).Abs()
		if min(off, utcDay-off) <= dailyTolerance {
			days[d.Unix()] = true
		}
	}
	return len(days) >= dailyDays
}

// LinksOf returns the safe outgoing links of a; the Grafana link fills
// grafanaTpl with the window [from, to].
func LinksOf(a store.Alert, grafanaTpl string, from, to time.Time) Links {
	return Links{
		Runbook:   safeURL(a.Annotations["runbook_url"]),
		Generator: safeURL(a.GeneratorURL),
		Grafana:   safeURL(Grafana(grafanaTpl, a, from, to)),
	}
}

// Grafana fills the placeholders of a grafana_url template with a's values,
// each query-escaped; {from} and {to} are Unix milliseconds and a missing
// label is "". It returns "" for an empty template.
func Grafana(tpl string, a store.Alert, from, to time.Time) string {
	if tpl == "" {
		return ""
	}
	values := map[string]string{
		"cluster": a.Cluster, "namespace": a.Labels["namespace"], "app": a.App, "node": a.Node, "pod": a.Labels["pod"],
		"from": strconv.FormatInt(from.UnixMilli(), 10), "to": strconv.FormatInt(to.UnixMilli(), 10),
	}
	return config.GrafanaPlaceholder.ReplaceAllStringFunc(tpl, func(p string) string {
		name := p[1 : len(p)-1]
		if label, ok := strings.CutPrefix(name, "label."); ok {
			return url.QueryEscape(a.Labels[label])
		}
		return url.QueryEscape(values[name])
	})
}

// safeURL returns raw when it is an absolute http(s) URL without userinfo,
// else "".
func safeURL(raw string) string {
	if config.CheckLink("link", raw) != nil {
		return ""
	}
	return raw
}

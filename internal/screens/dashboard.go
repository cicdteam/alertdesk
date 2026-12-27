// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

// Package screens shapes stored alerts into what the screens show. Its
// functions are pure: the API reads the rows, screens arranges them.
package screens

import (
	"cmp"
	"encoding/json"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/silence"
	"github.com/cicdteam/alertdesk/internal/store"
)

// ChronicAge is how long an alert fires before it counts as chronic.
const ChronicAge = 24 * time.Hour

const (
	// burstGap is the largest gap between starts chained into one burst.
	burstGap = 15 * time.Minute
	// stalePolls is how many poll intervals a poll or heartbeat may age.
	stalePolls = 3
)

// Cluster states, first match wins.
const (
	stateNoData      = "no_data"
	stateNoHeartbeat = "no_heartbeat"
	stateFiring      = "firing"
	stateOK          = "ok"
)

// Input is what the dashboard is built from.
type Input struct {
	Now      time.Time
	Config   *config.Config
	Counts   []store.FiringCount  // every firing alert: the tiles
	Firing   []store.Alert        // fresh rows of DashboardAlerts, firing less than ChronicAge
	Chronic  []store.Alert        // chronic rows of DashboardAlerts
	Sources  []store.SourceStatus // stored statuses; a configured source missing here never polled
	Resolved map[string]int       // raw severity -> count, last 12 h
	Noisy    []store.NoisyRow     // last 24 h, top 5

	// Truncated is set when a row list hit its cap: Firing may then miss
	// alerts of any cluster, so no tile shows a burst.
	Truncated bool

	BrokenRules int                // rules whose last evaluation failed, all clusters
	RuleSources []store.RuleSource // every rules endpoint
}

// Dashboard is the summary on the main page.
type Dashboard struct {
	Now         time.Time        `json:"now"`
	Clusters    []ClusterRow     `json:"clusters"`     // config order
	Apps        []Row            `json:"apps"`         // fresh firing with app, worst severity then newest
	Infra       []Row            `json:"infra"`        // fresh firing without app
	Chronic     []Row            `json:"chronic"`      // firing longer than 24 h, any kind
	Resolved12h map[string]int   `json:"resolved_12h"` // bucket -> count
	Noisy24h    []store.NoisyRow `json:"noisy_24h"`
	BrokenRules int              `json:"broken_rules"`
	// BrokenRuleSources are the rules endpoints whose last read failed.
	BrokenRuleSources []BrokenRuleSource `json:"broken_rule_sources"` // never null
	Truncated         bool               `json:"truncated"`           // a row list hit its cap
}

// BrokenRuleSource is a rules endpoint whose last read failed, with its address.
type BrokenRuleSource struct {
	store.RuleSource
	URL string `json:"url,omitempty"` // rules.urls[origin] without credentials and query; "": not configured
}

// ClusterRow is the honest state of one cluster.
type ClusterRow struct {
	Name      string         `json:"name"`
	State     string         `json:"state"` // ok | firing | no_data | no_heartbeat
	Since     time.Time      `json:"since,omitzero"`
	Reason    string         `json:"reason,omitempty"`
	Counts    map[string]int `json:"counts"` // bucket -> firing, never null
	Silenced  int            `json:"silenced"`
	Inhibited int            `json:"inhibited"`
	Burst     *Burst         `json:"burst,omitempty"`
}

// Burst is the latest run of alerts that started close together.
type Burst struct {
	Since time.Time `json:"since"`
	Until time.Time `json:"until"` // start of the last alert: started_to of the feed is inclusive
	Count int       `json:"count"`
}

// Row is one line of firing alerts: an app of a namespace of a cluster, or
// an alertname without app.
type Row struct {
	Cluster    string          `json:"cluster"`
	Namespace  string          `json:"namespace,omitempty"` // of the app: the same name elsewhere is another app
	App        string          `json:"app,omitempty"`
	Node       string          `json:"node,omitempty"`
	Nodes      int             `json:"nodes,omitempty"` // > 1: one alertname on this many nodes
	Alertnames []NameCount     `json:"alertnames"`
	Severity   string          `json:"severity"` // bucket of the worst alert
	Since      time.Time       `json:"since"`
	AlertID    int64           `json:"alert_id"` // worst, then oldest alert of the row
	Hint       json.RawMessage `json:"hint,omitempty"`
	Deployment string          `json:"deployment,omitempty"` // whose silence mutes that alert
	Count      int             `json:"count"`
}

// NameCount is how many alerts of a row carry an alertname.
type NameCount struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// Build summarizes the firing counts, the firing rows and the source health
// into the dashboard.
func Build(in Input) Dashboard {
	cfg := in.Config
	d := Dashboard{
		Now: in.Now, Clusters: []ClusterRow{}, Resolved12h: map[string]int{}, Noisy24h: in.Noisy,
		BrokenRules: in.BrokenRules, BrokenRuleSources: broken(cfg, in.RuleSources), Truncated: in.Truncated,
	}
	if d.Noisy24h == nil {
		d.Noisy24h = []store.NoisyRow{}
	}
	for sev, n := range in.Resolved {
		d.Resolved12h[bucket(cfg, sev)] += n
	}

	counts := map[string]map[string]int{} // cluster -> bucket -> firing
	silenced, inhibited := map[string]int{}, map[string]int{}
	for _, c := range in.Counts {
		switch {
		case c.Silenced:
			silenced[c.Cluster] += c.N
		case c.Inhibited:
			inhibited[c.Cluster] += c.N
		default:
			if counts[c.Cluster] == nil {
				counts[c.Cluster] = map[string]int{}
			}
			counts[c.Cluster][bucket(cfg, c.Severity)] += c.N
		}
	}
	fresh := map[string][]store.Alert{} // by cluster, for bursts
	var apps, infra []store.Alert
	for _, a := range in.Firing {
		if a.App != "" {
			apps = append(apps, a)
		} else {
			infra = append(infra, a)
		}
		fresh[a.Cluster] = append(fresh[a.Cluster], a)
	}
	d.Apps, d.Infra, d.Chronic = rows(cfg, apps), rows(cfg, infra), rows(cfg, in.Chronic)

	statuses := make(map[string]store.SourceStatus, len(in.Sources))
	for _, st := range in.Sources {
		statuses[st.Source] = st
	}
	for _, name := range clusterNames(cfg) {
		c := ClusterRow{Name: name, Counts: counts[name], Silenced: silenced[name], Inhibited: inhibited[name]}
		if !in.Truncated {
			c.Burst = burst(fresh[name])
		}
		if c.Counts == nil {
			c.Counts = map[string]int{}
		}
		c.State, c.Since, c.Reason = state(in, name, statuses)
		if c.State == stateOK && len(c.Counts) > 0 {
			c.State = stateFiring
		}
		d.Clusters = append(d.Clusters, c)
	}
	return d
}

// broken returns the sources whose last read failed, never nil. An error
// stays until a later read succeeds, as on the rules page.
func broken(cfg *config.Config, sources []store.RuleSource) []BrokenRuleSource {
	out := []BrokenRuleSource{}
	for _, s := range sources {
		if s.LastError != "" && !s.LastOKAt.After(s.LastErrorAt) {
			out = append(out, BrokenRuleSource{RuleSource: s, URL: sourceURL(cfg, s)})
		}
	}
	return out
}

// sourceURL is the configured address of a rules endpoint without the
// credentials, query and fragment that may carry secrets, or "" when the
// config no longer lists it or it is not a plain http(s) URL. Config
// validation (checkURL in internal/config) already rejects such addresses;
// this is the second line of defense, since the address goes to the browser.
func sourceURL(cfg *config.Config, s store.RuleSource) string {
	c, ok := cfg.Cluster(s.Cluster)
	if !ok || c.Rules == nil || s.Origin < 0 || s.Origin >= len(c.Rules.URLs) {
		return ""
	}
	u, err := url.Parse(c.Rules.URLs[s.Origin])
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Opaque != "" {
		return ""
	}
	u.User, u.RawQuery, u.Fragment, u.ForceQuery = nil, "", "", false
	return u.String()
}

// bucket is the severity bucket of a raw severity: itself when known, else "?".
func bucket(cfg *config.Config, severity string) string {
	if slices.Contains(cfg.SeverityOrder, severity) {
		return severity
	}
	return "?"
}

// clusterNames lists the configured clusters, then the clusters of the
// sources (source.cluster, then the values of source.clusters) not listed yet.
func clusterNames(cfg *config.Config) []string {
	var names []string
	add := func(n string) {
		if !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	for _, c := range cfg.Clusters {
		add(c.Name)
	}
	for _, s := range cfg.Sources {
		for _, c := range s.ClusterNames() {
			add(c)
		}
	}
	return names
}

// state applies the no_data and no_heartbeat rules to the sources of a
// cluster and returns ok when neither matches. A cluster without a source is
// no_data: alertdesk knows nothing about it. A heartbeat is expected only
// through the sources whose clusters map to the cluster: a source's fallback
// cluster gets none from Watchdogs that carry a mapped cluster label.
func state(in Input, cluster string, statuses map[string]store.SourceStatus) (string, time.Time, string) {
	var sts, beating []store.SourceStatus
	for _, s := range in.Config.Sources {
		mapped := slices.Contains(slices.Collect(maps.Values(s.Clusters)), cluster)
		if s.Cluster == cluster || mapped {
			sts = append(sts, statuses[s.Name])
		}
		if mapped {
			beating = append(beating, statuses[s.Name])
		}
	}
	if len(sts) == 0 {
		return stateNoData, time.Time{}, "no source"
	}
	stale := func(t time.Time) bool { return Stale(in.Config, in.Now, t) }
	for _, st := range sts {
		if stale(st.LastPollOKAt) {
			return stateNoData, st.LastPollOKAt, st.LastPollError
		}
	}
	if in.Config.HeartbeatOn() {
		// Since the first of the sources lost it; one that never had it has no time.
		var since time.Time
		silent := false
		for _, st := range beating {
			hb := st.Heartbeats[cluster]
			if !stale(hb) {
				continue
			}
			silent = true
			if since.IsZero() || (!hb.IsZero() && hb.Before(since)) {
				since = hb
			}
		}
		if silent {
			return stateNoHeartbeat, since, ""
		}
	}
	return stateOK, time.Time{}, ""
}

// Stale reports whether a source whose last good poll or heartbeat was at t,
// zero for none, is not heard from any more at now.
func Stale(cfg *config.Config, now, t time.Time) bool {
	return t.IsZero() || now.Sub(t) > stalePolls*cfg.PollInterval
}

// Silent lists the clusters of source s, with status st, whose heartbeat came
// before and stopped, while the source itself is heard from: the evaluator of
// their alerts is gone, not their Alertmanager. A cluster that never had a
// heartbeat is left out, unlike in state.
func Silent(cfg *config.Config, now time.Time, s config.Source, st store.SourceStatus) []string {
	if !cfg.HeartbeatOn() || Stale(cfg, now, st.LastPollOKAt) {
		return nil
	}
	var out []string
	for _, c := range slices.Compact(slices.Sorted(maps.Values(s.Clusters))) {
		if hb := st.Heartbeats[c]; !hb.IsZero() && Stale(cfg, now, hb) {
			out = append(out, c)
		}
	}
	return out
}

// burst chains the starts of fresh firing alerts no more than burstGap apart
// and returns the last chain of at least two, or nil.
func burst(alerts []store.Alert) *Burst {
	slices.SortFunc(alerts, func(x, y store.Alert) int {
		return x.StartsAt.Compare(y.StartsAt)
	})
	var b *Burst
	for i := 0; i < len(alerts); {
		j := i + 1
		for j < len(alerts) && alerts[j].StartsAt.Sub(alerts[j-1].StartsAt) <= burstGap {
			j++
		}
		if j-i >= 2 {
			b = &Burst{Since: alerts[i].StartsAt, Until: alerts[j-1].StartsAt, Count: j - i}
		}
		i = j
	}
	return b
}

// title is how an alert is named on screen: its summary, else its alertname.
func title(a store.Alert) string {
	return cmp.Or(a.Annotations["summary"], a.Alertname)
}

// rowKey groups alerts with an app by (cluster, namespace, app) and the
// others by (cluster, alertname).
type rowKey struct{ cluster, namespace, app, alertname string }

// rows groups alerts into rows, worst severity then newest first: what just
// broke is on top, not below what has fired since the morning.
func rows(cfg *config.Config, alerts []store.Alert) []Row {
	groups := map[rowKey][]store.Alert{}
	for _, a := range alerts {
		k := rowKey{cluster: a.Cluster, app: a.App}
		if a.App == "" {
			k.alertname = a.Alertname
		} else {
			k.namespace = a.Labels["namespace"]
		}
		groups[k] = append(groups[k], a)
	}
	out := make([]Row, 0, len(groups))
	for k, as := range groups {
		out = append(out, row(cfg, k, as))
	}
	slices.SortFunc(out, func(x, y Row) int {
		return cmp.Or(cmp.Compare(cfg.SeverityRank(x.Severity), cfg.SeverityRank(y.Severity)),
			y.Since.Compare(x.Since), cmp.Compare(y.AlertID, x.AlertID))
	})
	return out
}

// row sums up the alerts of a row. Its worst alert is the most severe, of
// equal rank one of known severity ("?" ranks as warning), then the oldest.
func row(cfg *config.Config, k rowKey, alerts []store.Alert) Row {
	unknown := func(a store.Alert) int {
		if bucket(cfg, a.Severity) == "?" {
			return 1
		}
		return 0
	}
	slices.SortFunc(alerts, func(x, y store.Alert) int {
		return cmp.Or(cmp.Compare(cfg.SeverityRank(x.Severity), cfg.SeverityRank(y.Severity)),
			cmp.Compare(unknown(x), unknown(y)), x.StartsAt.Compare(y.StartsAt), cmp.Compare(x.ID, y.ID))
	})
	worst := alerts[0]
	r := Row{
		Cluster: k.cluster, Namespace: k.namespace, App: k.app, Severity: bucket(cfg, worst.Severity), Since: worst.StartsAt,
		AlertID: worst.ID, Hint: worst.Hint, Deployment: silence.Deployment(cfg, worst.Labels, worst.Hint), Count: len(alerts),
	}
	names := map[string]int{}
	nodes := map[string]bool{}
	for _, a := range alerts {
		names[a.Alertname]++
		if a.Node != "" {
			nodes[a.Node] = true
		}
		if a.StartsAt.Before(r.Since) {
			r.Since = a.StartsAt
		}
	}
	for n, c := range names {
		r.Alertnames = append(r.Alertnames, NameCount{Name: n, Count: c})
	}
	slices.SortFunc(r.Alertnames, func(x, y NameCount) int {
		return cmp.Or(cmp.Compare(y.Count, x.Count), strings.Compare(x.Name, y.Name))
	})
	if k.app == "" {
		if len(nodes) > 1 {
			r.Nodes = len(nodes)
		} else {
			for n := range nodes {
				r.Node = n
			}
		}
	}
	return r
}

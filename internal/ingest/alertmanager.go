// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package ingest

import (
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/store"
)

// mapLimits bounds the labels or the annotations of one alert.
type mapLimits struct {
	maxN, maxName, maxVal, maxTotal int // entries, bytes of a name, of a value, of all names and values
	first                           []string
	firstPrefixes                   []string
	marker                          string // set to "true" when anything was trimmed; "" sets none
	// cut cuts a value that is too long instead of dropping the entry. Never
	// for labels: a silence built from a cut label would match nothing.
	cut bool
}

// Limits on the labels and the annotations of one alert.
var (
	// ponytail: fixed priority, config-aware (app_labels, cluster_labels) if a dropped label hurts
	// maxVal keeps the labels that are index keys (alertname, node, namespace)
	// within the 2704 bytes of a Postgres index row: over it the insert fails,
	// and with it the alerts stored together with this one.
	labelLimits = mapLimits{
		maxN: 64, maxName: 128, maxVal: 2048, maxTotal: 32768,
		first:         []string{"alertname", "severity", "namespace", "pod", "container", "node", "cluster", "job", "instance", "service", "app"},
		firstPrefixes: []string{"exported_", "alertdesk_"},
		marker:        store.TrimmedLabel,
	}
	annotationLimits = mapLimits{
		maxN: 64, maxName: 128, maxVal: 16384, maxTotal: 32768,
		first: []string{"summary", "description", "runbook_url"},
		cut:   true,
	}
)

// amAlert is an Alertmanager alert as received by webhook (v4) or poll (API v2).
// The poller fills State, SilencedBy and InhibitedBy; the webhook leaves them empty.
type amAlert struct {
	Status       string            `json:"status"`
	Labels       map[string]string `json:"labels"`
	Annotations  map[string]string `json:"annotations"`
	StartsAt     time.Time         `json:"startsAt"`
	EndsAt       time.Time         `json:"endsAt"`
	GeneratorURL string            `json:"generatorURL"`
	Fingerprint  string            `json:"fingerprint"`

	State       string   `json:"-"`
	SilencedBy  []string `json:"-"`
	InhibitedBy []string `json:"-"`

	trimmedLabels, trimmedAnnotations bool // set by trim
}

// trim brings the labels and the annotations within their limits, and notes
// what it had to trim. A second call changes nothing.
func (a *amAlert) trim() {
	var labels, annotations bool
	a.Labels, labels = fitMap(a.Labels, labelLimits)
	a.Annotations, annotations = fitMap(a.Annotations, annotationLimits)
	a.trimmedLabels = a.trimmedLabels || labels
	a.trimmedAnnotations = a.trimmedAnnotations || annotations
}

// cleanText replaces NUL and invalid UTF-8 with U+FFFD.
func cleanText(s string) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	return strings.ReplaceAll(s, "\x00", "\uFFFD")
}

// fitMap repairs the text of m (Postgres jsonb rejects NUL) and trims it
// to l: keys are kept in priority order while maxN and maxTotal allow
// (leaving room for the marker). A name over maxName drops the entry; a
// value over maxVal or over the room left in the total is cut to fit with
// cut, else it drops the entry.
// The result depends only on m: webhook and poll must store the same
// labels for one alert.
func fitMap(m map[string]string, l mapLimits) (out map[string]string, trimmed bool) {
	m = repairMap(m)
	if l.fits(m) {
		return m, false
	}
	maxN, maxTotal := l.maxN, l.maxTotal
	if l.marker != "" {
		maxN--
		maxTotal -= len(l.marker) + len("true")
	}
	out = make(map[string]string, maxN+1)
	total := 0
	for _, k := range l.order(m) {
		if len(out) == maxN {
			break
		}
		room := maxTotal - total - len(k)
		v := m[k]
		if l.cut {
			v = cutText(cutText(v, l.maxVal), room)
		}
		if len(k) > l.maxName || len(v) > min(l.maxVal, room) || (v == "" && m[k] != "") {
			continue // name too long, value too long or no room, or nothing of it fits
		}
		out[k] = v
		total += len(k) + len(v)
	}
	if l.marker != "" {
		out[l.marker] = "true"
	}
	return out, true
}

// repairMap returns m with cleanText applied to every key and value. Of keys
// that differ only in the bytes cleanText replaces, the first by raw key wins.
func repairMap(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for _, raw := range slices.Sorted(maps.Keys(m)) {
		k := cleanText(raw)
		if _, dup := out[k]; !dup {
			out[k] = cleanText(m[raw])
		}
	}
	return out
}

// fits reports whether m is within l as it is.
func (l mapLimits) fits(m map[string]string) bool {
	if len(m) > l.maxN {
		return false
	}
	total := 0
	for k, v := range m {
		if len(k) > l.maxName || len(v) > l.maxVal {
			return false
		}
		total += len(k) + len(v)
	}
	return total <= l.maxTotal
}

// LabelOrder lists the names of labels, those that tell the most of an alert
// first.
func LabelOrder(labels map[string]string) []string { return labelLimits.order(labels) }

// order lists the keys of m in trimming priority: first in its order, then
// the keys with a firstPrefixes prefix, then the rest, both by name.
func (l mapLimits) order(m map[string]string) []string {
	var keys, prefixed, rest []string
	for _, k := range l.first {
		if _, ok := m[k]; ok {
			keys = append(keys, k)
		}
	}
	for k := range m {
		switch {
		case slices.Contains(l.first, k):
		case slices.ContainsFunc(l.firstPrefixes, func(p string) bool { return strings.HasPrefix(k, p) }):
			prefixed = append(prefixed, k)
		default:
			rest = append(rest, k)
		}
	}
	slices.Sort(prefixed)
	slices.Sort(rest)
	return slices.Concat(keys, prefixed, rest)
}

// cutText cuts valid UTF-8 s to at most n bytes on a rune boundary.
func cutText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:max(n, 0)], "")
}

// maxYear is the last year (in UTC) of a time that is stored. JSON holds none
// past 9999, so one later time would fail every answer that lists its alert;
// the margin is for the times computed from it.
const maxYear = 9000

// validateAlert returns "" for a usable alert, else the rejection reason,
// and whether the labels and the annotations were trimmed to their limits.
// It repairs NUL and invalid UTF-8 in place.
func validateAlert(a *amAlert) (reason string, trimmedLabels, trimmedAnnotations bool) {
	switch {
	case a.Status != string(store.StatusFiring) && a.Status != string(store.StatusResolved):
		return "status", false, false
	case !store.ValidFingerprint(a.Fingerprint):
		return "fingerprint", false, false
	case a.StartsAt.IsZero() || a.StartsAt.Year() <= 1 || a.StartsAt.UTC().Year() > maxYear:
		return "starts_at", false, false
	}
	// An oversized alert is trimmed, not dropped: dropping it from a poll
	// would close a live alert as stale.
	a.trim()
	a.GeneratorURL = cleanText(a.GeneratorURL)
	a.State = cleanText(a.State)
	a.SilencedBy = cleanTexts(a.SilencedBy)
	a.InhibitedBy = cleanTexts(a.InhibitedBy)
	return "", a.trimmedLabels, a.trimmedAnnotations
}

// alertStates are the Alertmanager alert states a poll may report.
var alertStates = []string{"active", "suppressed", "unprocessed"}

func cleanTexts(v []string) []string {
	for i := range v {
		v[i] = cleanText(v[i])
	}
	return v
}

func normTime(t time.Time) time.Time { return t.UTC().Truncate(time.Millisecond) }

// toStoreAlert is the only conversion from amAlert to store.Alert.
func toStoreAlert(cfg *config.Config, src config.Source, a amAlert, m *Metrics) store.Alert {
	cluster, rejected := ResolveCluster(src, a.Labels)
	if rejected {
		m.clusterRejected.WithLabelValues(src.Name).Inc()
	}
	out := store.Alert{
		Source:       src.Name,
		Cluster:      cluster,
		Fingerprint:  a.Fingerprint,
		Alertname:    a.Labels["alertname"],
		Severity:     a.Labels[cfg.SeverityLabel],
		App:          ResolveApp(a.Labels, cfg.AppLabels),
		Node:         a.Labels["node"],
		Status:       store.Status(a.Status),
		State:        a.State,
		SilencedBy:   a.SilencedBy,
		InhibitedBy:  a.InhibitedBy,
		StartsAt:     normTime(a.StartsAt),
		Labels:       a.Labels,
		Annotations:  a.Annotations,
		GeneratorURL: a.GeneratorURL,

		SnapshotPriority: cfg.SeverityRank(a.Labels[cfg.SeverityLabel]),
	}
	if out.Status == store.StatusResolved && a.EndsAt.Year() > 1 && a.EndsAt.UTC().Year() <= maxYear {
		out.EndsAt = normTime(a.EndsAt)
	}
	return out
}

// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

// Package rules polls alerting rules and matches alerts to the rule that fired them.
package rules

import (
	"cmp"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/cicdteam/alertdesk/internal/store"
)

// MatchBy tells how a rule was matched: "labels" or "name".
type MatchBy string

// Match kinds.
const (
	ByLabels MatchBy = "labels"
	ByName   MatchBy = "name"
)

// Match is the rule that fired an alert.
type Match struct {
	Rule         store.Rule
	By           MatchBy
	SeriesLabels map[string]string // labels of the alert's series: non-empty matched labels minus rule labels, sourceLabels, ignore
}

// sourceLabels are added to every alert by the rule evaluator itself and are
// on no series: alertname (Prometheus and vmalert) and alertgroup (vmalert,
// unless run with -disableAlertgroupLabel).
var sourceLabels = []string{"alertname", "alertgroup"}

// Find picks the rule that fired an alert with these labels; reason says why none.
func Find(rules []store.Rule, alert map[string]string, ignore []string) (m Match, ok bool, reason string) {
	name, has := alert["alertname"]
	if !has {
		return Match{}, false, "alert has no alertname"
	}
	var cands []store.Rule
	for _, r := range rules {
		if r.Name == name && ruleLabelsFit(r.Labels, alert) {
			cands = append(cands, r)
		}
	}
	// Sorting makes the result independent of input order.
	slices.SortFunc(cands, compareRules)

	best, bestSize := -1, -1
	var bestSet map[string]string
	for i, r := range cands {
		for _, set := range r.Active {
			n, fits := subsetSize(set, alert, ignore)
			if fits && n > bestSize {
				best, bestSize, bestSet = i, n, set
			}
		}
	}
	switch {
	case best >= 0:
		return Match{Rule: cands[best], By: ByLabels, SeriesLabels: seriesLabels(bestSet, cands[best], ignore)}, true, ""
	case oneRule(cands):
		return Match{Rule: cands[0], By: ByName, SeriesLabels: seriesLabels(alert, cands[0], ignore)}, true, ""
	case len(cands) == 0:
		return Match{}, false, "no rule named " + name
	}
	return Match{}, false, strconv.Itoa(len(cands)) + " rules named " + name + " and none has this alert active"
}

// oneRule reports whether cands are one rule, maybe listed by several origins
// (both replicas of an HA pair in rules.urls). cands share the name.
func oneRule(cands []store.Rule) bool {
	for _, r := range cands {
		if r.Group != cands[0].Group || r.Expr != cands[0].Expr || !maps.Equal(r.Labels, cands[0].Labels) {
			return false
		}
	}
	return len(cands) > 0
}

func compareRules(a, b store.Rule) int {
	return cmp.Or(cmp.Compare(a.Cluster, b.Cluster), cmp.Compare(a.Origin, b.Origin),
		cmp.Compare(a.Group, b.Group), cmp.Compare(a.Name, b.Name))
}

// ruleLabelsFit reports whether the rule labels are a subset of the alert labels,
// skipping templated values. A missing alert label equals an empty rule label:
// that is how a Prometheus rule removes a label from its alerts.
func ruleLabelsFit(rule, alert map[string]string) bool {
	for k, v := range rule {
		if !strings.Contains(v, "{{") && alert[k] != v {
			return false
		}
	}
	return true
}

// subsetSize reports whether set minus ignore is a subset of alert, and how
// many non-empty labels it has. As in ruleLabelsFit, a missing alert label
// equals an empty one; empty ones fit any alert lacking them, so they do not count.
func subsetSize(set, alert map[string]string, ignore []string) (int, bool) {
	n := 0
	for k, v := range set {
		if slices.Contains(ignore, k) {
			continue
		}
		if alert[k] != v {
			return 0, false
		}
		if v != "" {
			n++
		}
	}
	return n, true
}

func seriesLabels(from map[string]string, r store.Rule, ignore []string) map[string]string {
	out := make(map[string]string, len(from))
	for k, v := range from {
		if _, isRule := r.Labels[k]; isRule || v == "" || slices.Contains(sourceLabels, k) || slices.Contains(ignore, k) {
			continue
		}
		out[k] = v
	}
	return out
}

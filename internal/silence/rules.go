// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package silence

import (
	"cmp"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/store"
)

const (
	maxMatchers   = 30
	maxValueBytes = 1024
	maxComment    = 1000
	minDuration   = time.Minute
	manyAlerts    = 10
)

var matcherName = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

// Preset is a suggested matcher set built from an alert's labels.
type Preset struct {
	Kind     string    `json:"kind"` // "alert" | "app" | "deployment" | "node"
	Matchers []Matcher `json:"matchers"`
	// PodMatchers, of "deployment" only, are a second silence for the alerts
	// of its pods: they name the pod and not the deployment, and matchers of
	// one silence all have to match.
	PodMatchers []Matcher `json:"pod_matchers,omitempty"`
}

// podSuffix matches what Kubernetes appends to a deployment's name for its
// pods: "-<hash>-<5>", of a long name cut to "-<part of the hash><5>". Its
// names have no vowels and no 0, 1 or 3, so "-worker-..." does not match.
// ponytail: a name over 57 characters is cut itself and its pods do not match.
const podSuffix = `-[bcdfghjklmnpqrstvwxz2456789]{5,15}(-[bcdfghjklmnpqrstvwxz2456789]{5})?`

// Validate checks the matchers of a silence request.
func Validate(ms []Matcher) error {
	if len(ms) < 1 || len(ms) > maxMatchers {
		return fmt.Errorf("need 1-%d matchers, got %d", maxMatchers, len(ms))
	}
	positive := false
	for _, m := range ms {
		if !matcherName.MatchString(m.Name) {
			return fmt.Errorf("invalid matcher name %q", m.Name)
		}
		if len(m.Value) > maxValueBytes {
			return fmt.Errorf("value of matcher %q is longer than %d bytes", m.Name, maxValueBytes)
		}
		if m.IsRegex {
			if _, err := regexp.Compile("^(?:" + m.Value + ")$"); err != nil {
				return fmt.Errorf("invalid regex in matcher %q", m.Name)
			}
		}
		if m.IsEqual && !m.IsRegex && m.Value != "" {
			positive = true
		}
	}
	if !positive {
		return errors.New("need at least one equality matcher with a non-empty value")
	}
	return nil
}

// ValidateRequest checks the matchers, comment and duration of a silence request.
func ValidateRequest(ms []Matcher, comment string, d, maxDuration time.Duration) error {
	if err := Validate(ms); err != nil {
		return err
	}
	if c := strings.TrimSpace(comment); c == "" || len(c) > maxComment {
		return fmt.Errorf("comment must be 1-%d bytes", maxComment)
	}
	if d < minDuration || d > maxDuration {
		return fmt.Errorf("duration must be between %s and %s", minDuration, maxDuration)
	}
	return nil
}

// Presets returns the matcher sets offered for an alert with the given labels
// whose snapshot found deployment, "" for none.
func Presets(labels map[string]string, src config.Source, appLabels []string, deployment string) []Preset {
	var out []Preset

	// A subset of the labels still matches the alert, a little more broadly.
	names := make([]string, 0, len(labels))
	for n, v := range labels {
		if presetLabel(n, v) {
			names = append(names, n)
		}
	}
	// Past the matcher limit, alertname and the cluster labels are kept first.
	rank := func(n string) int {
		if n == "alertname" || slices.Contains(src.ClusterLabels, n) {
			return 0
		}
		return 1
	}
	slices.SortFunc(names, func(a, b string) int { return cmp.Or(cmp.Compare(rank(a), rank(b)), strings.Compare(a, b)) })
	names = names[:min(len(names), maxMatchers)]
	slices.Sort(names)
	if len(names) > 0 {
		out = append(out, Preset{Kind: "alert", Matchers: equalities(labels, names)})
	}

	var cluster []string
	for _, n := range src.ClusterLabels {
		if labels[n] != "" {
			cluster = append(cluster, n)
		}
	}
	build := func(kind string, before, after []string) {
		all := slices.Concat(before, cluster, after)
		if labels["alertname"] == "" || slices.ContainsFunc(after, func(n string) bool { return n == "" || labels[n] == "" }) {
			return
		}
		out = append(out, Preset{Kind: kind, Matchers: equalities(labels, all)})
	}

	var appLabel string
	for _, n := range appLabels {
		if labels[n] != "" {
			appLabel = n
			break
		}
	}
	// An empty appLabel makes build skip the preset.
	build("app", []string{"alertname"}, []string{"namespace", appLabel})
	if deployment != "" && labels["namespace"] != "" {
		scope := equalities(labels, append(slices.Clone(cluster), "namespace"))
		out = append(out, Preset{
			Kind:        "deployment",
			Matchers:    append(slices.Clone(scope), Matcher{Name: "deployment", Value: deployment, IsEqual: true}),
			PodMatchers: append(scope, Matcher{Name: "pod", Value: regexp.QuoteMeta(deployment) + podSuffix, IsRegex: true, IsEqual: true}),
		})
	}
	build("node", []string{"alertname"}, []string{"node"})
	return out
}

// presetLabel reports whether the label n=v goes into the "alert" preset:
// one a matcher may hold, so that the preset passes Validate, and not the
// trimmed marker, which is alertdesk's own and absent from Alertmanager's
// copy of the alert.
func presetLabel(n, v string) bool {
	return v != "" && n != store.TrimmedLabel && matcherName.MatchString(n) && len(v) <= maxValueBytes
}

func equalities(labels map[string]string, names []string) []Matcher {
	ms := make([]Matcher, 0, len(names))
	for _, n := range names {
		ms = append(ms, Matcher{Name: n, Value: labels[n], IsEqual: true})
	}
	return ms
}

// ConfirmReasons returns, sorted, any of "matches_many", "no_alertname", "no_cluster".
func ConfirmReasons(ms []Matcher, matched int, src config.Source) []string {
	var out []string
	if matched > manyAlerts {
		out = append(out, "matches_many")
	}
	hasEq := func(name string) bool {
		return slices.ContainsFunc(ms, func(m Matcher) bool {
			return m.Name == name && m.IsEqual && !m.IsRegex
		})
	}
	if !hasEq("alertname") {
		out = append(out, "no_alertname")
	}
	if len(src.ClusterLabels) > 0 && !slices.ContainsFunc(src.ClusterLabels, hasEq) {
		out = append(out, "no_cluster")
	}
	return out // already in sorted order
}

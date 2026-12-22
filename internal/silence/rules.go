// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package silence

import (
	"cmp"
	"encoding/json"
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

// maxDeployment is the longest name of a deployment whose pods podsOf can tell
// from those of its neighbors.
const maxDeployment = 55

// podsOf is the regex of the names Kubernetes gives the pods of deployment:
// "<deployment>-<hash>-<random>", where the API server cuts all before the
// random part to 58 characters. The hash is a number written in letters of its
// own, so the pods of a DaemonSet or a Job of the same name do not match, nor
// those of "<deployment>-https", which a word of any letters would let in.
// ponytail: of a name of 55 characters the cut leaves two letters of the hash,
// and a neighbor "<deployment>-db" matches; of a longer one, one or none.
func podsOf(deployment string) string {
	const (
		hash   = `[bcdf456789]`
		random = `[bcdfghjklmnpqrstvwxz2456789]{5}`
	)
	pods := hash + `{5,10}-` + random
	if room := 58 - len(deployment+"-"); room <= 10 {
		pods = fmt.Sprintf(`(%s|%s{%d}%s)`, pods, hash, room, random)
	}
	return regexp.QuoteMeta(deployment) + `-` + pods
}

// Deployment returns the deployment that the hint of an alert's snapshot names
// when the silences of its preset mute that alert, else "". The hint alone does
// not tell: alerts about one name share a snapshot whatever its kind, and that
// of an autoscaler names the deployment it scales. An alert with an
// exported_namespace has the namespace of its exporter in namespace: silenced
// by that, deployments of the same name everywhere would go quiet. An exporter
// itself has no such preset (isReporter).
func Deployment(cfg *config.Config, labels map[string]string, hint json.RawMessage) string {
	var found struct {
		Deployment string `json:"deployment"`
	}
	if len(hint) == 0 || json.Unmarshal(hint, &found) != nil {
		return ""
	}
	d, ns := found.Deployment, labels["namespace"]
	if d == "" || len(d) > maxDeployment || ns == "" || labels["exported_namespace"] != "" ||
		isReporter(d, ns, cfg.Snapshot.ReporterContainers) {
		return ""
	}
	// ponytail: a regex per alert of a pod, about 10 us each; keep them by name
	// if a feed of thousands ever shows it.
	if labels["deployment"] != d && !regexp.MustCompile(`^(`+podsOf(d)+`)$`).MatchString(labels["pod"]) {
		return ""
	}
	return d
}

// isReporter reports whether a deployment is, by its name, one of the exporters
// of snapshot.reporter_containers. An alert made of their metrics carries their
// pod unless it names another: a silence of the pods of kube-state-metrics
// would mute the alerts of all nodes.
// ponytail: an exporter deployed under a name without that of its container is
// not recognized; its containers would have to come with the snapshot.
func isReporter(deployment, namespace string, containers []string) bool {
	return slices.ContainsFunc(containers, func(c string) bool {
		ns, name, ok := strings.Cut(c, "/")
		if !ok {
			ns, name = namespace, c
		}
		return ns == namespace && strings.Contains(deployment, name)
	})
}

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
// and deployment to silence, as Deployment returned it.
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
	if deployment != "" {
		scope := equalities(labels, append(slices.Clone(cluster), "namespace"))
		out = append(out, Preset{
			Kind:        "deployment",
			Matchers:    append(slices.Clone(scope), Matcher{Name: "deployment", Value: deployment, IsEqual: true}),
			PodMatchers: append(scope, Matcher{Name: "pod", Value: podsOf(deployment), IsRegex: true, IsEqual: true}),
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

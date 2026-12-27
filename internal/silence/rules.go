// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package silence

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/ingest"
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
	// LeftOut, of "alert" only, names the labels that Matchers lack: alerts
	// that differ in nothing else are muted too. store.TrimmedLabel among them
	// stands for those that ingest dropped.
	LeftOut []string `json:"left_out,omitempty"`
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

// Matches reports whether a label with value passes m, as Alertmanager reads
// it. A regex that does not compile here passes everything: what it mutes is
// not known.
func (m Matcher) Matches(value string) bool {
	if !m.IsRegex {
		return (m.Value == value) == m.IsEqual
	}
	re, err := regexp.Compile("^(?:" + m.Value + ")$")
	return err != nil || re.MatchString(value) == m.IsEqual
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

	if names, leftOut := alertNames(labels, src); len(names) > 0 {
		out = append(out, Preset{Kind: "alert", Matchers: equalities(labels, names), LeftOut: leftOut})
	}

	cluster := clusterNames(labels, src)
	build := func(kind string, of ...string) {
		all := append([]string{"alertname"}, cluster...)
		if labels["alertname"] == "" {
			return
		}
		for _, n := range of {
			if n == "" || labels[n] == "" {
				return
			}
			all = append(all, n)
			// n is then of the exporter that made the alert, the same for all
			// the objects it tells of.
			if exported := "exported_" + n; labels[exported] != "" {
				all = append(all, exported)
			}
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
	build("app", "namespace", appLabel) // an empty appLabel makes build skip the preset
	if deployment != "" {
		own, pods := deploymentMatchers(labels, src, deployment)
		out = append(out, Preset{Kind: "deployment", Matchers: own, PodMatchers: pods})
	}
	build("node", "node")
	return out
}

// alertNames are the labels of the "alert" preset and those it leaves out, both
// sorted. A subset of the labels still matches the alert, but others too. Past
// the matcher limit, alertname and the cluster labels are kept first, then those
// that name the object.
func alertNames(labels map[string]string, src config.Source) (names, leftOut []string) {
	order := slices.Concat([]string{"alertname"}, src.ClusterLabels, ingest.LabelOrder(labels))
	for _, n := range order {
		switch v := labels[n]; {
		case v == "" || slices.Contains(names, n) || slices.Contains(leftOut, n):
		case len(names) < maxMatchers && presetLabel(n, v):
			names = append(names, n)
		default:
			leftOut = append(leftOut, n)
		}
	}
	slices.Sort(names)
	slices.Sort(leftOut)
	return names, leftOut
}

// clusterNames are the cluster labels of src that labels have.
func clusterNames(labels map[string]string, src config.Source) []string {
	return slices.DeleteFunc(slices.Clone(src.ClusterLabels), func(n string) bool { return labels[n] == "" })
}

// deploymentMatchers are the matchers of the two silences of deployment, its
// own and that of its pods, in the cluster and the namespace of labels.
func deploymentMatchers(labels map[string]string, src config.Source, deployment string) (own, pods []Matcher) {
	scope := equalities(labels, append(clusterNames(labels, src), "namespace"))
	own = append(slices.Clone(scope), Matcher{Name: "deployment", Value: deployment, IsEqual: true})
	return own, append(scope, Matcher{Name: "pod", Value: podsOf(deployment), IsRegex: true, IsEqual: true})
}

// Cluster returns the cluster of every alert a silence of src with matchers ms
// can mute, the one ingest gives an alert with these labels, or "" when they may
// be of several: its cluster labels, in order until one has a value, all have to
// be equalities, since the first that an alert has decides.
func Cluster(ms []Matcher, src config.Source) string {
	labels := make(map[string]string, len(ms))
	for _, m := range ms {
		if m.IsEqual && !m.IsRegex {
			labels[m.Name] = m.Value
		}
	}
	if len(src.ClusterNames()) > 1 {
		for _, n := range src.ClusterLabels {
			v, ok := labels[n]
			if !ok {
				return ""
			}
			if v != "" {
				break
			}
		}
	}
	c, _ := ingest.ResolveCluster(src, labels)
	return c
}

// Pairs finds the silences of a deployment among all, those of src: two active
// ones with exactly the matchers of its preset, by one person with one comment,
// so that nobody removes or extends what somebody else silenced as half of
// their own. It returns the id of the other half by the id of each. Where one
// of the two is there twice, as when a person silences the same deployment
// twice, no half is certain to belong to the other and none is returned.
func Pairs(all []Silence, src config.Source) map[string]string {
	key := func(s Silence, ms []Matcher) string {
		return fmt.Sprintf("%s %q %q", matchersKey(ms), s.CreatedBy, s.Comment)
	}
	active := make(map[string][]string) // ids by key
	for _, s := range all {
		if s.State == "active" {
			k := key(s, s.Matchers)
			active[k] = append(active[k], s.ID)
		}
	}
	pairs := make(map[string]string)
	for _, s := range all {
		labels := make(map[string]string, len(s.Matchers))
		for _, m := range s.Matchers {
			labels[m.Name] = m.Value
		}
		d := labels["deployment"]
		if d == "" || len(d) > maxDeployment || labels["namespace"] == "" {
			continue
		}
		ownMatchers, podMatchers := deploymentMatchers(labels, src, d)
		own, pods := active[key(s, ownMatchers)], active[key(s, podMatchers)]
		if len(own) == 1 && len(pods) == 1 {
			pairs[own[0]], pairs[pods[0]] = pods[0], own[0]
		}
	}
	return pairs
}

// matchersKey is the same for the same matchers in any order.
func matchersKey(ms []Matcher) string {
	keys := make([]string, len(ms))
	for i, m := range ms {
		keys[i] = fmt.Sprintf("%q %q %t %t", m.Name, m.Value, m.IsRegex, m.IsEqual)
	}
	slices.Sort(keys)
	return strings.Join(keys, ",")
}

// presetLabel reports whether the label n=v may go into the "alert" preset:
// one a matcher may hold, so that the preset passes Validate, and one that
// Alertmanager's copy of the alert has: not the trimmed marker, which is
// alertdesk's own, nor a value with U+FFFD, which ingest puts for bytes that
// Postgres does not take.
func presetLabel(n, v string) bool {
	return n != store.TrimmedLabel && matcherName.MatchString(n) && len(v) <= maxValueBytes && !strings.ContainsRune(v, '\uFFFD')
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

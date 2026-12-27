// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package silence

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/store"
)

func eq(name, value string) Matcher { return Matcher{Name: name, Value: value, IsEqual: true} }

func TestValidate(t *testing.T) {
	many := make([]Matcher, 31)
	for i := range many {
		many[i] = eq("a", "b")
	}
	tests := []struct {
		name    string
		ms      []Matcher
		wantErr bool
	}{
		{"none", nil, true},
		{"31 matchers", many, true},
		{"only regex", []Matcher{{Name: "a", Value: "b", IsRegex: true, IsEqual: true}}, true},
		{"only negative", []Matcher{{Name: "pod", Value: "x"}}, true},
		{"empty equality", []Matcher{eq("a", "")}, true},
		{"bad name", []Matcher{eq("a-b", "x")}, true},
		{"long value", []Matcher{eq("a", strings.Repeat("x", 1025))}, true},
		{"bad regex", []Matcher{eq("a", "x"), {Name: "b", Value: "(", IsRegex: true, IsEqual: true}}, true},
		{"ok", []Matcher{eq("alertname", "A"), {Name: "pod", Value: "api-.*", IsRegex: true, IsEqual: true}}, false},
	}
	for _, tt := range tests {
		if err := Validate(tt.ms); (err != nil) != tt.wantErr {
			t.Errorf("Validate(%s) error = %v, wantErr %v", tt.name, err, tt.wantErr)
		}
	}
}

func TestValidateRequest(t *testing.T) {
	ms := []Matcher{eq("alertname", "A")}
	max := 168 * time.Hour
	tests := []struct {
		name    string
		comment string
		d       time.Duration
		wantErr bool
	}{
		{"blank comment", "  ", time.Hour, true},
		{"long comment", strings.Repeat("x", 1001), time.Hour, true},
		{"too short", "c", 30 * time.Second, true},
		{"over max", "c", max + time.Second, true},
		{"max", "c", max, false},
		{"min", "c", time.Minute, false},
	}
	for _, tt := range tests {
		if err := ValidateRequest(ms, tt.comment, tt.d, max); (err != nil) != tt.wantErr {
			t.Errorf("ValidateRequest(%s) error = %v, wantErr %v", tt.name, err, tt.wantErr)
		}
	}
	if err := ValidateRequest(nil, "c", time.Hour, max); err == nil {
		t.Error("ValidateRequest(no matchers) = nil, want error")
	}
}

func TestPresets(t *testing.T) {
	labels := map[string]string{
		"alertname": "KubePodCrashLooping", "cluster": "prod-1", "namespace": "shop",
		"pod": "api-1", "container": "api", "app": "api", "node": "n1",
	}
	appLabels := []string{"app_kubernetes_io_name", "app"}
	shared := config.Source{ClusterLabels: []string{"cluster"}}

	got := Presets(labels, shared, appLabels, "")
	want := []Preset{
		{Kind: "alert", Matchers: []Matcher{
			eq("alertname", "KubePodCrashLooping"), eq("app", "api"), eq("cluster", "prod-1"),
			eq("container", "api"), eq("namespace", "shop"), eq("node", "n1"), eq("pod", "api-1"),
		}},
		{Kind: "app", Matchers: []Matcher{
			eq("alertname", "KubePodCrashLooping"), eq("cluster", "prod-1"), eq("namespace", "shop"), eq("app", "api"),
		}},
		{Kind: "node", Matchers: []Matcher{
			eq("alertname", "KubePodCrashLooping"), eq("cluster", "prod-1"), eq("node", "n1"),
		}},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Presets() mismatch (-want +got):\n%s", diff)
	}

	single := Presets(labels, config.Source{}, appLabels, "")
	if diff := cmp.Diff(want[1].Matchers[2:], single[1].Matchers[1:]); diff != "" {
		t.Errorf("single-cluster app preset mismatch:\n%s", diff)
	}
	if len(single[2].Matchers) != 2 {
		t.Errorf("single-cluster node matchers = %v, want alertname and node", single[2].Matchers)
	}

	// The trimmed marker is alertdesk's own; Alertmanager's alert lacks it,
	// so a matcher on it would make the silence match nothing.
	trimmed := map[string]string{"alertname": "A", "namespace": "shop", store.TrimmedLabel: "true"}
	for _, p := range Presets(trimmed, shared, appLabels, "") {
		if slices.ContainsFunc(p.Matchers, func(m Matcher) bool { return m.Name == store.TrimmedLabel }) {
			t.Errorf("Presets(trimmed) %s preset = %v, want no %s matcher", p.Kind, p.Matchers, store.TrimmedLabel)
		}
	}

	noNode := map[string]string{"alertname": "A", "namespace": "shop"}
	for _, p := range Presets(noNode, shared, appLabels, "") {
		if p.Kind != "alert" {
			t.Errorf("Presets(no node, no app) has kind %q, want only alert", p.Kind)
		}
	}
}

// TestAppPresetOfExporter checks that the app of an alert made by an exporter
// is silenced in its own namespace, not in that of the exporter alone.
func TestAppPresetOfExporter(t *testing.T) {
	labels := map[string]string{"alertname": "A", "namespace": "monitoring", "exported_namespace": "staging", "app": "web"}
	got := findPreset(Presets(labels, config.Source{}, []string{"app"}, ""), "app")
	want := &Preset{Kind: "app", Matchers: []Matcher{
		eq("alertname", "A"), eq("namespace", "monitoring"), eq("exported_namespace", "staging"), eq("app", "web"),
	}}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("app preset mismatch (-want +got):\n%s", diff)
	}
}

// TestNodePresetOfExporter is the same for the node of an alert.
func TestNodePresetOfExporter(t *testing.T) {
	labels := map[string]string{"alertname": "A", "node": "n1", "exported_node": "worker-5"}
	got := findPreset(Presets(labels, config.Source{}, nil, ""), "node")
	want := &Preset{Kind: "node", Matchers: []Matcher{eq("alertname", "A"), eq("node", "n1"), eq("exported_node", "worker-5")}}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("node preset mismatch (-want +got):\n%s", diff)
	}
}

// TestAlertPresetLeftOut checks that the alert preset keeps the labels that
// name the object and tells which it left out.
func TestAlertPresetLeftOut(t *testing.T) {
	many := map[string]string{"alertname": "A", "zone": "z1", "severity": "critical", "namespace": "shop", "pod": "api-1", "exported_pod": "x"}
	for i := range 30 {
		many[fmt.Sprintf("a%02d", i)] = "v" // sort before all of them
	}
	tests := []struct {
		name   string
		labels map[string]string
		has    []string
		want   []string
	}{
		{name: "all fit", labels: map[string]string{"alertname": "A", "pod": "api-1", "empty": ""}, has: []string{"pod"}},
		{
			name: "36 labels", labels: many, has: []string{"alertname", "zone", "severity", "namespace", "pod", "exported_pod"},
			want: []string{"a24", "a25", "a26", "a27", "a28", "a29"},
		},
		{
			name:   "no matcher can hold them",
			labels: map[string]string{"alertname": "A", "k8s.pod.name": "api-1", "message": strings.Repeat("x", 1025), "raw": "a\uFFFDb"},
			want:   []string{"k8s.pod.name", "message", "raw"},
		},
		{
			name:   "trimmed by ingest",
			labels: map[string]string{"alertname": "A", store.TrimmedLabel: "true"},
			want:   []string{store.TrimmedLabel},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := findPreset(Presets(tt.labels, config.Source{ClusterLabels: []string{"zone"}}, nil, ""), "alert")
			if got == nil {
				t.Fatal("Presets() has no alert preset")
			}
			for _, n := range tt.has {
				if !slices.ContainsFunc(got.Matchers, func(m Matcher) bool { return m.Name == n }) {
					t.Errorf("alert preset lacks %s", n)
				}
			}
			if diff := cmp.Diff(tt.want, got.LeftOut); diff != "" {
				t.Errorf("LeftOut mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

// findPreset is the preset of kind among ps, nil for none.
func findPreset(ps []Preset, kind string) *Preset {
	if i := slices.IndexFunc(ps, func(p Preset) bool { return p.Kind == kind }); i >= 0 {
		return &ps[i]
	}
	return nil
}

// Alerts of a deployment's pods do not name it, so the preset holds a second
// set of matchers for them.
func TestDeploymentPreset(t *testing.T) {
	src := config.Source{ClusterLabels: []string{"cluster"}}
	labels := map[string]string{"alertname": "KubePodNotReady", "cluster": "prod-1", "namespace": "shop", "pod": "api.v1-7b54ff8f8d-tjdmh"}
	p := findPreset(Presets(labels, src, nil, "api.v1"), "deployment")
	if p == nil {
		t.Fatal("Presets(deployment api.v1) has no deployment preset")
	}
	if diff := cmp.Diff([]Matcher{eq("cluster", "prod-1"), eq("namespace", "shop"), eq("deployment", "api.v1")}, p.Matchers); diff != "" {
		t.Errorf("Matchers mismatch (-want +got):\n%s", diff)
	}
	pod := Matcher{Name: "pod", Value: podsOf("api.v1"), IsRegex: true, IsEqual: true}
	if diff := cmp.Diff([]Matcher{eq("cluster", "prod-1"), eq("namespace", "shop"), pod}, p.PodMatchers); diff != "" {
		t.Errorf("PodMatchers mismatch (-want +got):\n%s", diff)
	}
	for _, ms := range [][]Matcher{p.Matchers, p.PodMatchers} {
		if err := Validate(ms); err != nil {
			t.Errorf("Validate(%v) = %v, want nil", ms, err)
		}
	}
	if p := findPreset(Presets(labels, src, nil, ""), "deployment"); p != nil {
		t.Errorf("Presets(no deployment) = %+v, want no deployment preset", p)
	}
}

// A silence of a deployment mutes every pod Kubernetes may name after it and
// no pod of a neighbor, of any kind.
func TestPodsOf(t *testing.T) {
	// generated is the name of a pod as the API server makes it of the name
	// its owner asks for (k8s.io/apiserver/pkg/storage/names).
	generated := func(base string) string { return base[:min(len(base), 58)] + "tjdmh" }
	matches := func(deployment, pod string) bool {
		return regexp.MustCompile("^(?:" + podsOf(deployment) + ")$").MatchString(pod) // as Alertmanager anchors it
	}
	long := strings.Repeat("a", 253)
	for n := 1; n <= maxDeployment; n++ {
		d := long[:n]
		for _, hash := range []string{"7b54ff8f8d", "8d94c7b56", "5b8c9fd6", "5b8c9f"} {
			if pod := generated(d + "-" + hash + "-"); !matches(d, pod) {
				t.Errorf("podsOf(%d characters) = %s does not match its pod %s", n, podsOf(d), pod)
			}
		}
		for _, neighbor := range []string{
			d,               // a DaemonSet or a Job of the same name
			d + "-https",    // one whose name has the letters of generated names only
			d + "-29964952", // a Job of a CronJob: the minute it was due
			d + "-worker-7b54ff8f8d",
			d + "-https-7b54ff8f8d",
			d + "b-7b54ff8f8d",
		} {
			if pod := generated(neighbor + "-"); matches(d, pod) {
				t.Errorf("podsOf(%d characters) = %s matches %s, a pod of %s", n, podsOf(d), pod, neighbor)
			}
		}
		for _, pod := range []string{d, d + "-0", d + "-12345", d + "-https"} {
			if matches(d, pod) {
				t.Errorf("podsOf(%d characters) = %s matches the pod %s", n, podsOf(d), pod)
			}
		}
	}
	if pod := "apixv1-7b54ff8f8d-tjdmh"; matches("api.v1", pod) {
		t.Errorf("podsOf(api.v1) = %s matches %s: the dot is a dot", podsOf("api.v1"), pod)
	}
}

// The preset of a deployment is for the alerts it mutes: the snapshot is
// shared by the alerts about one name and may name a deployment that is not
// the alert's own.
func TestDeployment(t *testing.T) {
	cfg := &config.Config{Snapshot: config.Snapshot{ReporterContainers: []string{"kube-state-metrics", "ingress/controller"}}}
	mutes := func(ms []Matcher, labels map[string]string) bool {
		return !slices.ContainsFunc(ms, func(m Matcher) bool {
			if m.IsRegex {
				return !regexp.MustCompile("^(?:" + m.Value + ")$").MatchString(labels[m.Name])
			}
			return labels[m.Name] != m.Value
		})
	}
	long := strings.Repeat("a", maxDeployment+1)
	tests := []struct {
		name       string
		labels     map[string]string
		deployment string // of the snapshot
		want       string
	}{
		{"its pod", map[string]string{"namespace": "shop", "pod": "api-7b54ff8f8d-tjdmh"}, "api", "api"},
		{"its label", map[string]string{"namespace": "shop", "deployment": "api", "pod": "kube-state-metrics-0"}, "api", "api"},
		{"a pod of a StatefulSet of that name", map[string]string{"namespace": "shop", "pod": "api-0"}, "api", ""},
		{"a pod of a DaemonSet of that name", map[string]string{"namespace": "shop", "pod": "api-tjdmh"}, "api", ""},
		{"the autoscaler of the deployment", map[string]string{"namespace": "shop", "horizontalpodautoscaler": "api"}, "api", ""},
		{"no namespace", map[string]string{"deployment": "api"}, "api", ""},
		{
			"the namespace is the exporter's",
			map[string]string{"namespace": "monitoring", "exported_namespace": "shop", "deployment": "api"},
			"api", "",
		},
		{"an exporter", map[string]string{"namespace": "monitoring", "pod": "kube-state-metrics-7b54ff8f8d-tjdmh"}, "kube-state-metrics", ""},
		{"an exporter in its namespace", map[string]string{"namespace": "ingress", "deployment": "nginx-controller"}, "nginx-controller", ""},
		{"the name of that one elsewhere", map[string]string{"namespace": "shop", "deployment": "nginx-controller"}, "nginx-controller", "nginx-controller"},
		{"pods that a long name leaves no hash", map[string]string{"namespace": "shop", "deployment": long}, long, ""},
		{"none found", map[string]string{"namespace": "shop", "deployment": "api"}, "", ""},
	}
	for _, tt := range tests {
		hint, err := json.Marshal(map[string]any{"pods": 1, "deployment": tt.deployment})
		if err != nil {
			t.Fatal(err)
		}
		got := Deployment(cfg, tt.labels, hint)
		if got != tt.want {
			t.Errorf("Deployment(%s) = %q, want %q", tt.name, got, tt.want)
		}
		if got == "" {
			continue
		}
		p := findPreset(Presets(tt.labels, config.Source{}, nil, got), "deployment")
		if p == nil || !mutes(p.Matchers, tt.labels) && !mutes(p.PodMatchers, tt.labels) {
			t.Errorf("the silences of the preset %+v do not mute the alert about %s", p, tt.name)
		}
	}
	if got := Deployment(cfg, map[string]string{"namespace": "shop", "deployment": "api"}, nil); got != "" {
		t.Errorf("Deployment(no snapshot) = %q, want none", got)
	}
}

// The two silences that the preset of a deployment makes are one to the person
// who made them. Remove and extend act on both, so nothing else may pass for
// one of them.
func TestPairs(t *testing.T) {
	src := config.Source{ClusterLabels: []string{"cluster"}}
	at := map[string]string{"alertname": "KubePodNotReady", "cluster": "prod-1", "namespace": "shop"}
	// pair is what the preset of deployment makes for an alert with labels.
	pair := func(labels map[string]string, src config.Source, deployment string) (own, pods []Matcher) {
		p := findPreset(Presets(labels, src, nil, deployment), "deployment")
		if p == nil {
			t.Fatalf("Presets(%v, %q) has no deployment preset", labels, deployment)
		}
		return p.Matchers, p.PodMatchers
	}
	own, pods := pair(at, src, "api")
	active := func(id string, ms []Matcher) Silence { return Silence{ID: id, State: "active", Matchers: ms} }
	in := func(state string, s Silence) Silence { s.State = state; return s }
	by := func(author, comment string, s Silence) Silence { s.CreatedBy, s.Comment = author, comment; return s }
	// with is ms with m in the place of the matcher of its name, or added.
	with := func(ms []Matcher, m Matcher) []Matcher {
		out := slices.DeleteFunc(slices.Clone(ms), func(x Matcher) bool { return x.Name == m.Name })
		return append(out, m)
	}
	without := func(ms []Matcher, name string) []Matcher {
		return slices.DeleteFunc(slices.Clone(ms), func(x Matcher) bool { return x.Name == name })
	}
	reversed := slices.Clone(pods)
	slices.Reverse(reversed)
	noCluster, noClusterPods := pair(map[string]string{"namespace": "shop"}, src, "api")
	dotted, dottedPods := pair(at, src, "api.v1")
	lookalike := with(own, eq("deployment", "apixv1"))
	unescaped := with(dottedPods, Matcher{Name: "pod", Value: strings.ReplaceAll(podsOf("api.v1"), `\.`, "."), IsRegex: true, IsEqual: true})
	worker, workerPods := pair(at, src, "api-worker")
	long := strings.Repeat("a", maxDeployment+1)
	longPods := Matcher{Name: "pod", Value: podsOf(long), IsRegex: true, IsEqual: true}
	both := map[string]string{"a": "b", "b": "a"}

	tests := []struct {
		name string
		all  []Silence
		src  config.Source
		want map[string]string // by id, the other half
	}{
		{"the two of a deployment", []Silence{active("a", own), active("b", pods)}, src, both},
		{"in another order", []Silence{active("b", reversed), active("a", own)}, src, both},
		{"without a cluster label", []Silence{active("a", noCluster), active("b", noClusterPods)}, src, both},
		{"a name with a dot", []Silence{active("a", dotted), active("b", dottedPods)}, src, both},
		{
			"two deployments",
			[]Silence{active("a", own), active("c", worker), active("b", pods), active("d", workerPods)},
			src,
			map[string]string{"a": "b", "b": "a", "c": "d", "d": "c"},
		},
		{"a third that is not active yet", []Silence{active("a", own), active("b", pods), in("pending", active("c", pods))}, src, both},
		{"a statefulset of that name", []Silence{active("a", own), active("b", pods), active("c", with(without(own, "deployment"), eq("statefulset", "api")))}, src, both},
		{
			"two people silence one deployment",
			[]Silence{
				by("alice", "deploy", active("a", own)), by("bob", "deploy", active("c", own)),
				by("bob", "deploy", active("d", pods)), by("alice", "deploy", active("b", pods)),
			},
			src,
			map[string]string{"a": "b", "b": "a", "c": "d", "d": "c"},
		},

		{"one alone", []Silence{active("a", own)}, src, nil},
		{"the pods of another deployment", []Silence{active("a", own), active("b", workerPods)}, src, nil},
		{"another namespace", []Silence{active("a", own), active("b", with(pods, eq("namespace", "billing")))}, src, nil},
		{"another cluster", []Silence{active("a", own), active("b", with(pods, eq("cluster", "prod-2")))}, src, nil},
		{"a cluster on one side only", []Silence{active("a", own), active("b", without(pods, "cluster"))}, src, nil},
		{"no namespace", []Silence{active("a", without(own, "namespace")), active("b", without(pods, "namespace"))}, src, nil},
		{"an empty namespace", []Silence{active("a", with(own, eq("namespace", ""))), active("b", with(pods, eq("namespace", "")))}, src, nil},
		{"an extra matcher", []Silence{active("a", own), active("b", with(pods, eq("severity", "critical")))}, src, nil},
		{"the same extra matcher", []Silence{active("a", with(own, eq("alertname", "A"))), active("b", with(pods, eq("alertname", "A")))}, src, nil},
		{"two namespaces in one", []Silence{active("a", own), active("b", append(slices.Clone(pods), eq("namespace", "billing")))}, src, nil},
		{"not that deployment", []Silence{active("a", with(own, Matcher{Name: "deployment", Value: "api"})), active("b", pods)}, src, nil},
		{"a regex of deployments", []Silence{active("a", with(own, Matcher{Name: "deployment", Value: "api", IsRegex: true, IsEqual: true})), active("b", pods)}, src, nil},
		{"all but its pods", []Silence{active("a", own), active("b", with(pods, Matcher{Name: "pod", Value: podsOf("api"), IsRegex: true}))}, src, nil},
		{"all but that namespace", []Silence{active("a", with(own, Matcher{Name: "namespace", Value: "shop"})), active("b", with(pods, Matcher{Name: "namespace", Value: "shop"}))}, src, nil},
		{"one pod", []Silence{active("a", own), active("b", with(pods, eq("pod", "api-7b54ff8f8d-tjdmh")))}, src, nil},
		{"a wider regex of pods", []Silence{active("a", own), active("b", with(pods, Matcher{Name: "pod", Value: "api-.*", IsRegex: true, IsEqual: true}))}, src, nil},
		{"the dot of a name left a regex", []Silence{active("a", dotted), active("b", unescaped)}, src, nil},
		{"a name that the dot would match", []Silence{active("a", lookalike), active("b", dottedPods)}, src, nil},
		{"a name too long for its pods", []Silence{active("a", with(own, eq("deployment", long))), active("b", with(pods, longPods))}, src, nil},
		{"a half of somebody else", []Silence{by("dana", "noise", active("a", own)), by("alice", "noise", active("b", pods))}, src, nil},
		{"a half with a reason of its own", []Silence{by("alice", "moving out", active("a", own)), by("alice", "noise", active("b", pods))}, src, nil},
		{"an expired half", []Silence{active("a", own), in("expired", active("b", pods))}, src, nil},
		{"a half that is not active yet", []Silence{in("pending", active("a", own)), active("b", pods)}, src, nil},
		{"two of the deployment", []Silence{active("a", own), active("b", pods), active("c", own)}, src, nil},
		{"two of the pods", []Silence{active("a", own), active("b", pods), active("c", pods)}, src, nil},
		{"a label that is not of the cluster here", []Silence{active("a", own), active("b", pods)}, config.Source{}, nil},
	}
	for _, tt := range tests {
		if diff := cmp.Diff(tt.want, Pairs(tt.all, tt.src), cmpopts.EquateEmpty()); diff != "" {
			t.Errorf("Pairs(%s) mismatch (-want +got):\n%s", tt.name, diff)
		}
	}
}

// TestAlertPresetValidates checks that the "alert" preset passes Validate
// for labels that ingest stores but a silence may not hold: more labels than
// matchers, long values and names outside the classic charset.
func TestAlertPresetValidates(t *testing.T) {
	src := config.Source{ClusterLabels: []string{"zone"}}
	many := map[string]string{"alertname": "A", "zone": "z1"}
	for i := range 40 {
		many[fmt.Sprintf("a%02d", i)] = "v" // sort before alertname and zone
	}
	tests := []struct {
		name    string
		labels  map[string]string
		wantLen int
		wantNot []string
	}{
		{name: "42 labels", labels: many, wantLen: maxMatchers},
		{
			name:    "long value",
			labels:  map[string]string{"alertname": "A", "zone": "z1", "message": strings.Repeat("x", 1500)},
			wantLen: 2, wantNot: []string{"message"},
		},
		{
			name:    "utf-8 name",
			labels:  map[string]string{"alertname": "A", "zone": "z1", "service.name": "shop"},
			wantLen: 2, wantNot: []string{"service.name"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ps := Presets(tt.labels, src, nil, "")
			i := slices.IndexFunc(ps, func(p Preset) bool { return p.Kind == "alert" })
			if i < 0 {
				t.Fatalf("Presets() = %+v, want an alert preset", ps)
			}
			ms := ps[i].Matchers
			if err := Validate(ms); err != nil {
				t.Errorf("Validate(alert preset) = %v, want nil", err)
			}
			if len(ms) != tt.wantLen {
				t.Errorf("alert preset has %d matchers, want %d", len(ms), tt.wantLen)
			}
			names := make([]string, len(ms))
			for j, m := range ms {
				names[j] = m.Name
			}
			for _, n := range []string{"alertname", "zone"} {
				if !slices.Contains(names, n) {
					t.Errorf("alert preset %v lacks %s", names, n)
				}
			}
			for _, n := range tt.wantNot {
				if slices.Contains(names, n) {
					t.Errorf("alert preset %v has %s", names, n)
				}
			}
			if !slices.IsSorted(names) {
				t.Errorf("alert preset names %v are not sorted", names)
			}
		})
	}
}

func TestConfirmReasons(t *testing.T) {
	shared := config.Source{ClusterLabels: []string{"cluster"}}
	full := []Matcher{eq("alertname", "A"), eq("cluster", "prod-1")}
	tests := []struct {
		name    string
		ms      []Matcher
		matched int
		src     config.Source
		want    []string
	}{
		{"fine", full, 10, shared, nil},
		{"many", full, 11, shared, []string{"matches_many"}},
		{"no alertname", []Matcher{eq("cluster", "prod-1")}, 1, shared, []string{"no_alertname"}},
		{"no cluster", []Matcher{eq("alertname", "A")}, 1, shared, []string{"no_cluster"}},
		{"single cluster", []Matcher{eq("alertname", "A")}, 1, config.Source{}, nil},
		{"regex alertname", []Matcher{{Name: "alertname", Value: "A", IsRegex: true, IsEqual: true}}, 1, config.Source{}, []string{"no_alertname"}},
		{"all", []Matcher{eq("pod", "p")}, 50, shared, []string{"matches_many", "no_alertname", "no_cluster"}},
	}
	for _, tt := range tests {
		got := ConfirmReasons(tt.ms, tt.matched, tt.src)
		if diff := cmp.Diff(tt.want, got); diff != "" {
			t.Errorf("ConfirmReasons(%s) mismatch (-want +got):\n%s", tt.name, diff)
		}
	}
}

// TestCluster checks that a silence gets the cluster of an alert with its
// labels only when every alert it can mute is of that cluster.
func TestCluster(t *testing.T) {
	shared := config.Source{
		Name: "am-main", Cluster: "main",
		Clusters:      map[string]string{"prod-1": "prod-1", "prod-2-dc1": "prod-2"},
		ClusterLabels: []string{"cluster"},
	}
	twoLabels := shared
	twoLabels.ClusterLabels = []string{"cluster", "k8s_cluster"}
	one := config.Source{Name: "am-prod-1", Cluster: "prod-1", Clusters: map[string]string{"prod-1": "prod-1"}}
	oneLabeled := one
	oneLabeled.ClusterLabels = []string{"cluster"}
	unlabeled := shared
	unlabeled.ClusterLabels = nil

	alertname := eq("alertname", "HighCPU")
	regex := Matcher{Name: "cluster", Value: "prod-1", IsRegex: true, IsEqual: true}
	not := Matcher{Name: "cluster", Value: "prod-1"}
	tests := []struct {
		name string
		ms   []Matcher
		src  config.Source
		want string
	}{
		{"one cluster", []Matcher{alertname}, one, "prod-1"},
		{"one cluster, its label not named", []Matcher{alertname}, oneLabeled, "prod-1"},
		{"clusters no label tells apart", []Matcher{alertname}, unlabeled, "main"},
		{"named", []Matcher{alertname, eq("cluster", "prod-1")}, shared, "prod-1"},
		{"named by a value of another name", []Matcher{eq("cluster", "prod-2-dc1")}, shared, "prod-2"},
		{"named by an unknown value, as its alerts", []Matcher{eq("cluster", "prod-9")}, shared, "main"},
		{"alerts without the label", []Matcher{eq("cluster", "")}, shared, "main"},
		{"not named", []Matcher{alertname}, shared, ""},
		{"regex", []Matcher{alertname, regex}, shared, ""},
		{"negated", []Matcher{alertname, not}, shared, ""},
		{"first label decides", []Matcher{eq("k8s_cluster", "prod-2-dc1"), eq("cluster", "prod-1")}, twoLabels, "prod-1"},
		{"first label alone", []Matcher{eq("cluster", "prod-1")}, twoLabels, "prod-1"},
		{"first label may name another cluster", []Matcher{eq("k8s_cluster", "prod-1")}, twoLabels, ""},
		{"first label a regex", []Matcher{regex, eq("k8s_cluster", "prod-2-dc1")}, twoLabels, ""},
		{"first label empty", []Matcher{eq("cluster", ""), eq("k8s_cluster", "prod-2-dc1")}, twoLabels, "prod-2"},
	}
	for _, tt := range tests {
		if got := Cluster(tt.ms, tt.src); got != tt.want {
			t.Errorf("Cluster(%s) = %q, want %q", tt.name, got, tt.want)
		}
	}
}

// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

// Package snapshot decides what the Kubernetes context of an alert looks at.
package snapshot

import (
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/cicdteam/alertdesk/internal/config"
)

// TargetKind says what a snapshot inspects.
type TargetKind string

// Target kinds.
const (
	TargetNone      TargetKind = "none"
	TargetPod       TargetKind = "pod"
	TargetWorkload  TargetKind = "workload"
	TargetSelector  TargetKind = "selector"
	TargetService   TargetKind = "service"
	TargetNamespace TargetKind = "namespace"
	TargetRoute     TargetKind = "route" // Gateway API route rule
)

// PodRef names the pod that reported an alert (not its subject).
type PodRef struct{ Namespace, Name, Container string }

// Plan is the outcome of planning one alert.
type Plan struct {
	Cluster      string // target cluster
	Skip         string // non-empty: no snapshot, reason for the card
	NodeName     string // from node / kubernetes_io_hostname / instance host
	NodeIP       string // from instance when it is an IP
	NodeVia      string // label the node came from
	Reporter     *PodRef
	Kind         TargetKind
	Namespace    string
	Name         string // pod, workload or service name
	WorkloadKind string // Deployment | StatefulSet | DaemonSet | Job | HorizontalPodAutoscaler; HTTPRoute | GRPCRoute for TargetRoute
	RouteRule    int    // TargetRoute: rule index
	Container    string
	Selector     map[string]string
	Why          string   // human-readable reason, names the labels used
	Key          string   // dedup key, computed without touching the cluster
	Excluded     []string // the cluster's exclude_namespaces, for objects the cluster names
}

// Planner turns alert labels into a Plan. It is safe for concurrent use.
type Planner struct{ cfg *config.Config }

// NewPlanner returns a Planner reading cfg, which must not change afterwards.
func NewPlanner(cfg *config.Config) *Planner { return &Planner{cfg: cfg} }

// skipError is a reason to take no snapshot.
type skipError string

func (e skipError) Error() string { return string(e) }

// ExcludedNamespace is the reason of a target in a namespace the config excludes.
const ExcludedNamespace = "excluded namespace"

func invalid(label string) error { return skipError("invalid label " + label) }

var routeValue = regexp.MustCompile(`^(httproute|grpcroute)/([^/]+)/([^/]+)/rule/([0-9]+)`)

var routeKinds = map[string]string{"httproute": "HTTPRoute", "grpcroute": "GRPCRoute"}

// kindLabels are the workload labels of rule 6, in order.
var kindLabels = []struct{ label, kind string }{
	{"deployment", "Deployment"},
	{"statefulset", "StatefulSet"},
	{"daemonset", "DaemonSet"},
	{"job_name", "Job"},
	{"horizontalpodautoscaler", "HorizontalPodAutoscaler"},
}

var selectorLabels = []struct{ label, key string }{
	{"app_kubernetes_io_name", "app.kubernetes.io/name"},
	{"app_kubernetes_io_instance", "app.kubernetes.io/instance"},
	{"app", "app"},
}

// generated is the alphabet of Kubernetes generated names: no vowels and no
// 0, 1 or 3, so a word such as "-worker" or "-node1" is not taken for a suffix.
const generated = `[bcdfghjklmnpqrstvwxz2456789]`

// Pod-name suffixes of the owner kinds, tried in this order.
var ownerSuffixes = []*regexp.Regexp{
	regexp.MustCompile(`-` + generated + `{6,10}-` + generated + `{5}$`), // Deployment
	regexp.MustCompile(`-[0-9]+$`),                                       // StatefulSet
	regexp.MustCompile(`-` + generated + `{5}$`),                         // DaemonSet, Job
}

// Plan decides what to snapshot for an alert with the given labels in cluster.
// The labels are untrusted: every value that becomes a target is validated.
func (p *Planner) Plan(lbls map[string]string, cluster string) Plan {
	s := &p.cfg.Snapshot
	for i := range s.Policies {
		if s.Policies[i].Snapshot == "skip" && s.Policies[i].Matches(lbls) {
			return Plan{Cluster: cluster, Skip: "policy"}
		}
	}
	cluster = p.targetCluster(lbls, cluster)
	cl, ok := p.cfg.Cluster(cluster)
	if !ok || cl.Kubernetes == nil {
		return Plan{Cluster: cluster, Skip: "no Kubernetes access configured"}
	}
	return p.planIn(lbls, cluster)
}

// Labels plans a target from the labels alone, without the skip policies and
// whether Kubernetes access is configured: the logs of a pod the labels name
// need neither.
func (p *Planner) Labels(lbls map[string]string, cluster string) Plan {
	cluster = p.targetCluster(lbls, cluster)
	return p.planIn(lbls, cluster)
}

// targetCluster applies the alertdesk_cluster override when overrides are on.
func (p *Planner) targetCluster(lbls map[string]string, cluster string) string {
	if p.cfg.Snapshot.Overrides {
		if c := lbls["alertdesk_cluster"]; c != "" {
			if _, ok := p.cfg.Cluster(c); ok {
				return c
			}
		}
	}
	return cluster
}

func (p *Planner) planIn(lbls map[string]string, cluster string) Plan {
	pl := Plan{Cluster: cluster, Kind: TargetNone, Excluded: p.cfg.ExcludedNamespaces(cluster)}
	if err := p.plan(&pl, lbls); err != nil {
		return Plan{Cluster: cluster, Skip: err.Error()}
	}
	pl.Key = pl.key()
	return pl
}

// lookup reads labels through the canonical name, its exported_ form and the
// configured aliases.
type lookup struct {
	labels  map[string]string
	aliases map[string][]string
}

// orig returns the original (non-exported) value of a canonical label.
func (l lookup) orig(name string) (val, via string) {
	for _, n := range append([]string{name}, l.aliases[name]...) {
		if v := l.labels[n]; v != "" {
			return v, n
		}
	}
	return "", ""
}

// exported returns the exported_ value of a canonical label.
func (l lookup) exported(name string) (val, via string) {
	n := "exported_" + name
	return l.labels[n], n
}

// eff returns the exported value, else the original one.
func (l lookup) eff(name string) (val, via string) {
	if v, n := l.exported(name); v != "" {
		return v, n
	}
	return l.orig(name)
}

// Namespace returns the effective namespace of alert labels as the planner
// reads it: exported_namespace, else namespace, else its aliases.
func Namespace(lbls map[string]string, aliases map[string][]string) string {
	ns, _ := lookup{labels: lbls, aliases: aliases}.eff("namespace")
	return ns
}

// run is the state of planning one alert.
type run struct {
	p            *Planner
	pl           *Plan
	l            lookup
	reporter     bool
	ns           string // effective namespace
	nsVia        string
	exportedOnly bool // pod, container, service only from their exported_ forms
	nsUsable     bool // may be the namespace of a pod, selector, service or namespace target
}

func (p *Planner) plan(pl *Plan, lbls map[string]string) error {
	s := &p.cfg.Snapshot
	r := &run{p: p, pl: pl, l: lookup{labels: lbls, aliases: s.LabelAliases}}
	if err := planNodeLabels(pl, r.l); err != nil {
		return err
	}
	r.reporter = p.isReporter(r.l)
	// The reporter pod is read too, so an excluded or invalid namespace keeps
	// it out; the reporter rules still apply.
	if ns, nsVia := r.l.orig("namespace"); r.reporter && r.checkNS(ns, nsVia) == nil {
		pod, _ := r.l.orig("pod")
		c, _ := r.l.orig("container")
		pl.Reporter = &PodRef{Namespace: ns, Name: pod, Container: c}
	}
	r.ns, r.nsVia = r.l.eff("namespace")
	// A reporter's own namespace is not a target (rule 3); exported_* always is.
	exported := strings.HasPrefix(r.nsVia, "exported_")
	r.nsUsable = r.ns != "" && (!r.reporter || exported)
	// With a reporter or an exported namespace, the original pod, container
	// and service describe the scraper, not the subject.
	r.exportedOnly = r.reporter || exported

	if s.Overrides {
		if done, err := r.override(lbls); done || err != nil {
			return err
		}
	}
	for _, step := range []func() (bool, error){r.route, r.pod, r.workload, r.selector, r.service, r.namespace} {
		if done, err := step(); err != nil {
			return err
		} else if done {
			return nil
		}
	}
	// The instance is a node address only when no target was found; for
	// app pods it is a pod address.
	if pl.NodeName == "" {
		planInstance(pl, r.l)
	}
	return nil
}

func (r *run) checkNS(ns, via string) error {
	if len(validation.IsDNS1123Label(ns)) > 0 {
		return invalid(via)
	}
	if slices.Contains(r.pl.Excluded, ns) {
		return skipError(ExcludedNamespace)
	}
	return nil
}

func checkName(name, via string) error {
	if len(validation.IsDNS1123Subdomain(name)) > 0 {
		return invalid(via)
	}
	return nil
}

// val reads a label that a reporter must not use as its own (rule 3).
func (r *run) val(name string) (string, string) {
	if r.exportedOnly {
		return r.l.exported(name)
	}
	return r.l.eff(name)
}

// override handles the alertdesk_* labels (rule 0).
func (r *run) override(lbls map[string]string) (bool, error) {
	ns, sel := lbls["alertdesk_namespace"], lbls["alertdesk_selector"]
	if ns == "" || sel == "" {
		return false, nil
	}
	if err := r.checkNS(ns, "alertdesk_namespace"); err != nil {
		return false, err
	}
	set, err := parseSelector(sel)
	if err != nil {
		return false, invalid("alertdesk_selector")
	}
	r.pl.Kind, r.pl.Namespace, r.pl.Selector = TargetSelector, ns, set
	r.pl.Why = fmt.Sprintf("pods %s in %s (override alertdesk_selector)", sel, ns)
	return true, nil
}

// route handles Gateway API routes (rule 4a).
func (r *run) route() (bool, error) {
	for _, name := range r.p.cfg.Snapshot.RouteLabels {
		m := routeValue.FindStringSubmatch(r.l.labels[name])
		if m == nil {
			continue
		}
		rule, err := strconv.Atoi(m[4])
		if err != nil {
			return false, invalid(name)
		}
		if err := r.checkNS(m[2], name); err != nil {
			return false, err
		}
		if err := checkName(m[3], name); err != nil {
			return false, err
		}
		pl := r.pl
		pl.Kind, pl.Namespace, pl.Name, pl.WorkloadKind, pl.RouteRule = TargetRoute, m[2], m[3], routeKinds[m[1]], rule
		pl.Why = fmt.Sprintf("%s %s/%s rule %d (label %s)", pl.WorkloadKind, m[2], m[3], rule, name)
		return true, nil
	}
	return false, nil
}

func (r *run) pod() (bool, error) {
	pod, podVia := r.val("pod")
	if !r.nsUsable || pod == "" {
		return false, nil
	}
	if err := r.checkNS(r.ns, r.nsVia); err != nil {
		return false, err
	}
	if err := checkName(pod, podVia); err != nil {
		return false, err
	}
	if c, cVia := r.val("container"); c != "" {
		if len(validation.IsDNS1123Label(c)) > 0 {
			return false, invalid(cVia)
		}
		r.pl.Container = c
	}
	r.pl.Kind, r.pl.Namespace, r.pl.Name = TargetPod, r.ns, pod
	r.pl.Why = fmt.Sprintf("pod %s/%s (labels %s, %s)", r.ns, pod, r.nsVia, podVia)
	return true, nil
}

// workload handles the kind labels (rule 6), usable even for a reporter's namespace.
func (r *run) workload() (bool, error) {
	if r.ns == "" {
		return false, nil
	}
	for _, k := range kindLabels {
		name, via := r.l.eff(k.label)
		if name == "" {
			continue
		}
		if err := r.checkNS(r.ns, r.nsVia); err != nil {
			return false, err
		}
		if err := checkName(name, via); err != nil {
			return false, err
		}
		pl := r.pl
		pl.Kind, pl.Namespace, pl.Name, pl.WorkloadKind = TargetWorkload, r.ns, name, k.kind
		pl.Why = fmt.Sprintf("%s %s/%s (labels %s, %s)", k.kind, r.ns, name, r.nsVia, via)
		return true, nil
	}
	return false, nil
}

func (r *run) selector() (bool, error) {
	if !r.nsUsable {
		return false, nil
	}
	// A reporter's original app labels come from its own scrape target.
	app := r.l.eff
	if r.reporter {
		app = r.l.exported
	}
	for _, sl := range selectorLabels {
		v, via := app(sl.label)
		if v == "" {
			continue
		}
		if err := r.checkNS(r.ns, r.nsVia); err != nil {
			return false, err
		}
		set := map[string]string{sl.key: v}
		if _, err := labels.ValidatedSelectorFromSet(set); err != nil {
			return false, invalid(via)
		}
		r.pl.Kind, r.pl.Namespace, r.pl.Selector = TargetSelector, r.ns, set
		r.pl.Why = fmt.Sprintf("pods %s=%s in %s (label %s)", sl.key, v, r.ns, via)
		return true, nil
	}
	return false, nil
}

func (r *run) service() (bool, error) {
	svc, via := r.val("service")
	if !r.nsUsable || svc == "" {
		return false, nil
	}
	if err := r.checkNS(r.ns, r.nsVia); err != nil {
		return false, err
	}
	if err := checkName(svc, via); err != nil {
		return false, err
	}
	r.pl.Kind, r.pl.Namespace, r.pl.Name = TargetService, r.ns, svc
	r.pl.Why = fmt.Sprintf("service %s/%s (labels %s, %s)", r.ns, svc, r.nsVia, via)
	return true, nil
}

func (r *run) namespace() (bool, error) {
	if !r.nsUsable || slices.Contains(r.p.cfg.Snapshot.SystemNamespaces, r.ns) {
		return false, nil
	}
	if err := r.checkNS(r.ns, r.nsVia); err != nil {
		return false, err
	}
	r.pl.Kind, r.pl.Namespace = TargetNamespace, r.ns
	r.pl.Why = fmt.Sprintf("namespace %s (label %s)", r.ns, r.nsVia)
	return true, nil
}

// isReporter reports whether the alert's own container is a configured
// reporter (rule 3), using the original namespace/container labels.
func (p *Planner) isReporter(l lookup) bool {
	c, _ := l.orig("container")
	if c == "" {
		return false
	}
	ns, _ := l.orig("namespace")
	for _, r := range p.cfg.Snapshot.ReporterContainers {
		if rns, name, ok := strings.Cut(r, "/"); ok {
			if rns == ns && name == c {
				return true
			}
		} else if r == c {
			return true
		}
	}
	return false
}

// planNodeLabels fills the node from the node and hostname labels (rule 2).
func planNodeLabels(pl *Plan, l lookup) error {
	for _, n := range []string{"node", "kubernetes_io_hostname"} {
		v, via := l.orig(n)
		if v == "" {
			continue
		}
		if len(validation.IsDNS1123Subdomain(v)) > 0 {
			return invalid(via)
		}
		pl.NodeName, pl.NodeVia = v, via
		return nil
	}
	return nil
}

// planInstance takes the node from the instance host. An unusable instance
// is ignored: it is any scrape address.
func planInstance(pl *Plan, l lookup) {
	inst := l.labels["instance"]
	if inst == "" {
		return
	}
	host, _, err := net.SplitHostPort(inst)
	if err != nil {
		host = strings.Trim(inst, "[]")
	}
	if a, err := netip.ParseAddr(host); err == nil {
		pl.NodeIP, pl.NodeVia = a.WithZone("").String(), "instance"
	} else if len(validation.IsDNS1123Subdomain(host)) == 0 {
		pl.NodeName, pl.NodeVia = host, "instance"
	}
}

func parseSelector(s string) (map[string]string, error) {
	set := make(map[string]string)
	for _, kv := range strings.Split(s, ",") {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return nil, fmt.Errorf("bad selector term %q", kv)
		}
		set[k] = v
	}
	if _, err := labels.ValidatedSelectorFromSet(set); err != nil {
		return nil, err
	}
	return set, nil
}

// ownerGuess strips the generated suffix of a pod name.
func ownerGuess(pod string) string {
	for _, re := range ownerSuffixes {
		if loc := re.FindStringIndex(pod); loc != nil {
			return pod[:loc[0]]
		}
	}
	return pod
}

func (pl *Plan) key() string {
	var k string
	switch pl.Kind {
	case TargetPod:
		k = "w:" + pl.Namespace + "/" + ownerGuess(pl.Name)
	case TargetWorkload:
		k = "w:" + pl.Namespace + "/" + pl.Name
	case TargetSelector:
		terms := make([]string, 0, len(pl.Selector))
		for key, v := range pl.Selector {
			terms = append(terms, key+"="+v)
		}
		sort.Strings(terms)
		k = "s:" + pl.Namespace + "/" + strings.Join(terms, ",")
	case TargetService:
		k = "svc:" + pl.Namespace + "/" + pl.Name
	case TargetRoute:
		k = fmt.Sprintf("r:%s/%s/%s/%d", pl.Namespace, pl.WorkloadKind, pl.Name, pl.RouteRule)
	case TargetNamespace:
		k = "ns:" + pl.Namespace
	}
	if pl.Kind != TargetNone {
		return k
	}
	// Alerts about one node share a key; node details are not part of a
	// target's key, so a storm over one workload dedups.
	if pl.NodeName != "" {
		return "n:" + pl.NodeName
	}
	if pl.NodeIP != "" {
		return "n:" + pl.NodeIP
	}
	return ""
}

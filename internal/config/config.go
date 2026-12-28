// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

// Package config loads and validates the alertdesk YAML configuration.
package config

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	commoncfg "github.com/prometheus/common/config"
	"gopkg.in/yaml.v3"
)

// Config is the top-level alertdesk configuration.
type Config struct {
	Listen             string        `yaml:"listen"`
	MetricsListen      string        `yaml:"metrics_listen"`
	DatabaseURL        string        `yaml:"database_url"`
	Auth               Auth          `yaml:"auth"`
	Retention          time.Duration `yaml:"retention"`
	PollInterval       time.Duration `yaml:"poll_interval"`
	PollGrace          time.Duration `yaml:"poll_grace"`
	SeverityLabel      string        `yaml:"severity_label"`
	IgnoreAlertnames   []string      `yaml:"ignore_alertnames"`
	HeartbeatAlertname string        `yaml:"heartbeat_alertname"`
	AppLabels          []string      `yaml:"app_labels"`
	Sources            []Source      `yaml:"sources"`
	SeverityOrder      []string      `yaml:"severity_order"`
	Clusters           []Cluster     `yaml:"clusters"`
	Snapshot           Snapshot      `yaml:"snapshot"`
	RulesInterval      time.Duration `yaml:"rules_interval"` // >= 15s
	Logs               *Logs         `yaml:"logs"`           // nil: no logs
	Silences           Silences      `yaml:"silences"`
}

// Cluster is a Kubernetes cluster that alerts refer to by name.
type Cluster struct {
	Name              string      `yaml:"name"`
	Kubernetes        *Kubernetes `yaml:"kubernetes"` // nil: no snapshots for this cluster
	ExcludeNamespaces []string    `yaml:"exclude_namespaces"`
	Metrics           *Metrics    `yaml:"metrics"`     // nil: no graph
	Rules             *Rules      `yaml:"rules"`       // nil: no rule lookup
	GrafanaURL        string      `yaml:"grafana_url"` // link template, see GrafanaPlaceholder; "": no link
}

// GrafanaPlaceholder matches one placeholder of a grafana_url template:
// {cluster}, {namespace}, {app}, {node}, {pod}, {from}, {to} or {label.<name>}.
var GrafanaPlaceholder = regexp.MustCompile(`\{(?:cluster|namespace|app|node|pod|from|to|label\.[a-zA-Z_][a-zA-Z0-9_]*)\}`)

// Kubernetes is read-only API access for one cluster. The referenced files are
// not read at load time (mounted Secrets may appear later).
type Kubernetes struct {
	KubeconfigFile string        `yaml:"kubeconfig_file"` // exactly one of kubeconfig_file / api_url
	APIURL         string        `yaml:"api_url"`
	TokenFile      string        `yaml:"token_file"` // required with api_url
	CAFile         string        `yaml:"ca_file"`
	QPS            float32       `yaml:"qps"`
	Burst          int           `yaml:"burst"`
	Timeout        time.Duration `yaml:"timeout"`
}

// Snapshot tunes Kubernetes context snapshots.
type Snapshot struct {
	Workers            int                 `yaml:"workers"`             // per replica
	ClusterConcurrency int                 `yaml:"cluster_concurrency"` // across all replicas
	RequestBudget      int                 `yaml:"request_budget"`
	MaxPods            int                 `yaml:"max_pods"`
	DetailPods         int                 `yaml:"detail_pods"`
	LogLines           int64               `yaml:"log_lines"`
	LogBytes           int64               `yaml:"log_bytes"`
	Timeout            time.Duration       `yaml:"timeout"`
	ResnapshotInterval time.Duration       `yaml:"resnapshot_interval"`
	BreakerFailures    int                 `yaml:"breaker_failures"`
	BreakerCooldown    time.Duration       `yaml:"breaker_cooldown"`
	ReporterContainers []string            `yaml:"reporter_containers"` // "container" or "namespace/container"
	ReporterLogs       []string            `yaml:"reporter_logs"`       // containers whose current log is taken
	LabelAliases       map[string][]string `yaml:"label_aliases"`       // canonical label -> extra names
	RouteLabels        []string            `yaml:"route_labels"`
	SystemNamespaces   []string            `yaml:"system_namespaces"`
	NoisyEventReasons  []string            `yaml:"noisy_event_reasons"`
	OwnerKeys          []string            `yaml:"owner_keys"`
	Overrides          bool                `yaml:"overrides"` // alertdesk_* labels
	Policies           []Policy            `yaml:"policies"`
}

// canonicalLabels are the label names LabelAliases may extend.
var canonicalLabels = map[string]bool{
	"namespace": true, "pod": true, "container": true, "service": true, "node": true,
	"deployment": true, "statefulset": true, "daemonset": true, "job_name": true,
	"horizontalpodautoscaler": true,
}

// Auth selects how users authenticate.
type Auth struct {
	Mode           string        `yaml:"mode"`             // "none" | "ldap"
	SessionTTL     time.Duration `yaml:"session_ttl"`      // idle, sliding; default 168h, 2h..8760h
	SessionMaxAge  time.Duration `yaml:"session_max_age"`  // from login; default 720h, >= session_ttl, <= 8760h
	ClientIPHeader string        `yaml:"client_ip_header"` // "" = RemoteAddr; e.g. "X-Forwarded-For", "X-Real-IP"
	// TrustedProxies are the CIDRs or IPs of the proxies whose
	// client_ip_header is believed; required with client_ip_header.
	TrustedProxies       []string       `yaml:"trusted_proxies"`
	TrustedProxyPrefixes []netip.Prefix `yaml:"-"` // TrustedProxies parsed by Load
	// InsecureCookie drops Secure and the __Host- prefix of the session
	// cookie, for a setup served over plain http (a local stand): Safari
	// keeps a Secure cookie only over https, even on 127.0.0.1.
	InsecureCookie bool `yaml:"insecure_cookie"`
	// NoneCanSilence lets the anonymous user of mode none silence; without
	// it mode none is read-only.
	NoneCanSilence bool `yaml:"none_can_silence"`
	LDAP           LDAP `yaml:"ldap"`
}

// LDAP is login by the user's own bind: no service account is configured.
type LDAP struct {
	URL                  string        `yaml:"url"`
	StartTLS             bool          `yaml:"start_tls"`
	CAFile               string        `yaml:"ca_file"`          // existence is checked at startup, not here
	BindDNTemplate       string        `yaml:"bind_dn_template"` // "uid={user},ou=people,dc=example,dc=com" or "{user}@example.com"
	UserBaseDN           string        `yaml:"user_base_dn"`
	UserFilter           string        `yaml:"user_filter"`            // default "(uid={user})"
	LoginAttribute       string        `yaml:"login_attribute"`        // default "uid"
	NameAttribute        string        `yaml:"name_attribute"`         // default "cn"
	Groups               []string      `yaml:"groups"`                 // DNs, a member of any may log in; a list since a DN holds commas
	SilenceGroups        []string      `yaml:"silence_groups"`         // DNs, a member of any may silence; empty: everyone who logs in
	GroupMemberAttribute string        `yaml:"group_member_attribute"` // "member" (default) | "uniqueMember" | "memberUid"
	NestedGroups         bool          `yaml:"nested_groups"`          // AD only; requires group_member_attribute member
	AllowAnyLDAPUser     bool          `yaml:"allow_any_ldap_user"`
	Timeout              time.Duration `yaml:"timeout"` // default 5s, 1s..30s
}

// Silences limits what users may create in Alertmanager.
type Silences struct {
	MaxDuration time.Duration `yaml:"max_duration"` // default 168h, 1h..8760h
}

// Source is one Alertmanager cluster (HA peers) feeding alertdesk.
type Source struct {
	Name             string                     `yaml:"name"`
	Cluster          string                     `yaml:"cluster"`
	Clusters         map[string]string          `yaml:"clusters"`
	ClusterLabels    []string                   `yaml:"cluster_labels"`
	AlertmanagerURLs []string                   `yaml:"alertmanager_urls"`
	HTTPConfig       commoncfg.HTTPClientConfig `yaml:"http_config"`
	Receiver         string                     `yaml:"receiver"`
	WebhookToken     string                     `yaml:"webhook_token"`
	WebhookAuth      string                     `yaml:"webhook_auth"`
}

// ClusterNames lists the clusters the alerts of s may belong to: its own, then
// those of its mapping in order, each once.
func (s *Source) ClusterNames() []string {
	names := slices.Compact(slices.Sorted(maps.Values(s.Clusters)))
	names = slices.DeleteFunc(names, func(n string) bool { return n == s.Cluster })
	return append([]string{s.Cluster}, names...)
}

// minRetention guards against a typo silently deleting resolved history.
const minRetention = 24 * time.Hour

const minRulesInterval = 15 * time.Second

var sourceName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// Load reads, expands, decodes (strictly), defaults and validates the file at path.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return nil, fmt.Errorf("reading config: %w", err)
	}
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("parsing config: %w", err)
	}
	if err := expandEnv(&root); err != nil {
		return nil, fmt.Errorf("expanding config: %w", err)
	}
	expanded, err := yaml.Marshal(&root)
	if err != nil {
		return nil, fmt.Errorf("re-encoding config: %w", err)
	}
	c := &Config{
		Listen:             ":8080",
		MetricsListen:      ":9090",
		Retention:          720 * time.Hour,
		PollInterval:       time.Minute,
		RulesInterval:      time.Minute,
		SeverityLabel:      "severity",
		IgnoreAlertnames:   []string{"Watchdog", "InfoInhibitor"},
		HeartbeatAlertname: "Watchdog",
		AppLabels:          []string{"app_kubernetes_io_name", "app_kubernetes_io_instance", "app", "deployment", "statefulset", "daemonset"},
		SeverityOrder:      []string{"critical", "warning", "info"},
		Auth: Auth{SessionTTL: 168 * time.Hour, SessionMaxAge: 720 * time.Hour, LDAP: LDAP{
			UserFilter: "(uid={user})", LoginAttribute: "uid", NameAttribute: "cn",
			GroupMemberAttribute: "member", Timeout: 5 * time.Second,
		}},
		Silences: Silences{MaxDuration: 168 * time.Hour},
		Snapshot: Snapshot{
			Workers:            4,
			ClusterConcurrency: 2,
			RequestBudget:      30,
			MaxPods:            50,
			DetailPods:         5,
			LogLines:           200,
			LogBytes:           65536,
			Timeout:            time.Minute,
			ResnapshotInterval: 10 * time.Minute,
			BreakerFailures:    3,
			BreakerCooldown:    time.Minute,
			ReporterContainers: []string{"node-problem-detector", "node-exporter", "kube-state-metrics", "blackbox-exporter", "smartctl-exporter", "application-controller", "ingress-nginx/controller", "envoy-gateway-system/envoy"},
			ReporterLogs:       []string{"node-problem-detector"},
			RouteLabels:        []string{"envoy_cluster_name"},
			SystemNamespaces:   []string{"kube-system"},
			NoisyEventReasons:  []string{"DNSConfigForming"},
			OwnerKeys:          []string{"team", "owner"},
			// GitOps alerts (Argo CD) have no pod to inspect.
			Policies: []Policy{{Matchers: []string{`dest_server=~".+"`}, Snapshot: "skip"}},
		},
	}
	dec := yaml.NewDecoder(bytes.NewReader(expanded))
	dec.KnownFields(true)
	if err := dec.Decode(c); err != nil {
		return nil, fmt.Errorf("decoding config: %w", err)
	}
	if err := c.finish(); err != nil {
		return nil, err
	}
	return c, nil
}

// Cluster returns the cluster with the given name.
func (c *Config) Cluster(name string) (Cluster, bool) {
	for _, cl := range c.Clusters {
		if cl.Name == name {
			return cl, true
		}
	}
	return Cluster{}, false
}

// ClusterNames lists every cluster the config names, each once: those of
// clusters, then those that only a source names.
func (c *Config) ClusterNames() []string {
	var names []string
	add := func(name string) {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	for i := range c.Clusters {
		add(c.Clusters[i].Name)
	}
	for i := range c.Sources {
		for _, name := range c.Sources[i].ClusterNames() {
			add(name)
		}
	}
	return names
}

// ExcludedNamespaces are the namespaces of the named cluster that alertdesk must
// not read. What was stored under a name the config no longer has, as before a
// rename, may be of any cluster: for such a name they are those of all. A
// cluster that only a source names is not such a name and has none.
func (c *Config) ExcludedNamespaces(cluster string) []string {
	if cl, ok := c.Cluster(cluster); ok {
		return cl.ExcludeNamespaces
	}
	if slices.Contains(c.ClusterNames(), cluster) {
		return nil
	}
	var all []string
	for _, cl := range c.Clusters {
		all = append(all, cl.ExcludeNamespaces...)
	}
	return all
}

// HeartbeatOn reports whether the heartbeat is checked: heartbeat_alertname
// is neither empty nor "-".
func (c *Config) HeartbeatOn() bool {
	return c.HeartbeatAlertname != "" && c.HeartbeatAlertname != "-"
}

// SeverityRank returns the index of severity in SeverityOrder (lower is more
// urgent). Unknown or empty severities rank as "warning", or last when the
// order has no "warning".
func (c *Config) SeverityRank(severity string) int {
	if i := slices.Index(c.SeverityOrder, severity); i >= 0 {
		return i
	}
	if i := slices.Index(c.SeverityOrder, "warning"); i >= 0 {
		return i
	}
	return len(c.SeverityOrder)
}

// Source returns the source with the given name.
func (c *Config) Source(name string) (Source, bool) {
	for _, s := range c.Sources {
		if s.Name == name {
			return s, true
		}
	}
	return Source{}, false
}

func (c *Config) finish() error {
	if c.PollGrace == 0 {
		// Prometheus re-sends to a restarted Alertmanager at its next rule
		// evaluation; 5 min covers groups evaluated up to every 4 min.
		c.PollGrace = max(5*time.Minute, 2*c.PollInterval)
	}
	switch {
	case c.DatabaseURL == "":
		return errors.New("database_url is required")
	case c.Retention < minRetention:
		return fmt.Errorf("retention must be at least %s", minRetention)
	case c.PollInterval <= 0:
		return errors.New("poll_interval must be positive")
	case c.PollGrace < c.PollInterval:
		return errors.New("poll_grace must not be below poll_interval")
	case c.RulesInterval < minRulesInterval:
		return fmt.Errorf("rules_interval must be at least %s", minRulesInterval)
	case len(c.Sources) == 0:
		return errors.New("sources: at least one source is required")
	}
	if err := c.checkSeverityOrder(); err != nil {
		return err
	}
	if err := c.finishAuth(); err != nil {
		return err
	}
	seen := make(map[string]bool)
	for i := range c.Sources {
		s := &c.Sources[i]
		if seen[s.Name] {
			return fmt.Errorf("source %q: duplicate name", s.Name)
		}
		seen[s.Name] = true
		if err := s.finish(); err != nil {
			return fmt.Errorf("source %q: %w", s.Name, err)
		}
	}
	if err := c.finishClusters(); err != nil {
		return err
	}
	if err := c.finishLogs(); err != nil {
		return err
	}
	return c.Snapshot.finish()
}

func (c *Config) checkSeverityOrder() error {
	if len(c.SeverityOrder) == 0 {
		return errors.New("severity_order must not be empty")
	}
	// "?" is the bucket of empty and unknown severities.
	for i, sev := range c.SeverityOrder {
		if sev == "" || sev == "?" || slices.Index(c.SeverityOrder, sev) < i {
			return fmt.Errorf("severity_order[%d]: must be unique, not empty and not \"?\"", i)
		}
	}
	return nil
}

// Bounds shared by session lifetimes and the longest silence.
const (
	minSessionSpan = time.Hour
	maxSessionSpan = 8760 * time.Hour
	// minSessionTTL leaves room to slide: a session slides only after an
	// hour without a request.
	minSessionTTL = 2 * time.Hour
)

func (c *Config) finishAuth() error {
	if err := c.Auth.finish(); err != nil {
		return err
	}
	return c.Silences.finish()
}

func (a *Auth) finish() error {
	switch a.Mode {
	case "":
		return errors.New("auth.mode is required")
	case "none", "ldap":
	default:
		return fmt.Errorf("auth.mode %q is not supported (use \"none\" or \"ldap\")", a.Mode)
	}
	if a.SessionTTL < minSessionTTL || a.SessionTTL > maxSessionSpan {
		return fmt.Errorf("auth.session_ttl must be within %s..%s", minSessionTTL, maxSessionSpan)
	}
	if a.SessionMaxAge < a.SessionTTL || a.SessionMaxAge > maxSessionSpan {
		return fmt.Errorf("auth.session_max_age must be within session_ttl..%s", maxSessionSpan)
	}
	if err := a.finishTrustedProxies(); err != nil {
		return err
	}
	if a.Mode != "ldap" {
		return nil
	}
	if err := a.LDAP.finish(); err != nil {
		return fmt.Errorf("auth.ldap: %w", err)
	}
	return nil
}

// finishTrustedProxies parses TrustedProxies into TrustedProxyPrefixes: a
// bare IP is a /32 or /128.
func (a *Auth) finishTrustedProxies() error {
	for i, s := range a.TrustedProxies {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			ip, ipErr := netip.ParseAddr(s)
			if ipErr != nil {
				return fmt.Errorf("auth.trusted_proxies[%d]: not a CIDR or IP", i)
			}
			p = netip.PrefixFrom(ip, ip.BitLen())
		}
		a.TrustedProxyPrefixes = append(a.TrustedProxyPrefixes, p)
	}
	// Without them the header could come from anyone and pick the address
	// that the login limits count.
	if a.ClientIPHeader != "" && len(a.TrustedProxyPrefixes) == 0 {
		return errors.New("auth.client_ip_header needs trusted_proxies")
	}
	return nil
}

func (s *Silences) finish() error {
	if s.MaxDuration < minSessionSpan || s.MaxDuration > maxSessionSpan {
		return fmt.Errorf("silences.max_duration must be within %s..%s", minSessionSpan, maxSessionSpan)
	}
	return nil
}

func (l *LDAP) finish() error {
	// Errors name the field only: the URL may carry a password.
	u, err := url.Parse(l.URL)
	switch {
	case err != nil || (u.Scheme != "ldap" && u.Scheme != "ldaps") || u.Host == "" || u.User != nil || strings.Contains(l.URL, "@"):
		return errors.New("url: must be an ldaps:// or ldap:// URL without userinfo")
	case u.Scheme == "ldap" && !l.StartTLS:
		return errors.New("start_tls: required with an ldap:// url")
	case u.Scheme == "ldaps" && l.StartTLS:
		return errors.New("start_tls: not allowed with an ldaps:// url")
	}
	return l.checkDirectory()
}

func (l *LDAP) checkDirectory() error {
	switch {
	case strings.Count(l.BindDNTemplate, "{user}") != 1:
		return errors.New("bind_dn_template: must contain {user} exactly once")
	case l.UserBaseDN == "":
		return errors.New("user_base_dn is required")
	case !strings.Contains(l.UserFilter, "{user}"):
		return errors.New("user_filter: must contain {user}")
	case len(l.Groups) == 0 && !l.AllowAnyLDAPUser:
		return errors.New("groups is required unless allow_any_ldap_user is true")
	case !slices.Contains([]string{"member", "uniqueMember", "memberUid"}, l.GroupMemberAttribute):
		return errors.New("group_member_attribute: want member, uniqueMember or memberUid")
	case l.NestedGroups && l.GroupMemberAttribute != "member":
		return errors.New("nested_groups: requires group_member_attribute member")
	case l.Timeout < time.Second || l.Timeout > 30*time.Second:
		return errors.New("timeout must be within 1s..30s")
	}
	if err := checkGroups("groups", l.Groups); err != nil {
		return err
	}
	return checkGroups("silence_groups", l.SilenceGroups)
}

// checkGroups refuses an empty entry in the list of group DNs named key.
func checkGroups(key string, groups []string) error {
	for i, g := range groups {
		if strings.TrimSpace(g) == "" {
			return fmt.Errorf("%s[%d]: empty", key, i)
		}
	}
	return nil
}

func (c *Config) finishLogs() error {
	if c.Logs == nil {
		return nil
	}
	if err := c.Logs.finish(c); err != nil {
		return fmt.Errorf("logs: %w", err)
	}
	return nil
}

func (c *Config) finishClusters() error {
	seen := make(map[string]bool)
	for i := range c.Clusters {
		cl := &c.Clusters[i]
		if cl.Name == "" {
			return fmt.Errorf("clusters[%d]: name is required", i)
		}
		if seen[cl.Name] {
			return fmt.Errorf("cluster %q: duplicate name", cl.Name)
		}
		seen[cl.Name] = true
		if cl.Metrics != nil {
			if err := cl.Metrics.finish(); err != nil {
				return fmt.Errorf("clusters[%d]: metrics: %w", i, err)
			}
		}
		if cl.Rules != nil {
			if err := cl.Rules.finish(); err != nil {
				return fmt.Errorf("clusters[%d]: rules: %w", i, err)
			}
		}
		if err := CheckLink("grafana_url", GrafanaPlaceholder.ReplaceAllString(cl.GrafanaURL, "x")); err != nil {
			return fmt.Errorf("clusters[%d]: %w", i, err)
		}
		if cl.Kubernetes == nil {
			continue
		}
		if err := cl.Kubernetes.finish(); err != nil {
			return fmt.Errorf("cluster %q: kubernetes: %w", cl.Name, err)
		}
	}
	return nil
}

func (k *Kubernetes) finish() error {
	switch {
	case (k.KubeconfigFile == "") == (k.APIURL == ""):
		return errors.New("exactly one of kubeconfig_file and api_url is required")
	case k.APIURL != "" && k.TokenFile == "":
		return errors.New("token_file is required with api_url")
	}
	if k.APIURL != "" {
		// The URL may carry a password: never echo it.
		u, err := url.Parse(k.APIURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(k.APIURL, "?#") {
			return errors.New("api_url: must be an absolute http(s) URL without query or fragment")
		}
	}
	k.QPS, k.Burst, k.Timeout = cmp.Or(k.QPS, 5), cmp.Or(k.Burst, 10), cmp.Or(k.Timeout, 10*time.Second)
	// A negative QPS fails every request, which would hold the breaker open.
	if k.QPS <= 0 || k.Burst <= 0 || k.Timeout <= 0 {
		return errors.New("qps, burst and timeout must be positive")
	}
	return nil
}

func (s *Snapshot) finish() error {
	for name, v := range map[string]int{
		"workers": s.Workers, "cluster_concurrency": s.ClusterConcurrency,
		"request_budget": s.RequestBudget, "max_pods": s.MaxPods,
		"breaker_failures": s.BreakerFailures,
	} {
		if v < 1 {
			return fmt.Errorf("snapshot.%s must be at least 1", name)
		}
	}
	if s.DetailPods < 0 || s.LogLines < 0 || s.LogBytes < 0 {
		return errors.New("snapshot: detail_pods, log_lines and log_bytes must not be negative")
	}
	if s.Timeout <= 0 || s.ResnapshotInterval <= 0 || s.BreakerCooldown <= 0 {
		return errors.New("snapshot: timeout, resnapshot_interval and breaker_cooldown must be positive")
	}
	return s.checkLists()
}

func (s *Snapshot) checkLists() error {
	for i, r := range s.ReporterContainers {
		ns, name, ok := strings.Cut(r, "/")
		if !ok {
			ns, name = "x", r
		}
		if ns == "" || name == "" || strings.Contains(name, "/") {
			return fmt.Errorf("snapshot.reporter_containers[%d]: want \"container\" or \"namespace/container\"", i)
		}
	}
	for k := range s.LabelAliases {
		if !canonicalLabels[k] {
			return fmt.Errorf("snapshot.label_aliases: %q is not a canonical label", k)
		}
	}
	for i := range s.Policies {
		p := &s.Policies[i]
		if p.Snapshot != "skip" {
			return fmt.Errorf("snapshot.policies[%d]: snapshot must be \"skip\"", i)
		}
		if len(p.Matchers) == 0 {
			return fmt.Errorf("snapshot.policies[%d]: at least one matcher is required", i)
		}
		if err := p.compile(); err != nil {
			return fmt.Errorf("snapshot.policies[%d]: %w", i, err)
		}
	}
	return nil
}

func (s *Source) finish() error {
	if !sourceName.MatchString(s.Name) {
		return errors.New("name must match " + sourceName.String())
	}
	if s.Cluster == "" {
		s.Cluster = s.Name
	}
	// clusters: {} decodes to an empty, non-nil map; it means unset too.
	if len(s.Clusters) == 0 {
		s.Clusters = map[string]string{s.Cluster: s.Cluster}
	}
	for k, v := range s.Clusters {
		if k == "" || v == "" {
			return errors.New("clusters: keys and values must be non-empty")
		}
	}
	// A block present in the file gets prometheus' defaults while decoding;
	// an absent one is the zero value, so give it the same defaults.
	if reflect.DeepEqual(s.HTTPConfig, commoncfg.HTTPClientConfig{}) {
		s.HTTPConfig = commoncfg.DefaultHTTPClientConfig
	}
	if err := s.checkEndpoints(); err != nil {
		return err
	}
	return s.checkWebhookAuth()
}

func (s *Source) checkEndpoints() error {
	if len(s.AlertmanagerURLs) == 0 {
		return errors.New("alertmanager_urls: at least one URL is required")
	}
	// Errors name the entry only: the URL may carry a password, and
	// url.Parse errors repeat it.
	for i, raw := range s.AlertmanagerURLs {
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" || strings.Contains(raw, "#") || strings.Contains(raw, "?") {
			return fmt.Errorf("alertmanager_urls[%d]: must be an absolute http(s) URL without query or fragment", i)
		}
		s.AlertmanagerURLs[i] = strings.TrimRight(raw, "/")
	}
	if s.Receiver != "" {
		if _, err := regexp.Compile(s.Receiver); err != nil {
			return fmt.Errorf("receiver: invalid regex: %v", err)
		}
	}
	return nil
}

func (s *Source) checkWebhookAuth() error {
	switch s.WebhookAuth {
	case "":
		if len(s.WebhookToken) < 24 {
			return errors.New("webhook_token is required and must be at least 24 characters")
		}
	case "none", "off":
		if s.WebhookToken != "" {
			return fmt.Errorf("webhook_auth: %s cannot be combined with webhook_token", s.WebhookAuth)
		}
	default:
		return fmt.Errorf("webhook_auth %q is not supported (use \"\", \"none\" or \"off\")", s.WebhookAuth)
	}
	return nil
}

// Metrics is the Prometheus-compatible API of one cluster, used for graph points.
type Metrics struct {
	URL         string                     `yaml:"url"` // /api/v1/... is appended
	HTTPConfig  commoncfg.HTTPClientConfig `yaml:"http_config"`
	ExtraLabels []string                   `yaml:"extra_labels"` // "name=value", VictoriaMetrics extra_label
	Timeout     time.Duration              `yaml:"timeout"`      // default 15s, (0, 60s]
	Concurrency int                        `yaml:"concurrency"`  // default 2, >= 1
}

// Rules is the set of rule evaluators (vmalert, Prometheus) of one cluster.
type Rules struct {
	URLs         []string                   `yaml:"urls"` // /api/v1/rules is appended
	HTTPConfig   commoncfg.HTTPClientConfig `yaml:"http_config"`
	IgnoreLabels []string                   `yaml:"ignore_labels"` // labels the evaluator adds but series lack
}

// Logs configures log lookup in Elasticsearch.
type Logs struct {
	Elasticsearch Elasticsearch `yaml:"elasticsearch"`
	Access        []AccessLogs  `yaml:"access"`
}

// Elasticsearch is the application log backend.
type Elasticsearch struct {
	URL           string                     `yaml:"url"`
	HTTPConfig    commoncfg.HTTPClientConfig `yaml:"http_config"`
	Index         string                     `yaml:"index"`
	Fields        LogFields                  `yaml:"fields"`
	ClusterValues map[string]string          `yaml:"cluster_values"` // cluster name -> value of fields.cluster
	Levels        []string                   `yaml:"levels"`
	Limit         int                        `yaml:"limit"`      // default 100, 1..500
	Timeout       time.Duration              `yaml:"timeout"`    // default 15s
	KibanaURL     string                     `yaml:"kibana_url"` // template with {from} {to} {query}
}

// LogFields maps application log concepts to Elasticsearch field names.
type LogFields struct {
	Time      string `yaml:"time"`
	Message   string `yaml:"message"`
	Level     string `yaml:"level"`
	Namespace string `yaml:"namespace"`
	Pod       string `yaml:"pod"`
	Container string `yaml:"container"`
	Cluster   string `yaml:"cluster"`
}

// AccessLogs is the access log index of one reporter (ingress, gateway).
type AccessLogs struct {
	Reporter  string       `yaml:"reporter"` // "container" or "namespace/container", as in reporter_containers
	Index     string       `yaml:"index"`
	Fields    AccessFields `yaml:"fields"`
	KibanaURL string       `yaml:"kibana_url"`
}

// AccessFields maps access log concepts to Elasticsearch field names.
type AccessFields struct {
	Time           string `yaml:"time"`
	Status         string `yaml:"status"`
	Namespace      string `yaml:"namespace"`
	Service        string `yaml:"service"`
	Route          string `yaml:"route"` // prefix-matched route name (Envoy Gateway)
	UpstreamStatus string `yaml:"upstream_status"`
	UpstreamAddr   string `yaml:"upstream_addr"`
	Request        string `yaml:"request"`
	Cluster        string `yaml:"cluster"`
}

var (
	extraLabel    = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*=.+$`)
	defaultLevels = []string{"error", "ERROR", "fatal", "FATAL", "critical", "CRITICAL"}
)

// checkURL validates a configured backend URL. Errors name the field only:
// the URL may carry a password.
func checkURL(field, raw string) error {
	u, err := url.Parse(raw)
	switch {
	case err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "":
		return fmt.Errorf("%s: must be an absolute http(s) URL", field)
	case u.User != nil || strings.Contains(raw, "@"):
		return fmt.Errorf("%s: userinfo is not allowed (use http_config)", field)
	case u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(raw, "?#"):
		return fmt.Errorf("%s: must not have a query or a fragment", field)
	}
	return nil
}

// checkKibana validates a Kibana link template, which may carry a fragment.
func checkKibana(field, tmpl string) error {
	return CheckLink(field, strings.NewReplacer("{from}", "x", "{to}", "x", "{query}", "x").Replace(tmpl))
}

// CheckLink validates a link, or a link template whose placeholders were
// replaced by x: empty, or an absolute http(s) URL without userinfo. The error
// names the field only: the link may carry a password.
func CheckLink(field, raw string) error {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return fmt.Errorf("%s: must be an absolute http(s) URL without userinfo", field)
	}
	return nil
}

func checkIndex(field, index string) error {
	if index == "" || strings.ContainsAny(index, "/?#, ") || strings.Contains(index, "..") {
		return fmt.Errorf("%s: must be non-empty and free of slash, ?, #, comma, space and dot-dot", field)
	}
	return nil
}

func defaultHTTP(h *commoncfg.HTTPClientConfig) {
	if reflect.DeepEqual(*h, commoncfg.HTTPClientConfig{}) {
		*h = commoncfg.DefaultHTTPClientConfig
	}
}

func (m *Metrics) finish() error {
	if err := checkURL("url", m.URL); err != nil {
		return err
	}
	m.URL = strings.TrimRight(m.URL, "/")
	defaultHTTP(&m.HTTPConfig)
	for i, l := range m.ExtraLabels {
		if !extraLabel.MatchString(l) {
			return fmt.Errorf("extra_labels[%d]: want name=value", i)
		}
	}
	m.Timeout, m.Concurrency = cmp.Or(m.Timeout, 15*time.Second), cmp.Or(m.Concurrency, 2)
	if m.Timeout < 0 || m.Timeout > time.Minute {
		return errors.New("timeout must be within (0, 1m]")
	}
	if m.Concurrency < 1 {
		return errors.New("concurrency must be at least 1")
	}
	return nil
}

func (r *Rules) finish() error {
	if len(r.URLs) == 0 {
		return errors.New("urls: at least one URL is required")
	}
	for i, raw := range r.URLs {
		if err := checkURL(fmt.Sprintf("urls[%d]", i), raw); err != nil {
			return err
		}
		r.URLs[i] = strings.TrimRight(raw, "/")
	}
	defaultHTTP(&r.HTTPConfig)
	return nil
}

func (l *Logs) finish(c *Config) error {
	if err := l.Elasticsearch.finish(c); err != nil {
		return fmt.Errorf("elasticsearch: %w", err)
	}
	for i := range l.Access {
		if err := l.Access[i].finish(); err != nil {
			return fmt.Errorf("access[%d]: %w", i, err)
		}
		// One Elasticsearch for several clusters: without the term, access
		// lines of every cluster running the service would mix.
		if l.Elasticsearch.Fields.Cluster != "" && l.Access[i].Fields.Cluster == "" {
			return fmt.Errorf("access[%d]: fields.cluster is required when elasticsearch.fields.cluster is set", i)
		}
	}
	return nil
}

func (e *Elasticsearch) finish(c *Config) error {
	if err := checkURL("url", e.URL); err != nil {
		return err
	}
	e.URL = strings.TrimRight(e.URL, "/")
	defaultHTTP(&e.HTTPConfig)
	if err := checkIndex("index", e.Index); err != nil {
		return err
	}
	f := e.Fields
	if f.Time == "" || f.Message == "" || f.Namespace == "" || f.Pod == "" {
		return errors.New("fields: time, message, namespace and pod are required")
	}
	for k, v := range e.ClusterValues {
		if _, ok := c.Cluster(k); !ok || v == "" {
			return errors.New("cluster_values: keys must be configured clusters and values non-empty")
		}
	}
	if len(e.Levels) == 0 { // "levels: []" would match no line
		e.Levels = slices.Clone(defaultLevels)
	}
	e.Limit, e.Timeout = cmp.Or(e.Limit, 100), cmp.Or(e.Timeout, 15*time.Second)
	if e.Limit < 1 || e.Limit > 500 {
		return errors.New("limit must be within 1..500")
	}
	if e.Timeout < 0 || e.Timeout > time.Minute {
		return errors.New("timeout must be within (0, 1m]")
	}
	return checkKibana("kibana_url", e.KibanaURL)
}

func (a *AccessLogs) finish() error {
	ns, name, ok := strings.Cut(a.Reporter, "/")
	if !ok {
		ns, name = "x", a.Reporter
	}
	if ns == "" || name == "" || strings.Contains(name, "/") {
		return errors.New("access: reporter must be \"container\" or \"namespace/container\"")
	}
	if err := checkIndex("index", a.Index); err != nil {
		return err
	}
	f := a.Fields
	if f.Time == "" || f.Status == "" {
		return errors.New("access: fields.time and fields.status are required")
	}
	if (f.Namespace == "") != (f.Service == "") {
		return errors.New("access: fields.namespace and fields.service go together")
	}
	return checkKibana("kibana_url", a.KibanaURL)
}

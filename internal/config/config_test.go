// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package config

import (
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	commoncfg "github.com/prometheus/common/config"
)

const goodToken = "abcdefghijklmnopqrstuvwx" // 24 chars

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	return p
}

func TestLoadDefaults(t *testing.T) {
	got, err := Load("testdata/minimal.yaml")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := &Config{
		Listen:             ":8080",
		MetricsListen:      ":9090",
		DatabaseURL:        "postgres://u:p@db/alertdesk",
		Auth:               Auth{Mode: "none", SessionTTL: 168 * time.Hour, SessionMaxAge: 720 * time.Hour, LDAP: defaultLDAP()},
		Silences:           Silences{MaxDuration: 168 * time.Hour},
		Retention:          720 * time.Hour,
		PollInterval:       time.Minute,
		RulesInterval:      time.Minute,
		PollGrace:          5 * time.Minute,
		SeverityLabel:      "severity",
		IgnoreAlertnames:   []string{"Watchdog", "InfoInhibitor"},
		HeartbeatAlertname: "Watchdog",
		AppLabels:          []string{"app_kubernetes_io_name", "app_kubernetes_io_instance", "app", "deployment", "statefulset", "daemonset"},
		Sources: []Source{{
			Name:             "prod-1",
			Cluster:          "prod-1",
			Clusters:         map[string]string{"prod-1": "prod-1"},
			AlertmanagerURLs: []string{"http://am:9093"},
			WebhookToken:     goodToken,
		}},
		SeverityOrder: []string{"critical", "warning", "info"},
		Snapshot:      defaultSnapshot(),
	}
	if diff := cmp.Diff(want, got, cmpopts.IgnoreFields(Source{}, "HTTPConfig"), cmpopts.IgnoreUnexported(Policy{})); diff != "" {
		t.Errorf("Load() mismatch (-want +got):\n%s", diff)
	}
	if hc := got.Sources[0].HTTPConfig; !hc.FollowRedirects || !hc.EnableHTTP2 {
		t.Errorf("absent http_config: FollowRedirects=%v EnableHTTP2=%v, want both true", hc.FollowRedirects, hc.EnableHTTP2)
	}
	if s, ok := got.Source("prod-1"); !ok || s.Name != "prod-1" {
		t.Errorf("Source(prod-1) = %v, %v", s.Name, ok)
	}
	if _, ok := got.Source("nope"); ok {
		t.Errorf("Source(nope) found, want not found")
	}
}

func TestLoadExpandsEnv(t *testing.T) {
	for _, v := range []string{"Zx9 #q", "&a b", "pa$$word", "x: y", "line1\nother_key: 1\n"} {
		t.Run(v, func(t *testing.T) {
			v += "-padding-to-24-chars-or-more"
			t.Setenv("ALERTDESK_TEST_DSN", v)
			t.Setenv("ALERTDESK_TEST_TOKEN", v)
			got, err := Load("testdata/env.yaml")
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if got.DatabaseURL != v {
				t.Errorf("DatabaseURL = %q, want %q", got.DatabaseURL, v)
			}
			if got.Sources[0].WebhookToken != v {
				t.Errorf("WebhookToken = %q, want %q", got.Sources[0].WebhookToken, v)
			}
			if got.Sources[0].Receiver != "pa$$word" {
				t.Errorf("Receiver = %q, want literal pa$$word", got.Sources[0].Receiver)
			}
		})
	}
}

func TestLoadHTTPConfig(t *testing.T) {
	t.Setenv("ALERTDESK_TEST_TOKEN", "s3cret")
	got, err := Load("testdata/httpconfig.yaml")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	hc := got.Sources[0].HTTPConfig
	if string(hc.Authorization.Credentials) != "s3cret" {
		t.Errorf("credentials = %q, want s3cret", hc.Authorization.Credentials)
	}
	if hc.TLSConfig.CAFile != "/x" {
		t.Errorf("ca_file = %q, want /x", hc.TLSConfig.CAFile)
	}
}

func TestLoadURLPath(t *testing.T) {
	const head = "database_url: postgres://x\nauth: {mode: none}\nsources:\n  - name: a\n    webhook_token: " + goodToken + "\n    alertmanager_urls: "
	for in, want := range map[string]string{
		"https://host/alertmanager":  "https://host/alertmanager",
		"https://host/alertmanager/": "https://host/alertmanager",
		"http://am:9093/":            "http://am:9093",
		"http://u:p@am:9093":         "http://u:p@am:9093",
	} {
		got, err := Load(writeConfig(t, head+"[\""+in+"\"]\n"))
		if err != nil {
			t.Errorf("Load(%q): %v", in, err)
			continue
		}
		if g := got.Sources[0].AlertmanagerURLs[0]; g != want {
			t.Errorf("url %q loaded as %q, want %q", in, g, want)
		}
	}
}

func TestLoadRetentionOneDayAccepted(t *testing.T) {
	minimal, err := os.ReadFile("testdata/minimal.yaml")
	if err != nil {
		t.Fatal(err)
	}
	got, err := Load(writeConfig(t, "retention: 24h\n"+string(minimal)))
	if err != nil || got.Retention != 24*time.Hour {
		t.Errorf("Load() retention = %v, %v, want 24h", got.Retention, err)
	}
}

func TestLoadRetentionDefaultKept(t *testing.T) {
	got, err := Load("testdata/minimal.yaml")
	if err != nil || got.Retention != 720*time.Hour {
		t.Errorf("Load() retention = %v, %v, want 720h", got.Retention, err)
	}
}

// TestLoadPollGraceDefault: an unset poll_grace outlasts Prometheus re-sending
// to a restarted Alertmanager (5 min) and two polls; a set one is kept.
func TestLoadPollGraceDefault(t *testing.T) {
	minimal, err := os.ReadFile("testdata/minimal.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		head string
		want time.Duration
	}{
		{head: "poll_interval: 1m\n", want: 5 * time.Minute},
		{head: "poll_interval: 4m\n", want: 8 * time.Minute},
		{head: "poll_interval: 15s\npoll_grace: 30s\n", want: 30 * time.Second},
	} {
		got, err := Load(writeConfig(t, tc.head+string(minimal)))
		if err != nil {
			t.Errorf("Load(%q) = %v", tc.head, err)
			continue
		}
		if got.PollGrace != tc.want {
			t.Errorf("Load(%q) poll_grace = %v, want %v", tc.head, got.PollGrace, tc.want)
		}
	}
}

func TestLoadErrors(t *testing.T) {
	const head = "database_url: postgres://x\nauth: {mode: none}\n"
	src := func(extra string) string {
		return head + "sources:\n  - name: prod-1\n    alertmanager_urls: [\"http://am:9093\"]\n    webhook_token: " + goodToken + "\n" + extra
	}
	tests := []struct {
		name string
		body string
		want string
	}{
		{"unset env", strings.Replace(src(""), "postgres://x", "${MISSING_ALERTDESK_VAR}", 1), "MISSING_ALERTDESK_VAR"},
		{"empty env", strings.Replace(src(""), "postgres://x", "${EMPTY_ALERTDESK_VAR}", 1), "EMPTY_ALERTDESK_VAR"},
		{"missing auth mode", strings.Replace(src(""), "auth: {mode: none}", "auth: {}", 1), "auth.mode"},
		{"oidc unsupported", strings.Replace(src(""), "mode: none", "mode: oidc", 1), "auth.mode"},
		{"no sources", head, "sources"},
		{"duplicate names", src("") + "  - name: prod-1\n    alertmanager_urls: [\"http://am:9093\"]\n    webhook_token: " + goodToken + "\n", "duplicate"},
		{"bad name", strings.Replace(src(""), "prod-1", "Prod_1", 1), "Prod_1"},
		{"no urls", strings.Replace(src(""), `["http://am:9093"]`, "[]", 1), "alertmanager_urls"},
		{"ftp url", strings.Replace(src(""), "http://am:9093", "ftp://x", 1), "alertmanager_urls[0]"},
		{"query url", strings.Replace(src(""), "http://am:9093", "http://am:9093?x=1", 1), "alertmanager_urls[0]"},
		{"fragment url", strings.Replace(src(""), "http://am:9093", "http://am:9093#f", 1), "alertmanager_urls[0]"},
		{"retention zero", head + "retention: 0s\n" + strings.TrimPrefix(src(""), head), "retention"},
		{"retention negative", head + "retention: -1h\n" + strings.TrimPrefix(src(""), head), "retention"},
		{"retention short", head + "retention: 30m\n" + strings.TrimPrefix(src(""), head), "retention"},
		{"retention under a day", head + "retention: 23h\n" + strings.TrimPrefix(src(""), head), "retention"},
		{"missing database_url", strings.Replace(src(""), "database_url: postgres://x\n", "", 1), "database_url"},
		{"unknown field", src("    bogus: 1\n"), "bogus"},
		{"short token", strings.Replace(src(""), goodToken, goodToken[:23], 1), "webhook_token"},
		{"no token no auth", strings.Replace(src(""), "    webhook_token: "+goodToken+"\n", "", 1), "webhook_token"},
		{"none with token", src("    webhook_auth: none\n"), "webhook_auth"},
		{"basic auth", strings.Replace(src("    webhook_auth: basic\n"), "    webhook_token: "+goodToken+"\n", "", 1), "webhook_auth"},
		{"empty cluster key", src("    clusters: {\"\": x}\n"), "clusters"},
		{"empty cluster value", src("    clusters: {a: \"\"}\n"), "clusters"},
		{"bad receiver", src("    receiver: \"(\"\n"), "receiver"},
		{"grace below interval", head + "poll_interval: 2m\npoll_grace: 1m\n" + strings.TrimPrefix(src(""), head), "poll_grace"},
		{"empty severity_order", head + "severity_order: []\n" + strings.TrimPrefix(src(""), head), "severity_order"},
		{"null severity_order", head + "severity_order:\n" + strings.TrimPrefix(src(""), head), "severity_order"},
		{"unknown bucket in severity_order", head + "severity_order: [P1, \"?\"]\n" + strings.TrimPrefix(src(""), head), "severity_order[1]"},
		{"blank in severity_order", head + "severity_order: [P1, \"\"]\n" + strings.TrimPrefix(src(""), head), "severity_order[1]"},
		{"duplicate in severity_order", head + "severity_order: [P1, P2, P1]\n" + strings.TrimPrefix(src(""), head), "severity_order[2]"},
	}
	t.Setenv("EMPTY_ALERTDESK_VAR", "")
	for _, raw := range []string{"https://admin:s3cret@am:9093?x=1", "http://admin:s3cret@[::1"} {
		t.Run("no secrets in "+raw, func(t *testing.T) {
			_, err := Load(writeConfig(t, strings.Replace(src(""), "http://am:9093", raw, 1)))
			if err == nil {
				t.Fatalf("Load succeeded, want error")
			}
			for _, leak := range []string{"s3cret", "admin"} {
				if strings.Contains(err.Error(), leak) {
					t.Errorf("Load error = %q, leaks %q", err, leak)
				}
			}
		})
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(writeConfig(t, tc.body))
			if err == nil {
				t.Fatalf("Load succeeded, want error mentioning %q", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Load error = %q, want it to contain %q", err, tc.want)
			}
		})
	}
}

// TestLoadWebhookAuthOff checks that a polled-only source needs no token and
// refuses one, since a token would suggest a webhook that does not exist.
func TestLoadWebhookAuthOff(t *testing.T) {
	const body = "database_url: postgres://x\nauth: {mode: none}\nsources:\n  - name: prod-1\n    alertmanager_urls: [\"http://am:9093\"]\n    webhook_auth: off\n"
	got, err := Load(writeConfig(t, body))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.Sources[0].WebhookAuth != "off" {
		t.Errorf("webhook_auth = %q, want off", got.Sources[0].WebhookAuth)
	}
	_, err = Load(writeConfig(t, body+"    webhook_token: "+goodToken+"\n"))
	if err == nil || !strings.Contains(err.Error(), "webhook_auth: off") {
		t.Errorf("Load with webhook_token: error = %v, want it to name webhook_auth: off", err)
	}
}

func defaultSnapshot() Snapshot {
	return Snapshot{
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
		Policies:           []Policy{{Matchers: []string{`dest_server=~".+"`}, Snapshot: "skip"}},
	}
}

func TestLoadClusters(t *testing.T) {
	got, err := Load("testdata/clusters.yaml")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	wantClusters := []Cluster{
		{Name: "a", Kubernetes: &Kubernetes{KubeconfigFile: "/etc/alertdesk/a.kubeconfig", QPS: 5, Burst: 10, Timeout: 10 * time.Second}},
		{Name: "b", Kubernetes: &Kubernetes{APIURL: "https://b.example:6443", TokenFile: "/var/run/secrets/b/token", CAFile: "/var/run/secrets/b/ca.crt", QPS: 2, Burst: 10, Timeout: 10 * time.Second}, ExcludeNamespaces: []string{"vault"}},
		{Name: "c"},
	}
	if diff := cmp.Diff(wantClusters, got.Clusters); diff != "" {
		t.Errorf("Clusters mismatch (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff(defaultSnapshot(), got.Snapshot, cmpopts.IgnoreUnexported(Policy{})); diff != "" {
		t.Errorf("Snapshot mismatch (-want +got):\n%s", diff)
	}
	if c, ok := got.Cluster("b"); !ok || c.Name != "b" {
		t.Errorf("Cluster(b) = %v, %v", c.Name, ok)
	}
	if _, ok := got.Cluster("zz"); ok {
		t.Errorf("Cluster(zz) found, want not found")
	}
}

func TestLoadPoliciesEmptyDisablesDefault(t *testing.T) {
	const body = "database_url: postgres://x\nauth: {mode: none}\nsources:\n  - name: p\n    alertmanager_urls: [\"http://am:9093\"]\n    webhook_token: " + goodToken + "\nsnapshot:\n  policies: []\n"
	got, err := Load(writeConfig(t, body))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if n := len(got.Snapshot.Policies); n != 0 {
		t.Errorf("len(Policies) = %d, want 0", n)
	}
}

// An empty clusters map is the same as none: the source still expects the
// heartbeat of its own cluster.
func TestLoadEmptySourceClustersDefault(t *testing.T) {
	const body = "database_url: postgres://x\nauth: {mode: none}\nsources:\n  - name: p\n    cluster: c\n    clusters: {}\n    alertmanager_urls: [\"http://am:9093\"]\n    webhook_token: " + goodToken + "\n"
	got, err := Load(writeConfig(t, body))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if diff := cmp.Diff(map[string]string{"c": "c"}, got.Sources[0].Clusters); diff != "" {
		t.Errorf("Clusters mismatch (-want +got):\n%s", diff)
	}
}

func TestSourceClusterNames(t *testing.T) {
	tests := []struct {
		name string
		src  Source
		want []string
	}{
		{"own cluster alone", Source{Cluster: "prod-1", Clusters: map[string]string{"prod-1": "prod-1"}}, []string{"prod-1"}},
		{
			"several values of one cluster, and the fallback first",
			Source{Cluster: "main", Clusters: map[string]string{"b": "prod-2", "a": "prod-1", "a-dc2": "prod-1"}},
			[]string{"main", "prod-1", "prod-2"},
		},
	}
	for _, tt := range tests {
		if diff := cmp.Diff(tt.want, tt.src.ClusterNames()); diff != "" {
			t.Errorf("ClusterNames() of %s mismatch (-want +got):\n%s", tt.name, diff)
		}
	}
}

func TestLoadClustersRejects(t *testing.T) {
	const head = "database_url: postgres://x\nauth: {mode: none}\nsources:\n  - name: p\n    alertmanager_urls: [\"http://am:9093\"]\n    webhook_token: " + goodToken + "\n"
	const tok = "/secret/tokenpath"
	tests := []struct {
		name string
		body string
	}{
		{"duplicate name", "clusters:\n  - name: a\n  - name: a\n"},
		{"empty name", "clusters:\n  - name: \"\"\n"},
		{"both", "clusters:\n  - name: a\n    kubernetes: {kubeconfig_file: /k, api_url: \"https://u:pw@h\", token_file: " + tok + "}\n"},
		{"neither", "clusters:\n  - name: a\n    kubernetes: {qps: 3}\n"},
		{"api_url without token_file", "clusters:\n  - name: a\n    kubernetes: {api_url: \"https://u:pw@h\"}\n"},
		{"ftp api_url", "clusters:\n  - name: a\n    kubernetes: {api_url: \"ftp://u:pw@h\", token_file: " + tok + "}\n"},
		{"query api_url", "clusters:\n  - name: a\n    kubernetes: {api_url: \"https://u:pw@h?x=1\", token_file: " + tok + "}\n"},
		{"policy snapshot keep", "snapshot:\n  policies:\n    - {matchers: ['a=\"b\"'], snapshot: keep}\n"},
		{"policy without matchers", "snapshot:\n  policies:\n    - {snapshot: skip}\n"},
		{"reporter too many slashes", "snapshot:\n  reporter_containers: [a/b/c]\n"},
		{"reporter empty part", "snapshot:\n  reporter_containers: [\"a/\"]\n"},
		{"label_aliases bad key", "snapshot:\n  label_aliases: {foo: [bar]}\n"},
		{"matcher bad syntax", "snapshot:\n  policies:\n    - {matchers: ['foo~\"x\"'], snapshot: skip}\n"},
		{"matcher bad regex", "snapshot:\n  policies:\n    - {matchers: ['foo=~\"(\"'], snapshot: skip}\n"},
		{"cluster_concurrency zero", "snapshot:\n  cluster_concurrency: 0\n"},
		{"request_budget zero", "snapshot:\n  request_budget: 0\n"},
		{"negative qps", "clusters:\n  - name: a\n    kubernetes: {kubeconfig_file: /k, qps: -1}\n"},
		{"negative burst", "clusters:\n  - name: a\n    kubernetes: {kubeconfig_file: /k, burst: -1}\n"},
		{"negative timeout", "clusters:\n  - name: a\n    kubernetes: {kubeconfig_file: /k, timeout: -1s}\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(writeConfig(t, head+tc.body))
			if err == nil {
				t.Fatalf("Load succeeded, want error")
			}
			for _, leak := range []string{tok, "pw", "u:pw"} {
				if strings.Contains(err.Error(), leak) {
					t.Errorf("Load error = %q, leaks %q", err, leak)
				}
			}
		})
	}
}

func TestSeverityRank(t *testing.T) {
	c := &Config{SeverityOrder: []string{"critical", "warning", "info"}}
	for sev, want := range map[string]int{"critical": 0, "warning": 1, "info": 2, "": 1, "warninig": 1} {
		if got := c.SeverityRank(sev); got != want {
			t.Errorf("SeverityRank(%q) = %d, want %d", sev, got, want)
		}
	}
	c = &Config{SeverityOrder: []string{"page", "ticket"}}
	if got := c.SeverityRank("bogus"); got != 2 {
		t.Errorf("SeverityRank(bogus) without warning = %d, want 2", got)
	}
}

// ignoreHTTP skips HTTPClientConfig, whose unexported fields cmp cannot compare.
var ignoreHTTP = cmpopts.IgnoreTypes(commoncfg.HTTPClientConfig{})

func TestLoadObservability(t *testing.T) {
	got, err := Load("testdata/observability.yaml")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.RulesInterval != time.Minute {
		t.Errorf("RulesInterval = %v, want 1m", got.RulesInterval)
	}
	wantCluster := Cluster{
		Name: "prod-1",
		Metrics: &Metrics{
			URL: "http://vm.example.com:8428", HTTPConfig: commoncfg.DefaultHTTPClientConfig,
			ExtraLabels: []string{"cluster=prod-1"}, Timeout: 15 * time.Second, Concurrency: 2,
		},
		Rules: &Rules{
			URLs:         []string{"http://vmalert-0.example.com:8880", "http://vmalert-1.example.com:8880"},
			HTTPConfig:   commoncfg.DefaultHTTPClientConfig,
			IgnoreLabels: []string{"cluster"},
		},
	}
	if diff := cmp.Diff([]Cluster{wantCluster}, got.Clusters, ignoreHTTP); diff != "" {
		t.Errorf("Clusters mismatch (-want +got):\n%s", diff)
	}
	wantLogs := &Logs{
		Elasticsearch: Elasticsearch{
			URL: "https://es.example.com:9200", HTTPConfig: commoncfg.DefaultHTTPClientConfig,
			Index: "logs-k8s-*",
			Fields: LogFields{
				Time: "@timestamp", Message: "message", Namespace: "kubernetes.namespace",
				Pod: "kubernetes.pod", Cluster: "cluster",
			},
			ClusterValues: map[string]string{"prod-1": "prod-one"},
			Levels:        []string{"error", "ERROR", "fatal", "FATAL", "critical", "CRITICAL"},
			Limit:         100,
			Timeout:       15 * time.Second,
			KibanaURL:     "https://kibana.example.com/app/discover#/?from={from}&to={to}&q={query}",
		},
		Access: []AccessLogs{{
			Reporter: "ingress-nginx/controller", Index: "nginx-*",
			Fields: AccessFields{Time: "@timestamp", Status: "status", Namespace: "namespace", Service: "service", Cluster: "cluster"},
		}},
	}
	if diff := cmp.Diff(wantLogs, got.Logs, ignoreHTTP); diff != "" {
		t.Errorf("Logs mismatch (-want +got):\n%s", diff)
	}
}

func TestLoadObservabilityRejects(t *testing.T) {
	const head = "database_url: postgres://x\nauth: {mode: none}\nsources:\n  - name: prod-1\n    alertmanager_urls: [\"http://am:9093\"]\n    webhook_token: " + goodToken + "\n"
	cl := func(extra string) string { return head + "clusters:\n  - name: prod-1\n" + extra }
	const esFields = "    fields: {time: t, message: m, namespace: n, pod: p}\n"
	es := func(extra string) string {
		return head + "logs:\n  elasticsearch:\n    url: http://es:9200\n    index: logs\n" + esFields + extra
	}
	tests := []struct{ name, body, want string }{
		{"metrics ftp", cl("    metrics: {url: \"ftp://x\"}\n"), "metrics"},
		{"metrics userinfo", cl("    metrics: {url: \"http://u:p@vm:8428\"}\n"), "userinfo"},
		{"extra label no value", cl("    metrics: {url: \"http://vm\", extra_labels: [cluster]}\n"), "extra_labels"},
		{"extra label bad name", cl("    metrics: {url: \"http://vm\", extra_labels: [\"1x=a\"]}\n"), "extra_labels"},
		{"metrics timeout", cl("    metrics: {url: \"http://vm\", timeout: 2m}\n"), "timeout"},
		{"rules empty", cl("    rules: {urls: []}\n"), "rules"},
		{"rules userinfo", cl("    rules: {urls: [\"http://u:p@vm\"]}\n"), "userinfo"},
		{"rules interval", head + "rules_interval: 5s\n", "rules_interval"},
		{"es index slash", strings.Replace(es(""), "index: logs", "index: logs/x", 1), "index"},
		{"es no pod", strings.Replace(es(""), ", pod: p", "", 1), "fields"},
		{"es limit", es("    limit: 501\n"), "limit"},
		{"es kibana scheme", es("    kibana_url: \"javascript:x\"\n"), "kibana_url"},
		{"es cluster_values unknown", es("    cluster_values: {nope: x}\n"), "cluster_values"},
		{"access ns without service", es("  access:\n    - {reporter: c, index: i, fields: {time: t, status: s, namespace: n}}\n"), "access"},
		{"access no reporter", es("  access:\n    - {index: i, fields: {time: t, status: s}}\n"), "access"},
		{
			"access no cluster in multi-cluster es",
			strings.Replace(es("  access:\n    - {reporter: c, index: i, fields: {time: t, status: s}}\n"), "pod: p}", "pod: p, cluster: c}", 1),
			"fields.cluster",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(writeConfig(t, tc.body))
			if err == nil {
				t.Fatalf("Load succeeded, want error mentioning %q", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Load error = %q, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestLoadEmptyLevelsDefault(t *testing.T) {
	const body = "database_url: postgres://x\nauth: {mode: none}\nsources:\n  - name: prod-1\n    alertmanager_urls: [\"http://am:9093\"]\n    webhook_token: " + goodToken + "\n" +
		"logs:\n  elasticsearch:\n    url: http://es:9200\n    index: logs\n    fields: {time: t, message: m, namespace: n, pod: p}\n    levels: []\n"
	got, err := Load(writeConfig(t, body))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if diff := cmp.Diff(defaultLevels, got.Logs.Elasticsearch.Levels); diff != "" {
		t.Errorf("Levels mismatch (-want +got):\n%s", diff)
	}
}

const ldapHead = "database_url: postgres://x\nsources:\n  - name: prod-1\n    alertmanager_urls: [\"http://am:9093\"]\n    webhook_token: " + goodToken + "\n"

// ldapConfig builds an ldap-mode config from extra auth lines and the ldap body.
func ldapConfig(authExtra, ldapBody string) string {
	return ldapHead + "auth:\n  mode: ldap\n" + authExtra + "  ldap:\n" + ldapBody
}

// goodGroups is a block list: in a flow list the DN's commas would split it.
const goodGroups = "    groups:\n" +
	"      - cn=oncall,ou=groups,dc=example,dc=com\n"

const goodLDAP = "    url: ldaps://ldap.example.com\n" +
	"    bind_dn_template: uid={user},ou=people,dc=example,dc=com\n" +
	"    user_base_dn: ou=people,dc=example,dc=com\n" + goodGroups

func TestLoadLDAPGroups(t *testing.T) {
	body := goodLDAP + "      - CN=Oncall Team,OU=Groups,DC=example,DC=com\n" +
		"    silence_groups:\n" +
		"      - cn=sre,ou=groups,dc=example,dc=com\n" +
		"      - \"cn=Smith\\\\, John,ou=groups,dc=example,dc=com\"\n"
	got, err := Load(writeConfig(t, ldapConfig("", body)))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	wantGroups := []string{"cn=oncall,ou=groups,dc=example,dc=com", "CN=Oncall Team,OU=Groups,DC=example,DC=com"}
	if diff := cmp.Diff(wantGroups, got.Auth.LDAP.Groups); diff != "" {
		t.Errorf("Groups mismatch (-want +got):\n%s", diff)
	}
	wantSilence := []string{"cn=sre,ou=groups,dc=example,dc=com", `cn=Smith\, John,ou=groups,dc=example,dc=com`}
	if diff := cmp.Diff(wantSilence, got.Auth.LDAP.SilenceGroups); diff != "" {
		t.Errorf("SilenceGroups mismatch (-want +got):\n%s", diff)
	}
}

func TestLoadNoneCanSilence(t *testing.T) {
	for _, tt := range []struct {
		name, auth string
		want       bool
	}{
		{name: "default", auth: "auth: {mode: none}\n", want: false},
		{name: "set", auth: "auth: {mode: none, none_can_silence: true}\n", want: true},
	} {
		got, err := Load(writeConfig(t, ldapHead+tt.auth))
		if err != nil {
			t.Errorf("%s: Load: %v", tt.name, err)
			continue
		}
		if got.Auth.NoneCanSilence != tt.want {
			t.Errorf("%s: Auth.NoneCanSilence = %v, want %v", tt.name, got.Auth.NoneCanSilence, tt.want)
		}
	}
}

func TestLoadLDAPDefaults(t *testing.T) {
	got, err := Load(writeConfig(t, ldapConfig("", goodLDAP)))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := Auth{
		Mode: "ldap", SessionTTL: 168 * time.Hour, SessionMaxAge: 720 * time.Hour,
		LDAP: LDAP{
			URL: "ldaps://ldap.example.com", BindDNTemplate: "uid={user},ou=people,dc=example,dc=com",
			UserBaseDN: "ou=people,dc=example,dc=com", UserFilter: "(uid={user})",
			LoginAttribute: "uid", NameAttribute: "cn", Groups: []string{"cn=oncall,ou=groups,dc=example,dc=com"},
			GroupMemberAttribute: "member", Timeout: 5 * time.Second,
		},
	}
	if diff := cmp.Diff(want, got.Auth); diff != "" {
		t.Errorf("Auth mismatch (-want +got):\n%s", diff)
	}
	if got.Silences.MaxDuration != 168*time.Hour {
		t.Errorf("Silences.MaxDuration = %v, want 168h", got.Silences.MaxDuration)
	}
}

func TestLoadRejectsLDAP(t *testing.T) {
	rep := func(old, new string) string { return strings.Replace(goodLDAP, old, new, 1) }
	tests := []struct {
		name, auth, ldap, want string
	}{
		{"ldap without start_tls", "", rep("ldaps://", "ldap://"), "start_tls"},
		{"ldaps with start_tls", "", goodLDAP + "    start_tls: true\n", "start_tls"},
		{"http url", "", rep("ldaps://", "http://"), "url"},
		{"userinfo in url", "", rep("ldaps://", "ldaps://u:p@"), "url"},
		{"no bind_dn_template", "", rep("    bind_dn_template: uid={user},ou=people,dc=example,dc=com\n", ""), "bind_dn_template"},
		{"template without user", "", rep("uid={user}", "uid=x"), "bind_dn_template"},
		{"template with two users", "", rep("uid={user}", "uid={user},cn={user}"), "bind_dn_template"},
		{"unknown bind_dn", "", goodLDAP + "    bind_dn: cn=svc\n", "bind_dn"},
		{"unknown bind_password", "", goodLDAP + "    bind_password: hunter2\n", "bind_password"},
		{"no user_base_dn", "", rep("    user_base_dn: ou=people,dc=example,dc=com\n", ""), "user_base_dn"},
		{"filter without user", "", goodLDAP + "    user_filter: (uid=x)\n", "user_filter"},
		{"no group and not any", "", rep(goodGroups, ""), "groups is required unless allow_any_ldap_user is true"},
		{"empty groups and not any", "", rep(goodGroups, "    groups: []\n"), "groups is required unless allow_any_ldap_user is true"},
		{"old group_dn", "", goodLDAP + "    group_dn: cn=oncall,ou=groups,dc=example,dc=com\n", "field group_dn not found"},
		{"group_dn instead of groups", "", rep(goodGroups, "    group_dn: cn=oncall,ou=groups,dc=example,dc=com\n"), "field group_dn not found"},
		{"groups as a string", "", rep(goodGroups, "    groups: cn=oncall,ou=groups,dc=example,dc=com\n"), "into []string"},
		{"empty group", "", rep(goodGroups, goodGroups+"      - \"\"\n"), "groups[1]: empty"},
		{"blank group", "", rep(goodGroups, goodGroups+"      - \" \"\n"), "groups[1]: empty"},
		{"empty silence group", "", goodLDAP + "    silence_groups: [\"\"]\n", "silence_groups[0]: empty"},
		{"bad member attribute", "", goodLDAP + "    group_member_attribute: owner\n", "group_member_attribute"},
		{"nested memberUid", "", goodLDAP + "    nested_groups: true\n    group_member_attribute: memberUid\n", "nested_groups"},
		{"timeout zero", "", goodLDAP + "    timeout: 0s\n", "timeout"},
		{"timeout long", "", goodLDAP + "    timeout: 1m\n", "timeout"},
		{"short session_ttl", "  session_ttl: 30m\n", goodLDAP, "session_ttl"},
		{"session_ttl that never slides", "  session_ttl: 1h\n", goodLDAP, "session_ttl"},
		{"max age below ttl", "  session_ttl: 48h\n  session_max_age: 24h\n", goodLDAP, "session_max_age"},
		{"client_ip_header without trusted_proxies", "  client_ip_header: X-Forwarded-For\n", goodLDAP, "client_ip_header needs trusted_proxies"},
		{"bad trusted proxy", "  client_ip_header: X-Forwarded-For\n  trusted_proxies: [10.0.0.0/33]\n", goodLDAP, "trusted_proxies[0]: not a CIDR or IP"},
		{"hostname as trusted proxy", "  trusted_proxies: [ingress.example.com]\n", goodLDAP, "trusted_proxies[0]: not a CIDR or IP"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Load(writeConfig(t, ldapConfig(tt.auth, tt.ldap)))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("Load() error = %v, want containing %q", err, tt.want)
			}
			if err != nil && strings.Contains(err.Error(), "hunter2") {
				t.Errorf("error echoes a secret: %v", err)
			}
		})
	}
	t.Run("oidc", func(t *testing.T) {
		_, err := Load(writeConfig(t, ldapHead+"auth: {mode: oidc}\n"))
		if err == nil || !strings.Contains(err.Error(), "auth.mode") {
			t.Errorf("Load() error = %v, want auth.mode", err)
		}
	})
}

func TestLoadTrustedProxies(t *testing.T) {
	auth := "  client_ip_header: X-Forwarded-For\n  trusted_proxies: [10.0.0.0/8, 192.0.2.7, 2001:db8::1, \"fd00::/8\"]\n"
	got, err := Load(writeConfig(t, ldapConfig(auth, goodLDAP)))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := []netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("192.0.2.7/32"),
		netip.MustParsePrefix("2001:db8::1/128"), netip.MustParsePrefix("fd00::/8"),
	}
	if !slices.Equal(got.Auth.TrustedProxyPrefixes, want) {
		t.Errorf("Auth.TrustedProxyPrefixes = %v, want %v", got.Auth.TrustedProxyPrefixes, want)
	}
}

func TestLoadLDAPAllowAnyUser(t *testing.T) {
	body := strings.Replace(goodLDAP, goodGroups, "    allow_any_ldap_user: true\n", 1)
	if _, err := Load(writeConfig(t, ldapConfig("", body))); err != nil {
		t.Errorf("Load: %v", err)
	}
}

// TestLoadShortestSessionTTL loads the shortest session_ttl that still
// slides: a session slides only after an hour without a request.
func TestLoadShortestSessionTTL(t *testing.T) {
	got, err := Load(writeConfig(t, ldapConfig("  session_ttl: 2h\n", goodLDAP)))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.Auth.SessionTTL != 2*time.Hour {
		t.Errorf("Auth.SessionTTL = %v, want 2h", got.Auth.SessionTTL)
	}
}

func TestLoadSilencesMaxDuration(t *testing.T) {
	for _, tt := range []struct {
		val string
		ok  bool
	}{{"30m", false}, {"9000h", false}, {"720h", true}} {
		_, err := Load(writeConfig(t, ldapHead+"auth: {mode: none}\nsilences: {max_duration: "+tt.val+"}\n"))
		if (err == nil) != tt.ok {
			t.Errorf("max_duration %s: err = %v, want ok=%v", tt.val, err, tt.ok)
		}
	}
}

func TestLoadNoneIgnoresLDAPBlock(t *testing.T) {
	if _, err := Load(writeConfig(t, ldapHead+"auth: {mode: none}\n")); err != nil {
		t.Errorf("Load: %v", err)
	}
}

// defaultLDAP is the ldap block of a config that has none.
func defaultLDAP() LDAP {
	return LDAP{UserFilter: "(uid={user})", LoginAttribute: "uid", NameAttribute: "cn", GroupMemberAttribute: "member", Timeout: 5 * time.Second}
}

func TestLoadGrafanaURL(t *testing.T) {
	const head = "database_url: postgres://x\nauth: {mode: none}\nsources:\n  - name: p\n    alertmanager_urls: [\"http://am:9093\"]\n    webhook_token: " + goodToken + "\nclusters:\n  - name: prod-1\n    grafana_url: "
	const good = "https://grafana.example.com/d/x?var-ns={namespace}&var-team={label.team}&from={from}&to={to}"
	got, err := Load(writeConfig(t, head+"\""+good+"\"\n"))
	if err != nil {
		t.Fatalf("Load(grafana_url %q) = %v", good, err)
	}
	if got.Clusters[0].GrafanaURL != good {
		t.Errorf("GrafanaURL = %q, want %q", got.Clusters[0].GrafanaURL, good)
	}
	for _, bad := range []string{"ftp://x/{namespace}", "not a url {pod}", "{cluster}/d/x", "https://u:secretpw@grafana.example.com/{pod}"} {
		_, err := Load(writeConfig(t, head+"\""+bad+"\"\n"))
		if err == nil {
			t.Errorf("Load(grafana_url %q) succeeded, want error", bad)
			continue
		}
		if !strings.Contains(err.Error(), "clusters[0]: grafana_url") || strings.Contains(err.Error(), "secretpw") || strings.Contains(err.Error(), "{") {
			t.Errorf("Load(grafana_url %q) error = %q, want it to name clusters[0]: grafana_url and not echo the URL", bad, err)
		}
	}
}

// TestLoadMetricsListenEmpty checks that an empty metrics_listen stays empty
// (no metrics server) instead of falling back to the default.
func TestLoadMetricsListenEmpty(t *testing.T) {
	minimal, err := os.ReadFile("testdata/minimal.yaml")
	if err != nil {
		t.Fatal(err)
	}
	got, err := Load(writeConfig(t, "metrics_listen: \"\"\n"+string(minimal)))
	if err != nil || got.MetricsListen != "" {
		t.Errorf("Load() metrics_listen = %q, %v, want \"\"", got.MetricsListen, err)
	}
}

func TestClusterNames(t *testing.T) {
	c := &Config{
		Clusters: []Cluster{{Name: "a"}, {Name: "b"}},
		Sources:  []Source{{Cluster: "b", Clusters: map[string]string{"x": "c", "y": "a"}}, {Cluster: "c"}, {Cluster: "d"}},
	}
	if diff := cmp.Diff([]string{"a", "b", "c", "d"}, c.ClusterNames()); diff != "" {
		t.Errorf("ClusterNames() mismatch (-want +got):\n%s", diff)
	}
}

func TestExcludedNamespaces(t *testing.T) {
	c := &Config{
		Clusters: []Cluster{{Name: "a", ExcludeNamespaces: []string{"vault"}}, {Name: "b", ExcludeNamespaces: []string{"billing"}}, {Name: "c"}},
		Sources:  []Source{{Name: "am", Cluster: "a", Clusters: map[string]string{"x": "mapped"}}, {Name: "am-2", Cluster: "own"}},
	}
	for cluster, want := range map[string][]string{
		"a":      {"vault"},
		"c":      nil,
		"own":    nil, // only a source names it
		"mapped": nil,
		"gone":   {"vault", "billing"},
	} {
		if diff := cmp.Diff(want, c.ExcludedNamespaces(cluster)); diff != "" {
			t.Errorf("ExcludedNamespaces(%s) mismatch (-want +got):\n%s", cluster, diff)
		}
	}
}

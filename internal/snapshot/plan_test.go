// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package snapshot

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/cicdteam/alertdesk/internal/config"
)

const baseConfig = `
database_url: postgres://x
auth: {mode: none}
sources:
  - name: s
    webhook_token: abcdefghijklmnopqrstuvwx
    alertmanager_urls: [http://am:9093]
clusters:
  - name: c1
    kubernetes: {kubeconfig_file: /k}
    exclude_namespaces: [vault]
  - name: c2
    kubernetes: {kubeconfig_file: /k2}
  - name: nok8s
`

func loadConfig(t *testing.T, extra string) *config.Config {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte(baseConfig+extra), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	cfg, err := config.Load(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return cfg
}

// ignoreExcluded leaves the cluster's excluded namespaces to TestPlanCarriesExcluded.
var ignoreExcluded = cmpopts.IgnoreFields(Plan{}, "Excluded")

func TestPlanCarriesExcluded(t *testing.T) {
	pl := NewPlanner(loadConfig(t, ""))
	got := pl.Plan(map[string]string{"namespace": "shop", "pod": "p"}, "c1")
	if d := cmp.Diff([]string{"vault"}, got.Excluded); d != "" {
		t.Errorf("Excluded mismatch (-want +got):\n%s", d)
	}
}

func TestOwnerGuess(t *testing.T) {
	tests := []struct{ pod, want string }{
		{pod: "api-7d9f8c6b5-x2b4z", want: "api"},
		{pod: "api-migrate-x2bcd", want: "api-migrate"},
		{pod: "payment-worker-abcde", want: "payment-worker-abcde"}, // a vowel: not generated
		{pod: "kube-apiserver-node1", want: "kube-apiserver-node1"},
		{pod: "node-exporter-x2b4z", want: "node-exporter"},
		{pod: "web-0", want: "web"},
	}
	for _, tt := range tests {
		if got := ownerGuess(tt.pod); got != tt.want {
			t.Errorf("ownerGuess(%q) = %q, want %q", tt.pod, got, tt.want)
		}
	}
}

func TestPlan(t *testing.T) {
	pl := NewPlanner(loadConfig(t, `
snapshot:
  label_aliases:
    namespace: [destination_workload_namespace]
    deployment: [destination_workload]
`))
	tests := []struct {
		name   string
		labels map[string]string
		want   Plan
		why    string // substring of Why
	}{
		{
			name:   "crash looping pod",
			labels: map[string]string{"namespace": "shop", "pod": "api-7d9f8c6b5-x2b4z", "container": "api", "job": "kube-state-metrics", "instance": "10.244.1.17:8080"},
			want:   Plan{Cluster: "c1", Kind: TargetPod, Namespace: "shop", Name: "api-7d9f8c6b5-x2b4z", Container: "api", Key: "w:shop/api"},
			why:    "pod",
		},
		{
			name:   "replicas mismatch from kube-state-metrics",
			labels: map[string]string{"namespace": "shop", "deployment": "api", "pod": "kube-state-metrics-6c9d-x2b4z", "container": "kube-state-metrics"},
			want: Plan{
				Cluster: "c1", Reporter: &PodRef{"shop", "kube-state-metrics-6c9d-x2b4z", "kube-state-metrics"},
				Kind: TargetWorkload, Namespace: "shop", Name: "api", WorkloadKind: "Deployment", Key: "w:shop/api",
			},
			why: "deployment",
		},
		{
			name:   "node problem detector",
			labels: map[string]string{"node": "w3", "namespace": "monitoring", "pod": "npd-2rn5h", "container": "node-problem-detector"},
			want: Plan{
				Cluster: "c1", NodeName: "w3", NodeVia: "node", Reporter: &PodRef{"monitoring", "npd-2rn5h", "node-problem-detector"},
				Kind: TargetNone, Key: "n:w3",
			},
		},
		{
			name:   "node exporter",
			labels: map[string]string{"instance": "10.0.0.5:9100", "container": "node-exporter", "namespace": "monitoring", "pod": "ne-x1y2z"},
			want: Plan{
				Cluster: "c1", NodeIP: "10.0.0.5", NodeVia: "instance", Reporter: &PodRef{"monitoring", "ne-x1y2z", "node-exporter"},
				Kind: TargetNone, Key: "n:10.0.0.5",
			},
		},
		{
			name:   "etcd in system namespace",
			labels: map[string]string{"instance": "10.0.0.9:2379", "namespace": "kube-system"},
			want:   Plan{Cluster: "c1", NodeIP: "10.0.0.9", NodeVia: "instance", Kind: TargetNone, Key: "n:10.0.0.9"},
		},
		{
			name:   "ipv6 instance",
			labels: map[string]string{"instance": "[fd00::1]:9100"},
			want:   Plan{Cluster: "c1", NodeIP: "fd00::1", NodeVia: "instance", Kind: TargetNone, Key: "n:fd00::1"},
		},
		{
			name:   "hostname instance",
			labels: map[string]string{"instance": "w1.example:9100"},
			want:   Plan{Cluster: "c1", NodeName: "w1.example", NodeVia: "instance", Kind: TargetNone, Key: "n:w1.example"},
		},
		{
			name:   "kubernetes_io_hostname",
			labels: map[string]string{"kubernetes_io_hostname": "w2"},
			want:   Plan{Cluster: "c1", NodeName: "w2", NodeVia: "kubernetes_io_hostname", Kind: TargetNone, Key: "n:w2"},
		},
		{
			name:   "exported labels",
			labels: map[string]string{"namespace": "monitoring", "exported_namespace": "shop", "exported_pod": "web-0"},
			want:   Plan{Cluster: "c1", Kind: TargetPod, Namespace: "shop", Name: "web-0", Key: "w:shop/web"},
			why:    "exported_pod",
		},
		{
			name:   "app label",
			labels: map[string]string{"namespace": "shop", "app_kubernetes_io_name": "api"},
			want: Plan{
				Cluster: "c1", Kind: TargetSelector, Namespace: "shop",
				Selector: map[string]string{"app.kubernetes.io/name": "api"}, Key: "s:shop/app.kubernetes.io/name=api",
			},
			why: "app_kubernetes_io_name",
		},
		{
			name:   "service",
			labels: map[string]string{"namespace": "shop", "service": "api"},
			want:   Plan{Cluster: "c1", Kind: TargetService, Namespace: "shop", Name: "api", Key: "svc:shop/api"},
		},
		{
			name:   "job",
			labels: map[string]string{"namespace": "batch", "job_name": "nightly-29"},
			want:   Plan{Cluster: "c1", Kind: TargetWorkload, Namespace: "batch", Name: "nightly-29", WorkloadKind: "Job", Key: "w:batch/nightly-29"},
		},
		{
			name:   "hpa",
			labels: map[string]string{"namespace": "shop", "horizontalpodautoscaler": "api"},
			want:   Plan{Cluster: "c1", Kind: TargetWorkload, Namespace: "shop", Name: "api", WorkloadKind: "HorizontalPodAutoscaler", Key: "w:shop/api"},
		},
		{
			name:   "namespace only",
			labels: map[string]string{"namespace": "shop"},
			want:   Plan{Cluster: "c1", Kind: TargetNamespace, Namespace: "shop", Key: "ns:shop"},
		},
		{
			name:   "system namespace only",
			labels: map[string]string{"namespace": "kube-system"},
			want:   Plan{Cluster: "c1", Kind: TargetNone},
		},
		{
			name:   "gitops default policy",
			labels: map[string]string{"dest_server": "https://x", "namespace": "argocd", "pod": "argocd-application-controller-0"},
			want:   Plan{Cluster: "c1", Skip: "policy"},
		},
		{
			name: "ingress-nginx 5xx",
			labels: map[string]string{
				"namespace": "ingress-nginx", "pod": "ingress-nginx-controller-7c9f-x2b4z", "container": "controller",
				"exported_namespace": "shop", "exported_service": "api", "ingress": "api", "status": "503",
			},
			want: Plan{
				Cluster: "c1", Reporter: &PodRef{"ingress-nginx", "ingress-nginx-controller-7c9f-x2b4z", "controller"},
				Kind: TargetService, Namespace: "shop", Name: "api", Key: "svc:shop/api",
			},
		},
		{
			name: "ingress-nginx 5xx with the controller's app labels",
			labels: map[string]string{
				"namespace": "ingress-nginx", "pod": "ingress-nginx-controller-7c9f-x2b4z", "container": "controller",
				"app_kubernetes_io_name": "ingress-nginx", "app": "ingress-nginx",
				"exported_namespace": "shop", "exported_service": "api", "ingress": "api", "status": "503",
			},
			want: Plan{
				Cluster: "c1", Reporter: &PodRef{"ingress-nginx", "ingress-nginx-controller-7c9f-x2b4z", "controller"},
				Kind: TargetService, Namespace: "shop", Name: "api", Key: "svc:shop/api",
			},
		},
		{
			name: "reporter with exported app label",
			labels: map[string]string{
				"namespace": "monitoring", "pod": "kube-state-metrics-6c9d-x2b4z", "container": "kube-state-metrics",
				"app": "kube-state-metrics", "exported_namespace": "shop", "exported_app": "api",
			},
			want: Plan{
				Cluster: "c1", Reporter: &PodRef{"monitoring", "kube-state-metrics-6c9d-x2b4z", "kube-state-metrics"},
				Kind: TargetSelector, Namespace: "shop", Selector: map[string]string{"app": "api"}, Key: "s:shop/app=api",
			},
			why: "exported_app",
		},
		{
			name: "envoy gateway 5xx",
			labels: map[string]string{
				"namespace": "envoy-gateway-system", "pod": "envoy-default-eg-1a2b3c4d-7d9f8c6b5-x2b4z", "container": "envoy",
				"envoy_cluster_name": "httproute/shop/api/rule/1",
			},
			want: Plan{
				Cluster: "c1", Reporter: &PodRef{"envoy-gateway-system", "envoy-default-eg-1a2b3c4d-7d9f8c6b5-x2b4z", "envoy"},
				Kind: TargetRoute, Namespace: "shop", Name: "api", WorkloadKind: "HTTPRoute", RouteRule: 1, Key: "r:shop/HTTPRoute/api/1",
			},
			why: "envoy_cluster_name",
		},
		{
			name:   "app pod with envoy sidecar",
			labels: map[string]string{"namespace": "shop", "pod": "api-7d9f8c6b5-x2b4z", "container": "envoy"},
			want:   Plan{Cluster: "c1", Kind: TargetPod, Namespace: "shop", Name: "api-7d9f8c6b5-x2b4z", Container: "envoy", Key: "w:shop/api"},
		},
		{
			name:   "aliases",
			labels: map[string]string{"destination_workload_namespace": "shop", "destination_workload": "api"},
			want:   Plan{Cluster: "c1", Kind: TargetWorkload, Namespace: "shop", Name: "api", WorkloadKind: "Deployment", Key: "w:shop/api"},
		},
		{
			name:   "pod with node",
			labels: map[string]string{"namespace": "shop", "pod": "db-1", "node": "w1"},
			want:   Plan{Cluster: "c1", Kind: TargetPod, Namespace: "shop", Name: "db-1", NodeName: "w1", NodeVia: "node", Key: "w:shop/db"},
		},
		{
			name:   "exported namespace does not mix with original pod",
			labels: map[string]string{"namespace": "monitoring", "pod": "ksm-xxx", "exported_namespace": "shop", "exported_deployment": "api"},
			want:   Plan{Cluster: "c1", Kind: TargetWorkload, Namespace: "shop", Name: "api", WorkloadKind: "Deployment", Key: "w:shop/api"},
		},
		{
			name: "reporter service is not the target",
			labels: map[string]string{
				"namespace": "ingress-nginx", "pod": "ingress-nginx-controller-7c9f-x2b4z", "container": "controller",
				"service": "ingress-nginx-controller", "exported_namespace": "shop",
			},
			want: Plan{
				Cluster: "c1", Reporter: &PodRef{"ingress-nginx", "ingress-nginx-controller-7c9f-x2b4z", "controller"},
				Kind: TargetNamespace, Namespace: "shop", Key: "ns:shop",
			},
		},
		{
			name:   "nothing",
			labels: map[string]string{"alertname": "X"},
			want:   Plan{Cluster: "c1", Kind: TargetNone},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := pl.Plan(tt.labels, "c1")
			why := got.Why
			got.Why = ""
			if tt.want.Kind == "" && tt.want.Skip == "" {
				t.Fatal("bad test: Kind unset")
			}
			if diff := cmp.Diff(tt.want, got, ignoreExcluded); diff != "" {
				t.Errorf("Plan mismatch (-want +got):\n%s", diff)
			}
			if tt.why != "" && !strings.Contains(why, tt.why) {
				t.Errorf("Why = %q, want it to contain %q", why, tt.why)
			}
		})
	}
}

func TestPlanRejectsUntrustedTargets(t *testing.T) {
	off := NewPlanner(loadConfig(t, ""))
	on := NewPlanner(loadConfig(t, "snapshot: {overrides: true}\n"))
	tests := []struct {
		name     string
		pl       *Planner
		cluster  string
		labels   map[string]string
		wantSkip string // prefix
		want     Plan   // compared when wantSkip is empty
	}{
		{name: "excluded namespace", pl: off, cluster: "c1", labels: map[string]string{"namespace": "vault", "pod": "p"}, wantSkip: "excluded namespace"},
		{name: "bad namespace", pl: off, cluster: "c1", labels: map[string]string{"namespace": "Bad_NS", "pod": "p"}, wantSkip: "invalid label namespace"},
		{name: "bad pod", pl: off, cluster: "c1", labels: map[string]string{"namespace": "shop", "pod": "a/../b"}, wantSkip: "invalid label pod"},
		{name: "bad selector value", pl: off, cluster: "c1", labels: map[string]string{"namespace": "shop", "app": "a b"}, wantSkip: "invalid label app"},
		{name: "bad route", pl: off, cluster: "c1", labels: map[string]string{"envoy_cluster_name": "httproute/Bad_NS/api/rule/1"}, wantSkip: "invalid label envoy_cluster_name"},
		{name: "no kubernetes", pl: off, cluster: "nok8s", labels: map[string]string{"namespace": "shop", "pod": "p"}, wantSkip: "no Kubernetes access configured"},
		{name: "unknown cluster", pl: off, cluster: "zz", labels: map[string]string{"namespace": "shop", "pod": "p"}, wantSkip: "no Kubernetes access configured"},
		{
			name: "overrides off", pl: off, cluster: "c1",
			labels: map[string]string{"alertdesk_namespace": "other", "alertdesk_selector": "app=x", "alertdesk_cluster": "c2", "namespace": "shop", "pod": "p"},
			want:   Plan{Cluster: "c1", Kind: TargetPod, Namespace: "shop", Name: "p", Key: "w:shop/p"},
		},
		{
			name: "overrides unknown cluster", pl: on, cluster: "c1",
			labels: map[string]string{"alertdesk_cluster": "unknown", "namespace": "shop", "pod": "p"},
			want:   Plan{Cluster: "c1", Kind: TargetPod, Namespace: "shop", Name: "p", Key: "w:shop/p"},
		},
		{
			name: "overrides known cluster", pl: on, cluster: "c1",
			labels: map[string]string{"alertdesk_cluster": "c2", "namespace": "shop", "pod": "p"},
			want:   Plan{Cluster: "c2", Kind: TargetPod, Namespace: "shop", Name: "p", Key: "w:shop/p"},
		},
		{
			name: "overrides selector", pl: on, cluster: "c1",
			labels: map[string]string{"alertdesk_namespace": "other", "alertdesk_selector": "app=x,tier=web"},
			want: Plan{
				Cluster: "c1", Kind: TargetSelector, Namespace: "other",
				Selector: map[string]string{"app": "x", "tier": "web"}, Key: "s:other/app=x,tier=web",
			},
		},
		{name: "overrides bad selector", pl: on, cluster: "c1", labels: map[string]string{"alertdesk_namespace": "other", "alertdesk_selector": "app"}, wantSkip: "invalid label alertdesk_selector"},
		{name: "overrides excluded namespace", pl: on, cluster: "c1", labels: map[string]string{"alertdesk_namespace": "vault", "alertdesk_selector": "app=x"}, wantSkip: "excluded namespace"},
		{
			name: "reporter in excluded namespace", pl: off, cluster: "c1",
			labels: map[string]string{"namespace": "vault", "pod": "vault-0", "container": "node-problem-detector"},
			want:   Plan{Cluster: "c1", Kind: TargetNone},
		},
		{
			name: "reporter in bad namespace", pl: off, cluster: "c1",
			labels: map[string]string{"namespace": "Bad_NS", "pod": "p", "container": "node-problem-detector"},
			want:   Plan{Cluster: "c1", Kind: TargetNone},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.pl.Plan(tt.labels, tt.cluster)
			if tt.wantSkip != "" {
				if !strings.HasPrefix(got.Skip, tt.wantSkip) {
					t.Errorf("Skip = %q, want prefix %q", got.Skip, tt.wantSkip)
				}
				if got.Kind != "" && got.Kind != TargetNone {
					t.Errorf("Kind = %q, want none on skip", got.Kind)
				}
				return
			}
			got.Why = ""
			if diff := cmp.Diff(tt.want, got, ignoreExcluded); diff != "" {
				t.Errorf("Plan mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestPlanStormSharesKey(t *testing.T) {
	pl := NewPlanner(loadConfig(t, ""))
	var keys []string
	for _, l := range []map[string]string{
		{"namespace": "shop", "pod": "api-7d9f8c6b5-x2b4z", "instance": "10.1.2.3:8080"},
		{"namespace": "shop", "pod": "api-7d9f8c6b5-q5bcd", "instance": "10.1.2.4:8080"},
		{"namespace": "shop", "pod": "api-7d9f8c6b5-z4cdf", "instance": "10.1.2.5:8080", "node": "w1"},
	} {
		p := pl.Plan(l, "c1")
		if p.NodeIP != "" {
			t.Errorf("NodeIP = %q for a pod target, want empty", p.NodeIP)
		}
		keys = append(keys, p.Key)
	}
	for _, k := range keys {
		if k != "w:shop/api" {
			t.Errorf("Key = %q, want w:shop/api", k)
		}
	}
}

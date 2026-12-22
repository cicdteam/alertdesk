// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package snapshot

import (
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/cicdteam/alertdesk/internal/kube"
)

func TestSummarize(t *testing.T) {
	t1 := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Hour)
	running := []kube.Container{{Name: "api", Ready: true}}
	tests := []struct {
		name string
		doc  Document
		want Summary
	}{
		{
			name: "problem pods",
			doc: Document{Pods: Part[PodsView]{Status: PartOK, Data: PodsView{Total: 2, Pods: []PodView{
				{Problem: true, Pod: kube.Pod{Name: "api-1", Containers: []kube.Container{{
					Name: "api", RestartCount: 1, Limits: map[string]string{"memory": "256Mi"},
					LastTerminated: &kube.Terminated{Reason: "Error", ExitCode: 1, FinishedAt: t1},
				}}}},
				{Problem: true, Pod: kube.Pod{Name: "api-2", Containers: []kube.Container{{
					Name: "api", RestartCount: 3, Limits: map[string]string{"memory": "512Mi"},
					LastTerminated: &kube.Terminated{Reason: "OOMKilled", ExitCode: 137, FinishedAt: t2},
				}}}},
			}}}},
			want: Summary{
				Pods: 2, Restarts: 4, Reasons: map[string]int{"OOMKilled": 1, "Error": 1},
				ExitCode: new(int32(137)), Limit: "512Mi",
			},
		},
		{
			name: "deployment",
			doc:  Document{Owner: Part[OwnerView]{Status: PartOK, Data: OwnerView{Workload: kube.Workload{Kind: "Deployment", Name: "api"}}}},
			want: Summary{Deployment: "api"},
		},
		{
			name: "another workload is no deployment",
			doc:  Document{Owner: Part[OwnerView]{Status: PartOK, Data: OwnerView{Workload: kube.Workload{Kind: "StatefulSet", Name: "db"}}}},
			want: Summary{},
		},
		{
			name: "image pull wait",
			doc: Document{Pods: Part[PodsView]{Status: PartOK, Data: PodsView{Total: 1, Pods: []PodView{
				{Problem: true, Pod: kube.Pod{Name: "api-1", Containers: []kube.Container{
					{Name: "init", State: "waiting"},
					{
						Name: "api", Image: "busybox:0.0.0-does-not-exist",
						State: "waiting", StateReason: "ImagePullBackOff",
					},
					{Name: "sidecar", Image: "envoy:1", State: "waiting", StateReason: "ErrImagePull"},
				}}},
			}}}},
			want: Summary{Pods: 1, Waiting: &Waiting{Reason: "ImagePullBackOff", Image: "busybox:0.0.0-does-not-exist"}},
		},
		{
			name: "crash loop is not a wait",
			doc: Document{Pods: Part[PodsView]{Status: PartOK, Data: PodsView{Total: 1, Pods: []PodView{
				{Problem: true, Pod: kube.Pod{Name: "api-1", Containers: []kube.Container{{
					Name: "api", Image: "app:1.43", RestartCount: 2, State: "waiting", StateReason: "CrashLoopBackOff",
				}}}},
			}}}},
			want: Summary{Pods: 1, Restarts: 2},
		},
		{
			name: "rollout",
			doc: Document{Owner: Part[OwnerView]{Status: PartOK, Data: OwnerView{Revisions: []kube.Revision{
				{Created: t2, Images: []string{"app:1.43"}},
				{Created: t1, Images: []string{"app:1.42"}},
			}}}},
			want: Summary{RolloutAt: t2, Images: []string{"app:1.42", "app:1.43"}},
		},
		{
			name: "rollout without an image change",
			doc: Document{Owner: Part[OwnerView]{Status: PartOK, Data: OwnerView{Revisions: []kube.Revision{
				{Created: t2, Images: []string{"app:1.43"}},
				{Created: t1, Images: []string{"app:1.43"}},
			}}}},
			want: Summary{RolloutAt: t2},
		},
		{
			name: "rollback to a revision made before the last one",
			doc: Document{Owner: Part[OwnerView]{Status: PartOK, Data: OwnerView{Revisions: []kube.Revision{
				{Revision: 3, Created: t1, Images: []string{"app:1.42"}},
				{Revision: 2, Created: t2, Images: []string{"app:1.43"}},
			}}}},
			want: Summary{Images: []string{"app:1.43", "app:1.42"}},
		},
		{
			name: "service without ready endpoints",
			doc: Document{Services: Part[[]ServiceView]{Status: PartOK, Data: []ServiceView{
				{Namespace: "shop", Name: "api", Endpoints: kube.Endpoints{NotReady: 2, Terminating: 1}},
				{Namespace: "shop", Name: "api-admin", Endpoints: kube.Endpoints{Ready: 1}},
			}}},
			want: Summary{Endpoints: &Ready{Ready: 0, Total: 3}},
		},
		{
			name: "node conditions",
			doc: Document{
				Target: TargetView{Kind: string(TargetNone), Node: "worker-3"},
				Node: Part[NodeView]{Status: PartOK, Data: NodeView{Node: kube.Node{Name: "worker-3", Conditions: []kube.Condition{
					{Type: "Ready", Status: "True"},
					{Type: "NetworkUnavailable", Status: "True"},
					{Type: "MemoryPressure", Status: "False"},
				}}}},
			},
			want: Summary{NodeConditions: []string{"NetworkUnavailable"}},
		},
		{
			name: "node not ready",
			doc: Document{Node: Part[NodeView]{Status: PartOK, Data: NodeView{Node: kube.Node{Name: "worker-3", Conditions: []kube.Condition{
				{Type: "Ready", Status: "Unknown"},
			}}}}},
			want: Summary{NodeConditions: []string{"Ready"}},
		},
		{
			name: "no target",
			doc: Document{
				Target: TargetView{Kind: string(TargetPod), NoTarget: "no access"},
				Pods:   Part[PodsView]{Status: PartForbidden},
			},
			want: Summary{NoTarget: "no access"},
		},
		{
			name: "healthy pods and no revisions",
			doc: Document{
				Pods: Part[PodsView]{Status: PartOK, Data: PodsView{Total: 2, Pods: []PodView{
					{Pod: kube.Pod{Name: "api-1", Containers: running}},
					{Pod: kube.Pod{Name: "api-2", Containers: running}},
				}}},
				Owner: Part[OwnerView]{Status: PartOK, Data: OwnerView{Workload: kube.Workload{Kind: "Deployment", Name: "api"}}},
			},
			want: Summary{Pods: 2, Deployment: "api"},
		},
		{
			name: "pod list cut by the API server",
			doc: Document{Pods: Part[PodsView]{Status: PartOK, Data: PodsView{Total: 500, More: true, Pods: []PodView{
				{Pod: kube.Pod{Name: "api-1", Containers: running}},
			}}}},
			want: Summary{Pods: 500, MorePods: true},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if diff := cmp.Diff(tt.want, Summarize(tt.doc)); diff != "" {
				t.Errorf("Summarize() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

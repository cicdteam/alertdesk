// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package snapshot

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/cicdteam/alertdesk/internal/kube"
)

const (
	eventWindow = time.Hour // older events are dropped
	maxRevs     = 5
)

// EventGroup is the events of one object and reason, or of a noisy reason
// across all objects.
type EventGroup struct {
	Object  string    `json:"object"` // "Pod/api-x2abc"; "*" for a collapsed noisy reason
	Type    string    `json:"type"`
	Reason  string    `json:"reason"`
	Message string    `json:"message,omitempty"` // of the latest event in the group
	Count   int32     `json:"count"`
	First   time.Time `json:"first,omitzero"`
	Last    time.Time `json:"last,omitzero"`
	Noisy   bool      `json:"noisy,omitempty"`
}

// OwnerView is the workload and its rollout history.
type OwnerView struct {
	Workload  kube.Workload   `json:"workload"`
	Revisions []kube.Revision `json:"revisions,omitempty"` // newest first, at most 5
	OldestPod time.Time       `json:"oldest_pod,omitzero"`
	NewestPod time.Time       `json:"newest_pod,omitzero"`
}

// groupEvents drops events older than since and groups the rest by object and
// reason; noisy reasons collapse into one group per reason. Warnings come
// first, then the rarer, then the newer.
func groupEvents(evs []kube.Event, since time.Time, noisy map[string]bool) []EventGroup {
	type key struct{ object, reason string }
	idx := map[key]int{}
	var out []EventGroup
	for _, e := range evs {
		if !e.Last.IsZero() && e.Last.Before(since) {
			continue
		}
		obj, n, c := e.Object, noisy[e.Reason], max(e.Count, 1)
		if n {
			obj = "*"
		}
		i, ok := idx[key{obj, e.Reason}]
		if !ok {
			idx[key{obj, e.Reason}] = len(out)
			out = append(out, EventGroup{Object: obj, Type: e.Type, Reason: e.Reason, Message: e.Message, Count: c, First: e.First, Last: e.Last, Noisy: n})
			continue
		}
		g := &out[i]
		g.Count += c
		if g.First.IsZero() || (!e.First.IsZero() && e.First.Before(g.First)) {
			g.First = e.First
		}
		if e.Last.After(g.Last) {
			g.Last, g.Message, g.Type = e.Last, e.Message, e.Type
		}
	}
	slices.SortStableFunc(out, func(a, b EventGroup) int {
		return cmp.Or(
			cmp.Compare(b2i(b.Type == "Warning"), b2i(a.Type == "Warning")),
			cmp.Compare(a.Count, b.Count),
			b.Last.Compare(a.Last),
			cmp.Compare(a.Reason, b.Reason),
			cmp.Compare(a.Object, b.Object),
		)
	})
	return out
}

// detailPods are the pods that get events and logs: the focus pod, then
// problem pods, at most n.
func detailPods(t Target, n int, now time.Time) []kube.Pod {
	var out []kube.Pod
	if i := slices.IndexFunc(t.Pods, func(p kube.Pod) bool { return p.Name == t.Focus }); t.Focus != "" && i >= 0 {
		out = append(out, t.Pods[i])
	}
	for _, p := range t.Pods {
		if p.Name != t.Focus && problem(p, now) {
			out = append(out, p)
		}
	}
	if len(out) > n {
		out = out[:max(n, 0)]
	}
	return out
}

// ownerPart reads the rollout history of the target workload.
func ownerPart(ctx context.Context, k Kube, t Target) Part[OwnerView] {
	w := t.Workload
	if w == nil {
		return Part[OwnerView]{Status: PartSkipped}
	}
	revs, err := k.Revisions(ctx, *w)
	if err != nil {
		p := partFail[OwnerView](err)
		p.Data.Workload = *w
		return p
	}
	slices.SortStableFunc(revs, func(a, b kube.Revision) int { return cmp.Compare(b.Revision, a.Revision) })
	v := OwnerView{Workload: *w, Revisions: revs[:min(len(revs), maxRevs)]}
	for _, p := range t.Pods {
		if p.Created.IsZero() {
			continue
		}
		if v.OldestPod.IsZero() || p.Created.Before(v.OldestPod) {
			v.OldestPod = p.Created
		}
		if p.Created.After(v.NewestPod) {
			v.NewestPod = p.Created
		}
	}
	return Part[OwnerView]{Status: PartOK, Data: v}
}

// eventsPart reads the events of the objects eventQueries names, each by one
// field-selector call.
func eventsPart(ctx context.Context, k Kube, t Target, nodeTarget bool, owner Part[OwnerView], lim Limits, now time.Time) Part[[]EventGroup] {
	qs := eventQueries(t, nodeTarget, owner, lim, now)
	if len(qs) == 0 {
		return Part[[]EventGroup]{Status: PartSkipped}
	}
	var out Part[[]EventGroup]
	var all []kube.Event
	for _, q := range qs {
		evs, err := k.Events(ctx, q)
		if err != nil {
			if out.Status == "" {
				f := partFail[[]EventGroup](err)
				out.Status, out.Error = f.Status, f.Error
			}
			if fatal(err) {
				break
			}
			continue
		}
		all = append(all, evs...)
	}
	out.Data = groupEvents(all, now.Add(-eventWindow), lim.NoisyReasons)
	if out.Status == "" {
		out.Status = PartOK
	}
	return out
}

// eventQueries names at most 4 objects: the first detail pod, the workload,
// the newest ReplicaSet of a Deployment, and the node when it is the target.
// Events have no watch cache, so each query reads the namespace's events
// from etcd; sibling pods carry the same reasons and are not queried. Node
// events live in namespace default, where the field selector cannot use an
// index and the API server reads every node's events, so other targets skip
// them.
func eventQueries(t Target, nodeTarget bool, owner Part[OwnerView], lim Limits, now time.Time) []kube.EventQuery {
	var qs []kube.EventQuery
	for _, p := range detailPods(t, min(lim.DetailPods, 1), now) {
		if p.UID != "" {
			qs = append(qs, kube.EventQuery{Namespace: p.Namespace, UID: p.UID})
		}
	}
	if w := t.Workload; w != nil {
		if w.UID != "" {
			qs = append(qs, kube.EventQuery{Namespace: w.Namespace, UID: w.UID})
		}
		if revs := owner.Data.Revisions; w.Kind == "Deployment" && len(revs) > 0 && revs[0].UID != "" {
			qs = append(qs, kube.EventQuery{Namespace: w.Namespace, UID: revs[0].UID})
		}
	}
	if t.Node != "" && nodeTarget {
		// kubelet and node-problem-detector write the node name into uid, so a node is found by kind and name.
		qs = append(qs, kube.EventQuery{Namespace: "default", Kind: "Node", Name: t.Node})
	}
	return qs
}

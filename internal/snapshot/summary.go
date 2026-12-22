// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package snapshot

import (
	"slices"
	"time"
)

// Summary is the one-line hint of a snapshot that lists show without opening
// the document. It holds facts, not phrasing: "deployed 7 min before" is the
// reader's job, since alerts that share a snapshot started at different times.
type Summary struct {
	Pods           int            `json:"pods,omitempty"`      // found, before the cut to the listed pods
	MorePods       bool           `json:"more_pods,omitempty"` // the API server had more than Pods: the rest went unseen
	Restarts       int            `json:"restarts,omitempty"`  // of the listed pods only
	Reasons        map[string]int `json:"reasons,omitempty"`   // last terminated reason -> containers, of the listed pods only
	ExitCode       *int32         `json:"exit_code,omitempty"` // of the most recent termination
	Limit          string         `json:"limit,omitempty"`     // memory limit of the container behind ExitCode
	Waiting        *Waiting       `json:"waiting,omitempty"`   // first container of the listed pods that waits to start
	RolloutAt      time.Time      `json:"rollout_at,omitzero"` // newest revision's creation; zero when unknown, as after a rollback
	Images         []string       `json:"images,omitempty"`    // previous then newest revision's first image, when they differ
	Endpoints      *Ready         `json:"endpoints,omitempty"` // first service of the target
	NodeConditions []string       `json:"node_conditions,omitempty"`
	NoTarget       string         `json:"no_target,omitempty"`
	Deployment     string         `json:"deployment,omitempty"` // that owns the pods
}

// Waiting is why a container has not started: an image it cannot pull, a
// volume it cannot mount. A crash loop is not one: the restarts tell it.
type Waiting struct {
	Reason string `json:"reason"`
	Image  string `json:"image,omitempty"`
}

// Ready counts the ready endpoints of a service among all of them.
type Ready struct {
	Ready int `json:"ready"`
	Total int `json:"total"`
}

// Summarize digests d into its hint.
func Summarize(d Document) Summary {
	s := Summary{Pods: d.Pods.Data.Total, MorePods: d.Pods.Data.More, NoTarget: d.Target.NoTarget}
	s.addPods(d.Pods.Data.Pods)
	if w := d.Owner.Data.Workload; w.Kind == "Deployment" {
		s.Deployment = w.Name
	}
	if revs := d.Owner.Data.Revisions; len(revs) > 0 {
		// A rollback puts an old revision on top again: it was made before
		// the one it replaced, and when it rolled out is not known.
		if len(revs) == 1 || !revs[1].Created.After(revs[0].Created) {
			s.RolloutAt = revs[0].Created
		}
		if len(revs) > 1 && len(revs[0].Images) > 0 && len(revs[1].Images) > 0 && revs[0].Images[0] != revs[1].Images[0] {
			s.Images = []string{revs[1].Images[0], revs[0].Images[0]}
		}
	}
	// A service that was not read has no endpoint counts to tell.
	if i := slices.IndexFunc(d.Services.Data, func(v ServiceView) bool { return v.Reason == "" }); i >= 0 {
		e := d.Services.Data[i].Endpoints
		s.Endpoints = &Ready{Ready: e.Ready, Total: e.Ready + e.NotReady + e.Terminating}
	}
	for _, c := range d.Node.Data.Node.Conditions {
		// Ready is bad unless True; any other condition is bad when True.
		if (c.Type == "Ready") != (c.Status == "True") {
			s.NodeConditions = append(s.NodeConditions, c.Type)
		}
	}
	return s
}

// addPods adds the restarts and last terminations of pods to s; ExitCode and
// Limit come from the most recent termination, Waiting from the first
// container that waits.
func (s *Summary) addPods(pods []PodView) {
	var lastAt time.Time
	for _, p := range pods {
		for _, c := range p.Containers {
			s.Restarts += int(c.RestartCount)
			if s.Waiting == nil && c.State == "waiting" && c.StateReason != "" && c.StateReason != "CrashLoopBackOff" {
				s.Waiting = &Waiting{Reason: c.StateReason, Image: c.Image}
			}
			t := c.LastTerminated
			if t == nil {
				continue
			}
			if t.Reason != "" {
				if s.Reasons == nil {
					s.Reasons = map[string]int{}
				}
				s.Reasons[t.Reason]++
			}
			if s.ExitCode == nil || t.FinishedAt.After(lastAt) {
				s.ExitCode, s.Limit, lastAt = new(t.ExitCode), c.Limits["memory"], t.FinishedAt
			}
		}
	}
}

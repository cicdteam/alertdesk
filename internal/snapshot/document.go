// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package snapshot

import (
	"time"

	"github.com/cicdteam/alertdesk/internal/kube"
	"github.com/cicdteam/alertdesk/internal/store"
)

// PartStatus says how collecting one part of the document went.
type PartStatus string

// Part statuses.
const (
	PartOK        PartStatus = "ok"
	PartError     PartStatus = "error"
	PartForbidden PartStatus = "forbidden"
	PartNotFound  PartStatus = "not_found"
	PartBudget    PartStatus = "budget"
	PartSkipped   PartStatus = "skipped"
)

// Part is one section of the document. A section that could not be read says
// why; it is never silently empty.
type Part[T any] struct {
	Status PartStatus `json:"status"`
	Error  string     `json:"error,omitempty"`
	Data   T          `json:"data,omitzero"`
}

// Document is the stored snapshot, JSON version 1.
type Document struct {
	Version      int                 `json:"version"`
	TakenAt      time.Time           `json:"taken_at"`
	AfterResolve bool                `json:"after_resolve"`
	Target       TargetView          `json:"target"`
	Pods         Part[PodsView]      `json:"pods"`
	Node         Part[NodeView]      `json:"node"`
	Services     Part[[]ServiceView] `json:"services"`
	Events       Part[[]EventGroup]  `json:"events"`
	Owner        Part[OwnerView]     `json:"owner"`
	Logs         Part[[]LogView]     `json:"logs"`
}

// TargetView is what the snapshot looked at.
type TargetView struct {
	Kind            string        `json:"kind"`
	Namespace       string        `json:"namespace,omitempty"`
	Name            string        `json:"name,omitempty"`
	WorkloadKind    string        `json:"workload_kind,omitempty"`
	RouteRule       *int          `json:"route_rule,omitempty"`
	Container       string        `json:"container,omitempty"`
	Why             string        `json:"why,omitempty"`
	NoTarget        string        `json:"no_target,omitempty"`
	Node            string        `json:"node,omitempty"`
	NodeVia         string        `json:"node_via,omitempty"`
	Focus           string        `json:"focus,omitempty"`
	OriginalPodGone bool          `json:"original_pod_gone,omitempty"`
	Reporter        *ReporterView `json:"reporter,omitempty"`
}

// ReporterView is the pod that reported the alert.
type ReporterView struct {
	Namespace string `json:"namespace"`
	Pod       string `json:"pod"`
	Container string `json:"container,omitempty"`
	Node      string `json:"node,omitempty"`
	Ready     bool   `json:"ready"`
	Restarts  int32  `json:"restarts"`
}

// ServiceView is the endpoint summary of one service.
type ServiceView struct {
	Namespace string         `json:"namespace"`
	Name      string         `json:"name"`
	Endpoints kube.Endpoints `json:"endpoints"`
	Reason    string         `json:"reason,omitempty"` // set when the service was not read
}

// PodsView lists the considered pods; Total counts those found before the cut.
// More reports that the API server had further pods than it listed, so Total
// is a lower bound.
type PodsView struct {
	Total int       `json:"total"`
	More  bool      `json:"more,omitempty"`
	Pods  []PodView `json:"pods"`
}

// PodView is a pod with the problem mark.
type PodView struct {
	kube.Pod
	Problem bool `json:"problem"`
}

// Death is a container termination.
type Death struct {
	Namespace  string    `json:"namespace"`
	Pod        string    `json:"pod"`
	Container  string    `json:"container"`
	Reason     string    `json:"reason"`
	ExitCode   int32     `json:"exit_code"`
	FinishedAt time.Time `json:"finished_at"`
}

// NodeView is the node and what happened on it around the alert.
type NodeView struct {
	Node          kube.Node `json:"node"`
	NotReadyPods  int       `json:"not_ready_pods"`
	DiedNearStart []Death   `json:"died_near_start"` // terminated within +-5m of the alert's startsAt, OOMKilled first
}

// Limits bound one snapshot.
type Limits struct {
	Budget, MaxPods, DetailPods int
	LogLines, LogBytes          int64
	NoisyReasons                map[string]bool
	ReporterLogs                map[string]bool // container names
}

// Result is a collected snapshot.
type Result struct {
	Doc    Document
	Status store.SnapshotStatus // ok | partial | failed | no_target
	App    string

	// Unavailable is set when any call answered kube.ErrUnavailable, even
	// though the document was still built.
	Unavailable bool

	// Unauthorized is set when any call answered kube.ErrUnauthorized.
	Unauthorized bool
}

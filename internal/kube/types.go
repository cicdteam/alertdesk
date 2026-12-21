// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package kube

import "time"

// OwnerRef is the controller owner of an object.
type OwnerRef struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// Pod holds the explicitly copied fields of a pod. Env, args, commands and
// volumes never appear here.
type Pod struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	UID       string `json:"uid,omitempty"`
	Node      string `json:"node,omitempty"`
	Phase     string `json:"phase,omitempty"`
	IP        string `json:"ip,omitempty"`

	HostNetwork bool              `json:"host_network,omitempty"`
	Created     time.Time         `json:"created,omitzero"`
	Owner       OwnerRef          `json:"owner,omitzero"` // controller owner
	Labels      map[string]string `json:"labels,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty"`
	Conditions  []Condition       `json:"conditions,omitempty"`
	Containers  []Container       `json:"containers,omitempty"` // init containers excluded
}

// Container is the status and resources of one pod container.
type Container struct {
	Name           string            `json:"name"`
	Image          string            `json:"image,omitempty"`
	Ready          bool              `json:"ready"`
	RestartCount   int32             `json:"restart_count"`
	State          string            `json:"state,omitempty"` // running | waiting | terminated
	StateReason    string            `json:"state_reason,omitempty"`
	StateMessage   string            `json:"state_message,omitempty"`
	LastTerminated *Terminated       `json:"last_terminated,omitempty"`
	Requests       map[string]string `json:"requests,omitempty"` // cpu, memory as Quantity.String()
	Limits         map[string]string `json:"limits,omitempty"`
}

// Terminated is the last terminated state of a container.
type Terminated struct {
	Reason     string    `json:"reason,omitempty"`
	ExitCode   int32     `json:"exit_code"`
	StartedAt  time.Time `json:"started_at,omitzero"`
	FinishedAt time.Time `json:"finished_at,omitzero"`
}

// Condition is a pod or node condition.
type Condition struct {
	Type    string `json:"type"`
	Status  string `json:"status"`
	Reason  string `json:"reason,omitempty"`
	Message string `json:"message,omitempty"`

	LastTransition time.Time `json:"last_transition,omitzero"`
}

// Node holds the explicitly copied fields of a node.
type Node struct {
	Name          string      `json:"name"`
	UID           string      `json:"uid,omitempty"`
	Unschedulable bool        `json:"unschedulable,omitempty"`
	Taints        []string    `json:"taints,omitempty"` // "key=value:Effect"
	InternalIPs   []string    `json:"internal_ips,omitempty"`
	Conditions    []Condition `json:"conditions,omitempty"`
}

// Event is a Kubernetes event.
type Event struct {
	Object  string    `json:"object,omitempty"` // "Pod/name"
	Type    string    `json:"type"`
	Reason  string    `json:"reason"`
	Message string    `json:"message,omitempty"`
	Count   int32     `json:"count"`
	First   time.Time `json:"first,omitzero"`
	Last    time.Time `json:"last,omitzero"` // series.lastObservedTime, else lastTimestamp, else eventTime
}

// Workload is a controller object or a HorizontalPodAutoscaler.
type Workload struct {
	Kind               string            `json:"kind"`
	Namespace          string            `json:"namespace"`
	Name               string            `json:"name"`
	UID                string            `json:"uid,omitempty"`
	Generation         int64             `json:"generation"`
	ObservedGeneration int64             `json:"observed_generation"`
	Replicas           int32             `json:"replicas"`
	ReadyReplicas      int32             `json:"ready_replicas"`
	Selector           map[string]string `json:"selector,omitempty"` // matchLabels only; matchExpressions -> empty map
	Created            time.Time         `json:"created,omitzero"`
	Owner              OwnerRef          `json:"owner,omitzero"`
	Labels             map[string]string `json:"labels,omitempty"` // app keys and Keys only
	Annotations        map[string]string `json:"annotations,omitempty"`
	ScaleTarget        OwnerRef          `json:"scale_target,omitzero"` // HorizontalPodAutoscaler only
}

// Endpoints summarizes the EndpointSlices of one service.
type Endpoints struct {
	Ready        int      `json:"ready"`
	NotReady     int      `json:"not_ready"`
	Terminating  int      `json:"terminating"`
	NotReadyPods []string `json:"not_ready_pods,omitempty"` // targetRef names, at most 10
}

// BackendRef is one backendRef of a route rule.
type BackendRef struct {
	Kind, Namespace, Name string // Kind "" means Service; Namespace "" means the route's
	Port                  int32
}

// Route is a Gateway API HTTPRoute or GRPCRoute.
type Route struct {
	Kind, Namespace, Name string
	Rules                 [][]BackendRef // backendRefs per rule, in spec order
}

// Revision is a ReplicaSet or ControllerRevision of a workload.
type Revision struct {
	Name     string    `json:"name"`
	UID      string    `json:"uid,omitempty"` // ReplicaSet only, for its events
	Revision int64     `json:"revision"`      // deployment.kubernetes.io/revision or ControllerRevision.Revision
	Created  time.Time `json:"created,omitzero"`
	Images   []string  `json:"images,omitempty"`
	Replicas int32     `json:"replicas"`
}

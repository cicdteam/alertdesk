// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package snapshot

import (
	"context"
	"errors"
	"sync/atomic"

	"github.com/cicdteam/alertdesk/internal/kube"
)

// Kube is what snapshots need from a cluster; *kube.Client implements it.
type Kube interface {
	Pod(ctx context.Context, ns, name string) (kube.Pod, error)
	Pods(ctx context.Context, ns string, selector map[string]string) ([]kube.Pod, bool, error)
	PodsOnNode(ctx context.Context, node string) ([]kube.Pod, error)
	PodsByIP(ctx context.Context, ip string) ([]kube.Pod, error)
	FirstPods(ctx context.Context, ns string, n int64) ([]kube.Pod, bool, error)
	Node(ctx context.Context, name string) (kube.Node, error)
	Events(ctx context.Context, q kube.EventQuery) ([]kube.Event, error)
	Workload(ctx context.Context, kind, ns, name string) (kube.Workload, error)
	Revisions(ctx context.Context, w kube.Workload) ([]kube.Revision, error)
	Service(ctx context.Context, ns, name string) (map[string]string, error)
	Log(ctx context.Context, ns, pod, container string, o kube.LogOptions) (string, error)
	Endpoints(ctx context.Context, ns, service string) (kube.Endpoints, error)
	Route(ctx context.Context, kind, ns, name string) (kube.Route, error)
}

var _ Kube = (*kube.Client)(nil)

// ServiceRef names a Service.
type ServiceRef struct {
	Namespace, Name string
	Reason          string // non-empty: not read, and why
}

// ErrBudget is returned when a snapshot has spent its Kubernetes requests.
var ErrBudget = errors.New("request budget exhausted")

// WithBudget wraps k so that each call spends one request out of n. When the
// budget is spent, calls return ErrBudget without reaching k. It is safe for
// concurrent use.
func WithBudget(k Kube, n int) Kube {
	return newBudgetKube(k, n)
}

func newBudgetKube(k Kube, n int) *budgetKube {
	b := &budgetKube{k: k}
	b.left.Store(int64(n))
	return b
}

// note remembers that the cluster answered kube.ErrUnavailable or
// kube.ErrUnauthorized.
func (b *budgetKube) note(err error) {
	switch {
	case errors.Is(err, kube.ErrUnavailable):
		b.unavailable.Store(true)
	case errors.Is(err, kube.ErrUnauthorized):
		b.unauthorized.Store(true)
	}
}

type budgetKube struct {
	k    Kube
	left atomic.Int64

	// Set once any call returned kube.ErrUnavailable, other than Log and
	// Events, or kube.ErrUnauthorized, other than Log.
	unavailable, unauthorized atomic.Bool
}

func (b *budgetKube) spend() error {
	if b.left.Add(-1) < 0 {
		return ErrBudget
	}
	return nil
}

func (b *budgetKube) Pod(ctx context.Context, ns, name string) (kube.Pod, error) {
	if err := b.spend(); err != nil {
		return kube.Pod{}, err
	}
	v, err := b.k.Pod(ctx, ns, name)
	b.note(err)
	return v, err
}

func (b *budgetKube) Pods(ctx context.Context, ns string, selector map[string]string) ([]kube.Pod, bool, error) {
	if err := b.spend(); err != nil {
		return nil, false, err
	}
	v, more, err := b.k.Pods(ctx, ns, selector)
	b.note(err)
	return v, more, err
}

func (b *budgetKube) PodsOnNode(ctx context.Context, node string) ([]kube.Pod, error) {
	if err := b.spend(); err != nil {
		return nil, err
	}
	v, err := b.k.PodsOnNode(ctx, node)
	b.note(err)
	return v, err
}

func (b *budgetKube) PodsByIP(ctx context.Context, ip string) ([]kube.Pod, error) {
	if err := b.spend(); err != nil {
		return nil, err
	}
	v, err := b.k.PodsByIP(ctx, ip)
	b.note(err)
	return v, err
}

func (b *budgetKube) FirstPods(ctx context.Context, ns string, n int64) ([]kube.Pod, bool, error) {
	if err := b.spend(); err != nil {
		return nil, false, err
	}
	v, more, err := b.k.FirstPods(ctx, ns, n)
	b.note(err)
	return v, more, err
}

func (b *budgetKube) Node(ctx context.Context, name string) (kube.Node, error) {
	if err := b.spend(); err != nil {
		return kube.Node{}, err
	}
	v, err := b.k.Node(ctx, name)
	b.note(err)
	return v, err
}

func (b *budgetKube) Events(ctx context.Context, q kube.EventQuery) ([]kube.Event, error) {
	if err := b.spend(); err != nil {
		return nil, err
	}
	v, err := b.k.Events(ctx, q)
	// Unavailable is not noted: events are read from etcd, at times one of
	// their own, and not from the watch cache, so their lists can fail while
	// the API server answers everything else.
	if !errors.Is(err, kube.ErrUnavailable) {
		b.note(err)
	}
	return v, err
}

func (b *budgetKube) Workload(ctx context.Context, kind, ns, name string) (kube.Workload, error) {
	if err := b.spend(); err != nil {
		return kube.Workload{}, err
	}
	v, err := b.k.Workload(ctx, kind, ns, name)
	b.note(err)
	return v, err
}

func (b *budgetKube) Revisions(ctx context.Context, w kube.Workload) ([]kube.Revision, error) {
	if err := b.spend(); err != nil {
		return nil, err
	}
	v, err := b.k.Revisions(ctx, w)
	b.note(err)
	return v, err
}

func (b *budgetKube) Service(ctx context.Context, ns, name string) (map[string]string, error) {
	if err := b.spend(); err != nil {
		return nil, err
	}
	v, err := b.k.Service(ctx, ns, name)
	b.note(err)
	return v, err
}

func (b *budgetKube) Log(ctx context.Context, ns, pod, container string, o kube.LogOptions) (string, error) {
	if err := b.spend(); err != nil {
		return "", err
	}
	// Not noted: a log is served by the node's kubelet, whose failures say
	// nothing about the API server the breaker guards.
	return b.k.Log(ctx, ns, pod, container, o)
}

func (b *budgetKube) Endpoints(ctx context.Context, ns, service string) (kube.Endpoints, error) {
	if err := b.spend(); err != nil {
		return kube.Endpoints{}, err
	}
	v, err := b.k.Endpoints(ctx, ns, service)
	b.note(err)
	return v, err
}

func (b *budgetKube) Route(ctx context.Context, kind, ns, name string) (kube.Route, error) {
	if err := b.spend(); err != nil {
		return kube.Route{}, err
	}
	v, err := b.k.Route(ctx, kind, ns, name)
	b.note(err)
	return v, err
}

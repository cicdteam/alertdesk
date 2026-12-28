// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/logs"
	"github.com/cicdteam/alertdesk/internal/snapshot"
	"github.com/cicdteam/alertdesk/internal/store"
)

const (
	logsBefore = 10 * time.Minute
	logsAfter  = 5 * time.Minute
	maxLogPods = 10
)

// LogSource is what the logs endpoint needs; Elasticsearch is the MVP implementation.
type LogSource interface {
	Logs(ctx context.Context, q logs.Query) (logs.Result, error)
	Access(ctx context.Context, q logs.AccessQuery) (logs.AccessResult, error)
}

type logsWindow struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

type logsTarget struct {
	Namespace string   `json:"namespace"`
	Pods      []string `json:"pods"`
	Container string   `json:"container,omitempty"`
	From      string   `json:"from"` // snapshot | labels
}

type logsResponse struct {
	Status      string             `json:"status"` // ok | pending | no_target | not_configured | error
	Reason      string             `json:"reason,omitempty"`
	Window      *logsWindow        `json:"window,omitempty"`
	Target      *logsTarget        `json:"target,omitempty"`
	Logs        *logs.Result       `json:"logs,omitempty"`
	LogsError   string             `json:"logs_error,omitempty"`
	Access      *logs.AccessResult `json:"access,omitempty"`
	AccessError string             `json:"access_error,omitempty"`
}

type logsHandler struct {
	rd      Reader
	cfg     *config.Config
	d       Deps
	planner *snapshot.Planner
}

func newLogsHandler(cfg *config.Config, rd Reader, d Deps) http.HandlerFunc {
	return (&logsHandler{rd: rd, cfg: cfg, d: d, planner: snapshot.NewPlanner(cfg)}).serve
}

func (h *logsHandler) serve(w http.ResponseWriter, r *http.Request) {
	id, ok := alertID(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), handlerTimeout)
	defer cancel()
	r = r.WithContext(ctx)
	a, err := h.rd.Alert(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	if err != nil {
		internalError(w, r, err)
		return
	}
	if h.d.Logs == nil {
		writeJSON(w, http.StatusOK, logsResponse{Status: "not_configured"})
		return
	}
	doc, docCluster, hasDoc, pending, err := snapshotDoc(r.Context(), h.cfg, h.rd, a)
	if err != nil {
		internalError(w, r, err)
		return
	}
	win := logsWindow{From: a.StartsAt.Add(-logsBefore), To: a.StartsAt.Add(logsAfter)}
	if pending {
		writeJSON(w, http.StatusOK, logsResponse{Status: "pending", Window: &win, Logs: h.linkOnly(a, win)})
		return
	}

	resp := logsResponse{Window: &win}
	cluster := a.Cluster
	if hasDoc {
		resp.Target = snapshotTarget(doc)
		if docCluster != "" {
			cluster = docCluster // the snapshot's target cluster (alertdesk_cluster override)
		}
	}
	if resp.Target == nil {
		resp.Target, cluster = h.labelTarget(a, docCluster)
	}
	if resp.Target == nil {
		resp.Status, resp.Reason = "no_target", "no pod to read logs of"
		resp.Logs = h.linkOnly(a, win)
	} else {
		resp.Status = "ok"
		h.appLogs(r, &resp, cluster, win)
	}
	if hasDoc && doc.Target.Reporter != nil {
		h.access(r.Context(), &resp, doc, cluster, win)
	}
	if resp.LogsError != "" || resp.AccessError != "" {
		resp.Status = "error"
	}
	writeJSON(w, http.StatusOK, resp)
}

// snapshotDoc reads the snapshot document and its target cluster; hasDoc is false while there is none.
// cluster is empty when cfg has no cluster of that name, as after a rename:
// nothing can be read there, and the caller takes the alert's cluster. It stays
// when alertdesk_cluster gave the name: the alert's cluster is then another one.
func snapshotDoc(ctx context.Context, cfg *config.Config, rd Reader, a store.Alert) (doc snapshot.Document, cluster string, hasDoc, pending bool, err error) {
	v, err := rd.SnapshotOf(ctx, a.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return doc, "", false, false, err
	}
	if v.Status == store.SnapshotPending {
		return doc, "", false, true, nil
	}
	if v.Snapshot == nil {
		return doc, "", false, false, nil
	}
	if err := json.Unmarshal(v.Snapshot.Data, &doc); err != nil {
		slog.Warn("decoding snapshot document", "alert", a.ID, "err", err)
		return snapshot.Document{}, "", false, false, nil
	}
	if name := v.Snapshot.Cluster; name == a.Labels["alertdesk_cluster"] || slices.Contains(cfg.ClusterNames(), name) {
		cluster = name
	}
	return doc, cluster, true, false, nil
}

// labelTarget plans a pod target from the alert labels, for alerts whose
// snapshot has no pods (or with no Kubernetes access at all). It returns nil
// unless the plan is a single pod. A docCluster that the config does not have
// stays the cluster: the planner would not take that name from the labels.
func (h *logsHandler) labelTarget(a store.Alert, docCluster string) (*logsTarget, string) {
	cluster := a.Cluster
	if docCluster != "" && !slices.Contains(h.cfg.ClusterNames(), docCluster) {
		cluster = docCluster
	}
	pl := h.planner.Labels(a.Labels, cluster)
	if pl.Skip != "" || pl.Kind != snapshot.TargetPod {
		return nil, cluster
	}
	return &logsTarget{Namespace: pl.Namespace, Pods: []string{pl.Name}, Container: pl.Container, From: "labels"}, pl.Cluster
}

func (h *logsHandler) appLogs(r *http.Request, resp *logsResponse, cluster string, win logsWindow) {
	res, err := h.d.Logs.Logs(r.Context(), logs.Query{
		Cluster: cluster, Namespace: resp.Target.Namespace, Pods: resp.Target.Pods, Container: resp.Target.Container,
		From: win.From, To: win.To, AllLevels: r.URL.Query().Get("levels") == "all",
	})
	if err != nil {
		resp.LogsError = cut(err.Error())
		res = logs.Result{Lines: []logs.Line{}, Link: res.Link} // the Kibana link is the fallback
	}
	resp.Logs = &res
}

// snapshotTarget picks up to maxLogPods pods: the focus, then the problem
// pods, then the rest. It returns nil when the document has no pods.
func snapshotTarget(doc snapshot.Document) *logsTarget {
	var pods []snapshot.PodView
	for _, p := range doc.Pods.Data.Pods {
		if doc.Target.Namespace != "" && p.Namespace == doc.Target.Namespace {
			pods = append(pods, p)
		}
	}
	if len(pods) == 0 {
		return nil
	}
	var names []string
	add := func(n string) {
		if n != "" && len(names) < maxLogPods && !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	add(doc.Target.Focus)
	for _, p := range pods {
		if p.Problem {
			add(p.Name)
		}
	}
	for _, p := range pods {
		add(p.Name)
	}
	if len(names) == 0 {
		return nil
	}
	return &logsTarget{Namespace: doc.Target.Namespace, Pods: names, Container: doc.Target.Container, From: "snapshot"}
}

// linkOnly is an empty result with the Kibana link for a window without a
// pod target, narrowed to the alert's namespace when it is a plain,
// non-excluded one.
func (h *logsHandler) linkOnly(a store.Alert, win logsWindow) *logs.Result {
	res := &logs.Result{Lines: []logs.Line{}}
	if h.cfg.Logs == nil {
		return res
	}
	es := h.cfg.Logs.Elasticsearch
	ns := a.Labels["namespace"]
	kql := ""
	if es.Fields.Namespace != "" && len(validation.IsDNS1123Label(ns)) == 0 && !slices.Contains(h.cfg.ExcludedNamespaces(a.Cluster), ns) {
		kql = es.Fields.Namespace + `:"` + ns + `"` // ns is a DNS label: nothing to escape
	}
	res.Link = logs.KibanaLink(es.KibanaURL, win.From, win.To, kql)
	return res
}

func (h *logsHandler) access(ctx context.Context, resp *logsResponse, doc snapshot.Document, cluster string, win logsWindow) {
	t := doc.Target
	q := logs.AccessQuery{
		Reporter: t.Reporter.Namespace + "/" + t.Reporter.Container,
		Cluster:  cluster, Namespace: t.Namespace, From: win.From, To: win.To,
	}
	switch {
	case t.Kind == string(snapshot.TargetRoute) && t.RouteRule != nil:
		q.Route = strings.ToLower(t.WorkloadKind) + "/" + t.Namespace + "/" + t.Name + "/rule/" + strconv.Itoa(*t.RouteRule)
	case t.Kind == string(snapshot.TargetService):
		q.Services = []string{t.Name}
	case doc.Services.Status == snapshot.PartOK:
		for _, s := range doc.Services.Data {
			if s.Reason == "" && len(q.Services) < maxLogPods {
				q.Services = append(q.Services, s.Name)
			}
		}
	}
	if q.Route == "" && len(q.Services) == 0 {
		return
	}
	res, err := h.d.Logs.Access(ctx, q)
	switch {
	case errors.Is(err, logs.ErrNoAccessLogs):
	case err != nil:
		resp.AccessError = cut(err.Error())
		resp.Access = &logs.AccessResult{Lines: []logs.AccessLine{}, Link: res.Link} // the Kibana link is the fallback
	default:
		resp.Access = &res
	}
}

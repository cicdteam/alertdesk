// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package snapshot

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/kube"
	"github.com/cicdteam/alertdesk/internal/store"
)

const (
	idleSleep      = 2 * time.Second
	queueInterval  = 15 * time.Second
	leaseSlack     = 30 * time.Second // lease = Snapshot.Timeout + leaseSlack
	retryAfter     = 30 * time.Second
	busyRetryAfter = 5 * time.Second // another worker holds the target
	releaseAfter   = 5 * time.Second // a job given back on shutdown or a store error
	releaseTimeout = 5 * time.Second // of a hand-back write, after the run context ends
)

// Store is what the runner needs from the database.
type Store interface {
	Alert(ctx context.Context, id int64) (store.Alert, error)
	ClaimSnapshotJob(ctx context.Context, o store.ClaimOptions) (store.SnapshotJob, bool, error)
	CompleteSnapshotJob(ctx context.Context, job store.SnapshotJob, rec store.SnapshotRecord) (int64, error)
	RetrySnapshotJob(ctx context.Context, job store.SnapshotJob, after time.Duration, errText string) error
	RecentSnapshot(ctx context.Context, cluster, key string, within time.Duration) (store.SnapshotRecord, bool, error)
	RecordClusterResult(ctx context.Context, cluster, failure string, threshold int, cooldown time.Duration) error
	SnapshotQueueLength(ctx context.Context) (int, error)
	MoveSnapshotJob(ctx context.Context, job store.SnapshotJob, cluster string) error
	LockTarget(ctx context.Context, cluster, key string) (unlock func(), ok bool, err error)
}

// Runner claims snapshot jobs and runs them. Replicas share the job table, so
// the per-cluster in-flight limit and the circuit breaker hold across them.
type Runner struct {
	cfg      *config.Config
	st       Store
	clusters map[string]Kube
	m        *Metrics
	planner  *Planner
	lim      Limits
	log      *slog.Logger
}

// NewRunner returns a Runner over the per-cluster clients; cfg must not change afterwards.
func NewRunner(cfg *config.Config, st Store, clusters map[string]Kube, m *Metrics) *Runner {
	return &Runner{
		cfg: cfg, st: st, clusters: clusters, m: m,
		planner: NewPlanner(cfg), lim: limitsFrom(cfg), log: slog.Default(),
	}
}

func limitsFrom(cfg *config.Config) Limits {
	s := &cfg.Snapshot
	set := func(names []string) map[string]bool {
		m := make(map[string]bool, len(names))
		for _, n := range names {
			m[n] = true
		}
		return m
	}
	return Limits{
		Budget: s.RequestBudget, MaxPods: s.MaxPods, DetailPods: s.DetailPods,
		LogLines: s.LogLines, LogBytes: s.LogBytes,
		NoisyReasons: set(s.NoisyEventReasons), ReporterLogs: set(s.ReporterLogs),
	}
}

// Run starts Snapshot.Workers loops and a queue-length reporter. It returns
// once ctx is done and all of them have stopped.
func (r *Runner) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for range r.cfg.Snapshot.Workers {
		wg.Go(func() { r.work(ctx) })
	}
	wg.Go(func() { r.reportQueue(ctx) })
	wg.Wait()
}

func (r *Runner) work(ctx context.Context) {
	for ctx.Err() == nil {
		ran, err := r.RunOnce(ctx)
		if err != nil && ctx.Err() == nil {
			r.log.Error("snapshot job failed", "err", err)
		}
		if ran && err == nil {
			continue
		}
		select {
		case <-ctx.Done():
		case <-time.After(idleSleep):
		}
	}
}

func (r *Runner) reportQueue(ctx context.Context) {
	t := time.NewTicker(queueInterval)
	defer t.Stop()
	for {
		if n, err := r.st.SnapshotQueueLength(ctx); err == nil {
			r.m.queue.Set(float64(n))
		} else if ctx.Err() == nil {
			r.log.Error("counting snapshot queue", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// RunOnce claims and processes at most one job. It reports false when none
// was runnable. An error means the job was handed back for a retry, or, when
// even that failed, left to its lease.
func (r *Runner) RunOnce(ctx context.Context) (bool, error) {
	s := &r.cfg.Snapshot
	job, ok, err := r.st.ClaimSnapshotJob(ctx, store.ClaimOptions{
		ClusterLimit: s.ClusterConcurrency, Lease: s.Timeout + leaseSlack,
	})
	if err != nil || !ok {
		return false, err
	}
	return true, r.process(ctx, job)
}

func (r *Runner) process(ctx context.Context, job store.SnapshotJob) (err error) {
	defer func() {
		if p := recover(); p != nil {
			r.log.Error("snapshot job panicked", "job", job.ID, "cluster", job.Cluster, "panic", p, "stack", string(debug.Stack()))
			err = r.failInternal(context.WithoutCancel(ctx), job)
		}
	}()
	switch {
	case job.Reclaims >= 2:
		// Its lease ran out twice: a job that kills its worker (out of
		// memory, say) must not take down every replica in turn.
		return r.giveUp(ctx, job, "worker died twice")
	case job.Expired:
		return r.giveUp(ctx, job, cmp.Or(job.LastError, "not taken before the deadline (queue backlog)"))
	}
	a, err := r.st.Alert(ctx, job.AlertID)
	if errors.Is(err, store.ErrNotFound) {
		return nil // the alert was deleted, and its job with it
	}
	if err != nil {
		r.release(ctx, job)
		return fmt.Errorf("reading alert %d: %w", job.AlertID, err)
	}
	plan := r.planner.Plan(a.Labels, a.Cluster)
	k := r.clusters[plan.Cluster]
	if plan.Skip == "" && k == nil {
		plan.Skip = "no Kubernetes client for the cluster"
	}
	if plan.Skip != "" {
		d := newDoc(a, TargetView{Kind: string(TargetNone), NoTarget: plan.Skip})
		_, err := r.complete(ctx, job, store.SnapshotRecord{Cluster: plan.Cluster, Status: store.SnapshotSkipped}, &d, "")
		return err
	}
	if plan.Cluster != job.Cluster {
		// An override: the claim gated on the wrong cluster, so re-file the job
		// and let the next claim apply that cluster's breaker and limit.
		err := r.st.MoveSnapshotJob(ctx, job, plan.Cluster)
		if errors.Is(err, store.ErrLeaseLost) {
			r.log.Debug("snapshot job lease lost, move dropped", "job", job.ID)
			return nil
		}
		if err != nil {
			r.release(ctx, job)
		}
		return err
	}
	return r.shareOrCollect(ctx, job, a, plan, k)
}

// giveUp ends a job without collecting: a failed snapshot that says why. It
// does not need the alert row, so a job whose alert cannot be read still ends.
func (r *Runner) giveUp(ctx context.Context, job store.SnapshotJob, why string) error {
	a, _ := r.st.Alert(ctx, job.AlertID) // only for after_resolve; a zero alert will do
	d := newDoc(a, TargetView{Kind: string(TargetNone), NoTarget: why})
	d.Pods = Part[PodsView]{Status: PartError, Error: why}
	_, err := r.complete(ctx, job, store.SnapshotRecord{Cluster: job.Cluster, Status: store.SnapshotFailed}, &d, "")
	return err
}

// failInternal ends a job whose processing panicked, so that it does not
// crash-loop every replica. It is a failed snapshot, not a cluster failure.
func (r *Runner) failInternal(ctx context.Context, job store.SnapshotJob) error {
	d := SkippedDocument("internal error")
	d.Pods = Part[PodsView]{Status: PartError, Error: "internal error"}
	_, err := r.complete(ctx, job, store.SnapshotRecord{Cluster: job.Cluster, Status: store.SnapshotFailed}, &d, "")
	return err
}

// shareOrCollect reuses a recent snapshot of the target, or takes one. A
// per-target lock keeps concurrent workers, on any replica, from collecting
// the same target twice; a loser retries soon and then shares.
func (r *Runner) shareOrCollect(ctx context.Context, job store.SnapshotJob, a store.Alert, plan Plan, k Kube) error {
	if plan.Key == "" {
		return r.collect(ctx, job, a, plan, k)
	}
	unlock, ok, err := r.st.LockTarget(ctx, plan.Cluster, plan.Key)
	if err != nil {
		r.release(ctx, job)
		return err
	}
	if !ok {
		err := r.st.RetrySnapshotJob(ctx, job, busyRetryAfter, "target busy")
		if errors.Is(err, store.ErrLeaseLost) {
			r.log.Debug("snapshot job lease lost, retry dropped", "job", job.ID)
			return nil
		}
		if err == nil {
			r.m.snapshots.WithLabelValues(plan.Cluster, "retry").Inc()
		}
		return err
	}
	defer unlock()
	rec, found, err := r.st.RecentSnapshot(ctx, plan.Cluster, plan.Key, r.cfg.Snapshot.ResnapshotInterval)
	if err != nil {
		r.release(ctx, job)
		return fmt.Errorf("looking for a recent snapshot: %w", err)
	}
	// A requeued alert asks for a fresh look, not for its own snapshot back.
	if found && rec.ID != a.SnapshotID {
		var d Document
		_ = json.Unmarshal(rec.Data, &d) // ponytail: an undecodable document only costs the node
		_, err := r.complete(ctx, job, store.SnapshotRecord{
			ID: rec.ID, Cluster: plan.Cluster, Status: rec.Status, App: rec.App, Node: sharedNode(d, plan),
		}, nil, "shared")
		return err
	}
	return r.collect(ctx, job, a, plan, k)
}

// collect snapshots the cluster and stores the result, or schedules a retry
// when the cluster is unavailable.
func (r *Runner) collect(ctx context.Context, job store.SnapshotJob, a store.Alert, plan Plan, k Kube) error {
	s := &r.cfg.Snapshot
	start := time.Now()
	tctx, cancel := context.WithTimeout(ctx, s.Timeout)
	defer cancel()
	res, err := Collect(tctx, k, plan, a, r.lim, start)
	r.m.duration.WithLabelValues(plan.Cluster).Observe(time.Since(start).Seconds())
	if ctx.Err() != nil {
		// Shutting down: whatever Collect got is cut short (a part may even
		// read "context canceled"), so another replica takes the job.
		r.release(ctx, job)
		return ctx.Err()
	}
	timedOut := errors.Is(tctx.Err(), context.DeadlineExceeded)
	failure := "" // what the breaker hears about this cluster
	switch {
	case timedOut:
		failure = fmt.Sprintf("snapshot timed out after %s", s.Timeout)
	case res.Unavailable:
		failure = "unavailable"
	case res.Unauthorized:
		failure = "unauthorized" // an expired token: the breaker may open
	}
	switch {
	case errors.Is(err, kube.ErrUnavailable) || (err != nil && timedOut):
		return r.retry(ctx, job, plan.Cluster, err.Error())
	case err != nil:
		// Not a cluster failure (budget spent): keep a failed document.
		d := newDoc(a, TargetView{Kind: string(plan.Kind), Namespace: plan.Namespace, Name: plan.Name, Why: plan.Why})
		d.Pods = Part[PodsView]{Status: PartError, Error: err.Error()}
		res = Result{Doc: d, Status: store.SnapshotFailed}
	}
	if res.Unauthorized {
		res.Status = store.SnapshotFailed // never shared: the next alert looks again
	}
	rec := store.SnapshotRecord{Cluster: plan.Cluster, TargetKey: plan.Key, Status: res.Status, App: res.App}
	ok, err := r.complete(ctx, job, rec, &res.Doc, "")
	if err != nil || !ok {
		return err
	}
	return r.record(ctx, plan.Cluster, failure)
}

// complete stores rec (with doc as its data, summary and node, when given)
// and counts it under status, which defaults to the record's. It reports false
// when the lease was lost: another replica owns the job, so the result is
// discarded.
func (r *Runner) complete(ctx context.Context, job store.SnapshotJob, rec store.SnapshotRecord, doc *Document, status string) (bool, error) {
	if doc != nil {
		data, err := encode(doc)
		if err != nil {
			return false, fmt.Errorf("encoding snapshot: %w", err)
		}
		summary, err := encode(Summarize(*doc))
		if err != nil {
			return false, fmt.Errorf("encoding summary: %w", err)
		}
		rec.Data, rec.Summary = data, summary
		rec.Node = cmp.Or(doc.Target.Node, podNode(*doc, doc.Target.Focus))
	}
	_, err := r.st.CompleteSnapshotJob(ctx, job, rec)
	if errors.Is(err, store.ErrLeaseLost) {
		r.log.Debug("snapshot job lease lost, result discarded", "job", job.ID, "cluster", rec.Cluster)
		return false, nil
	}
	if err != nil {
		// Release the job, or it holds a cluster slot until its lease runs
		// out. Not r.retry: a rejected result is not a cluster failure. The
		// card shows last_error, so it gets no database detail. As in
		// release, a shutdown meanwhile must not stop the write.
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
		defer cancel()
		if r.st.RetrySnapshotJob(rctx, job, retryAfter, "storing the snapshot failed") == nil {
			r.m.snapshots.WithLabelValues(rec.Cluster, "retry").Inc()
		}
		return false, fmt.Errorf("completing snapshot job %d: %w", job.ID, err)
	}
	if status == "" {
		status = string(rec.Status)
	}
	r.m.snapshots.WithLabelValues(rec.Cluster, status).Inc()
	return true, nil
}

// encode marshals v for a jsonb column. Postgres rejects the \u0000 escape,
// and Kubernetes text (event and termination messages, annotations, reasons)
// may hold a NUL byte, so NUL is dropped from every string and key. Not a
// byte replace of the JSON: `\\u0000` is an escaped backslash and text.
func encode(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil || !bytes.Contains(b, []byte(`\u0000`)) {
		return b, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber() // keeps integers exact
	var x any
	if err := dec.Decode(&x); err != nil {
		return nil, err
	}
	return json.Marshal(dropNUL(x))
}

// dropNUL removes NUL from the strings and keys of a decoded JSON value.
func dropNUL(v any) any {
	switch v := v.(type) {
	case string:
		return strings.ReplaceAll(v, "\x00", "")
	case []any:
		for i, e := range v {
			v[i] = dropNUL(e)
		}
	case map[string]any:
		m := make(map[string]any, len(v))
		for k, e := range v {
			m[strings.ReplaceAll(k, "\x00", "")] = dropNUL(e)
		}
		return m
	}
	return v
}

// sharedNode is the node of the alert planned as p, read from d, a snapshot
// taken for another alert with the same key. The key fixes the node only for
// an alert about a node; otherwise only the alert's own pod, when d lists it,
// tells it (d's focus is the other alert's pod).
func sharedNode(d Document, p Plan) string {
	switch p.Kind {
	case TargetNone:
		return d.Target.Node
	case TargetPod:
		return podNode(d, p.Name)
	}
	return ""
}

// podNode is the node of the named pod in d, or "".
func podNode(d Document, name string) string {
	pods := d.Pods.Data.Pods
	if i := slices.IndexFunc(pods, func(p PodView) bool { return p.Name == name }); name != "" && i >= 0 {
		return pods[i].Node
	}
	return ""
}

// release hands back a job this worker abandons by design (shutdown, a store
// error) for a retry soon. Left to its lease, the next claim would count it as
// a dead worker. The last error stays: giving a job back is no failure to report.
// A failed release leaves the job to its lease.
func (r *Runner) release(ctx context.Context, job store.SnapshotJob) {
	// ctx may be cancelled already: the release must still reach the database.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
	defer cancel()
	if r.st.RetrySnapshotJob(ctx, job, releaseAfter, job.LastError) == nil {
		r.m.snapshots.WithLabelValues(job.Cluster, "retry").Inc()
	}
}

func (r *Runner) retry(ctx context.Context, job store.SnapshotJob, cluster, errText string) error {
	err := r.st.RetrySnapshotJob(ctx, job, retryAfter, errText)
	if errors.Is(err, store.ErrLeaseLost) {
		r.log.Debug("snapshot job lease lost, retry dropped", "job", job.ID, "cluster", cluster)
		return nil
	}
	if err != nil {
		return err
	}
	r.m.snapshots.WithLabelValues(cluster, "retry").Inc()
	return r.record(ctx, cluster, errText)
}

func (r *Runner) record(ctx context.Context, cluster, failure string) error {
	s := &r.cfg.Snapshot
	return r.st.RecordClusterResult(ctx, cluster, failure, s.BreakerFailures, s.BreakerCooldown)
}

// SkippedDocument is the document of a snapshot that was not taken because of why.
func SkippedDocument(why string) Document {
	return newDoc(store.Alert{}, TargetView{Kind: string(TargetNone), NoTarget: why})
}

// newDoc is a version 1 document with every part skipped.
func newDoc(a store.Alert, t TargetView) Document {
	return Document{
		Version: 1, TakenAt: time.Now().UTC(), AfterResolve: a.Status == store.StatusResolved, Target: t,
		Pods:     Part[PodsView]{Status: PartSkipped},
		Node:     Part[NodeView]{Status: PartSkipped},
		Services: Part[[]ServiceView]{Status: PartSkipped},
		Events:   Part[[]EventGroup]{Status: PartSkipped},
		Owner:    Part[OwnerView]{Status: PartSkipped},
		Logs:     Part[[]LogView]{Status: PartSkipped},
	}
}

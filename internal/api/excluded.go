// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/snapshot"
	"github.com/cicdteam/alertdesk/internal/store"
)

// excludingReader hides what was read of a namespace before the config
// excluded it: the snapshot and its summary read as of a skipped one, and the
// reporter of another namespace's snapshot is left out.
type excludingReader struct {
	Reader
	cfg     *config.Config
	planner *snapshot.Planner
	hint    json.RawMessage // the summary of a skipped snapshot
}

// excluding wraps rd when cfg excludes any namespace.
func excluding(cfg *config.Config, rd Reader) Reader {
	if !slices.ContainsFunc(cfg.Clusters, func(c config.Cluster) bool { return len(c.ExcludeNamespaces) > 0 }) {
		return rd
	}
	hint := fmt.Appendf(nil, `{"no_target":%q}`, snapshot.ExcludedNamespace)
	return &excludingReader{Reader: rd, cfg: cfg, planner: snapshot.NewPlanner(cfg), hint: hint}
}

func (r *excludingReader) SnapshotOf(ctx context.Context, alertID int64) (store.SnapshotView, error) {
	v, err := r.Reader.SnapshotOf(ctx, alertID)
	if err != nil || v.Snapshot == nil {
		return v, err
	}
	var doc snapshot.Document
	if json.Unmarshal(v.Snapshot.Data, &doc) != nil {
		return v, nil
	}
	excluded := r.cfg.ExcludedNamespaces(v.Snapshot.Cluster)
	if !slices.Contains(excluded, doc.Target.Namespace) {
		rep := doc.Target.Reporter
		if rep == nil || !slices.Contains(excluded, rep.Namespace) {
			return v, nil
		}
		// As the planner does now: no reporter, so neither its log.
		doc.Target.Reporter = nil
		doc.Logs.Data = slices.DeleteFunc(doc.Logs.Data, func(l snapshot.LogView) bool { return l.Pod == rep.Pod })
		if len(doc.Logs.Data) == 0 && doc.Logs.Status == snapshot.PartOK {
			doc.Logs = snapshot.Part[[]snapshot.LogView]{Status: snapshot.PartSkipped}
		}
		s := *v.Snapshot
		if s.Data, err = json.Marshal(doc); err != nil {
			return store.SnapshotView{}, fmt.Errorf("encoding a snapshot without its reporter: %w", err)
		}
		v.Snapshot = &s
		return v, nil
	}
	if v.Status == store.SnapshotPending {
		v.Snapshot = nil // the new one will be skipped
		return v, nil
	}
	data, err := json.Marshal(snapshot.SkippedDocument(snapshot.ExcludedNamespace))
	if err != nil {
		return store.SnapshotView{}, fmt.Errorf("encoding a skipped snapshot: %w", err)
	}
	s := *v.Snapshot
	s.Status, s.Data = store.SnapshotSkipped, data
	v.Status, v.Snapshot = store.SnapshotSkipped, &s
	return v, nil
}

// hide hides the summaries. It goes by the labels, which name the namespace of
// the snapshot's target: its document is too large to read for a list.
func (r *excludingReader) hide(alerts []store.Alert) {
	for i := range alerts {
		a := &alerts[i]
		if a.SnapshotID == 0 || r.planner.Labels(a.Labels, a.Cluster).Skip != snapshot.ExcludedNamespace {
			continue
		}
		a.Hint = r.hint
		if a.SnapshotStatus != store.SnapshotPending {
			a.SnapshotStatus = store.SnapshotSkipped
		}
	}
}

func (r *excludingReader) Alert(ctx context.Context, id int64) (store.Alert, error) {
	a, err := r.Reader.Alert(ctx, id)
	one := []store.Alert{a}
	r.hide(one)
	return one[0], err
}

func (r *excludingReader) Alerts(ctx context.Context, f store.Filter) (store.Page, error) {
	p, err := r.Reader.Alerts(ctx, f)
	r.hide(p.Items)
	return p, err
}

func (r *excludingReader) DashboardAlerts(ctx context.Context, known []string, cutoff time.Time) (fresh, chronic []store.Alert, truncated bool, err error) {
	fresh, chronic, truncated, err = r.Reader.DashboardAlerts(ctx, known, cutoff)
	r.hide(fresh)
	r.hide(chronic)
	return fresh, chronic, truncated, err
}

func (r *excludingReader) Nearby(ctx context.Context, a store.Alert, from, to time.Time, limit int) ([]store.Alert, error) {
	out, err := r.Reader.Nearby(ctx, a, from, to, limit)
	r.hide(out)
	return out, err
}

func (r *excludingReader) Earlier(ctx context.Context, a store.Alert, limit int) ([]store.Alert, error) {
	out, err := r.Reader.Earlier(ctx, a, limit)
	r.hide(out)
	return out, err
}

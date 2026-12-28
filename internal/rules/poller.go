// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package rules

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/prom"
	"github.com/cicdteam/alertdesk/internal/store"
)

const (
	maxActive    = 200
	maxErrorText = 512
)

// Fetcher reads the rule groups of one rules endpoint.
type Fetcher interface {
	Rules(ctx context.Context) ([]prom.RuleGroup, error)
}

// Store persists polled rules.
type Store interface {
	Now(ctx context.Context) (time.Time, error)
	ReplaceRules(ctx context.Context, o store.RuleOrigin, readStart time.Time, rules []store.Rule) error
	RecordRulesError(ctx context.Context, o store.RuleOrigin, errText string) error
	AddRuleSources(ctx context.Context, origins []store.RuleOrigin) error
	PruneRules(ctx context.Context, keep []store.RuleOrigin) error
}

// Metrics counts rules polls.
type Metrics struct {
	polls *prometheus.CounterVec
}

// NewMetrics registers the poll counter on reg.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{polls: prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "alertdesk_rules_polls_total",
		Help: "Rules endpoint polls by cluster and result (ok, error).",
	}, []string{"cluster", "result"})}
	reg.MustRegister(m.polls)
	return m
}

func (m *Metrics) count(cluster, result string) {
	if m != nil {
		m.polls.WithLabelValues(cluster, result).Inc()
	}
}

// Poller keeps the rules table fresh. Run it on the leader replica only.
type Poller struct {
	interval time.Duration
	st       Store
	fetchers map[store.RuleOrigin]Fetcher
	m        *Metrics
	log      *slog.Logger
}

// NewPoller returns a Poller; m may be nil.
func NewPoller(cfg *config.Config, st Store, fetchers map[store.RuleOrigin]Fetcher, m *Metrics, log *slog.Logger) *Poller {
	return &Poller{interval: cfg.RulesInterval, st: st, fetchers: fetchers, m: m, log: log}
}

// Run polls once, then every RulesInterval until ctx is done.
func (p *Poller) Run(ctx context.Context) {
	p.PollOnce(ctx)
	t := time.NewTicker(p.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			p.PollOnce(ctx)
		}
	}
}

// PollOnce adds the origins not known yet, polls all origins in parallel,
// then prunes rules of origins no longer configured.
func (p *Poller) PollOnce(ctx context.Context) {
	keep := slices.Collect(maps.Keys(p.fetchers))
	// An origin that has not answered yet holds back the rule check of its
	// cluster instead of being left out of it.
	if err := p.st.AddRuleSources(ctx, keep); err != nil && ctx.Err() == nil {
		p.log.Error("adding rule sources", "err", err)
	}
	var wg sync.WaitGroup
	for o, f := range p.fetchers {
		wg.Go(func() { p.pollOrigin(ctx, o, f) })
	}
	wg.Wait()
	if ctx.Err() != nil {
		return // leadership lost or shutting down: nothing to prune with
	}
	if err := p.st.PruneRules(ctx, keep); err != nil {
		p.log.Error("pruning rules", "err", err)
	}
}

func (p *Poller) pollOrigin(ctx context.Context, o store.RuleOrigin, f Fetcher) {
	// The rules are stored as of the database time before the fetch: an alert
	// seen while the fetch runs is newer than they are.
	start, err := p.st.Now(ctx)
	shown := "rules not stored: database error" // to users; the log has the rest
	if err != nil {
		err = fmt.Errorf("reading database time: %w", err)
	} else {
		var groups []prom.RuleGroup
		if groups, err = f.Rules(ctx); err != nil {
			shown = cutError(err.Error())
		} else {
			err = p.st.ReplaceRules(ctx, o, start, convert(o, groups))
		}
	}
	if ctx.Err() != nil {
		return // shutting down: neither record nor count
	}
	if err != nil {
		// Also when the rules could not be stored: the old ones stay, and the
		// source must say that they are not current.
		if rerr := p.st.RecordRulesError(ctx, o, shown); rerr != nil {
			p.log.Error("recording rules error", "cluster", o.Cluster, "origin", o.Origin, "err", rerr)
		}
		p.m.count(o.Cluster, "error")
		p.log.Warn("polling rules", "cluster", o.Cluster, "origin", o.Origin, "err", cutError(err.Error()))
		return
	}
	p.m.count(o.Cluster, "ok")
}

func convert(o store.RuleOrigin, groups []prom.RuleGroup) []store.Rule {
	var out []store.Rule
	for _, g := range groups {
		for _, r := range g.Rules {
			if r.Type != "alerting" {
				continue
			}
			sr := store.Rule{
				Cluster: o.Cluster, Origin: o.Origin, Group: g.Name, File: g.File, Name: r.Name, Expr: r.Query,
				For: r.Duration, Labels: r.Labels, Annotations: r.Annotations, State: r.State, Health: r.Health,
				LastError: cutError(r.LastError), LastEvaluation: r.LastEvaluation,
			}
			var firing, pending []map[string]string
			for _, a := range r.Alerts {
				switch a.State {
				case "firing":
					firing = append(firing, a.Labels)
				case "pending":
					pending = append(pending, a.Labels)
				}
			}
			sr.FiringCount = len(firing)
			sr.ActiveCount = len(firing) + len(pending)
			sr.Active = slices.Concat(firing, pending)
			sr.Active = sr.Active[:min(len(sr.Active), maxActive)]
			out = append(out, sr)
		}
	}
	return out
}

func cutError(s string) string {
	if len(s) <= maxErrorText {
		return s
	}
	return strings.ToValidUTF8(s[:maxErrorText], "")
}

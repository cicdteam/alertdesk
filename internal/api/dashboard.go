// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package api

import (
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/screens"
)

// Dashboard windows.
const (
	resolvedWindow = 12 * time.Hour
	noisyWindow    = 24 * time.Hour
	noisyLimit     = 5
)

// getDashboard answers with the dashboard summary in eight statements: the
// firing counts, the fresh and the chronic firing rows, the source statuses,
// the resolved counts, the noisy rows, the broken rule count and the rule
// sources.
func getDashboard(cfg *config.Config, rd Reader, d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, now := r.Context(), d.Now()
		counts, err := rd.FiringCounts(ctx)
		if err != nil {
			internalError(w, r, err)
			return
		}
		fresh, chronic, truncated, err := rd.DashboardAlerts(ctx, cfg.SeverityOrder, now.Add(-screens.ChronicAge))
		if err != nil {
			internalError(w, r, err)
			return
		}
		sources, err := rd.SourceStatuses(ctx)
		if err != nil {
			internalError(w, r, err)
			return
		}
		resolved, err := rd.ResolvedCounts(ctx, now.Add(-resolvedWindow))
		if err != nil {
			internalError(w, r, err)
			return
		}
		noisy, err := rd.Noisy(ctx, now.Add(-noisyWindow), noisyLimit)
		if err != nil {
			internalError(w, r, err)
			return
		}
		broken, err := rd.BrokenRuleCount(ctx)
		if err != nil {
			internalError(w, r, err)
			return
		}
		ruleSources, err := rd.RuleSources(ctx)
		if err != nil {
			internalError(w, r, err)
			return
		}
		out := screens.Build(screens.Input{
			Now: now, Config: cfg, Counts: counts, Firing: fresh, Chronic: chronic, Sources: sources, Resolved: resolved,
			Noisy: noisy, BrokenRules: broken, RuleSources: ruleSources, Truncated: truncated,
		})
		writeJSON(w, http.StatusOK, out)
	}
}

// refreshCluster polls the sources of a cluster again at once: the ones
// whose cluster or one of whose mapped clusters it is, as for the state of
// its tile. The polls store the alerts they find and, when every
// Alertmanager of the source answered, close the ones gone whose rule
// confirms it, never by poll_grace. Any signed-in user may refresh: it
// changes nothing in Alertmanager.
func refreshCluster(cfg *config.Config, d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cluster := r.PathValue("cluster")
		var sources []string
		for _, s := range cfg.Sources {
			if s.Cluster == cluster || slices.Contains(slices.Collect(maps.Values(s.Clusters)), cluster) {
				sources = append(sources, s.Name)
			}
		}
		if len(sources) == 0 {
			writeError(w, http.StatusNotFound, "not found")
			return
		}
		repoll(r, d, sources...)
		w.WriteHeader(http.StatusNoContent)
	}
}

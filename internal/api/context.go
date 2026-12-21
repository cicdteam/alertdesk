// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/screens"
	"github.com/cicdteam/alertdesk/internal/series"
	"github.com/cicdteam/alertdesk/internal/store"
)

// Card context windows and limits.
const (
	nearbyWindow  = 15 * time.Minute // either side of the condition start
	maxNearby     = 50
	lastEarlier   = 5
	grafanaBefore = 30 * time.Minute // before the condition start
	grafanaAfter  = 15 * time.Minute // after ends_at, or now while firing
)

// getContext answers with what surrounds an alert in seven statements: the
// alert, its metrics row, the nearby alerts, the counts by cluster of the
// alerts started in the same window, the sums and the last of the earlier
// firings, and the starts of the 7 days before the alert's.
func getContext(cfg *config.Config, rd Reader, d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := alertID(w, r)
		if !ok {
			return
		}
		ctx := r.Context()
		a, err := rd.Alert(ctx, id)
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not found")
			return
		}
		if err != nil {
			internalError(w, r, err)
			return
		}
		start, err := conditionStart(ctx, rd, a)
		if err != nil {
			internalError(w, r, err)
			return
		}
		from, to := start.Add(-nearbyWindow), start.Add(nearbyWindow)
		// One more than shown: the alert itself may be among them.
		nearby, err := rd.Nearby(ctx, a, from, to, maxNearby+1)
		if err != nil {
			internalError(w, r, err)
			return
		}
		started, err := rd.StartedByCluster(ctx, a.Cluster, from, to)
		if err != nil {
			internalError(w, r, err)
			return
		}
		stats, err := rd.EarlierStats(ctx, a)
		if err != nil {
			internalError(w, r, err)
			return
		}
		last, err := rd.Earlier(ctx, a, lastEarlier)
		if err != nil {
			internalError(w, r, err)
			return
		}
		dayFrom, dayTo := screens.DailyWindow(a.StartsAt)
		starts, err := rd.StartsOf(ctx, a.Cluster, a.Alertname, dayFrom, dayTo)
		if err != nil {
			internalError(w, r, err)
			return
		}
		nearby = slices.DeleteFunc(nearby, func(n store.Alert) bool { return n.ID == a.ID })
		cl, _ := cfg.Cluster(a.Cluster)
		out := screens.Context{
			ConditionStart: start,
			Nearby:         screens.Briefs(nearby[:min(len(nearby), maxNearby)]),
			NearbyFrom:     from,
			NearbyTo:       to,
			StartedHere:    started[a.Cluster],
			OtherClusters:  screens.OtherClusters(started, a.Cluster),
			Earlier: screens.Earlier{
				Count: stats.Count, MedianSeconds: stats.MedianSeconds, SelfResolved: stats.SelfResolved, Last: screens.Briefs(last),
				StartedTo: a.StartsAt.Add(-time.Microsecond),
			},
			Links: screens.LinksOf(a, cl.GrafanaURL, start.Add(-grafanaBefore), cmp.Or(a.EndsAt, d.Now()).Add(grafanaAfter)),
		}
		if screens.Daily(starts, a.StartsAt) {
			out.DailyAt = a.StartsAt
		}
		writeJSON(w, http.StatusOK, out)
	}
}

// conditionStart is when the alert's condition began: starts_at minus the
// matched rule's for, or starts_at when no rule was stored.
func conditionStart(ctx context.Context, rd Reader, a store.Alert) (time.Time, error) {
	m, err := rd.AlertMetricsOf(ctx, a.ID)
	if errors.Is(err, store.ErrNotFound) {
		return a.StartsAt, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	var rule series.AlertRule
	if json.Unmarshal(m.Rule, &rule) != nil {
		return a.StartsAt, nil
	}
	return a.StartsAt.Add(-rule.For), nil
}

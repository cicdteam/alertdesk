// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package api

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/store"
)

// Resolution is what a link from chat opens.
type Resolution struct {
	Kind   string `json:"kind"`           // alert | feed | not_yet | expired
	ID     int64  `json:"id,omitempty"`   // kind alert
	More   int    `json:"more,omitempty"` // other firings of the same fingerprint
	Source string `json:"source"`         // alert: where it was found; feed: the source to show, "" for every source
}

// resolveLink answers GET /api/v1/resolve for a one-alert link (fingerprint,
// optional at in Unix seconds) or a group link (label.<name>=<value>, none
// from a route without group_by). A source not in the config searches every
// source.
func resolveLink(cfg *config.Config, rd Reader, d Deps, heavy slots) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		fp := q.Get("fingerprint")
		if fp != "" && !store.ValidFingerprint(fp) {
			writeError(w, http.StatusBadRequest, "invalid fingerprint")
			return
		}
		var at time.Time // zero: not given
		if v := q.Get("at"); v != "" {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n < 0 {
				writeError(w, http.StatusBadRequest, "invalid at, want Unix seconds")
				return
			}
			at = time.Unix(n, 0)
		}
		labels, msg := parseLabels(q)
		if msg != "" {
			writeError(w, http.StatusBadRequest, msg)
			return
		}
		source := q.Get("source")
		_, known := cfg.Source(source)
		if !known {
			source = ""
		}

		var res Resolution
		var err error
		switch {
		case fp != "":
			res, err = resolveAlert(r.Context(), rd, source, fp, at, d.Now().Add(-cfg.Retention))
		case len(labels) > 0:
			// Only this one may read every firing alert.
			err = heavy.run(r.Context(), func() (err error) {
				res, err = resolveGroup(r.Context(), cfg, rd, source, labels)
				return err
			})
		case known:
			res = Resolution{Kind: "feed", Source: source}
		default:
			writeError(w, http.StatusBadRequest, "fingerprint or labels required")
			return
		}
		if err != nil {
			internalError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, res)
	}
}

// resolveAlert resolves a one-alert link; at is zero when not given, and an
// at before oldest is past the retention.
func resolveAlert(ctx context.Context, rd Reader, source, fp string, at, oldest time.Time) (Resolution, error) {
	// Rows of one source never overlap, so the rows started before the end of
	// at's second hold the exact and the active row at their top.
	var before time.Time
	if !at.IsZero() {
		before = at.Add(time.Second)
	}
	rows, err := rd.Firings(ctx, source, fp, before)
	if err != nil {
		return Resolution{}, err
	}
	a, ok := pick(rows, at)
	if !ok {
		if !at.IsZero() && at.Before(oldest) {
			return Resolution{Kind: "expired"}, nil
		}
		return Resolution{Kind: "not_yet"}, nil
	}
	n, err := rd.CountFirings(ctx, source, fp)
	if err != nil {
		return Resolution{}, err
	}
	return Resolution{Kind: "alert", ID: a.ID, More: n - 1, Source: a.Source}, nil
}

// resolveGroup resolves a group link: the alert when exactly one firing row
// has the labels, else the feed.
func resolveGroup(ctx context.Context, cfg *config.Config, rd Reader, source string, labels map[string]string) (Resolution, error) {
	page, err := rd.Alerts(ctx, store.Filter{
		Source: source, Status: store.StatusFiring, Labels: labels, KnownSeverities: cfg.SeverityOrder,
	})
	if err != nil {
		return Resolution{}, err
	}
	if len(page.Items) != 1 {
		return Resolution{Kind: "feed", Source: source}, nil
	}
	return Resolution{Kind: "alert", ID: page.Items[0].ID, Source: page.Items[0].Source}, nil
}

// pick returns the row a one-alert link opens from rows, newest first. With
// at: the row that started in at's second, else the row active at at.
// Without at: the firing row, else the newest.
func pick(rows []store.Alert, at time.Time) (store.Alert, bool) {
	var match []func(store.Alert) bool
	if at.IsZero() {
		match = []func(store.Alert) bool{
			func(a store.Alert) bool { return a.Status == store.StatusFiring },
			func(store.Alert) bool { return true },
		}
	} else {
		match = []func(store.Alert) bool{
			func(a store.Alert) bool { return !a.StartsAt.Before(at) && a.StartsAt.Before(at.Add(time.Second)) },
			func(a store.Alert) bool { return !a.StartsAt.After(at) && (a.EndsAt.IsZero() || !a.EndsAt.Before(at)) },
		}
	}
	for _, m := range match {
		if i := slices.IndexFunc(rows, m); i >= 0 {
			return rows[i], true
		}
	}
	return store.Alert{}, false
}

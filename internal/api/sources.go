// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package api

import (
	"net/http"
	"time"

	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/screens"
	"github.com/cicdteam/alertdesk/internal/store"
)

type sourceItem struct {
	store.SourceStatus
	Clusters []string `json:"clusters"`
	Stale    bool     `json:"stale,omitempty"`  // not heard from: its clusters have no data
	Silent   []string `json:"silent,omitempty"` // its clusters whose heartbeat stopped
}

// listSources answers with every configured source in config order, merged
// with its stored status and its clusters; sources only in the database are not listed.
func listSources(cfg *config.Config, rd Reader, now func() time.Time) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		stored, err := rd.SourceStatuses(r.Context())
		if err != nil {
			internalError(w, r, err)
			return
		}
		byName := make(map[string]store.SourceStatus, len(stored))
		for _, st := range stored {
			byName[st.Source] = st
		}
		at := now()
		out := make([]sourceItem, 0, len(cfg.Sources))
		for _, s := range cfg.Sources {
			st := byName[s.Name]
			st.Source = s.Name
			out = append(out, sourceItem{
				SourceStatus: st, Clusters: s.ClusterNames(),
				Stale: screens.Stale(cfg, at, st.LastPollOKAt), Silent: screens.Silent(cfg, at, s, st),
			})
		}
		writeJSON(w, http.StatusOK, out)
	}
}

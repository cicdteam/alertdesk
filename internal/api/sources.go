// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package api

import (
	"net/http"

	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/store"
)

type sourceItem struct {
	store.SourceStatus
	Clusters []string `json:"clusters"`
}

// listSources answers with every configured source in config order, merged
// with its stored status and its clusters; sources only in the database are not listed.
func listSources(cfg *config.Config, rd Reader) http.HandlerFunc {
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
		out := make([]sourceItem, 0, len(cfg.Sources))
		for _, s := range cfg.Sources {
			st := byName[s.Name]
			st.Source = s.Name
			out = append(out, sourceItem{SourceStatus: st, Clusters: s.ClusterNames()})
		}
		writeJSON(w, http.StatusOK, out)
	}
}

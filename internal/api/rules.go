// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package api

import (
	"net/http"
	"slices"

	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/store"
)

type ruleView struct {
	store.Rule
	ForSeconds int  `json:"for_seconds"`
	NoSeverity bool `json:"no_severity"`
	NoRunbook  bool `json:"no_runbook"`
}

func listRules(cfg *config.Config, rd Reader) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rules, err := rd.Rules(r.Context(), r.URL.Query().Get("cluster"))
		if err != nil {
			internalError(w, r, err)
			return
		}
		srcs, err := rd.RuleSources(r.Context())
		if err != nil {
			internalError(w, r, err)
			return
		}
		views := make([]ruleView, 0, len(rules))
		for _, ru := range rules {
			views = append(views, ruleView{
				Rule:       ru,
				ForSeconds: int(ru.For.Seconds()),
				NoSeverity: !slices.Contains(cfg.SeverityOrder, ru.Labels[cfg.SeverityLabel]),
				NoRunbook:  ru.Annotations["runbook_url"] == "",
			})
		}
		if srcs == nil {
			srcs = []store.RuleSource{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"rules": views, "sources": srcs})
	}
}

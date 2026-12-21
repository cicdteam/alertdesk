// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cicdteam/alertdesk/internal/api"
	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/store"
)

func TestRulesFlags(t *testing.T) {
	r := &readerFake{rules: []store.Rule{
		{Name: "ok", For: 5 * time.Minute, Labels: map[string]string{"severity": "critical"}, Annotations: map[string]string{"runbook_url": "x"}},
		{Name: "nosev"},
		{Name: "typo", Labels: map[string]string{"severity": "warninig"}},
	}, ruleSrcs: []store.RuleSource{{Cluster: "c1"}}}
	w := serve(t, r, "GET", "/api/v1/rules?cluster=c1")
	if w.Code != 200 || r.rulesFor != "c1" {
		t.Fatalf("code %d, cluster %q", w.Code, r.rulesFor)
	}
	var got struct {
		Rules []struct {
			Name       string
			ForSeconds int  `json:"for_seconds"`
			NoSeverity bool `json:"no_severity"`
			NoRunbook  bool `json:"no_runbook"`
		}
		Sources []store.RuleSource
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	type flags struct {
		sec     int
		sev, rb bool
	}
	want := map[string]flags{"ok": {300, false, false}, "nosev": {0, true, true}, "typo": {0, true, true}}
	for _, x := range got.Rules {
		if g := (flags{x.ForSeconds, x.NoSeverity, x.NoRunbook}); g != want[x.Name] {
			t.Errorf("%s = %+v, want %+v", x.Name, g, want[x.Name])
		}
	}
	if len(got.Rules) != 3 || len(got.Sources) != 1 {
		t.Errorf("body = %s", w.Body)
	}
}

func TestRulesEmptyIsArray(t *testing.T) {
	w := serve(t, &readerFake{}, "GET", "/api/v1/rules")
	if got, want := w.Body.String(), "{\"rules\":[],\"sources\":[]}\n"; got != want {
		t.Errorf("body = %q, want %q", got, want)
	}
}

func TestRulesSeverityLabel(t *testing.T) {
	r := &readerFake{rules: []store.Rule{
		{Name: "WithPriority", Labels: map[string]string{"priority": "critical"}},
		{Name: "WithSeverityOnly", Labels: map[string]string{"severity": "critical"}},
	}}
	mux := http.NewServeMux()
	api.Register(mux, &config.Config{SeverityLabel: "priority", SeverityOrder: []string{"critical", "warning"}}, r, api.Deps{})
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/rules", nil))
	var got struct {
		Rules []struct {
			Name       string
			NoSeverity bool `json:"no_severity"`
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("status %d, body %s: %v", w.Code, w.Body, err)
	}
	want := map[string]bool{"WithPriority": false, "WithSeverityOnly": true}
	for _, x := range got.Rules {
		if x.NoSeverity != want[x.Name] {
			t.Errorf("%s no_severity = %v, want %v", x.Name, x.NoSeverity, want[x.Name])
		}
	}
	if len(got.Rules) != 2 {
		t.Errorf("body = %s", w.Body)
	}
}

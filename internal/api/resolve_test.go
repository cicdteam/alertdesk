// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/cicdteam/alertdesk/internal/api"
	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/store"
)

// Firings keeps the store's contract: rows started before before (zero: no
// bound), at most 100.
func (r *readerFake) Firings(_ context.Context, source, fingerprint string, before time.Time) ([]store.Alert, error) {
	r.firingsSource, r.firingsFP, r.firingsBefore = source, fingerprint, before
	var out []store.Alert
	for _, a := range r.firings {
		if (before.IsZero() || a.StartsAt.Before(before)) && len(out) < 100 {
			out = append(out, a)
		}
	}
	return out, r.err
}

func (r *readerFake) CountFirings(context.Context, string, string) (int, error) {
	return len(r.firings), r.err
}

const resolveFP = "0123456789abcdef"

var resolveNow = time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

func resolve(t *testing.T, r *readerFake, query string) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	api.Register(mux, &config.Config{
		Sources:       []config.Source{{Name: "prod-1"}, {Name: "prod-2"}},
		SeverityOrder: []string{"critical", "warning", "info"},
		Retention:     30 * 24 * time.Hour,
	}, r, api.Deps{Now: func() time.Time { return resolveNow }})
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/resolve?"+query, nil))
	return w
}

func checkResolution(t *testing.T, r *readerFake, query string, want api.Resolution) {
	t.Helper()
	w := resolve(t, r, query)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/resolve?%s = %d %s, want 200", query, w.Code, w.Body)
	}
	var got api.Resolution
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("GET /api/v1/resolve?%s mismatch (-want +got):\n%s", query, diff)
	}
}

func row(id int64, source string, starts, ends time.Time) store.Alert {
	a := store.Alert{ID: id, Source: source, Fingerprint: resolveFP, Status: store.StatusResolved, StartsAt: starts, EndsAt: ends}
	if ends.IsZero() {
		a.Status = store.StatusFiring
	}
	return a
}

func unix(t time.Time) string { return strconv.FormatInt(t.Unix(), 10) }

func TestResolveAlertAt(t *testing.T) {
	at := resolveNow.Add(-5 * time.Hour)
	r := &readerFake{firings: []store.Alert{
		row(3, "prod-1", resolveNow.Add(-time.Hour), time.Time{}),
		row(2, "prod-1", at.Add(400*time.Millisecond), at.Add(time.Minute)), // the same second as at
		row(1, "prod-1", at.Add(-time.Hour), at.Add(time.Hour)),             // also active at at
	}}

	checkResolution(t, r, "source=prod-1&fingerprint="+resolveFP+"&at="+unix(at), api.Resolution{Kind: "alert", ID: 2, More: 2, Source: "prod-1"})

	if want := at.Add(time.Second); r.firingsSource != "prod-1" || r.firingsFP != resolveFP || !r.firingsBefore.Equal(want) {
		t.Errorf("Firings(%q, %q, %v), want (prod-1, %s, %v)", r.firingsSource, r.firingsFP, r.firingsBefore, resolveFP, want)
	}
}

func TestResolveAtOlderThanNewest100(t *testing.T) {
	r := &readerFake{}
	for i := range 150 { // newest first, one firing every 10 minutes
		starts := resolveNow.Add(-time.Duration(i+1) * 10 * time.Minute)
		r.firings = append(r.firings, row(int64(150-i), "prod-1", starts, starts.Add(time.Minute)))
	}
	target := r.firings[120] // not among the newest 100

	checkResolution(t, r, "source=prod-1&fingerprint="+resolveFP+"&at="+unix(target.StartsAt),
		api.Resolution{Kind: "alert", ID: target.ID, More: 149, Source: "prod-1"})
}

func TestResolveActiveAt(t *testing.T) {
	at := resolveNow.Add(-5 * time.Hour)
	r := &readerFake{firings: []store.Alert{
		row(4, "prod-1", at.Add(time.Hour), time.Time{}),
		row(3, "prod-1", at.Add(-time.Hour), at), // ends exactly at at
		row(2, "prod-1", at.Add(-3*time.Hour), at.Add(-2*time.Hour)),
	}}

	checkResolution(t, r, "source=prod-1&fingerprint="+resolveFP+"&at="+unix(at), api.Resolution{Kind: "alert", ID: 3, More: 2, Source: "prod-1"})
	checkResolution(t, r, "source=prod-1&fingerprint="+resolveFP+"&at="+unix(at.Add(2*time.Hour)), api.Resolution{Kind: "alert", ID: 4, More: 2, Source: "prod-1"})
}

func TestResolveCurrentFiring(t *testing.T) {
	r := &readerFake{firings: []store.Alert{
		row(3, "prod-2", resolveNow.Add(-time.Hour), resolveNow.Add(-30*time.Minute)),
		row(2, "prod-1", resolveNow.Add(-2*time.Hour), time.Time{}),
		row(1, "prod-1", resolveNow.Add(-5*time.Hour), resolveNow.Add(-4*time.Hour)),
	}}
	checkResolution(t, r, "fingerprint="+resolveFP, api.Resolution{Kind: "alert", ID: 2, More: 2, Source: "prod-1"})

	// None firing: the newest.
	r.firings = []store.Alert{r.firings[0], r.firings[2]}
	checkResolution(t, r, "fingerprint="+resolveFP, api.Resolution{Kind: "alert", ID: 3, More: 1, Source: "prod-2"})
}

func TestResolveUnknownSourceSearchesAll(t *testing.T) {
	r := &readerFake{firings: []store.Alert{row(5, "prod-2", resolveNow.Add(-time.Hour), time.Time{})}}

	checkResolution(t, r, "source=nope&fingerprint="+resolveFP, api.Resolution{Kind: "alert", ID: 5, Source: "prod-2"})

	if r.firingsSource != "" {
		t.Errorf("Firings source = %q, want every source", r.firingsSource)
	}
}

func TestResolveNotYet(t *testing.T) {
	r := &readerFake{}
	checkResolution(t, r, "source=prod-1&fingerprint="+resolveFP+"&at="+unix(resolveNow.Add(-time.Minute)), api.Resolution{Kind: "not_yet"})
	checkResolution(t, r, "source=prod-1&fingerprint="+resolveFP, api.Resolution{Kind: "not_yet"})

	// Earlier firings within the retention, none active at at.
	r.firings = []store.Alert{row(1, "prod-1", resolveNow.Add(-3*time.Hour), resolveNow.Add(-2*time.Hour))}
	checkResolution(t, r, "source=prod-1&fingerprint="+resolveFP+"&at="+unix(resolveNow.Add(-time.Minute)), api.Resolution{Kind: "not_yet"})
}

func TestResolveExpired(t *testing.T) {
	// A later firing of the same fingerprint does not stand in for the expired one.
	r := &readerFake{firings: []store.Alert{row(9, "prod-1", resolveNow.Add(-time.Hour), time.Time{})}}
	at := resolveNow.Add(-40 * 24 * time.Hour)
	checkResolution(t, r, "source=prod-1&fingerprint="+resolveFP+"&at="+unix(at), api.Resolution{Kind: "expired"})
}

const groupQuery = "source=prod-1&label.alertname=HighErrorRate&label.namespace=shop"

func TestResolveGroupOne(t *testing.T) {
	r := &readerFake{page: store.Page{Items: []store.Alert{{ID: 7, Source: "prod-1"}}}}

	checkResolution(t, r, groupQuery, api.Resolution{Kind: "alert", ID: 7, Source: "prod-1"})

	want := store.Filter{
		Source: "prod-1", Status: store.StatusFiring, Labels: map[string]string{"alertname": "HighErrorRate", "namespace": "shop"},
		KnownSeverities: []string{"critical", "warning", "info"},
	}
	if diff := cmp.Diff(want, r.filter); diff != "" {
		t.Errorf("Alerts filter mismatch (-want +got):\n%s", diff)
	}
}

func TestResolveGroupMany(t *testing.T) {
	for _, items := range [][]store.Alert{{{ID: 7}, {ID: 8}}, nil} {
		checkResolution(t, &readerFake{page: store.Page{Items: items}}, groupQuery, api.Resolution{Kind: "feed", Source: "prod-1"})
	}
}

func TestResolveGroupUnknownSource(t *testing.T) {
	r := &readerFake{page: store.Page{Items: []store.Alert{{ID: 7}, {ID: 8}}}}
	w := resolve(t, r, "source=nope&label.namespace=shop")
	// The feed searches every source: source is present and empty.
	if want := "{\"kind\":\"feed\",\"source\":\"\"}\n"; w.Code != http.StatusOK || w.Body.String() != want {
		t.Errorf("GET /api/v1/resolve?source=nope&label.namespace=shop = %d %q, want 200 %q", w.Code, w.Body, want)
	}
	if r.filter.Source != "" {
		t.Errorf("Alerts filter source = %q, want every source", r.filter.Source)
	}
}

// A group link from a route without group_by has no labels.
func TestResolveGroupWithoutLabels(t *testing.T) {
	r := &readerFake{}
	checkResolution(t, r, "source=prod-2", api.Resolution{Kind: "feed", Source: "prod-2"})
	if r.filter.Status != "" {
		t.Errorf("Alerts called with %+v, want no read", r.filter)
	}
}

func TestResolveLabelLimit(t *testing.T) {
	r := &readerFake{page: store.Page{Items: []store.Alert{{ID: 7, Source: "prod-1"}}}}
	if w := resolve(t, r, "source=prod-1"+labelParams(64)); w.Code != http.StatusOK {
		t.Errorf("GET /api/v1/resolve with 64 labels = %d %s, want 200", w.Code, w.Body)
	}
	if w := resolve(t, r, "source=prod-1"+labelParams(65)); w.Code != http.StatusBadRequest {
		t.Errorf("GET /api/v1/resolve with 65 labels = %d %s, want 400", w.Code, w.Body)
	}
}

func TestResolveBadInput(t *testing.T) {
	for _, tc := range []struct {
		query, want string
	}{
		{query: "", want: "fingerprint or labels required"},
		{query: "source=nope", want: "fingerprint or labels required"},
		{query: "fingerprint=xyz", want: "invalid fingerprint"},
		{query: "fingerprint=0123456789ABCDEF", want: "invalid fingerprint"},
		{query: "fingerprint=" + resolveFP + "&at=abc", want: "invalid at"},
		{query: "fingerprint=" + resolveFP + "&at=-1", want: "invalid at"},
		{query: "label.bad-name=x", want: "invalid label parameter"},
	} {
		w := resolve(t, &readerFake{}, tc.query)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), tc.want) {
			t.Errorf("GET /api/v1/resolve?%s = %d %s, want 400 %q", tc.query, w.Code, w.Body, tc.want)
		}
	}
}

func TestResolveError(t *testing.T) {
	for _, query := range []string{"fingerprint=" + resolveFP, groupQuery} {
		w := resolve(t, &readerFake{err: errors.New("pq: secret detail")}, query)
		if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "secret") {
			t.Errorf("GET /api/v1/resolve?%s with a reader error = %d %s, want 500 internal error", query, w.Code, w.Body)
		}
	}
}

// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/cicdteam/alertdesk/internal/api"
	"github.com/cicdteam/alertdesk/internal/auth"
	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/silence"
	"github.com/cicdteam/alertdesk/internal/store"
)

type silenceClientStub struct {
	calls      atomic.Int32 // calls of any method: each reaches Alertmanager; List runs concurrently
	created    []silence.Silence
	createID   string
	createErr  error
	expired    []string
	expireErr  error
	lists      map[string][]silence.Silence
	listErrs   map[string]error
	matching   []map[string]string
	unanswered int
	matchErr   error
	writeCtx   []error // ctx.Err() as Create and Expire saw it
}

func (s *silenceClientStub) Create(ctx context.Context, _ string, sl silence.Silence) (string, error) {
	s.calls.Add(1)
	s.writeCtx = append(s.writeCtx, ctx.Err())
	if s.createErr != nil {
		return "", s.createErr
	}
	s.created = append(s.created, sl)
	return s.createID, nil
}

func (s *silenceClientStub) Expire(ctx context.Context, source, id string) error {
	s.calls.Add(1)
	s.writeCtx = append(s.writeCtx, ctx.Err())
	s.expired = append(s.expired, source+"/"+id)
	return s.expireErr
}

func (s *silenceClientStub) List(_ context.Context, source string) ([]silence.Silence, error) {
	s.calls.Add(1)
	return s.lists[source], s.listErrs[source]
}

func (s *silenceClientStub) Matching(context.Context, string, []silence.Matcher) ([]map[string]string, int, error) {
	s.calls.Add(1)
	return s.matching, s.unanswered, s.matchErr
}

var silenceNow = time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

const silenceID = "11111111-2222-3333-4444-555555555555"

// serveSilence sends a request as alice and returns the response and the audit log.
func serveSilence(t *testing.T, r *readerFake, st *silenceClientStub, method, target, body string) (*httptest.ResponseRecorder, string) {
	t.Helper()
	return serveSilenceCtx(t, context.Background(), r, st, method, target, body)
}

// alice may silence.
var alice = auth.User{Login: "alice", CanSilence: true}

// serveSilenceCtx is serveSilence with the request's parent context; the
// request is alice's unless ctx carries a user.
func serveSilenceCtx(t *testing.T, ctx context.Context, r *readerFake, st *silenceClientStub, method, target, body string) (*httptest.ResponseRecorder, string) {
	t.Helper()
	var logBuf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logBuf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	mux := http.NewServeMux()
	api.Register(mux, &config.Config{
		Sources: []config.Source{
			{
				Name: "prod-1", Cluster: "main", ClusterLabels: []string{"cluster"},
				Clusters: map[string]string{"prod-1": "prod-1", "prod-3": "prod-3"},
			},
			{Name: "prod-2", Cluster: "prod-2"},
			{Name: "prod-4", Cluster: "prod-4", Receiver: "oncall"},
		},
		AppLabels: []string{"app"}, PollInterval: time.Minute, HeartbeatAlertname: "Watchdog",
	}, r, api.Deps{
		Now: func() time.Time { return silenceNow }, Silences: st, MaxSilence: 168 * time.Hour,
	})
	if _, ok := auth.UserFrom(ctx); !ok {
		ctx = auth.WithUser(ctx, alice)
	}
	req := httptest.NewRequestWithContext(ctx, method, target, strings.NewReader(body))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	return w, logBuf.String()
}

func createBody(extra string) string {
	return `{"source":"prod-2","matchers":[{"name":"alertname","value":"HighCPU","is_equal":true}],` +
		`"duration":"1h30m","comment":"deploy"` + extra + `}`
}

func TestCreateSilence(t *testing.T) {
	st := &silenceClientStub{createID: silenceID}
	w, logs := serveSilence(t, &readerFake{}, st, "POST", "/api/v1/silences", createBody(`,"created_by":"mallory"`))
	if w.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body %s", w.Code, w.Body)
	}
	var got map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got["id"] != silenceID {
		t.Errorf("body = %s, want id %s", w.Body, silenceID)
	}
	want := []silence.Silence{{
		Matchers: []silence.Matcher{{Name: "alertname", Value: "HighCPU", IsEqual: true}},
		// Well in the past: Alertmanager makes it its own now, whatever its clock.
		StartsAt: silenceNow.Add(-time.Hour), EndsAt: silenceNow.Add(90 * time.Minute),
		CreatedBy: "alice", Comment: "deploy",
	}}
	if diff := cmp.Diff(want, st.created); diff != "" {
		t.Errorf("created mismatch (-want +got):\n%s", diff)
	}
	for _, s := range []string{
		`"msg":"silence created"`, `"user":"alice"`, `"source":"prod-2"`,
		`"id":"` + silenceID + `"`, `alertname=\"HighCPU\"`, `"ends_at":"2026-12-18T11:30:00Z"`,
	} {
		if !strings.Contains(logs, s) {
			t.Errorf("audit log %s lacks %s", logs, s)
		}
	}
}

func TestCreateSilenceNeedsConfirmation(t *testing.T) {
	var matching []map[string]string
	for i := range 12 {
		matching = append(matching, map[string]string{"pod": fmt.Sprint(i)})
	}
	st := &silenceClientStub{createID: silenceID, matching: matching, unanswered: 1}
	body := `{"source":"prod-1","matchers":[{"name":"namespace","value":"shop","is_equal":true}],"duration":"1h","comment":"c"`
	w, _ := serveSilence(t, &readerFake{}, st, "POST", "/api/v1/silences", body+`}`)
	if w.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409; body %s", w.Code, w.Body)
	}
	var got struct {
		Error      string   `json:"error"`
		Reasons    []string `json:"confirm_reasons"`
		Unanswered *int     `json:"unanswered_peers"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Error != "confirm_required" || !cmp.Equal(got.Reasons, []string{"matches_many", "no_alertname", "no_cluster"}) {
		t.Errorf("body = %s", w.Body)
	}
	if got.Unanswered == nil || *got.Unanswered != 1 {
		t.Errorf("body %s: unanswered_peers missing or not 1", w.Body)
	}
	if len(st.created) != 0 {
		t.Errorf("Create called %d times, want 0", len(st.created))
	}
	// Some of the reasons, as when more alerts match by now than were shown.
	w, _ = serveSilence(t, &readerFake{}, st, "POST", "/api/v1/silences", body+`,"confirmed":["no_alertname","no_cluster"]}`)
	if w.Code != http.StatusConflict || len(st.created) != 0 {
		t.Errorf("confirmed in part: status = %d, created = %d, want 409 and 0", w.Code, len(st.created))
	}
	w, _ = serveSilence(t, &readerFake{}, st, "POST", "/api/v1/silences", body+`,"confirmed":["matches_many","no_alertname","no_cluster"]}`)
	if w.Code != http.StatusCreated || len(st.created) != 1 {
		t.Errorf("confirmed: status = %d, created = %d, want 201 and 1", w.Code, len(st.created))
	}
}

func TestCreateSilenceValidation(t *testing.T) {
	m := `[{"name":"alertname","value":"A","is_equal":true}]`
	for name, body := range map[string]string{
		"no comment":     `{"source":"prod-2","matchers":` + m + `,"duration":"1h"}`,
		"too long":       `{"source":"prod-2","matchers":` + m + `,"duration":"169h","comment":"c"}`,
		"ends_at past":   `{"source":"prod-2","matchers":` + m + `,"ends_at":"2026-12-18T09:00:00Z","comment":"c"}`,
		"unknown source": `{"source":"nope","matchers":` + m + `,"duration":"1h","comment":"c"}`,
		"both":           `{"source":"prod-2","matchers":` + m + `,"duration":"1h","ends_at":"2026-12-18T11:00:00Z","comment":"c"}`,
		"neither":        `{"source":"prod-2","matchers":` + m + `,"comment":"c"}`,
		"no equality":    `{"source":"prod-2","matchers":[{"name":"a","value":"b","is_equal":false}],"duration":"1h","comment":"c"}`,
		"bad json":       `{`,
		"bad duration":   `{"source":"prod-2","matchers":` + m + `,"duration":"x","comment":"c"}`,
	} {
		t.Run(name, func(t *testing.T) {
			st := &silenceClientStub{}
			w, _ := serveSilence(t, &readerFake{}, st, "POST", "/api/v1/silences", body)
			if w.Code != http.StatusBadRequest {
				t.Errorf("status = %d, want 400; body %s", w.Code, w.Body)
			}
			if len(st.created) != 0 {
				t.Error("Create was called")
			}
		})
	}
}

func TestCreateSilenceEndsAt(t *testing.T) {
	st := &silenceClientStub{createID: silenceID}
	body := `{"source":"prod-2","matchers":[{"name":"alertname","value":"A","is_equal":true}],"ends_at":"2026-12-18T12:00:00Z","comment":"c"}`
	w, _ := serveSilence(t, &readerFake{}, st, "POST", "/api/v1/silences", body)
	if w.Code != http.StatusCreated || !st.created[0].EndsAt.Equal(silenceNow.Add(2*time.Hour)) {
		t.Errorf("status = %d, created = %+v", w.Code, st.created)
	}
}

func TestCreateSilenceAlertmanagerErrors(t *testing.T) {
	st := &silenceClientStub{createErr: &silence.AMError{Status: 400, Msg: "bad matcher"}}
	w, _ := serveSilence(t, &readerFake{}, st, "POST", "/api/v1/silences", createBody(""))
	var got map[string]string
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if w.Code != http.StatusBadGateway || got["error"] != "alertmanager" || got["detail"] != "bad matcher" {
		t.Errorf("AMError: status = %d body %s", w.Code, w.Body)
	}
	st = &silenceClientStub{createErr: fmt.Errorf("all peers: %w", silence.ErrUnavailable)}
	w, _ = serveSilence(t, &readerFake{}, st, "POST", "/api/v1/silences", createBody(""))
	if w.Code != http.StatusServiceUnavailable || w.Body.String() != `{"error":"alertmanager_unavailable","may_exist":true}`+"\n" {
		t.Errorf("unavailable: status = %d body %s, want 503 and may_exist", w.Code, w.Body)
	}
	// Unavailable while counting: nothing was written.
	st = &silenceClientStub{matchErr: fmt.Errorf("all peers: %w", silence.ErrUnavailable)}
	w, _ = serveSilence(t, &readerFake{}, st, "POST", "/api/v1/silences", createBody(""))
	if w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "may_exist") {
		t.Errorf("unavailable count: status = %d body %s, want 503 without may_exist", w.Code, w.Body)
	}
}

func TestUpdateSilence(t *testing.T) {
	const newID = "99999999-2222-3333-4444-555555555555"
	st := &silenceClientStub{createID: newID}
	w, logs := serveSilence(t, &readerFake{}, st, "POST", "/api/v1/silences", createBody(`,"id":"`+silenceID+`"`))
	if w.Code != http.StatusCreated || st.created[0].ID != silenceID || !strings.Contains(w.Body.String(), newID) {
		t.Fatalf("status = %d, body %s, created = %+v", w.Code, w.Body, st.created)
	}
	for _, s := range []string{`"msg":"silence updated"`, `"id":"` + newID + `"`, `"replaces":"` + silenceID + `"`} {
		if !strings.Contains(logs, s) {
			t.Errorf("audit log %s lacks %s", logs, s)
		}
	}
}

// TestSilenceWritesNeedTheRight checks that a user without the right to
// silence is refused every write before anything reaches Alertmanager, and
// that the refusal leaves an audit line.
func TestSilenceWritesNeedTheRight(t *testing.T) {
	bob := auth.WithUser(context.Background(), auth.User{Login: "bob"})
	tests := []struct {
		name, method, target, body string
		want                       []string
	}{
		{
			name: "create", method: "POST", target: "/api/v1/silences", body: createBody(""),
			want: []string{`"msg":"silence created"`, `"source":"prod-2"`, `alertname=\"HighCPU\"`, `"comment":"deploy"`},
		},
		{
			name: "update", method: "POST", target: "/api/v1/silences", body: createBody(`,"id":"` + silenceID + `"`),
			want: []string{`"msg":"silence updated"`, `"source":"prod-2"`, `"replaces":"` + silenceID + `"`},
		},
		{
			name: "expire", method: "DELETE", target: "/api/v1/silences/prod-2/" + silenceID,
			want: []string{`"msg":"silence expired"`, `"source":"prod-2"`, `"id":"` + silenceID + `"`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st := &silenceClientStub{createID: silenceID}
			w, logs := serveSilenceCtx(t, bob, &readerFake{}, st, tt.method, tt.target, tt.body)
			if want := `{"error":"silence_forbidden"}`; w.Code != http.StatusForbidden || strings.TrimSpace(w.Body.String()) != want {
				t.Errorf("status = %d body %s, want 403 %s", w.Code, w.Body, want)
			}
			if n := st.calls.Load(); n != 0 {
				t.Errorf("Alertmanager called %d times, want 0", n)
			}
			for _, s := range append(tt.want, `"user":"bob"`, `"result":"forbidden"`) {
				if !strings.Contains(logs, s) {
					t.Errorf("audit log %s lacks %s", logs, s)
				}
			}
		})
	}
}

// TestSilenceReadsNeedNoRight checks that the presets, the preview and the
// list, which change nothing, stay open to a user who may not silence.
func TestSilenceReadsNeedNoRight(t *testing.T) {
	bob := auth.WithUser(context.Background(), auth.User{Login: "bob"})
	r := &readerFake{alert: store.Alert{Source: "prod-2", Labels: map[string]string{"alertname": "HighCPU"}}}
	for _, tt := range []struct{ method, target, body string }{
		{method: "GET", target: "/api/v1/alerts/7/silence"},
		{method: "POST", target: "/api/v1/silences/preview", body: `{"source":"prod-2","matchers":[{"name":"alertname","value":"HighCPU","is_equal":true}]}`},
		{method: "GET", target: "/api/v1/silences"},
	} {
		w, _ := serveSilenceCtx(t, bob, r, &silenceClientStub{}, tt.method, tt.target, tt.body)
		if w.Code != http.StatusOK {
			t.Errorf("%s %s = %d, want 200; body %s", tt.method, tt.target, w.Code, w.Body)
		}
	}
}

func TestPresetsEndpoint(t *testing.T) {
	r := &readerFake{alert: store.Alert{Source: "prod-2", Labels: map[string]string{"alertname": "HighCPU", "namespace": "shop", "app": "web"}}}
	w, _ := serveSilence(t, r, &silenceClientStub{}, "GET", "/api/v1/alerts/7/silence", "")
	var got struct {
		Source          string           `json:"source"`
		Presets         []silence.Preset `json:"presets"`
		DefaultDuration string           `json:"default_duration"`
		MaxDuration     string           `json:"max_duration"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 {
		t.Fatalf("status = %d body %s", w.Code, w.Body)
	}
	if got.Source != "prod-2" || len(got.Presets) != 2 || got.DefaultDuration != "1h" || got.MaxDuration != "168h" {
		t.Errorf("got %+v", got)
	}
	// The deployment comes from the snapshot's summary.
	r.alert.Hint = json.RawMessage(`{"pods":1,"deployment":"web-42"}`)
	r.alert.Labels["pod"] = "web-42-7b54ff8f8d-tjdmh"
	w, _ = serveSilence(t, r, &silenceClientStub{}, "GET", "/api/v1/alerts/7/silence", "")
	if got := w.Body.String(); w.Code != 200 || !strings.Contains(got, `"kind":"deployment"`) || !strings.Contains(got, `"value":"web-42"`) {
		t.Errorf("with a deployment: status = %d body %s, want its preset", w.Code, got)
	}
	r = &readerFake{alertErr: store.ErrNotFound}
	w, _ = serveSilence(t, r, &silenceClientStub{}, "GET", "/api/v1/alerts/7/silence", "")
	if w.Code != http.StatusNotFound {
		t.Errorf("unknown alert: status = %d, want 404", w.Code)
	}
}

func TestListSilences(t *testing.T) {
	st := &silenceClientStub{
		lists: map[string][]silence.Silence{"prod-1": {
			{Source: "prod-1", ID: "b", StartsAt: silenceNow, EndsAt: time.Date(2049, 1, 1, 0, 0, 0, 0, time.UTC)},
			{Source: "prod-1", ID: "a", StartsAt: silenceNow, EndsAt: silenceNow.Add(time.Hour)},
		}},
		listErrs: map[string]error{"prod-2": fmt.Errorf("x: %w", silence.ErrUnavailable)},
	}
	w, _ := serveSilence(t, &readerFake{}, st, "GET", "/api/v1/silences", "")
	var got struct {
		Silences []map[string]any    `json:"silences"`
		Errors   []map[string]string `json:"errors"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 {
		t.Fatalf("status = %d body %s", w.Code, w.Body)
	}
	if len(got.Silences) != 2 || got.Silences[0]["id"] != "a" || got.Silences[1]["rule_disabled"] != true || got.Silences[0]["rule_disabled"] != nil {
		t.Errorf("silences = %v", got.Silences)
	}
	want := []map[string]string{{"source": "prod-2", "error": "alertmanager_unavailable"}}
	if diff := cmp.Diff(want, got.Errors); diff != "" {
		t.Errorf("errors mismatch (-want +got):\n%s", diff)
	}
	w, _ = serveSilence(t, &readerFake{}, &silenceClientStub{}, "GET", "/api/v1/silences?source=prod-2", "")
	if !strings.Contains(w.Body.String(), `"silences":[]`) || !strings.Contains(w.Body.String(), `"errors":[]`) {
		t.Errorf("empty lists must not be null: %s", w.Body)
	}
}

// TestListSilencesCluster checks that a silence names its cluster, and none
// when its source has several and it is not limited to one.
func TestListSilencesCluster(t *testing.T) {
	alertname := silence.Matcher{Name: "alertname", Value: "HighCPU", IsEqual: true}
	list := func(source, id string, ms ...silence.Matcher) silence.Silence {
		return silence.Silence{Source: source, ID: id, StartsAt: silenceNow, EndsAt: silenceNow.Add(time.Hour), Matchers: ms}
	}
	st := &silenceClientStub{lists: map[string][]silence.Silence{
		"prod-1": {
			list("prod-1", "named", alertname, silence.Matcher{Name: "cluster", Value: "prod-3", IsEqual: true}),
			list("prod-1", "whole", alertname),
		},
		"prod-2": {list("prod-2", "single", alertname)},
	}}
	w, _ := serveSilence(t, &readerFake{}, st, "GET", "/api/v1/silences", "")
	var got struct {
		Silences []map[string]any `json:"silences"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 {
		t.Fatalf("status = %d body %s", w.Code, w.Body)
	}
	clusters := map[string]any{}
	for _, s := range got.Silences {
		if c, ok := s["cluster"]; ok {
			clusters[s["id"].(string)] = c
		}
	}
	if diff := cmp.Diff(map[string]any{"named": "prod-3", "single": "prod-2"}, clusters); diff != "" {
		t.Errorf("clusters mismatch (-want +got):\n%s", diff)
	}
}

// TestListSilencesPairs checks that the list names the other half of each of
// the two silences of a deployment, and only within one source.
func TestListSilencesPairs(t *testing.T) {
	m := func(name, value string, regex bool) silence.Matcher {
		return silence.Matcher{Name: name, Value: value, IsRegex: regex, IsEqual: true}
	}
	list := func(source, id string, ms ...silence.Matcher) silence.Silence {
		return silence.Silence{
			Source: source, ID: id, State: "active", StartsAt: silenceNow, EndsAt: silenceNow.Add(time.Hour),
			Matchers: append([]silence.Matcher{m("cluster", "prod-1", false), m("namespace", "shop", false)}, ms...),
		}
	}
	own := m("deployment", "checkout", false)
	pods := m("pod", `checkout-[bcdf456789]{5,10}-[bcdfghjklmnpqrstvwxz2456789]{5}`, true)
	pairs := func(lists map[string][]silence.Silence) map[string]string {
		w, _ := serveSilence(t, &readerFake{}, &silenceClientStub{lists: lists}, "GET", "/api/v1/silences", "")
		var got struct {
			Silences []struct {
				ID     string  `json:"id"`
				PairID *string `json:"pair_id"`
			} `json:"silences"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 {
			t.Fatalf("status = %d body %s", w.Code, w.Body)
		}
		out := map[string]string{}
		for _, s := range got.Silences {
			if s.PairID != nil {
				out[s.ID] = *s.PairID
			}
		}
		return out
	}
	got := pairs(map[string][]silence.Silence{
		"prod-1": {list("prod-1", "a", own), list("prod-1", "b", pods), list("prod-1", "c", m("alertname", "HighCPU", false))},
	})
	if diff := cmp.Diff(map[string]string{"a": "b", "b": "a"}, got); diff != "" {
		t.Errorf("pair_id mismatch (-want +got):\n%s", diff)
	}
	got = pairs(map[string][]silence.Silence{"prod-1": {list("prod-1", "a", own)}, "prod-2": {list("prod-2", "b", pods)}})
	if len(got) != 0 {
		t.Errorf("pair_id across sources = %v, want none", got)
	}
}

// TestListSilencesMuted checks how many alerts a silence mutes, and that the
// number is left out where alertdesk cannot know it.
func TestListSilencesMuted(t *testing.T) {
	m := func(name, value string) silence.Matcher {
		return silence.Matcher{Name: name, Value: value, IsEqual: true}
	}
	re := func(name, value string) silence.Matcher {
		return silence.Matcher{Name: name, Value: value, IsEqual: true, IsRegex: true}
	}
	list := func(id string, ms ...silence.Matcher) silence.Silence {
		return silence.Silence{
			ID: id, State: "active", StartsAt: silenceNow.Add(-time.Hour), EndsAt: silenceNow.Add(time.Hour), Matchers: ms,
		}
	}
	started := func(s silence.Silence, at time.Time) silence.Silence {
		s.StartsAt = at
		return s
	}
	polled := silenceNow.Add(-time.Minute)
	shop, highCPU := m("namespace", "shop"), m("alertname", "HighCPU")
	pods := func(deployment string) silence.Matcher {
		return re("pod", deployment+`-[bcdf456789]{5,10}-[bcdfghjklmnpqrstvwxz2456789]{5}`)
	}
	future := list("pending", highCPU)
	future.State = "pending"
	st := &silenceClientStub{lists: map[string][]silence.Silence{
		"prod-1": {
			list("own", shop, m("deployment", "checkout")),
			list("pods", shop, pods("checkout")),
			list("one", highCPU),
			list("zero", highCPU, shop),
			list("zero of a namespace", shop),
			future,
			started(list("begun at the poll", highCPU), polled),
			started(list("begun since the poll", highCPU), polled.Add(time.Second)),
			started(list("zero read since it began", highCPU), polled.Add(-time.Minute)),
			started(list("zero maybe read before it began", highCPU), polled.Add(-59*time.Second)),
			// Of a pair the later start counts.
			list("early half", shop, m("deployment", "api")),
			started(list("late half", shop, pods("api")), polled.Add(time.Second)),
			list("heartbeat", m("alertname", "Watchdog"), m("severity", "none")),
			list("regex with the heartbeat", re("alertname", "Watch.*|HighCPU"), silence.Matcher{Name: "alertname", Value: "High.*", IsRegex: true}),
			list("whole cluster", m("cluster", "prod-1")),
			list("cluster but a namespace", m("cluster", "prod-1"), silence.Matcher{Name: "namespace", Value: "shop"}),
		},
		"prod-2": {list("one", highCPU), list("stale", highCPU)},
		"prod-4": {list("part", highCPU), list("part zero", highCPU)},
	}}
	for i := range st.lists {
		for j := range st.lists[i] {
			st.lists[i][j].Source = i
		}
	}
	r := &readerFake{
		statuses: []store.SourceStatus{
			{Source: "prod-1", LastPollOKAt: polled},
			{Source: "prod-2", LastPollOKAt: silenceNow.Add(-3*time.Minute - time.Second)},
			{Source: "prod-4", LastPollOKAt: polled},
		},
		muted: []store.MutedCount{
			{Source: "prod-1", SilencedBy: []string{"own"}, N: 1},
			{Source: "prod-1", SilencedBy: []string{"pods"}, N: 2},
			{Source: "prod-1", SilencedBy: []string{"one", "own", "pods", "begun at the poll"}, N: 4},
			{Source: "prod-1", SilencedBy: []string{"pending", "begun since the poll", "early half", "late half"}, N: 8},
			{Source: "prod-2", SilencedBy: []string{"one", "stale"}, N: 16},
			{Source: "prod-4", SilencedBy: []string{"part"}, N: 32},
		},
	}
	muted := func() map[string]int {
		w, _ := serveSilence(t, r, st, "GET", "/api/v1/silences", "")
		var got struct {
			Silences []struct {
				Source, ID string
				Muted      *int
			}
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 || len(got.Silences) != 20 {
			t.Fatalf("status = %d, %d silences, body %s", w.Code, len(got.Silences), w.Body)
		}
		out := map[string]int{}
		for _, s := range got.Silences {
			if s.Muted != nil {
				out[s.Source+" "+s.ID] = *s.Muted
			}
		}
		return out
	}
	want := map[string]int{
		"prod-1 own": 7, "prod-1 pods": 7, "prod-1 one": 4, "prod-1 zero": 0, "prod-1 zero of a namespace": 0,
		"prod-1 begun at the poll": 4, "prod-1 zero read since it began": 0, "prod-4 part": 32,
	}
	if diff := cmp.Diff(want, muted()); diff != "" {
		t.Errorf("muted mismatch (-want +got):\n%s", diff)
	}
	r.err = errors.New("database down")
	if got := muted(); len(got) != 0 {
		t.Errorf("muted without the database = %v, want none", got)
	}
}

func TestExpireSilence(t *testing.T) {
	st := &silenceClientStub{}
	w, logs := serveSilence(t, &readerFake{}, st, "DELETE", "/api/v1/silences/prod-2/"+silenceID, "")
	if w.Code != http.StatusNoContent || st.expired[0] != "prod-2/"+silenceID {
		t.Errorf("status = %d, expired = %v", w.Code, st.expired)
	}
	if !strings.Contains(logs, `"msg":"silence expired"`) || !strings.Contains(logs, `"user":"alice"`) {
		t.Errorf("audit log %s", logs)
	}
	st = &silenceClientStub{expireErr: silence.ErrNotFound}
	w, _ = serveSilence(t, &readerFake{}, st, "DELETE", "/api/v1/silences/prod-2/"+silenceID, "")
	// The UI tells it by the code from the 404 of a proxy.
	if want := `{"error":"not found"}`; w.Code != http.StatusNotFound || strings.TrimSpace(w.Body.String()) != want {
		t.Errorf("status = %d body %s, want 404 %s", w.Code, w.Body, want)
	}
}

func TestSilenceMalformedID(t *testing.T) {
	const bad = "11111111-2222-3333-4444-55555555555Z"
	st := &silenceClientStub{}
	w, _ := serveSilence(t, &readerFake{}, st, "DELETE", "/api/v1/silences/prod-2/"+bad, "")
	if w.Code != http.StatusBadRequest || len(st.expired) != 0 {
		t.Errorf("expire: status = %d, expired = %v, want 400 and none", w.Code, st.expired)
	}
	w, _ = serveSilence(t, &readerFake{}, st, "POST", "/api/v1/silences", createBody(`,"id":"`+bad+`"`))
	if w.Code != http.StatusBadRequest || len(st.created) != 0 {
		t.Errorf("update: status = %d, created = %v, want 400 and none", w.Code, st.created)
	}
}

func TestPreview(t *testing.T) {
	var matching []map[string]string
	for i := range 25 {
		matching = append(matching, map[string]string{"pod": fmt.Sprint(i)})
	}
	st := &silenceClientStub{matching: matching, unanswered: 1}
	body := `{"source":"prod-2","matchers":[{"name":"namespace","value":"shop","is_equal":true}]}`
	w, _ := serveSilence(t, &readerFake{}, st, "POST", "/api/v1/silences/preview", body)
	var got struct {
		Matched    int                 `json:"matched"`
		Unanswered *int                `json:"unanswered_peers"`
		Alerts     []map[string]string `json:"alerts"`
		Reasons    []string            `json:"confirm_reasons"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 {
		t.Fatalf("status = %d body %s", w.Code, w.Body)
	}
	if got.Matched != 25 || len(got.Alerts) != 20 || len(got.Reasons) != 2 {
		t.Errorf("got matched %d alerts %d reasons %v", got.Matched, len(got.Alerts), got.Reasons)
	}
	if got.Unanswered == nil || *got.Unanswered != 1 {
		t.Errorf("body %s: unanswered_peers missing or not 1", w.Body)
	}
}

// TestSilenceWritesOutliveTheClient checks that a browser going away does not
// cancel a write already on its way to Alertmanager.
func TestSilenceWritesOutliveTheClient(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	st := &silenceClientStub{createID: silenceID}
	serveSilenceCtx(t, ctx, &readerFake{}, st, "POST", "/api/v1/silences", createBody(""))
	serveSilenceCtx(t, ctx, &readerFake{}, st, "DELETE", "/api/v1/silences/prod-2/"+silenceID, "")
	if diff := cmp.Diff([]error{nil, nil}, st.writeCtx, cmpopts.EquateErrors()); diff != "" {
		t.Errorf("context errors seen by Create and Expire (-want +got):\n%s", diff)
	}
}

// TestSilenceAuditResult checks that every write attempt leaves an audit
// line with its outcome: unknown when no peer answered, since the silence may
// exist or the expire may have happened.
func TestSilenceAuditResult(t *testing.T) {
	unavailable := fmt.Errorf("POST am.example.com:9093: timeout: %w", silence.ErrUnavailable)
	refused := &silence.AMError{Status: 400, Msg: "bad matcher"}
	tests := []struct {
		name, method, target, body string
		st                         *silenceClientStub
		wantCode                   int
		want                       []string
	}{
		{
			name: "create ok", method: "POST", target: "/api/v1/silences", body: createBody(""),
			st: &silenceClientStub{createID: silenceID}, wantCode: 201,
			want: []string{`"msg":"silence created"`, `"result":"ok"`, `"id":"` + silenceID + `"`},
		},
		{
			name: "create unknown", method: "POST", target: "/api/v1/silences", body: createBody(""),
			st: &silenceClientStub{createErr: unavailable}, wantCode: 503,
			want: []string{`"msg":"silence created"`, `"result":"unknown"`, `"user":"alice"`, `alertname=\"HighCPU\"`, `am.example.com:9093: timeout`},
		},
		{
			name: "create failed", method: "POST", target: "/api/v1/silences", body: createBody(""),
			st: &silenceClientStub{createErr: refused}, wantCode: 502,
			want: []string{`"msg":"silence created"`, `"result":"failed"`, `bad matcher`},
		},
		{
			name: "update of a replaced one", method: "POST", target: "/api/v1/silences", body: createBody(`,"id":"` + silenceID + `"`),
			st: &silenceClientStub{createErr: silence.ErrNotFound}, wantCode: 404,
			want: []string{`"msg":"silence updated"`, `"result":"failed"`, `"replaces":"` + silenceID + `"`},
		},
		{
			name: "expire ok", method: "DELETE", target: "/api/v1/silences/prod-2/" + silenceID,
			st: &silenceClientStub{}, wantCode: 204,
			want: []string{`"msg":"silence expired"`, `"result":"ok"`},
		},
		{
			name: "expire unknown", method: "DELETE", target: "/api/v1/silences/prod-2/" + silenceID,
			st: &silenceClientStub{expireErr: unavailable}, wantCode: 503,
			want: []string{`"msg":"silence expired"`, `"result":"unknown"`, `"user":"alice"`, `"id":"` + silenceID + `"`},
		},
		{
			name: "expire not found", method: "DELETE", target: "/api/v1/silences/prod-2/" + silenceID,
			st: &silenceClientStub{expireErr: silence.ErrNotFound}, wantCode: 404,
			want: []string{`"msg":"silence expired"`, `"result":"failed"`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w, logs := serveSilence(t, &readerFake{}, tt.st, tt.method, tt.target, tt.body)
			if w.Code != tt.wantCode {
				t.Errorf("status = %d, want %d; body %s", w.Code, tt.wantCode, w.Body)
			}
			for _, s := range tt.want {
				if !strings.Contains(logs, s) {
					t.Errorf("audit log %s lacks %s", logs, s)
				}
			}
		})
	}
}

// TestSilenceAnswerWaitsForRepoll checks that a silence change answers only
// once its repoll has finished, so the reload the browser makes right after
// already sees the alerts silenced.
func TestSilenceAnswerWaitsForRepoll(t *testing.T) {
	tests := []struct {
		name, method, target, body string
		st                         *silenceClientStub
		wantCode                   int
	}{
		{name: "create", method: "POST", target: "/api/v1/silences", body: createBody(""), st: &silenceClientStub{createID: silenceID}, wantCode: 201},
		{name: "expire", method: "DELETE", target: "/api/v1/silences/prod-2/" + silenceID, st: &silenceClientStub{}, wantCode: 204},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			started := make(chan struct{})
			release := make(chan struct{})
			d := api.Deps{
				Now: func() time.Time { return silenceNow }, Silences: tt.st, MaxSilence: 168 * time.Hour,
				Repoll: func(context.Context, string) {
					close(started)
					<-release
				},
				RepollWait: time.Minute,
			}
			done := make(chan int, 1)
			go func() {
				mux := http.NewServeMux()
				api.Register(mux, &config.Config{Sources: []config.Source{{Name: "prod-2"}}}, &readerFake{}, d)
				req := httptest.NewRequest(tt.method, tt.target, strings.NewReader(tt.body))
				req = req.WithContext(auth.WithUser(req.Context(), alice))
				w := httptest.NewRecorder()
				mux.ServeHTTP(w, req)
				done <- w.Code
			}()
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("source not repolled")
			}
			select {
			case code := <-done:
				t.Fatalf("answered %d before the repoll finished", code)
			case <-time.After(100 * time.Millisecond):
			}
			close(release)
			select {
			case code := <-done:
				if code != tt.wantCode {
					t.Errorf("status = %d, want %d", code, tt.wantCode)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("no answer after the repoll finished")
			}
		})
	}
}

// TestSilenceRepollsSource checks that a silence change makes the source be
// polled again at once, detached from the request, and that a repoll that
// hangs delays the answer no longer than RepollWait.
func TestSilenceRepollsSource(t *testing.T) {
	tests := []struct {
		name, method, target, body string
		st                         *silenceClientStub
		wantCode                   int
		wantRepoll                 bool
	}{
		{name: "create", method: "POST", target: "/api/v1/silences", body: createBody(""), st: &silenceClientStub{createID: silenceID}, wantCode: 201, wantRepoll: true},
		{name: "expire", method: "DELETE", target: "/api/v1/silences/prod-2/" + silenceID, st: &silenceClientStub{}, wantCode: 204, wantRepoll: true},
		{
			name: "create refused", method: "POST", target: "/api/v1/silences", body: createBody(""),
			st: &silenceClientStub{createErr: &silence.AMError{Status: 400, Msg: "bad"}}, wantCode: 502,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			type call struct {
				source string
				ctxErr error
			}
			calls := make(chan call, 1)
			release := make(chan struct{})
			defer close(release)
			d := api.Deps{
				Now: func() time.Time { return silenceNow }, Silences: tt.st, MaxSilence: 168 * time.Hour,
				Repoll: func(ctx context.Context, source string) {
					calls <- call{source, ctx.Err()}
					<-release
				},
				RepollWait: time.Millisecond,
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			done := make(chan int, 1)
			go func() {
				mux := http.NewServeMux()
				api.Register(mux, &config.Config{Sources: []config.Source{{Name: "prod-2"}}}, &readerFake{}, d)
				req := httptest.NewRequestWithContext(ctx, tt.method, tt.target, strings.NewReader(tt.body))
				req = req.WithContext(auth.WithUser(req.Context(), alice))
				w := httptest.NewRecorder()
				mux.ServeHTTP(w, req)
				done <- w.Code
			}()
			select {
			case code := <-done:
				if code != tt.wantCode {
					t.Errorf("status = %d, want %d", code, tt.wantCode)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the answer waits for the repoll")
			}
			if !tt.wantRepoll {
				select {
				case c := <-calls:
					t.Errorf("repolled %s after a failed write", c.source)
				case <-time.After(100 * time.Millisecond):
				}
				return
			}
			select {
			case c := <-calls:
				if c.source != "prod-2" || c.ctxErr != nil {
					t.Errorf("Repoll(%s) with ctx error %v, want prod-2 and a live context", c.source, c.ctxErr)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("source not repolled")
			}
		})
	}
}

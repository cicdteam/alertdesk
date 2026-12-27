// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package silence

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/prometheus/client_golang/prometheus"
	commoncfg "github.com/prometheus/common/config"

	"github.com/cicdteam/alertdesk/internal/config"
)

const testUUID = "0a1b2c3d-0000-4000-8000-0123456789ab"

func newTestClient(t *testing.T, urls ...string) *Client {
	t.Helper()
	cfg := &config.Config{Sources: []config.Source{{
		Name:             "prod-1",
		AlertmanagerURLs: urls,
		HTTPConfig: commoncfg.HTTPClientConfig{
			BasicAuth:       &commoncfg.BasicAuth{Username: "u", Password: "secret"},
			FollowRedirects: true, // the default of a loaded configuration
		},
	}}}
	c, err := NewClient(cfg, NewMetrics(prometheus.NewRegistry()))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	return c
}

func TestCreate(t *testing.T) {
	var gotAuth string
	var gotBody map[string]any
	var gotPath, gotMethod string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		u, p, _ := r.BasicAuth()
		gotAuth = u + ":" + p
		gotBody = nil
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		_, _ = io.WriteString(w, `{"silenceID":"`+testUUID+`"}`)
	}))
	defer srv.Close()
	c := newTestClient(t, srv.URL)
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	s := Silence{
		Matchers:  []Matcher{{Name: "alertname", Value: "A", IsEqual: true}, {Name: "ns", Value: "a|b", IsRegex: true}},
		StartsAt:  start,
		EndsAt:    start.Add(time.Hour),
		CreatedBy: "alice",
		Comment:   "maintenance",
	}
	id, err := c.Create(t.Context(), "prod-1", s)
	if err != nil || id != testUUID {
		t.Fatalf("Create = %q, %v; want %q", id, err, testUUID)
	}
	if gotMethod != http.MethodPost || gotPath != "/api/v2/silences" {
		t.Errorf("request = %s %s", gotMethod, gotPath)
	}
	if gotAuth != "u:secret" {
		t.Errorf("basic auth = %q", gotAuth)
	}
	want := map[string]any{
		"matchers": []any{
			map[string]any{"name": "alertname", "value": "A", "isRegex": false, "isEqual": true},
			map[string]any{"name": "ns", "value": "a|b", "isRegex": true, "isEqual": false},
		},
		"startsAt": "2026-01-02T03:04:05Z", "endsAt": "2026-01-02T04:04:05Z",
		"createdBy": "alice", "comment": "maintenance",
	}
	if diff := cmp.Diff(want, gotBody); diff != "" {
		t.Errorf("body mismatch (-want +got):\n%s", diff)
	}
	s.ID = testUUID
	if _, err := c.Create(t.Context(), "prod-1", s); err != nil {
		t.Fatalf("Create update: %v", err)
	}
	if gotBody["id"] != testUUID {
		t.Errorf("update body id = %v", gotBody["id"])
	}
}

// TestCreateTriesNextPeer: a create moves on only from a peer it could not
// connect to.
func TestCreateTriesNextPeer(t *testing.T) {
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close()
	var calls atomic.Int32
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = io.WriteString(w, `{"silenceID":"`+testUUID+`"}`)
	}))
	defer good.Close()
	c := newTestClient(t, deadURL, good.URL)
	id, err := c.Create(t.Context(), "prod-1", Silence{})
	if err != nil || id != testUUID || calls.Load() != 1 {
		t.Fatalf("Create = %q, %v, good calls %d", id, err, calls.Load())
	}
}

// TestUpdateOfReplacedSilence: Alertmanager takes an update of a silence that
// an extension has replaced already, and then keeps both. One that has only
// ended may go on from now.
func TestUpdateOfReplacedSilence(t *testing.T) {
	t.Parallel()
	const checkout = `"matchers":[{"name":"deployment","value":"checkout","isRegex":false,"isEqual":true},{"name":"namespace","value":"shop","isRegex":false,"isEqual":true}]`
	const api = `"matchers":[{"name":"deployment","value":"api","isRegex":false,"isEqual":true},{"name":"namespace","value":"shop","isRegex":false,"isEqual":true}]`
	silence := func(id, state, matchers string) string {
		return `{"id":"` + id + `","status":{"state":"` + state + `"},` + matchers + `}`
	}
	tests := []struct {
		name string
		list []string // none: no answer in time
		want error
	}{
		{name: "active", list: []string{silence(testUUID, "active", checkout)}},
		{name: "active beside the same of somebody else", list: []string{silence("b", "active", checkout), silence(testUUID, "active", checkout)}},
		{name: "ended", list: []string{silence(testUUID, "expired", checkout)}},
		{name: "ended beside another", list: []string{silence(testUUID, "expired", checkout), silence("b", "active", api)}},
		{name: "ended after the one that replaced it", list: []string{silence(testUUID, "expired", checkout), silence("b", "expired", checkout)}},
		{name: "replaced", list: []string{silence(testUUID, "expired", checkout), silence("b", "active", checkout)}, want: ErrNotFound},
		{name: "replaced by one about to start", list: []string{silence("b", "pending", checkout)}, want: ErrNotFound},
		{name: "not told in time"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var updates atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPost:
					updates.Add(1)
					_, _ = io.WriteString(w, `{"silenceID":"new"}`)
				case tt.list == nil:
					<-r.Context().Done()
				default:
					_, _ = io.WriteString(w, "["+strings.Join(tt.list, ",")+"]")
				}
			}))
			defer srv.Close()
			start := time.Now()
			_, err := newTestClient(t, srv.URL).Create(t.Context(), "prod-1", Silence{ID: testUUID, Matchers: []Matcher{
				{Name: "namespace", Value: "shop", IsEqual: true}, {Name: "deployment", Value: "checkout", IsEqual: true},
			}})
			if !errors.Is(err, tt.want) {
				t.Errorf("Create(update) = %v, want %v", err, tt.want)
			}
			want := int32(1)
			if tt.want != nil {
				want = 0
			}
			if got := updates.Load(); got != want {
				t.Errorf("Create(update) sent %d updates, want %d", got, want)
			}
			if took := time.Since(start); took > matchTimeout+time.Second {
				t.Errorf("Create(update) took %s, want at most about %s", took.Round(time.Millisecond), matchTimeout)
			}
		})
	}
}

// hangUp reads the request and closes the connection without an answer:
// the peer may have stored what it got.
func hangUp(calls *atomic.Int32) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		conn, _, err := http.NewResponseController(w).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	}
}

// TestCreateDoesNotResendAfterSending checks that a create that reached a
// peer is not sent to the next one, which would store a second silence.
func TestCreateDoesNotResendAfterSending(t *testing.T) {
	var firstCalls, secondCalls atomic.Int32
	first := httptest.NewServer(hangUp(&firstCalls))
	defer first.Close()
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		secondCalls.Add(1)
		_, _ = io.WriteString(w, `{"silenceID":"`+testUUID+`"}`)
	}))
	defer second.Close()
	c := newTestClient(t, first.URL, second.URL)
	if _, err := c.Create(t.Context(), "prod-1", Silence{}); !errors.Is(err, ErrUnavailable) {
		t.Errorf("Create = %v, want ErrUnavailable", err)
	}
	if firstCalls.Load() != 1 || secondCalls.Load() != 0 {
		t.Errorf("calls = %d, %d, want 1, 0", firstCalls.Load(), secondCalls.Load())
	}

	// Expiring twice is harmless, so expire still moves on.
	firstCalls.Store(0)
	if err := c.Expire(t.Context(), "prod-1", testUUID); err != nil {
		t.Errorf("Expire = %v, want nil from the second peer", err)
	}
	if firstCalls.Load() != 1 || secondCalls.Load() != 1 {
		t.Errorf("expire calls = %d, %d, want 1, 1", firstCalls.Load(), secondCalls.Load())
	}
}

// TestCreateDoesNotResendAfterAnswer: any answer to a create that reached a
// peer, a 5xx or a 2xx that cannot be read, may come with a stored silence
// (a mesh proxy answers 503 when the upstream resets after the request), so
// the create is not sent to the next peer.
func TestCreateDoesNotResendAfterAnswer(t *testing.T) {
	status := func(code int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }
	}
	for _, tt := range []struct {
		name        string
		first       http.HandlerFunc
		expireMoves bool // expire, which is harmless twice, still moves on
	}{
		{name: "500", first: status(http.StatusInternalServerError), expireMoves: true},
		{name: "502", first: status(http.StatusBadGateway), expireMoves: true},
		{name: "503", first: status(http.StatusServiceUnavailable), expireMoves: true},
		{name: "504", first: status(http.StatusGatewayTimeout), expireMoves: true},
		{name: "cut 2xx body", first: func(w http.ResponseWriter, _ *http.Request) {
			conn, buf, err := http.NewResponseController(w).Hijack()
			if err != nil {
				return
			}
			_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n{\"silenceID\":")
			_ = buf.Flush()
			_ = conn.Close()
		}, expireMoves: true},
		{name: "undecodable 2xx body", first: func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `<html>`)
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			first := httptest.NewServer(tt.first)
			defer first.Close()
			var calls atomic.Int32
			second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				_, _ = io.WriteString(w, `{"silenceID":"`+testUUID+`"}`)
			}))
			defer second.Close()
			c := newTestClient(t, first.URL, second.URL)
			if _, err := c.Create(t.Context(), "prod-1", Silence{}); !errors.Is(err, ErrUnavailable) || calls.Load() != 0 {
				t.Errorf("Create = %v, second peer calls %d, want ErrUnavailable and 0", err, calls.Load())
			}
			if !tt.expireMoves {
				return
			}
			if err := c.Expire(t.Context(), "prod-1", testUUID); err != nil || calls.Load() != 1 {
				t.Errorf("Expire = %v, second peer calls %d, want nil and 1", err, calls.Load())
			}
		})
	}
}

func TestAllPeersDown(t *testing.T) {
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close()
	c := newTestClient(t, deadURL)
	_, err := c.Create(t.Context(), "prod-1", Silence{})
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v, want ErrUnavailable", err)
	}
	if strings.Contains(err.Error(), "http://") {
		t.Errorf("error text has the URL: %v", err)
	}
}

func TestCreateDoesNotRetry4xx(t *testing.T) {
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "bad matcher", http.StatusBadRequest)
	}))
	defer first.Close()
	var calls atomic.Int32
	second := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer second.Close()
	c := newTestClient(t, first.URL, second.URL)
	_, err := c.Create(t.Context(), "prod-1", Silence{})
	ae, ok := errors.AsType[*AMError](err)
	if !ok || ae.Status != 400 || ae.Msg != "bad matcher" {
		t.Fatalf("err = %#v, want AMError{400, bad matcher}", err)
	}
	if calls.Load() != 0 {
		t.Errorf("second peer called %d times", calls.Load())
	}
}

func TestAMErrorMsgCut(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, strings.Repeat("x", 2000))
	}))
	defer srv.Close()
	_, err := newTestClient(t, srv.URL).Create(t.Context(), "prod-1", Silence{})
	ae, ok := errors.AsType[*AMError](err)
	if !ok || len(ae.Msg) != 512 {
		t.Fatalf("err = %#v, want Msg of 512 bytes", err)
	}
}

func TestExpire(t *testing.T) {
	var calls atomic.Int32
	var gotMethod, gotPath string
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		gotMethod, gotPath = r.Method, r.URL.Path
		w.WriteHeader(status)
	}))
	defer srv.Close()
	c := newTestClient(t, srv.URL)
	if err := c.Expire(t.Context(), "prod-1", testUUID); err != nil {
		t.Fatalf("Expire: %v", err)
	}
	if gotMethod != http.MethodDelete || gotPath != "/api/v2/silence/"+testUUID {
		t.Errorf("request = %s %s", gotMethod, gotPath)
	}
	calls.Store(0)
	if err := c.Expire(t.Context(), "prod-1", "../alerts"); err == nil || calls.Load() != 0 {
		t.Errorf("bad id: err = %v, calls = %d", err, calls.Load())
	}
	status = http.StatusNotFound
	if err := c.Expire(t.Context(), "prod-1", testUUID); !errors.Is(err, ErrNotFound) {
		t.Errorf("404: err = %v, want ErrNotFound", err)
	}
}

func TestList(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `[
{"id":"a","status":{"state":"active"},"matchers":[{"name":"x","value":"y","isRegex":false,"isEqual":true}],
 "startsAt":"2026-01-02T03:04:05Z","endsAt":"2026-01-02T04:04:05Z","createdBy":"bob","comment":"c"},
{"id":"b","status":{"state":"expired"}},
{"id":"c","status":{"state":"pending"}}]`)
	}))
	defer srv.Close()
	got, err := newTestClient(t, srv.URL).List(t.Context(), "prod-1")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	want := []Silence{
		{
			Source: "prod-1", ID: "a", State: "active", CreatedBy: "bob", Comment: "c",
			Matchers: []Matcher{{Name: "x", Value: "y", IsEqual: true}},
			StartsAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), EndsAt: time.Date(2026, 1, 2, 4, 4, 5, 0, time.UTC),
		},
		{Source: "prod-1", ID: "c", State: "pending"},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("List mismatch (-want +got):\n%s", diff)
	}
}

// TestListEndPastYear9999: Alertmanager stores and writes such an end, which
// time.Time does not read; one of them must not hide the other silences.
func TestListEndPastYear9999(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `[
{"id":"a","status":{"state":"active"},"startsAt":"2026-01-02T03:04:05Z","endsAt":"12026-01-02T04:04:05.000Z"},
{"id":"b","status":{"state":"active"},"startsAt":"2026-01-02T03:04:05Z","endsAt":"2026-01-02T04:04:05Z"}]`)
	}))
	defer srv.Close()
	got, err := newTestClient(t, srv.URL).List(t.Context(), "prod-1")
	if err != nil || len(got) != 2 {
		t.Fatalf("List() = %+v, %v, want two silences", got, err)
	}
	if want := time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC); !got[0].EndsAt.Equal(want) {
		t.Errorf("EndsAt = %v, want %v", got[0].EndsAt, want)
	}
	if _, err := json.Marshal(got); err != nil {
		t.Errorf("Marshal(List()) = %v, want nil", err)
	}
}

// TestListOfSilentPeers: the browser waits 20 s for the silences of all
// sources, so two dead peers of one source must take well less.
func TestListOfSilentPeers(t *testing.T) {
	t.Parallel()
	silent := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer silent.Close()
	start := time.Now()
	_, err := newTestClient(t, silent.URL, silent.URL).List(t.Context(), "prod-1")
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("List took %s, want at most 10s", took.Round(time.Millisecond))
	}
	if !errors.Is(err, ErrUnavailable) {
		t.Errorf("List() error = %v, want ErrUnavailable", err)
	}
}

// TestRedirect: a 301, 302 or 303 makes a GET of a write, whose 200 says
// nothing about the silence. It is an error then, and one that is certain:
// nothing was written. 307 and 308 keep the method, and reads follow any.
func TestRedirect(t *testing.T) {
	for _, status := range []int{301, 302, 303, 307, 308} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var writes atomic.Int32
			am := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					_, _ = io.WriteString(w, `[]`)
					return
				}
				writes.Add(1)
				_, _ = io.WriteString(w, `{"silenceID":"`+testUUID+`"}`)
			}))
			defer am.Close()
			front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, am.URL+r.URL.Path, status)
			}))
			defer front.Close()
			c := newTestClient(t, front.URL)

			if _, err := c.List(t.Context(), "prod-1"); err != nil {
				t.Errorf("List() = %v, want nil", err)
			}
			_, createErr := c.Create(t.Context(), "prod-1", Silence{})
			expireErr := c.Expire(t.Context(), "prod-1", testUUID)
			if status >= 307 {
				if createErr != nil || expireErr != nil || writes.Load() != 2 {
					t.Errorf("Create() = %v, Expire() = %v, %d writes, want nil, nil, 2", createErr, expireErr, writes.Load())
				}
				return
			}
			for name, err := range map[string]error{"Create": createErr, "Expire": expireErr} {
				ae, ok := errors.AsType[*AMError](err)
				if !ok || ae.Status != status || !strings.Contains(ae.Msg, "alertmanager_urls") {
					t.Errorf("%s() = %v, want AMError %d that names alertmanager_urls", name, err, status)
				}
			}
		})
	}
}

// TestRedirectOfOnePeer: nothing was written behind the redirect, so the next
// peer is asked. When none takes the write, the redirect is the error, unless
// an earlier peer may have expired the silence.
func TestRedirectOfOnePeer(t *testing.T) {
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	}))
	defer redirect.Close()
	var calls atomic.Int32
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = io.WriteString(w, `{"silenceID":"`+testUUID+`"}`)
	}))
	defer good.Close()
	drops := httptest.NewServer(hangUp(&calls))
	defer drops.Close()
	const refused = "http://127.0.0.1:1"

	c := newTestClient(t, redirect.URL, good.URL)
	if id, err := c.Create(t.Context(), "prod-1", Silence{}); err != nil || id != testUUID {
		t.Errorf("Create() with a second good peer = %q, %v, want %q, nil", id, err, testUUID)
	}
	if err := c.Expire(t.Context(), "prod-1", testUUID); err != nil {
		t.Errorf("Expire() with a second good peer = %v, want nil", err)
	}
	if calls.Load() != 2 {
		t.Errorf("the good peer got %d writes, want 2", calls.Load())
	}

	isRedirect := func(err error) bool {
		ae, ok := errors.AsType[*AMError](err)
		return ok && ae.Status == http.StatusFound
	}
	if _, err := newTestClient(t, refused, redirect.URL).Create(t.Context(), "prod-1", Silence{}); !isRedirect(err) {
		t.Errorf("Create() after a refused connection = %v, want the redirect", err)
	}
	if err := newTestClient(t, drops.URL, redirect.URL).Expire(t.Context(), "prod-1", testUUID); isRedirect(err) || !errors.Is(err, ErrUnavailable) {
		t.Errorf("Expire() after a dropped connection = %v, want ErrUnavailable without the redirect", err)
	}
}

func TestRedirectLoop(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Redirect(w, r, r.URL.Path, http.StatusFound)
	}))
	defer srv.Close()
	if _, err := newTestClient(t, srv.URL).List(t.Context(), "prod-1"); err == nil {
		t.Error("List() through a redirect loop = nil, want an error")
	}
	if calls.Load() != 10 {
		t.Errorf("%d requests, want 10", calls.Load())
	}
}

func TestMatchingFilter(t *testing.T) {
	var gotQuery string
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery = r.URL.Path, r.URL.RawQuery
		_, _ = io.WriteString(w, `[{"labels":{"alertname":"A\"b","pod":"p"}}]`)
	}))
	defer srv.Close()
	ms := []Matcher{
		{Name: "alertname", Value: `A"b`, IsEqual: true},
		{Name: "namespace", Value: "shop|pay", IsRegex: true, IsEqual: true},
		{Name: "pod", Value: "x"},
		{Name: "job", Value: "z", IsRegex: true},
	}
	got, _, err := newTestClient(t, srv.URL).Matching(t.Context(), "prod-1", ms)
	if err != nil {
		t.Fatalf("Matching: %v", err)
	}
	if gotPath != "/api/v2/alerts" {
		t.Errorf("path = %q", gotPath)
	}
	wantQ := "filter=alertname%3D%22A%5C%22b%22&filter=namespace%3D~%22shop%7Cpay%22&filter=pod%21%3D%22x%22&filter=job%21~%22z%22"
	if gotQuery != wantQ {
		t.Errorf("query = %q, want %q", gotQuery, wantQ)
	}
	if diff := cmp.Diff([]map[string]string{{"alertname": `A"b`, "pod": "p"}}, got); diff != "" {
		t.Errorf("labels mismatch (-want +got):\n%s", diff)
	}
}

// TestMatchingUnionOfPeers asks every peer: one that has just restarted
// answers an empty list until vmalert resends, and must not hide the alerts
// the others hold.
func TestMatchingUnionOfPeers(t *testing.T) {
	serve := func(body string) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, body)
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close()
	c := newTestClient(t,
		serve(`[]`),
		deadURL,
		serve(`[{"labels":{"pod":"a"}},{"labels":{"pod":"b"}}]`),
		serve(`[{"labels":{"pod":"b"}},{"labels":{"pod":"c"}}]`),
	)
	got, unanswered, err := c.Matching(t.Context(), "prod-1", []Matcher{{Name: "alertname", Value: "A", IsEqual: true}})
	if err != nil {
		t.Fatalf("Matching: %v", err)
	}
	want := []map[string]string{{"pod": "a"}, {"pod": "b"}, {"pod": "c"}}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Matching mismatch (-want +got):\n%s", diff)
	}
	if unanswered != 1 {
		t.Errorf("Matching unanswered = %d, want 1 (the dead peer)", unanswered)
	}

	_, _, err = newTestClient(t, deadURL, deadURL).Matching(t.Context(), "prod-1", nil)
	if !errors.Is(err, ErrUnavailable) {
		t.Errorf("all peers down: err = %v, want ErrUnavailable", err)
	}
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "bad filter", http.StatusBadRequest)
	}))
	defer bad.Close()
	_, _, err = newTestClient(t, deadURL, bad.URL).Matching(t.Context(), "prod-1", nil)
	if ae, ok := errors.AsType[*AMError](err); !ok || ae.Status != 400 {
		t.Errorf("down and 400: err = %v, want AMError 400", err)
	}
}

// TestMatchingDoesNotWaitForSilentPeer: a blackholed peer costs a preview or
// a create at most matchTimeout, and the answer counts it as unanswered.
func TestMatchingDoesNotWaitForSilentPeer(t *testing.T) {
	t.Parallel()
	silent := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer silent.Close()
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `[{"labels":{"pod":"a"}}]`)
	}))
	defer ok.Close()
	start := time.Now()
	got, unanswered, err := newTestClient(t, silent.URL, ok.URL).Matching(t.Context(), "prod-1", nil)
	if took := time.Since(start); took > matchTimeout+time.Second {
		t.Errorf("Matching took %s, want about %s", took.Round(time.Millisecond), matchTimeout)
	}
	if err != nil {
		t.Fatalf("Matching: %v", err)
	}
	if diff := cmp.Diff([]map[string]string{{"pod": "a"}}, got); diff != "" {
		t.Errorf("Matching mismatch (-want +got):\n%s", diff)
	}
	if unanswered != 1 {
		t.Errorf("Matching unanswered = %d, want 1", unanswered)
	}
}

func TestEscapeValue(t *testing.T) {
	if got, want := escapeValue("a\\b\"c\nd"), `a\\b\"c\nd`; got != want {
		t.Errorf("escapeValue = %q, want %q", got, want)
	}
}

func TestUnknownSource(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer srv.Close()
	c := newTestClient(t, srv.URL)
	ctx := context.Background()
	_, e1 := c.Create(ctx, "nope", Silence{})
	e2 := c.Expire(ctx, "nope", testUUID)
	_, e3 := c.List(ctx, "nope")
	_, _, e4 := c.Matching(ctx, "nope", nil)
	for i, err := range []error{e1, e2, e3, e4} {
		if !errors.Is(err, ErrUnknownSource) {
			t.Errorf("call %d: err = %v", i, err)
		}
	}
	if calls.Load() != 0 {
		t.Errorf("requests sent: %d", calls.Load())
	}
}

func TestBodyCap(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "[")
		chunk := strings.Repeat(" ", 1<<20)
		for range 17 {
			_, _ = io.WriteString(w, chunk)
		}
		_, _ = io.WriteString(w, "]")
	}))
	defer srv.Close()
	if _, err := newTestClient(t, srv.URL).List(t.Context(), "prod-1"); err == nil {
		t.Fatal("List of a 17 MiB answer succeeded")
	}
}

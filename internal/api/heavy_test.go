// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package api_test

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cicdteam/alertdesk/internal/api"
	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/store"
)

// heavyPaths are the answers that share one limit.
var heavyPaths = []string{"/api/v1/alerts", "/api/v1/dashboard", "/api/v1/resolve?label.app=web"}

// gatedReaderFake counts the heavy requests that reached the store and holds
// each until gate lets it go. The tests start and release requests one by one,
// with synctest.Wait in between.
type gatedReaderFake struct {
	readerFake
	entered int
	gate    chan struct{}
}

func (r *gatedReaderFake) Alerts(context.Context, store.Filter) (store.Page, error) {
	r.entered++
	<-r.gate
	return store.Page{}, nil
}

func (r *gatedReaderFake) FiringCounts(context.Context) ([]store.FiringCount, error) {
	r.entered++
	<-r.gate
	return nil, nil
}

func heavyMux(r api.Reader) *http.ServeMux {
	mux := http.NewServeMux()
	api.Register(mux, &config.Config{}, r, api.Deps{})
	return mux
}

func TestHeavyAnswersAreBuiltTwoAtATime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rd := &gatedReaderFake{gate: make(chan struct{})}
		mux := heavyMux(rd)
		answered := make(chan int, 9)
		for i := range cap(answered) {
			go func() {
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, heavyPaths[i%len(heavyPaths)], nil))
				answered <- rec.Code
			}()
			synctest.Wait()
		}
		if rd.entered != 2 {
			t.Errorf("requests reading at once = %d, want 2", rd.entered)
		}
		rd.gate <- struct{}{}
		synctest.Wait()
		if rd.entered != 3 || len(answered) != 1 {
			t.Errorf("after one was built: %d entered, %d answered, want 3, 1", rd.entered, len(answered))
		}
		for range cap(answered) - 1 {
			rd.gate <- struct{}{}
			synctest.Wait()
		}
		for range cap(answered) {
			if code := <-answered; code != http.StatusOK {
				t.Errorf("status = %d, want 200", code)
			}
		}
	})
}

// A link by fingerprint reads a few rows, so it does not wait for the answers
// that may read every firing alert, as a link by labels does.
func TestFingerprintLinkNeedsNoSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rd := &gatedReaderFake{gate: make(chan struct{})}
		mux := heavyMux(rd)
		for _, path := range heavyPaths[:2] {
			go mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
			synctest.Wait()
		}
		for _, tc := range []struct {
			query    string
			wantCode int
		}{
			{"fingerprint=aaaaaaaaaaaaaaaa", http.StatusOK},
			{"fingerprint=aaaaaaaaaaaaaaaa&label.app=web", http.StatusOK},
			{"label.app=web", http.StatusInternalServerError}, // waited until its deadline
		} {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/resolve?"+tc.query, nil))
			cancel()
			if rec.Code != tc.wantCode {
				t.Errorf("resolve?%s with every slot taken = %d, want %d", tc.query, rec.Code, tc.wantCode)
			}
		}
		if rd.entered != 2 {
			t.Errorf("requests that read every firing alert = %d, want 2", rd.entered)
		}
		for range heavyPaths[:2] {
			rd.gate <- struct{}{}
			synctest.Wait()
		}
	})
}

// panicReaderFake panics in every heavy read while broken.
type panicReaderFake struct {
	readerFake
	broken bool
}

func (r *panicReaderFake) Alerts(ctx context.Context, f store.Filter) (store.Page, error) {
	if r.broken {
		panic("broken")
	}
	return r.readerFake.Alerts(ctx, f)
}

func TestPanicGivesTheSlotBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rd := &panicReaderFake{broken: true}
		mux := heavyMux(rd)
		serve := func(path string) (code int, panicked bool) {
			defer func() { panicked = recover() != nil }()
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil))
			return rec.Code, false
		}
		paths := []string{"/api/v1/alerts", "/api/v1/resolve?label.app=web"}
		for range 3 {
			for _, path := range paths {
				if code, panicked := serve(path); !panicked {
					t.Errorf("GET %s = %d, want the panic of the reader", path, code)
				}
			}
		}
		rd.broken = false
		for _, path := range paths {
			if code, _ := serve(path); code != http.StatusOK {
				t.Errorf("GET %s after the panics = %d, want 200", path, code)
			}
		}
	})
}

// slowClientStub takes no byte of the body until read is closed.
type slowClientStub struct {
	*httptest.ResponseRecorder
	read chan struct{}
}

func (w slowClientStub) Write(p []byte) (int, error) {
	<-w.read
	return w.ResponseRecorder.Write(p)
}

func TestSlowClientsHoldNoSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mux := heavyMux(&readerFake{})
		read := make(chan struct{})
		defer close(read)
		for range 5 {
			for _, path := range heavyPaths {
				go mux.ServeHTTP(slowClientStub{httptest.NewRecorder(), read}, httptest.NewRequest(http.MethodGet, path, nil))
				synctest.Wait()
			}
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/alerts", nil))
		if rec.Code != http.StatusOK {
			t.Errorf("status beside slow clients = %d, want 200", rec.Code)
		}
	})
}

func TestHeavyAnswerWaitEndsWithTheRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rd := &gatedReaderFake{gate: make(chan struct{})}
		mux := heavyMux(rd)
		for _, path := range heavyPaths[:2] {
			go mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
			synctest.Wait()
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/alerts", nil))
		if got, want := rec.Body.String(), "{\"error\":\"internal error\"}\n"; rec.Code != http.StatusInternalServerError || got != want {
			t.Errorf("answer = %d %q, want 500 %q", rec.Code, got, want)
		}
		if rd.entered != 2 {
			t.Errorf("requests that read = %d, want 2", rd.entered)
		}
		for range heavyPaths[:2] {
			rd.gate <- struct{}{}
			synctest.Wait()
		}
	})
}

// The feed is encoded alert by alert, and must be the JSON of the whole page.
func TestFeedIsTheJSONOfThePage(t *testing.T) {
	alert := func(id int64, summary string) store.Alert {
		return store.Alert{
			ID: id, Alertname: "HighCPU", Labels: map[string]string{"app": "web", "a": "b"},
			Annotations: map[string]string{"summary": summary}, StartsAt: time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC), Hint: json.RawMessage(`{"reason": "x"}`),
		}
	}
	bad := alert(2, "bad")
	bad.StartsAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		page    store.Page
		wantErr bool
	}{
		{name: "nil items", page: store.Page{}},
		{name: "empty", page: store.Page{Items: []store.Alert{}, SilencedHidden: 3, Firing: 4, Resolved: 5}},
		{name: "one", page: store.Page{Items: []store.Alert{alert(1, "cpu")}, NextCursor: "abc"}},
		{name: "several", page: store.Page{Items: []store.Alert{alert(1, "cpu"), alert(2, ""), alert(3, "é")}, Truncated: true}},
		{name: "HTML", page: store.Page{Items: []store.Alert{alert(1, `<b>"a" & 'b'</b> `+"\u2028")}, NextCursor: "<&>"}},
		{name: "bad first", page: store.Page{Items: []store.Alert{bad, alert(1, "cpu")}}, wantErr: true},
		{name: "bad last", page: store.Page{Items: []store.Alert{alert(1, strings.Repeat("long ", 50000)), bad}}, wantErr: true},
	} {
		for _, accept := range []string{"", "gzip"} {
			t.Run(tc.name+" "+accept, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodGet, "/api/v1/alerts", nil)
				req.Header.Set("Accept-Encoding", accept)
				rec := httptest.NewRecorder()
				heavyMux(&readerFake{page: tc.page}).ServeHTTP(rec, req)

				wantCode, want := http.StatusInternalServerError, "{\"error\":\"internal error\"}\n"
				if !tc.wantErr {
					page := tc.page
					if page.Items == nil {
						page.Items = []store.Alert{}
					}
					b, err := json.Marshal(page)
					if err != nil {
						t.Fatalf("json.Marshal() = %v", err)
					}
					wantCode, want = http.StatusOK, string(b)+"\n"
				}
				if rec.Code != wantCode {
					t.Errorf("status = %d, want %d", rec.Code, wantCode)
				}
				if got, want := rec.Header().Get("Content-Length"), strconv.Itoa(rec.Body.Len()); got != want {
					t.Errorf("Content-Length = %q, want %s", got, want)
				}
				if got := decoded(t, rec); got != want {
					t.Errorf("body = %.300q, want %.300q", got, want)
				}
			})
		}
	}
}

// decoded returns the body of rec, unzipped when it is gzipped.
func decoded(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	body := io.Reader(rec.Body)
	if rec.Header().Get("Content-Encoding") == "gzip" {
		zr, err := gzip.NewReader(body)
		if err != nil {
			t.Fatalf("gzip.NewReader() = %v", err)
		}
		body = zr
	}
	got, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("reading the body: %v", err)
	}
	return string(got)
}

func TestHeavyAnswersAreGzipped(t *testing.T) {
	bad := store.Page{Items: []store.Alert{{StartsAt: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)}}}
	good := store.Page{Items: []store.Alert{{Alertname: strings.Repeat("HighCPU", 500)}}}
	for _, tc := range []struct {
		name, path, accept string
		page               store.Page
		wantGzip           bool
		wantCode           int
	}{
		{"feed", "/api/v1/alerts", "gzip, deflate, br", good, true, 200},
		{"dashboard", "/api/v1/dashboard", "gzip", good, true, 200},
		{"no header", "/api/v1/alerts", "", good, false, 200},
		{"other codings", "/api/v1/alerts", "br, x-gzip2", good, false, 200},
		{"refused", "/api/v1/alerts", "br, gzip;q=0", good, false, 200},
		{"refused, spaced", "/api/v1/alerts", "br, GZIP ; Q=0.000", good, false, 200},
		{"weighted", "/api/v1/alerts", "br;q=1.0, gzip;q=0.5", good, true, 200},
		{"bad request", "/api/v1/alerts?status=x", "gzip", good, true, 400},
		{"value JSON cannot hold", "/api/v1/alerts", "gzip", bad, true, 500},
		{"value JSON cannot hold, plain", "/api/v1/alerts", "", bad, false, 500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux := heavyMux(&readerFake{page: tc.page})
			answer := func(accept string) *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodGet, tc.path, nil)
				if accept != "" {
					req.Header.Set("Accept-Encoding", accept)
				}
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, req)
				return rec
			}
			rec := answer(tc.accept)
			h := rec.Header()
			if rec.Code != tc.wantCode {
				t.Errorf("status = %d, want %d", rec.Code, tc.wantCode)
			}
			if got, want := h.Get("Content-Length"), strconv.Itoa(rec.Body.Len()); got != want {
				t.Errorf("Content-Length = %q, want %s", got, want)
			}
			if got := h.Get("Vary"); got != "Accept-Encoding" {
				t.Errorf("Vary = %q, want Accept-Encoding", got)
			}
			if got := h.Get("Content-Type"); got != "application/json" {
				t.Errorf("Content-Type = %q, want application/json", got)
			}
			if got := h.Get("Content-Encoding"); (got == "gzip") != tc.wantGzip || got != "" && got != "gzip" {
				t.Fatalf("Content-Encoding = %q, want gzip: %t", got, tc.wantGzip)
			}
			got := decoded(t, rec)
			if want := answer("").Body.String(); tc.path != "/api/v1/dashboard" && got != want {
				t.Errorf("body = %.200q, want %.200q", got, want)
			}
			if !strings.HasSuffix(got, "}\n") {
				t.Errorf("body ends in %q, want a whole JSON object", got[max(0, len(got)-20):])
			}
		})
	}
}

// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package api_test

import (
	"compress/gzip"
	"context"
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

func TestHeavyAnswersAreBuiltOneAtATime(t *testing.T) {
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
		if rd.entered != 1 {
			t.Errorf("requests reading at once = %d, want 1", rd.entered)
		}
		rd.gate <- struct{}{}
		synctest.Wait()
		if rd.entered != 2 || len(answered) != 1 {
			t.Errorf("after one was built: %d entered, %d answered, want 2, 1", rd.entered, len(answered))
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
		go mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/dashboard", nil))
		synctest.Wait()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/alerts", nil))
		if got, want := rec.Body.String(), "{\"error\":\"internal error\"}\n"; rec.Code != http.StatusInternalServerError || got != want {
			t.Errorf("answer = %d %q, want 500 %q", rec.Code, got, want)
		}
		if rd.entered != 1 {
			t.Errorf("requests that read = %d, want 1", rd.entered)
		}
		rd.gate <- struct{}{}
	})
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
		{"resolve", "/api/v1/resolve?label.app=web", "gzip", good, true, 200},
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
			body := io.Reader(rec.Body)
			if tc.wantGzip {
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
			if want := answer("").Body.String(); tc.path != "/api/v1/dashboard" && string(got) != want {
				t.Errorf("body = %.200q, want %.200q", got, want)
			}
			if !strings.HasSuffix(string(got), "}\n") {
				t.Errorf("body ends in %q, want a whole JSON object", got[max(0, len(got)-20):])
			}
		})
	}
}

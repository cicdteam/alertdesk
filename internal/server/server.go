// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

// Package server assembles the HTTP handlers of alertdesk.
package server

import (
	"context"
	"io/fs"
	"net/http"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/cicdteam/alertdesk/internal/api"
	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/ingest"
	"github.com/cicdteam/alertdesk/web"
)

const (
	readyTimeout = 2 * time.Second
	// requestTimeout bounds every handler and the database queries under
	// it: above the 50 s of the graph and logs handlers, below the 60 s
	// WriteTimeout of the server.
	requestTimeout = 55 * time.Second
	csp            = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; " +
		"object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'"
)

// Pinger reports whether the database is reachable.
type Pinger interface {
	Ping(ctx context.Context) error
}

// Options are the dependencies of the HTTP handlers.
type Options struct {
	Config   *config.Config
	DB       Pinger
	Writer   ingest.AlertWriter
	Reader   api.Reader
	API      api.Deps
	Registry *prometheus.Registry
	Metrics  *ingest.Metrics
	// Auth wraps every /api/ route except the webhook. Plan 1 passes
	// the identity function (auth.mode none); plan 4 passes the session check.
	Auth func(http.Handler) http.Handler
	// AuthRoutes registers the auth routes (login, logout, me) on the main
	// mux; nil = none. They are more specific than the "/api/" pattern,
	// so Auth does not wrap them: login and logout need no session, and me
	// checks the session itself.
	AuthRoutes func(*http.ServeMux)
	// UI is the built app, served at / by web.Handler; nil = no UI routes.
	UI fs.FS
}

// New returns the main handler (healthz, readyz, webhook, API, UI), wrapped
// in a request deadline, http.NewCrossOriginProtection and then the security
// headers, and the metrics handler (/metrics only).
func New(o Options) (main, metrics http.Handler) {
	apiMux := http.NewServeMux()
	api.Register(apiMux, o.Config, o.Reader, o.API)
	// Unknown API paths get a JSON 404 and never reach the UI. GET only, so
	// a wrong method on a known route still answers 405.
	apiMux.HandleFunc("GET /api/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"not found"}` + "\n"))
	})

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), readyTimeout)
		defer cancel()
		if err := o.DB.Ping(ctx); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("not ready"))
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	mux.Handle("/api/v1/webhook/alertmanager/{source}", ingest.NewWebhookHandler(o.Config, o.Writer, o.Metrics))
	if o.AuthRoutes != nil {
		o.AuthRoutes(mux)
	}
	mux.Handle("/api/", o.Auth(apiMux))
	if o.UI != nil {
		mux.Handle("/", web.Handler(o.UI))
	}

	mm := http.NewServeMux()
	mm.Handle("GET /metrics", promhttp.HandlerFor(o.Registry, promhttp.HandlerOpts{}))
	return securityHeaders(http.NewCrossOriginProtection().Handler(withTimeout(mux))), mm
}

// withTimeout gives the request context a deadline, so that a slow query
// does not run on for as long as the client waits.
func withTimeout(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), requestTimeout)
		defer cancel()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// securityHeaders sets the CSP and nosniff headers before next runs, so that
// every response, its errors (403, 401, 404) included, carries them. Answers
// under /api/ also get no-store: alerts and logs must not stay in the
// browser's disk cache after logout.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", csp)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		// ponytail: a path prefix check here, not a wrapper per /api/ mount: it
		// also covers the auth routes, the webhook and the 403 of the
		// cross-origin check, which never reach the API mux.
		if strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

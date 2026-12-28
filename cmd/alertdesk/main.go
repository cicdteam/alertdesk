// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

// Command alertdesk ingests alerts from Alertmanagers into Postgres and serves them.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"

	"github.com/cicdteam/alertdesk/internal/api"
	"github.com/cicdteam/alertdesk/internal/auth"
	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/ingest"
	"github.com/cicdteam/alertdesk/internal/kube"
	"github.com/cicdteam/alertdesk/internal/leader"
	"github.com/cicdteam/alertdesk/internal/logs"
	"github.com/cicdteam/alertdesk/internal/prom"
	"github.com/cicdteam/alertdesk/internal/rules"
	"github.com/cicdteam/alertdesk/internal/series"
	"github.com/cicdteam/alertdesk/internal/server"
	"github.com/cicdteam/alertdesk/internal/silence"
	"github.com/cicdteam/alertdesk/internal/snapshot"
	"github.com/cicdteam/alertdesk/internal/store"
	"github.com/cicdteam/alertdesk/web"
)

var version = "dev"

const (
	startupTimeout  = 2 * time.Minute
	shutdownTimeout = 15 * time.Second
)

func main() {
	cfgPath := flag.String("config", "/etc/alertdesk/config.yaml", "path to the YAML configuration")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return
	}
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	setMemoryLimit()
	if err := run(*cfgPath); err != nil {
		slog.Error("alertdesk failed", "err", err)
		os.Exit(1)
	}
}

func run(cfgPath string) error {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	warnOpenAccess(cfg)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	startCtx, cancel := context.WithTimeout(ctx, startupTimeout)
	st, err := store.Open(startCtx, cfg.DatabaseURL, store.WithLockConns(cfg.Snapshot.Workers))
	if err == nil {
		err = st.Migrate(startCtx)
	}
	cancel()
	if err != nil {
		if st != nil {
			st.Close()
		}
		return fmt.Errorf("preparing database: %w", err)
	}
	defer st.Close()

	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	m := ingest.NewMetrics(reg, cfg.Sources)
	leaderGauge := prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "alertdesk_leader", Help: "1 while this replica is the leader.",
	})
	reg.MustRegister(leaderGauge)
	retentionM := newRetentionMetrics(reg)
	poller, err := ingest.NewPoller(cfg, st, m)
	if err != nil {
		return err
	}

	runner, err := newRunner(cfg, st, reg)
	if err != nil {
		return err
	}

	deps, rulesPoller, capturer, err := newBackends(cfg, st, reg)
	if err != nil {
		return err
	}
	deps.Repoll = poller.PollSource

	h, err := newAuth(cfg.Auth, st, reg)
	if err != nil {
		return err
	}
	mainH, metricsH := server.New(server.Options{
		Config: cfg, DB: st, Writer: st, Reader: st, API: deps, Registry: reg, Metrics: m,
		Auth: h.Middleware, AuthRoutes: h.Register, UI: web.Dist(),
	})
	servers := newServers(cfg, mainH, metricsH)

	errc := make(chan error, len(servers)+1)
	for _, s := range servers {
		go func() {
			slog.Info("listening", "addr", s.Addr)
			if err := s.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
				errc <- fmt.Errorf("serving %s: %w", s.Addr, err)
			}
		}()
	}
	lead := func(ctx context.Context) {
		leadTerm(ctx, leaderGauge, st.Migrate, poller.Run, rulesPoller.Run, capturer.Run, func(ctx context.Context) {
			retentionLoop(ctx, st, retentionM, cfg.Retention, retentionFirst)
		})
	}
	// Snapshot workers run on every replica; the queue and the breaker live in Postgres.
	runnerDone := make(chan struct{})
	go func() {
		defer close(runnerDone)
		runner.Run(ctx)
	}()
	leaderDone := make(chan struct{})
	go func() {
		defer close(leaderDone)
		if err := leader.Run(ctx, st.ConnConfig(), "leader", 5*time.Second, lead); err != nil && ctx.Err() == nil {
			errc <- fmt.Errorf("leader election: %w", err)
		}
	}()

	var runErr error
	select {
	case <-ctx.Done():
	case runErr = <-errc:
		stop()
	}
	shutdown(servers, leaderDone, runnerDone)
	return runErr
}

// leadTerm runs the jobs of the leader until ctx is done or one of them returns
// by itself, as the poller does when it reaches no source: that ends the others
// too. It returns once every job has, so that the lock is given up after the
// last of them. It brings the schema up first: a database lost and created anew
// while alertdesk runs ends every term, and is empty at the next. If that fails
// it returns, so that the lock is given up and the term tried again.
func leadTerm(ctx context.Context, gauge prometheus.Gauge, migrate func(context.Context) error, jobs ...func(context.Context)) {
	mctx, cancel := context.WithTimeout(ctx, startupTimeout)
	err := migrate(mctx)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("preparing database", "err", err)
		}
		return
	}
	gauge.Set(1)
	defer gauge.Set(0)
	slog.Info("became leader")
	ctx, end := context.WithCancel(ctx)
	defer end()
	var wg sync.WaitGroup
	for _, job := range jobs {
		wg.Go(func() {
			defer end()
			job(ctx)
		})
	}
	wg.Wait()
	slog.Info("stopped leading")
}

// newAuth builds the login handlers. Mode none passes no provider and no
// session store. NewLDAP captures slog.Default(), which main has set by now.
func newAuth(cfg config.Auth, st *store.Store, reg prometheus.Registerer) (*auth.Handlers, error) {
	m := auth.NewMetrics(reg)
	if cfg.Mode != "ldap" {
		return auth.New(cfg, nil, nil, m), nil
	}
	p, err := auth.NewLDAP(cfg.LDAP)
	if err != nil {
		return nil, fmt.Errorf("auth.ldap: %w", err)
	}
	return auth.New(cfg, p, st, m), nil
}

func warnOpenAccess(cfg *config.Config) {
	if cfg.Auth.Mode == "none" {
		slog.Warn("auth.mode is none: the API is open to anyone who can reach it")
	}
	if cfg.Auth.Mode != "none" && cfg.Auth.InsecureCookie {
		slog.Warn("auth.insecure_cookie is on: the session cookie is sent over plain http too; use it only for a local setup")
	}
	for _, s := range cfg.Sources {
		switch s.WebhookAuth {
		case "none":
			slog.Warn("webhook_auth is none: the webhook accepts unauthenticated requests", "source", s.Name)
		case "off":
			slog.Info("webhook is off: the source is polled only", "source", s.Name)
		}
	}
}

// newRunner builds one kube.Client per cluster with kubernetes access. A client
// that cannot be built (for example a bad kubeconfig) is a config error.
func newRunner(cfg *config.Config, st *store.Store, reg prometheus.Registerer) (*snapshot.Runner, error) {
	km := kube.NewMetrics(reg)
	clients := make(map[string]snapshot.Kube)
	for _, cl := range cfg.Clusters {
		if cl.Kubernetes == nil {
			continue
		}
		c, err := kube.New(*cl.Kubernetes, kube.Options{Cluster: cl.Name, Keys: cfg.Snapshot.OwnerKeys, Metrics: km})
		if err != nil {
			return nil, fmt.Errorf("cluster %s: %w", cl.Name, err)
		}
		clients[cl.Name] = c
	}
	return snapshot.NewRunner(cfg, st, clients, snapshot.NewMetrics(reg)), nil
}

// newBackends builds the metrics, rules and logs components and the API deps.
func newBackends(cfg *config.Config, st *store.Store, reg prometheus.Registerer) (api.Deps, *rules.Poller, *series.Capturer, error) {
	queriers, fetchers, err := newPromClients(cfg, reg)
	if err != nil {
		return api.Deps{}, nil, nil, err
	}
	sc, err := silence.NewClient(cfg, silence.NewMetrics(reg))
	if err != nil {
		return api.Deps{}, nil, nil, err
	}
	deps := api.Deps{Now: time.Now, Queriers: queriers, Silences: sc, MaxSilence: cfg.Silences.MaxDuration, Version: version}
	if cfg.Logs != nil {
		es, err := logs.NewElastic(cfg.Logs, clusterNames(cfg))
		if err != nil {
			return api.Deps{}, nil, nil, err
		}
		deps.Logs = es
	}
	return deps, rules.NewPoller(cfg, st, fetchers, rules.NewMetrics(reg), slog.Default()),
		series.NewCapturer(cfg, st, queriers, series.NewMetrics(reg)), nil
}

// newPromClients builds one metrics client per cluster with metrics and one
// rules client per rules URL. Errors name the cluster (and the rules index),
// never the URL.
func newPromClients(cfg *config.Config, reg prometheus.Registerer) (map[string]series.Querier, map[store.RuleOrigin]rules.Fetcher, error) {
	pm := prom.NewMetrics(reg)
	queriers := make(map[string]series.Querier)
	fetchers := make(map[store.RuleOrigin]rules.Fetcher)
	for _, cl := range cfg.Clusters {
		if mc := cl.Metrics; mc != nil {
			c, err := prom.New(prom.Options{
				Name: cl.Name, URL: mc.URL, HTTPConfig: mc.HTTPConfig, ExtraLabels: mc.ExtraLabels,
				Timeout: mc.Timeout, Concurrency: mc.Concurrency,
			}, pm)
			if err != nil {
				return nil, nil, fmt.Errorf("cluster %s: metrics: %w", cl.Name, err)
			}
			queriers[cl.Name] = c
		}
		if rc := cl.Rules; rc != nil {
			for i, u := range rc.URLs {
				c, err := prom.New(prom.Options{
					Name: cl.Name, URL: u, HTTPConfig: rc.HTTPConfig, Timeout: 15 * time.Second, Concurrency: 2,
				}, pm)
				if err != nil {
					return nil, nil, fmt.Errorf("cluster %s: rules[%d]: %w", cl.Name, i, err)
				}
				fetchers[store.RuleOrigin{Cluster: cl.Name, Origin: i}] = c
			}
		}
	}
	return queriers, fetchers, nil
}

func clusterNames(cfg *config.Config) []string {
	names := make([]string, len(cfg.Clusters))
	for i, cl := range cfg.Clusters {
		names[i] = cl.Name
	}
	return names
}

// shutdown stops the servers, then waits for the leader (and its poller and
// retention loop) and the snapshot runner so the pool is not closed under in-flight queries and the
// leader gauge and log are final. ctx must already be cancelled.
func shutdown(servers []*http.Server, leaderDone, runnerDone <-chan struct{}) {
	slog.Info("shutting down")
	sctx, scancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer scancel()
	for _, s := range servers {
		if err := s.Shutdown(sctx); err != nil {
			slog.Error("shutting down server", "addr", s.Addr, "err", err)
		}
	}
	for name, done := range map[string]<-chan struct{}{"leader": leaderDone, "snapshot runner": runnerDone} {
		select {
		case <-done:
		case <-sctx.Done():
			slog.Error("did not stop before the shutdown deadline", "component", name)
		}
	}
}

// newServers returns the main server and, unless metrics_listen is empty, the
// metrics server.
func newServers(cfg *config.Config, mainH, metricsH http.Handler) []*http.Server {
	s := []*http.Server{newServer(cfg.Listen, mainH)}
	if cfg.MetricsListen != "" {
		s = append(s, newServer(cfg.MetricsListen, metricsH))
	}
	return s
}

func newServer(addr string, h http.Handler) *http.Server {
	return &http.Server{
		Addr: addr, Handler: h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
}

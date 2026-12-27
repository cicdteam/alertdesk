// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package ingest

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log/slog"
	"mime"
	"net/http"
	"slices"
	"time"

	"golang.org/x/sync/semaphore"

	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/store"
)

const (
	maxBodyBytes = 10 << 20
	// webhookBudget bounds the bytes of the bodies of one source in work at
	// once. Usual bodies are of some KiB, so many of them fit.
	webhookBudget = 2 * maxBodyBytes
	// webhookWait is how long a request waits for room in the budget. Then it
	// answers 503, which Alertmanager retries.
	webhookWait = 5 * time.Second
)

// AlertWriter is satisfied by *store.Store.
type AlertWriter interface {
	UpsertAlerts(ctx context.Context, alerts []store.Alert, o store.UpsertOptions) ([]store.UpsertResult, error)
	RecordWebhook(ctx context.Context, source string) error
	RecordHeartbeat(ctx context.Context, source string, clusters []string) error
}

type webhookPayload struct {
	Alerts alertList `json:"alerts"`
}

type webhookHandler struct {
	cfg *config.Config
	w   AlertWriter
	m   *Metrics
	// budgets holds the webhookBudget of each source: one source, whose token
	// may have leaked, cannot use up the room of the others.
	budgets map[string]*semaphore.Weighted
}

// NewWebhookHandler serves POST /api/v1/webhook/alertmanager/{source}.
func NewWebhookHandler(cfg *config.Config, w AlertWriter, m *Metrics) http.Handler {
	h := &webhookHandler{cfg: cfg, w: w, m: m, budgets: make(map[string]*semaphore.Weighted, len(cfg.Sources))}
	for _, src := range cfg.Sources {
		h.budgets[src.Name] = semaphore.NewWeighted(webhookBudget)
	}
	return h
}

// authorized compares SHA-256 digests so the token length is not leaked.
func authorized(src config.Source, header string) bool {
	if src.WebhookAuth == "none" {
		return true
	}
	if src.WebhookToken == "" {
		return false
	}
	got := sha256.Sum256([]byte(header))
	want := sha256.Sum256([]byte("Bearer " + src.WebhookToken))
	return subtle.ConstantTimeCompare(got[:], want[:]) == 1
}

// check runs the cheap request checks and replies on failure.
func (h *webhookHandler) check(rw http.ResponseWriter, r *http.Request) (config.Source, bool) {
	if r.Method != http.MethodPost {
		rw.Header().Set("Allow", http.MethodPost)
		http.Error(rw, "method not allowed", http.StatusMethodNotAllowed)
		return config.Source{}, false
	}
	// An off source answers like an unknown one: it is polled only.
	src, ok := h.cfg.Source(r.PathValue("source"))
	if !ok || src.WebhookAuth == "off" {
		http.Error(rw, "unknown source", http.StatusNotFound)
		return src, false
	}
	if !authorized(src, r.Header.Get("Authorization")) {
		http.Error(rw, "unauthorized", http.StatusUnauthorized)
		return src, false
	}
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		http.Error(rw, "content type must be application/json", http.StatusUnsupportedMediaType)
		return src, false
	}
	return src, true
}

// filter validates and converts the payload alerts, dropping ignored ones.
// valid counts alerts that passed validation; heartbeats lists the distinct
// clusters of firing heartbeat alerts.
func (h *webhookHandler) filter(src config.Source, alerts []amAlert) (out []store.Alert, valid int, heartbeats []string) {
	for _, a := range alerts {
		reason, trimmedLabels, trimmedAnnotations := validateAlert(&a)
		if reason != "" {
			h.m.rejected.WithLabelValues(src.Name, reason).Inc()
			continue
		}
		h.m.countTrimmed(src.Name, trimmedLabels, trimmedAnnotations)
		valid++
		name := a.Labels["alertname"]
		isHeartbeat := h.cfg.HeartbeatOn() && name == h.cfg.HeartbeatAlertname
		if isHeartbeat && a.Status == string(store.StatusFiring) {
			heartbeats = addCluster(heartbeats, src, a.Labels)
		}
		if isHeartbeat || slices.Contains(h.cfg.IgnoreAlertnames, name) {
			continue
		}
		sa := toStoreAlert(h.cfg, src, a, h.m)
		h.m.received.WithLabelValues(src.Name, string(store.OriginWebhook), string(sa.Status)).Inc()
		out = append(out, sa)
	}
	return out, valid, heartbeats
}

func (h *webhookHandler) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	src, ok := h.check(rw, r)
	if !ok {
		return
	}
	size := r.ContentLength
	if size < 0 || size > maxBodyBytes {
		size = maxBodyBytes // not told, or cut there below
	}
	wctx, cancel := context.WithTimeout(r.Context(), webhookWait)
	defer cancel()
	if err := h.budgets[src.Name].Acquire(wctx, size); err != nil {
		slog.Warn("too many webhook bodies at once", "source", src.Name)
		http.Error(rw, "too many requests in work", http.StatusServiceUnavailable)
		return
	}
	defer h.budgets[src.Name].Release(size)
	var p webhookPayload
	if err := json.NewDecoder(http.MaxBytesReader(rw, r.Body, maxBodyBytes)).Decode(&p); err != nil {
		if errors.Is(err, errTooManyAlerts) {
			http.Error(rw, errTooManyAlerts.Error(), http.StatusRequestEntityTooLarge)
			return
		}
		if _, tooBig := errors.AsType[*http.MaxBytesError](err); tooBig {
			http.Error(rw, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(rw, "malformed JSON", http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	out, valid, heartbeats := h.filter(src, p.Alerts)
	if len(p.Alerts) > 0 && valid == 0 {
		http.Error(rw, "no valid alerts", http.StatusBadRequest)
		return
	}
	if len(heartbeats) > 0 {
		if err := h.w.RecordHeartbeat(ctx, src.Name, heartbeats); err != nil {
			slog.Error("recording heartbeat", "source", src.Name, "err", err)
		}
	}
	if len(out) > 0 {
		if _, err := h.w.UpsertAlerts(ctx, out, store.UpsertOptions{Origin: store.OriginWebhook}); err != nil {
			slog.Error("storing webhook alerts", "source", src.Name, "err", err)
			http.Error(rw, "storage unavailable", http.StatusServiceUnavailable)
			return
		}
	}
	if err := h.w.RecordWebhook(ctx, src.Name); err != nil {
		slog.Error("recording webhook", "source", src.Name, "err", err)
	}
	rw.WriteHeader(http.StatusOK)
}

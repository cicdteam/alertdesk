// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"
	commoncfg "github.com/prometheus/common/config"

	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/store"
	"github.com/cicdteam/alertdesk/internal/store/storetest"
)

// amFake serves GET /api/v2/alerts like an Alertmanager peer.
type amFake struct {
	srv *httptest.Server

	mu     sync.Mutex
	body   string // JSON array
	code   int
	query  string
	auth   string
	delay  time.Duration
	hits   int
	prefix string
}

func newAMFake(t *testing.T, alerts ...map[string]any) *amFake {
	t.Helper()
	f := &amFake{code: http.StatusOK}
	f.set(alerts...)
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		body, code, delay := f.body, f.code, f.delay
		f.query, f.auth = r.URL.RawQuery, r.Header.Get("Authorization")
		f.hits++
		f.mu.Unlock()
		if r.URL.Path != f.prefix+"/api/v2/alerts" {
			http.NotFound(w, r)
			return
		}
		time.Sleep(delay)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *amFake) set(alerts ...map[string]any) {
	if alerts == nil {
		alerts = []map[string]any{}
	}
	b, _ := json.Marshal(alerts)
	f.mu.Lock()
	f.body = string(b)
	f.mu.Unlock()
}

func (f *amFake) setRaw(code int, body string) {
	f.mu.Lock()
	f.code, f.body = code, body
	f.mu.Unlock()
}

func (f *amFake) seen() (query, auth string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.query, f.auth
}

func amJSON(fp, name, startsAt, state string, silenced ...string) map[string]any {
	if silenced == nil {
		silenced = []string{}
	}
	return map[string]any{
		"labels":       map[string]string{"alertname": name},
		"annotations":  map[string]string{},
		"startsAt":     startsAt,
		"endsAt":       "2026-12-17T11:00:00.000Z",
		"updatedAt":    startsAt,
		"generatorURL": "http://prom/graph",
		"fingerprint":  fp,
		"receivers":    []map[string]string{{"name": "alertdesk"}},
		"status":       map[string]any{"state": state, "silencedBy": silenced, "inhibitedBy": []string{}},
	}
}

const startA = "2026-12-17T10:00:00.000Z"

type pollEnv struct {
	cfg *config.Config
	s   *store.Store
	m   *Metrics
	p   *Poller
}

func newPollEnv(t *testing.T, mod func(*config.Source), urls ...string) *pollEnv {
	t.Helper()
	cfg := testConfig()
	cfg.PollInterval = time.Second
	cfg.PollGrace = 2 * time.Second
	cfg.Sources[0].AlertmanagerURLs = urls
	if mod != nil {
		mod(&cfg.Sources[0])
	}
	s := storetest.New(t)
	m := NewMetrics(prometheus.NewRegistry(), cfg.Sources)
	p, err := NewPoller(cfg, s, m)
	if err != nil {
		t.Fatalf("NewPoller() = %v", err)
	}
	return &pollEnv{cfg: cfg, s: s, m: m, p: p}
}

func (e *pollEnv) conn(t *testing.T) *pgx.Conn {
	t.Helper()
	ctx := context.Background()
	c, err := pgx.ConnectConfig(ctx, e.s.ConnConfig())
	if err != nil {
		t.Fatalf("connecting: %v", err)
	}
	t.Cleanup(func() { _ = c.Close(ctx) })
	return c
}

func (e *pollEnv) sql(t *testing.T, q string, args ...any) {
	t.Helper()
	if _, err := e.conn(t).Exec(context.Background(), q, args...); err != nil {
		t.Fatalf("exec %q: %v", q, err)
	}
}

func (e *pollEnv) count(t *testing.T, where string) int {
	t.Helper()
	var n int
	if err := e.conn(t).QueryRow(context.Background(), "SELECT count(*) FROM alerts WHERE "+where).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

// row returns the single row of source/fingerprint.
func (e *pollEnv) row(t *testing.T, source, fp string) store.Alert {
	t.Helper()
	var id int64
	if err := e.conn(t).QueryRow(context.Background(), "SELECT id FROM alerts WHERE source=$1 AND fingerprint=$2", source, fp).Scan(&id); err != nil {
		t.Fatalf("finding %s/%s: %v", source, fp, err)
	}
	a, err := e.s.Alert(context.Background(), id)
	if err != nil {
		t.Fatalf("Alert(%d) = %v", id, err)
	}
	return a
}

// heartbeatAt returns the last heartbeat of cluster of source prod-1, or nil.
func (e *pollEnv) heartbeatAt(t *testing.T, cluster string) *time.Time {
	t.Helper()
	var hb *time.Time
	err := e.conn(t).QueryRow(context.Background(),
		"SELECT last_at FROM heartbeats WHERE source='prod-1' AND cluster=$1", cluster).Scan(&hb)
	if err != nil && err != pgx.ErrNoRows {
		t.Fatalf("reading heartbeat: %v", err)
	}
	return hb
}

func (e *pollEnv) pollStatus(t *testing.T) (okAt *time.Time, errText string) {
	t.Helper()
	err := e.conn(t).QueryRow(context.Background(),
		"SELECT last_poll_ok_at, last_poll_error FROM source_status WHERE source='prod-1'").Scan(&okAt, &errText)
	if err != nil {
		t.Fatalf("reading poll status: %v", err)
	}
	return okAt, errText
}

// webhookUpsert stores a firing alert the way the webhook would.
func (e *pollEnv) webhookUpsert(t *testing.T, fp, name, startsAt string) {
	t.Helper()
	st, err := time.Parse(time.RFC3339Nano, startsAt)
	if err != nil {
		t.Fatalf("parsing %q: %v", startsAt, err)
	}
	a := validAlert()
	a.Fingerprint, a.StartsAt = fp, st
	a.Labels = map[string]string{"alertname": name}
	_, err = e.s.UpsertAlerts(context.Background(),
		[]store.Alert{toStoreAlert(e.cfg, e.cfg.Sources[0], a, e.m)}, store.UpsertOptions{Origin: store.OriginWebhook})
	if err != nil {
		t.Fatalf("UpsertAlerts() = %v", err)
	}
}

func (e *pollEnv) poll() { e.p.PollOnce(context.Background()) }

func TestPollInsertsMissing(t *testing.T) {
	am := newAMFake(t, amJSON("0123456789abcdef", "HighCPU", startA, "active"))
	e := newPollEnv(t, nil, am.srv.URL)
	e.poll()
	got := e.row(t, "prod-1", "0123456789abcdef")
	if got.Status != store.StatusFiring || got.Cluster != "prod-1" || got.State != "active" || got.Alertname != "HighCPU" {
		t.Errorf("row = %s/%s/%s/%s, want firing/prod-1/active/HighCPU", got.Status, got.Cluster, got.State, got.Alertname)
	}
	if v := testutil.ToFloat64(e.m.received.WithLabelValues("prod-1", "poll", "firing")); v != 1 {
		t.Errorf("received_total{poll,firing} = %v, want 1", v)
	}
	if okAt, text := e.pollStatus(t); okAt == nil || text != "" {
		t.Errorf("poll status ok=%v err=%q, want ok set and no error", okAt, text)
	}
	if v := testutil.ToFloat64(e.m.pollLastSuccess.WithLabelValues("prod-1")); v == 0 {
		t.Error("poll_last_success_timestamp_seconds not set")
	}
}

func TestPollStoresSuppression(t *testing.T) {
	am := newAMFake(t, amJSON("0123456789abcdef", "HighCPU", startA, "suppressed", "s1"))
	e := newPollEnv(t, nil, am.srv.URL)
	e.poll()
	got := e.row(t, "prod-1", "0123456789abcdef")
	if got.State != "suppressed" || len(got.SilencedBy) != 1 || got.SilencedBy[0] != "s1" {
		t.Errorf("row = %s %v, want suppressed [s1]", got.State, got.SilencedBy)
	}
	am.set(amJSON("0123456789abcdef", "HighCPU", startA, "active"))
	e.poll()
	got = e.row(t, "prod-1", "0123456789abcdef")
	if got.State != "active" || len(got.SilencedBy) != 0 {
		t.Errorf("row = %s %v, want active []", got.State, got.SilencedBy)
	}
}

func TestPollStoresUnknownStateAsActive(t *testing.T) {
	am := newAMFake(t,
		amJSON("0123456789abcdef", "Bad", startA, "weird"),
		amJSON("0123456789abcde0", "Good", startA, "active"))
	e := newPollEnv(t, nil, am.srv.URL)
	e.poll()
	if n := e.count(t, "true"); n != 2 {
		t.Errorf("rows = %d, want 2", n)
	}
	if got := e.row(t, "prod-1", "0123456789abcdef"); got.State != "active" {
		t.Errorf("state of unknown-state alert = %q, want active", got.State)
	}
	if v := testutil.ToFloat64(e.m.rejected.WithLabelValues("prod-1", "state")); v != 1 {
		t.Errorf("rejected_total{state} = %v, want 1", v)
	}
}

// An alert whose annotation grows past the value limit while it keeps firing
// stays firing, with the annotation cut.
func TestPollKeepsAlertWithGrownAnnotation(t *testing.T) {
	am := newAMFake(t, amJSON("0123456789abcdef", "HighCPU", startA, "active"))
	e := newPollEnv(t, nil, am.srv.URL)
	e.poll()
	e.sql(t, "UPDATE alerts SET last_seen_at = now() - interval '1 hour'")
	big := amJSON("0123456789abcdef", "HighCPU", startA, "active")
	big["annotations"] = map[string]string{"description": strings.Repeat("x", annotationLimits.maxVal+1)}
	am.set(big)
	e.poll()
	got := e.row(t, "prod-1", "0123456789abcdef")
	if got.Status != store.StatusFiring {
		t.Errorf("status = %s/%q, want firing", got.Status, got.ResolvedBy)
	}
	if n := len(got.Annotations["description"]); n != annotationLimits.maxVal {
		t.Errorf("description length = %d, want %d", n, annotationLimits.maxVal)
	}
	if v := testutil.ToFloat64(e.m.trimmed.WithLabelValues("prod-1", "annotations")); v != 1 {
		t.Errorf("trimmed{annotations} = %v, want 1", v)
	}
}

// randomText returns n random letters and digits. Repeated ones would not do
// for an index limit: Postgres compresses them.
func randomText(n int) string {
	const chars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	rnd := rand.New(rand.NewPCG(1, 2))
	b := make([]byte, n)
	for i := range b {
		b[i] = chars[rnd.IntN(len(chars))]
	}
	return string(b)
}

// The labels that are index keys must fit into an index row at any length:
// one alert that Postgres refuses stops every alert stored with it.
func TestPollStoresAlertsNextToLongLabel(t *testing.T) {
	for _, label := range []string{"alertname", "node", "namespace"} {
		for _, size := range []int{labelLimits.maxVal, labelLimits.maxVal + 1, 4096} {
			t.Run(fmt.Sprintf("%s of %d", label, size), func(t *testing.T) {
				long := amJSON("0000000000000000", "Long", startA, "active")
				labels := map[string]string{"alertname": "Long", "severity": "info"}
				labels[label] = randomText(size)
				long["labels"] = labels
				am := newAMFake(t, long, amJSON("0123456789abcdef", "HighCPU", startA, "active"))
				e := newPollEnv(t, nil, am.srv.URL)
				e.poll()
				if _, text := e.pollStatus(t); text != "" {
					t.Errorf("poll error = %q, want none", text)
				}
				if n := e.count(t, "status='firing'"); n != 2 {
					t.Errorf("firing alerts = %d, want 2", n)
				}
			})
		}
	}
}

// An answer that breaks off keeps the alerts read before the break, and
// counts as a failed poll, so that it closes nothing.
func TestPollStoresAlertsBeforeBreak(t *testing.T) {
	am := newAMFake(t)
	one, err := json.Marshal(amJSON("0123456789abcdef", "HighCPU", startA, "active"))
	if err != nil {
		t.Fatal(err)
	}
	am.setRaw(http.StatusOK, "["+string(one)+`,{"labels":{"alertname":`)
	e := newPollEnv(t, nil, am.srv.URL)
	e.webhookUpsert(t, "1111111111111111", "Unlisted", startA)
	e.poll()
	if got := e.row(t, "prod-1", "0123456789abcdef"); got.Status != store.StatusFiring {
		t.Errorf("status of the alert read = %s, want firing", got.Status)
	}
	if got := e.row(t, "prod-1", "1111111111111111"); got.Status != store.StatusFiring {
		t.Errorf("status of the alert not listed = %s, want firing", got.Status)
	}
	if okAt, text := e.pollStatus(t); okAt != nil || !strings.Contains(text, "unexpected EOF") {
		t.Errorf("poll status ok=%v err=%q, want a failure with unexpected EOF", okAt, text)
	}
}

func TestFetchStopsAtMaxAlerts(t *testing.T) {
	tests := []struct {
		name    string
		n       int
		want    int
		wantErr bool
	}{
		{name: "at the limit", n: maxAlerts, want: maxAlerts},
		{name: "over the limit", n: maxAlerts + 1, want: maxAlerts, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			am := newAMFake(t)
			am.setRaw(http.StatusOK, "["+strings.TrimSuffix(strings.Repeat("{},", tt.n), ",")+"]")
			cfg := testConfig()
			p, err := NewPoller(cfg, nil, NewMetrics(prometheus.NewRegistry(), cfg.Sources))
			if err != nil {
				t.Fatalf("NewPoller() = %v", err)
			}
			got, err := p.fetch(context.Background(), cfg.Sources[0], am.srv.URL)
			if len(got) != tt.want {
				t.Errorf("fetch() returned %d alerts, want %d", len(got), tt.want)
			}
			if errors.Is(err, errTooManyAlerts) != tt.wantErr || (err != nil) != tt.wantErr {
				t.Errorf("fetch() error = %v, want errTooManyAlerts: %v", err, tt.wantErr)
			}
		})
	}
}

// The alerts of all peers are held at once, so each must be within its limits
// as soon as it is read, and still be counted as trimmed.
func TestPollTrimsAlertsAsRead(t *testing.T) {
	big := amJSON("0123456789abcdef", "HighCPU", startA, "active")
	labels, annotations := map[string]string{"alertname": "HighCPU"}, map[string]string{}
	for i := range 500 {
		labels[fmt.Sprintf("l%03d", i)] = "v"
		annotations[fmt.Sprintf("a%03d", i)] = "v"
	}
	big["labels"], big["annotations"] = labels, annotations
	am := newAMFake(t, big)
	e := newPollEnv(t, nil, am.srv.URL)
	got, err := e.p.fetch(context.Background(), e.cfg.Sources[0], am.srv.URL)
	if err != nil || len(got) != 1 {
		t.Fatalf("fetch() = %d alerts, %v, want 1 and no error", len(got), err)
	}
	if n, m := len(got[0].Labels), len(got[0].Annotations); n != labelLimits.maxN || m != annotationLimits.maxN {
		t.Errorf("fetch() kept %d labels and %d annotations, want %d and %d", n, m, labelLimits.maxN, annotationLimits.maxN)
	}
	e.poll()
	for _, part := range []string{"labels", "annotations"} {
		if v := testutil.ToFloat64(e.m.trimmed.WithLabelValues("prod-1", part)); v != 1 {
			t.Errorf("trimmed{%s} = %v, want 1", part, v)
		}
	}
}

func TestPollURLPathPrefix(t *testing.T) {
	am := newAMFake(t, amJSON("0123456789abcdef", "HighCPU", startA, "active"))
	am.prefix = "/alertmanager"
	e := newPollEnv(t, nil, am.srv.URL+"/alertmanager")
	e.poll()
	if n := e.count(t, "true"); n != 1 {
		t.Errorf("rows = %d, want 1 (request must go to <prefix>/api/v2/alerts)", n)
	}
}

func TestTruncateErrTextKeepsUTF8(t *testing.T) {
	in := strings.Repeat("a", errTextLimit-1) + "éé"
	got := truncateErrText(in)
	if !utf8.ValidString(got) || len(got) > errTextLimit {
		t.Errorf("truncateErrText() len %d valid=%v, want <=%d valid", len(got), utf8.ValidString(got), errTextLimit)
	}
	if got != strings.Repeat("a", errTextLimit-1) {
		t.Errorf("truncateErrText() = %q..., want the 499 ASCII bytes", got[:10])
	}
}

func TestPollCancelledIsNotAFailure(t *testing.T) {
	am := newAMFake(t)
	e := newPollEnv(t, nil, am.srv.URL)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	e.p.PollOnce(ctx)
	if v := testutil.ToFloat64(e.m.pollErrors.WithLabelValues("prod-1")); v != 0 {
		t.Errorf("poll_errors_total = %v, want 0", v)
	}
	if n := e.count(t, "true"); n != 0 {
		t.Fatalf("rows = %d, want 0", n)
	}
	var n int
	if err := e.conn(t).QueryRow(context.Background(), "SELECT count(*) FROM source_status").Scan(&n); err != nil || n != 0 {
		t.Errorf("source_status rows = %d, %v, want 0 (RecordPoll must not run)", n, err)
	}
}

func TestPollObservesDuration(t *testing.T) {
	am := newAMFake(t)
	e := newPollEnv(t, nil, am.srv.URL)
	e.poll()
	var m dto.Metric
	if err := e.m.pollDuration.WithLabelValues("prod-1").(prometheus.Metric).Write(&m); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if got := m.GetHistogram().GetSampleCount(); got != 1 {
		t.Errorf("poll_duration_seconds sample count = %d, want 1", got)
	}
}

func TestPollKeepsRecentlySeenUnknownSource(t *testing.T) {
	am := newAMFake(t)
	e := newPollEnv(t, nil, am.srv.URL)
	a := toStoreAlert(e.cfg, config.Source{Name: "new", Cluster: "new"}, validAlert(), e.m)
	if _, err := e.s.UpsertAlerts(context.Background(), []store.Alert{a}, store.UpsertOptions{Origin: store.OriginWebhook}); err != nil {
		t.Fatalf("UpsertAlerts() = %v", err)
	}
	e.poll()
	if got := e.row(t, "new", "0123456789abcdef"); got.Status != store.StatusFiring {
		t.Errorf("recently seen row of unknown source = %s, want firing", got.Status)
	}
}

func TestPollUsesReceiverFilter(t *testing.T) {
	am := newAMFake(t)
	e := newPollEnv(t, func(s *config.Source) { s.Receiver = "alert desk|x" }, am.srv.URL)
	e.poll()
	if q, _ := am.seen(); q != "receiver=alert+desk%7Cx" {
		t.Errorf("query = %q, want receiver=alert+desk%%7Cx", q)
	}
}

func TestPollGraceKeepsRecentlySeen(t *testing.T) {
	am := newAMFake(t, amJSON("0123456789abcdef", "HighCPU", startA, "active"))
	e := newPollEnv(t, nil, am.srv.URL)
	e.poll()
	seen := e.row(t, "prod-1", "0123456789abcdef")
	am.set()
	e.poll()
	if got := e.row(t, "prod-1", "0123456789abcdef"); got.Status != store.StatusFiring {
		t.Fatalf("status after one empty poll = %s, want firing", got.Status)
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(300 * time.Millisecond)
		e.poll()
		if e.row(t, "prod-1", "0123456789abcdef").Status == store.StatusResolved {
			break
		}
	}
	got := e.row(t, "prod-1", "0123456789abcdef")
	if got.Status != store.StatusResolved || got.ResolvedBy != "poll" || !got.EndsAt.Equal(seen.LastSeenAt) {
		t.Errorf("row = %s/%s ends %v, want resolved/poll ends %v", got.Status, got.ResolvedBy, got.EndsAt, seen.LastSeenAt)
	}
}

// pollsKeepFiring polls for d and fails the test once fp is not firing.
func (e *pollEnv) pollsKeepFiring(t *testing.T, fp string, d time.Duration) {
	t.Helper()
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		e.poll()
		if got := e.row(t, "prod-1", fp); got.Status != store.StatusFiring {
			t.Fatalf("status within poll_grace of the first clean poll = %s/%s, want firing", got.Status, got.ResolvedBy)
		}
	}
}

// pollUntilResolved polls until fp is resolved, for up to 5 s.
func (e *pollEnv) pollUntilResolved(t *testing.T, fp string) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		e.poll()
		got := e.row(t, "prod-1", fp)
		if got.Status == store.StatusResolved {
			if got.ResolvedBy != "poll" {
				t.Errorf("resolved by %q, want poll", got.ResolvedBy)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("still firing after 5 s of clean polls")
		}
	}
}

// TestPollNoResolveRightAfterOutage: an Alertmanager back from an outage
// lists nothing until Prometheus re-sends, so absence closes an alert only
// once the source has answered cleanly for a whole poll_grace.
func TestPollNoResolveRightAfterOutage(t *testing.T) {
	am := newAMFake(t, amJSON("0123456789abcdef", "HighCPU", startA, "active"))
	e := newPollEnv(t, nil, am.srv.URL)
	e.cfg.PollGrace = time.Second
	e.poll()
	am.setRaw(http.StatusServiceUnavailable, "restarting")
	for end := time.Now().Add(e.cfg.PollGrace + 300*time.Millisecond); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		e.poll()
	}
	am.setRaw(http.StatusOK, "[]")
	e.pollsKeepFiring(t, "0123456789abcdef", e.cfg.PollGrace/2)
	e.pollUntilResolved(t, "0123456789abcdef")
}

// TestPollFirstGraceAfterStartResolvesNothing: a new poller has seen no clean
// poll yet, so it closes nothing for its first poll_grace, however long ago
// an alert was last seen.
func TestPollFirstGraceAfterStartResolvesNothing(t *testing.T) {
	am := newAMFake(t)
	e := newPollEnv(t, nil, am.srv.URL)
	e.cfg.PollGrace = time.Second
	e.webhookUpsert(t, "0123456789abcdef", "Stale", startA)
	e.sql(t, "UPDATE alerts SET last_seen_at = now() - interval '1 hour'")
	e.pollsKeepFiring(t, "0123456789abcdef", e.cfg.PollGrace/2)
	e.pollUntilResolved(t, "0123456789abcdef")
}

// TestPollRunStartsStreakOver: a replica that leads again did not watch the
// sources while another led, so its clean streak starts over.
func TestPollRunStartsStreakOver(t *testing.T) {
	am := newAMFake(t)
	e := newPollEnv(t, nil, am.srv.URL)
	e.cfg.PollGrace = time.Second
	e.poll()
	time.Sleep(e.cfg.PollGrace)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	e.p.Run(ctx) // a leader term that ends at once
	e.webhookUpsert(t, "0123456789abcdef", "Stale", startA)
	e.sql(t, "UPDATE alerts SET last_seen_at = now() - interval '1 hour'")
	e.pollsKeepFiring(t, "0123456789abcdef", e.cfg.PollGrace/2)
}

// TestPollSourceResolvesNothingStale: a re-poll may run on a replica that does
// not lead, whose few polls cannot vouch for the source in between, so only
// the leader's polls close alerts by poll_grace.
func TestPollSourceResolvesNothingStale(t *testing.T) {
	am := newAMFake(t)
	e := newPollEnv(t, nil, am.srv.URL)
	e.cfg.PollGrace = time.Second
	e.webhookUpsert(t, "0123456789abcdef", "Stale", startA)
	e.sql(t, "UPDATE alerts SET last_seen_at = now() - interval '1 hour'")
	ctx := context.Background()
	e.p.PollSource(ctx, "prod-1")
	time.Sleep(e.cfg.PollGrace)
	e.p.PollSource(ctx, "prod-1")
	if got := e.row(t, "prod-1", "0123456789abcdef"); got.Status != store.StatusFiring {
		t.Errorf("status after re-polls a poll_grace apart = %s/%s, want firing", got.Status, got.ResolvedBy)
	}
}

// resolveSpy passes every call to the store and records the resolver calls.
type resolveSpy struct {
	PollStore
	mu         sync.Mutex
	now        time.Time // the latest Now result: the start of the running poll
	byRules    []rulesCall
	byRulesErr error // if set, ResolveByRules fails with it instead
	stale      int
}

// rulesCall is one ResolveByRules call; atStart says its pollStart was the
// start of the poll.
type rulesCall struct {
	source  string
	atStart bool
}

func (s *resolveSpy) Now(ctx context.Context) (time.Time, error) {
	now, err := s.PollStore.Now(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.now = now
	return now, err
}

func (s *resolveSpy) ResolveByRules(ctx context.Context, source string, pollStart time.Time) (int64, error) {
	s.mu.Lock()
	s.byRules = append(s.byRules, rulesCall{source, pollStart.Equal(s.now)})
	err := s.byRulesErr
	s.mu.Unlock()
	if err != nil {
		return 0, err
	}
	return s.PollStore.ResolveByRules(ctx, source, pollStart)
}

func (s *resolveSpy) ResolveStale(ctx context.Context, source string, cutoff time.Time) (int64, error) {
	s.mu.Lock()
	s.stale++
	s.mu.Unlock()
	return s.PollStore.ResolveStale(ctx, source, cutoff)
}

// calls returns the ResolveByRules calls and the number of ResolveStale calls.
func (s *resolveSpy) calls() ([]rulesCall, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.byRules), s.stale
}

// spy routes the store calls of the poller of e through a resolveSpy.
func (e *pollEnv) spy() *resolveSpy {
	s := &resolveSpy{PollStore: e.s}
	e.p.store = s
	return s
}

// TestPollResolvesByRulesOnCleanScheduledPoll: the rule check does not wait
// for a clean streak, so the first poll of a leader term already closes an
// absent alert whose rule is idle.
func TestPollResolvesByRulesOnCleanScheduledPoll(t *testing.T) {
	am := newAMFake(t)
	e := newPollEnv(t, nil, am.srv.URL)
	e.webhookUpsert(t, "0123456789abcdef", "Down", startA)
	e.sql(t, "UPDATE alerts SET last_seen_at = now() - interval '1 minute'")
	e.sql(t, `INSERT INTO rules (cluster, origin, group_name, name, expr, labels, annotations, last_evaluation)
		VALUES ('prod-1', 0, 'g', 'Down', 'vector(1)', '{}', '{}', now())`)
	e.sql(t, "INSERT INTO rule_sources (cluster, origin, last_ok_at) VALUES ('prod-1', 0, now())")
	spy := e.spy()
	e.poll()
	byRules, stale := spy.calls()
	if want := []rulesCall{{"prod-1", true}}; !slices.Equal(byRules, want) {
		t.Errorf("ResolveByRules calls = %v, want %v", byRules, want)
	}
	if stale != 0 {
		t.Errorf("ResolveStale calls = %d, want 0 within the first poll_grace", stale)
	}
	if got := e.row(t, "prod-1", "0123456789abcdef"); got.Status != store.StatusResolved || got.ResolvedBy != "rules" {
		t.Errorf("row = %s/%s, want resolved/rules", got.Status, got.ResolvedBy)
	}
}

// TestPollResolvesByRulesOfActiveRule: a poll closes an absent alert whose
// rule still fires another one as soon as it lists that one, not while a
// restarted Alertmanager lists none.
func TestPollResolvesByRulesOfActiveRule(t *testing.T) {
	am := newAMFake(t)
	e := newPollEnv(t, nil, am.srv.URL)
	e.webhookUpsert(t, "0123456789abcdef", "Down", startA)
	e.sql(t, "UPDATE alerts SET last_seen_at = now() - interval '1 minute'")
	e.sql(t, `INSERT INTO rules (cluster, origin, group_name, name, expr, labels, annotations, last_evaluation, active_count, firing_count, active)
		VALUES ('prod-1', 0, 'g', 'Down', 'vector(1)', '{}', '{}', now(), 1, 1, '[{"alertname": "Down", "pod": "p2"}]')`)
	e.sql(t, "INSERT INTO rule_sources (cluster, origin, last_ok_at) VALUES ('prod-1', 0, now())")
	e.poll()
	if got := e.row(t, "prod-1", "0123456789abcdef"); got.Status != store.StatusFiring {
		t.Errorf("row while no alert is listed = %s/%s, want firing", got.Status, got.ResolvedBy)
	}
	sibling := amJSON("0123456789abcde0", "Down", startA, "active")
	sibling["labels"] = map[string]string{"alertname": "Down", "pod": "p2", "prometheus": "k8s"}
	am.set(sibling)
	e.poll()
	if got := e.row(t, "prod-1", "0123456789abcdef"); got.Status != store.StatusResolved || got.ResolvedBy != "rules" {
		t.Errorf("row once the sibling is listed = %s/%s, want resolved/rules", got.Status, got.ResolvedBy)
	}
	if got := e.row(t, "prod-1", "0123456789abcde0"); got.Status != store.StatusFiring {
		t.Errorf("sibling = %s/%s, want firing", got.Status, got.ResolvedBy)
	}
}

func TestPollSkipsResolveByRulesOnFailedURL(t *testing.T) {
	healthy := newAMFake(t)
	failed := newAMFake(t)
	failed.setRaw(http.StatusInternalServerError, "oops")
	e := newPollEnv(t, nil, healthy.srv.URL, failed.srv.URL)
	spy := e.spy()
	e.poll()
	if byRules, _ := spy.calls(); len(byRules) != 0 {
		t.Errorf("ResolveByRules calls = %v, want none", byRules)
	}
}

// TestPollSourceResolvesByRules: the rule check rests on the rules data in
// Postgres, not on the leader's streak, so a re-poll on any replica makes it
// when every URL answered; it never closes by poll_grace.
func TestPollSourceResolvesByRules(t *testing.T) {
	healthy := newAMFake(t)
	flaky := newAMFake(t)
	e := newPollEnv(t, nil, healthy.srv.URL, flaky.srv.URL)
	e.cfg.PollGrace = 0 // nothing to wait for if a re-poll could close by poll_grace
	spy := e.spy()
	ctx := context.Background()
	e.p.PollSource(ctx, "prod-1")
	byRules, stale := spy.calls()
	if want := []rulesCall{{"prod-1", true}}; !slices.Equal(byRules, want) {
		t.Errorf("ResolveByRules calls = %v, want %v", byRules, want)
	}
	if stale != 0 {
		t.Errorf("ResolveStale calls = %d, want 0", stale)
	}
	flaky.setRaw(http.StatusInternalServerError, "oops")
	e.p.PollSource(ctx, "prod-1")
	if again, stale := spy.calls(); len(again) != 1 || stale != 0 {
		t.Errorf("after a failed URL: ResolveByRules calls = %v, ResolveStale calls = %d, want no new ones", again, stale)
	}
}

// TestPollGoesOnAfterResolveByRulesError: the rule check only speeds closes
// up, so its failure is logged and counted, and the poll still counts as
// clean: the streak goes on and the poll_grace close runs.
func TestPollGoesOnAfterResolveByRulesError(t *testing.T) {
	am := newAMFake(t)
	e := newPollEnv(t, nil, am.srv.URL)
	e.cfg.PollGrace = 0 // the first clean poll already closes by poll_grace
	e.webhookUpsert(t, "0123456789abcdef", "Down", startA)
	e.sql(t, "UPDATE alerts SET last_seen_at = now() - interval '1 hour'")
	spy := e.spy()
	spy.byRulesErr = errors.New("db hiccup")
	e.poll()
	if byRules, stale := spy.calls(); len(byRules) != 1 || stale != 1 {
		t.Errorf("ResolveByRules calls = %v, ResolveStale calls = %d, want 1 and 1", byRules, stale)
	}
	if got := e.row(t, "prod-1", "0123456789abcdef"); got.Status != store.StatusResolved || got.ResolvedBy != "poll" {
		t.Errorf("row = %s/%s, want resolved/poll", got.Status, got.ResolvedBy)
	}
	if okAt, text := e.pollStatus(t); okAt == nil || text != "" {
		t.Errorf("poll status = %v, %q, want ok without error", okAt, text)
	}
	if v := testutil.ToFloat64(e.m.pollErrors.WithLabelValues("prod-1")); v != 1 {
		t.Errorf("poll_errors_total = %v, want 1", v)
	}
	e.p.mu.Lock()
	_, streak := e.p.cleanSince["prod-1"]
	e.p.mu.Unlock()
	if !streak {
		t.Error("clean streak ended, want it to go on")
	}
}

func TestPollPeerDownSkipsReconcile(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	closedURL := closed.URL
	closed.Close()
	tests := []struct {
		name string
		url  func(t *testing.T) string
	}{
		{"refuses", func(*testing.T) string { return closedURL }},
		{"500", func(t *testing.T) string {
			f := newAMFake(t)
			f.setRaw(http.StatusInternalServerError, "oops")
			return f.srv.URL
		}},
		{"invalid json", func(t *testing.T) string {
			f := newAMFake(t)
			f.setRaw(http.StatusOK, "{not json")
			return f.srv.URL
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			healthy := newAMFake(t, amJSON("0123456789abcde0", "Healthy", startA, "active"))
			e := newPollEnv(t, nil, healthy.srv.URL, tt.url(t))
			e.webhookUpsert(t, "0123456789abcdef", "Stale", startA)
			e.sql(t, "UPDATE alerts SET last_seen_at = now() - interval '1 hour'")
			e.poll()
			if got := e.row(t, "prod-1", "0123456789abcdef"); got.Status != store.StatusFiring {
				t.Errorf("stale row status = %s, want firing", got.Status)
			}
			if got := e.row(t, "prod-1", "0123456789abcde0"); got.Status != store.StatusFiring {
				t.Errorf("healthy alert status = %s, want firing", got.Status)
			}
			if v := testutil.ToFloat64(e.m.pollErrors.WithLabelValues("prod-1")); v != 1 {
				t.Errorf("poll_errors_total = %v, want 1", v)
			}
			if _, text := e.pollStatus(t); text == "" {
				t.Error("RecordPoll stored no error text")
			}
		})
	}
}

func TestPollUnionOfPeers(t *testing.T) {
	a := newAMFake(t, amJSON("0123456789abcde1", "X", startA, "active"))
	b := newAMFake(t, amJSON("0123456789abcde2", "Y", startA, "active"))
	e := newPollEnv(t, nil, a.srv.URL, b.srv.URL)
	e.poll()
	if n := e.count(t, "status='firing'"); n != 2 {
		t.Errorf("firing rows = %d, want 2", n)
	}
	if n := e.count(t, "status='resolved'"); n != 0 {
		t.Errorf("resolved rows = %d, want 0", n)
	}
}

func TestPollUnionStoresAllOfLargeUnion(t *testing.T) {
	var alerts []map[string]any
	for i := range 1200 {
		alerts = append(alerts, amJSON(fmt.Sprintf("%016x", i), "Many", startA, "active"))
	}
	am := newAMFake(t, alerts...)
	e := newPollEnv(t, nil, am.srv.URL, am.srv.URL)
	e.cfg.PollInterval = time.Minute // the cycle deadline; 1s is too short for 1200 upserts
	e.poll()
	if n := e.count(t, "status='firing'"); n != 1200 {
		t.Errorf("firing rows = %d, want 1200", n)
	}
}

func TestPollMatchesWebhookPrecision(t *testing.T) {
	am := newAMFake(t, amJSON("0123456789abcdef", "HighCPU", "2026-12-17T10:00:00.123Z", "active"))
	e := newPollEnv(t, nil, am.srv.URL)
	e.webhookUpsert(t, "0123456789abcdef", "HighCPU", "2026-12-17T10:00:00.123456789Z")
	e.poll()
	if n := e.count(t, "true"); n != 1 {
		t.Fatalf("rows = %d, want 1", n)
	}
	if got := e.row(t, "prod-1", "0123456789abcdef"); got.Status != store.StatusFiring {
		t.Errorf("status = %s, want firing", got.Status)
	}
}

func TestPollReopensFalselyResolved(t *testing.T) {
	am := newAMFake(t, amJSON("0123456789abcdef", "HighCPU", startA, "active"))
	e := newPollEnv(t, nil, am.srv.URL)
	e.webhookUpsert(t, "0123456789abcdef", "HighCPU", startA)
	e.sql(t, "UPDATE alerts SET status='resolved', ends_at=now(), resolved_by='poll', updated_at=now()")
	e.poll()
	got := e.row(t, "prod-1", "0123456789abcdef")
	if got.Status != store.StatusFiring || got.ResolvedBy != "" {
		t.Errorf("row = %s/%q, want firing/empty", got.Status, got.ResolvedBy)
	}
}

func TestPollResolvesRemovedSource(t *testing.T) {
	am := newAMFake(t)
	e := newPollEnv(t, nil, am.srv.URL)
	a := toStoreAlert(e.cfg, config.Source{Name: "old", Cluster: "old"}, validAlert(), e.m)
	if _, err := e.s.UpsertAlerts(context.Background(), []store.Alert{a}, store.UpsertOptions{Origin: store.OriginWebhook}); err != nil {
		t.Fatalf("UpsertAlerts() = %v", err)
	}
	e.sql(t, "UPDATE alerts SET last_seen_at = now() - interval '1 hour'")
	e.poll()
	got := e.row(t, "old", "0123456789abcdef")
	if got.Status != store.StatusResolved || got.ResolvedBy != "source_removed" {
		t.Errorf("row = %s/%s, want resolved/source_removed", got.Status, got.ResolvedBy)
	}
}

func TestPollHeartbeat(t *testing.T) {
	am := newAMFake(t,
		amJSON("0123456789abcde0", "Watchdog", startA, "active"),
		amJSON("0123456789abcde1", "InfoInhibitor", startA, "active"),
		amJSON("0123456789abcde2", "Real", startA, "active"))
	e := newPollEnv(t, nil, am.srv.URL)
	e.poll()
	hb := e.heartbeatAt(t, "prod-1")
	if hb == nil {
		t.Fatal("heartbeat not recorded")
	}
	if n := e.count(t, "alertname IN ('Watchdog','InfoInhibitor')"); n != 0 {
		t.Errorf("ignored alerts stored = %d, want 0", n)
	}
	if n := e.count(t, "alertname='Real'"); n != 1 {
		t.Errorf("Real rows = %d, want 1", n)
	}
	am.set(amJSON("0123456789abcde2", "Real", startA, "active"))
	e.poll()
	if hb2 := e.heartbeatAt(t, "prod-1"); hb2 == nil || !hb2.Equal(*hb) {
		t.Errorf("heartbeat after poll without Watchdog = %v, want unchanged %v", hb2, hb)
	}
}

// TestPollHeartbeatPerCluster checks that a Watchdog beats for the cluster its
// cluster label resolves to, and an unknown value for the source's cluster.
func TestPollHeartbeatPerCluster(t *testing.T) {
	watchdog := func(fp, cluster string) map[string]any {
		a := amJSON(fp, "Watchdog", startA, "active")
		a["labels"] = map[string]string{"alertname": "Watchdog", "cluster": cluster}
		return a
	}
	am := newAMFake(t, watchdog("0123456789abcde0", "a"), watchdog("0123456789abcde1", "zzz"))
	e := newPollEnv(t, func(s *config.Source) {
		s.Cluster = "central"
		s.Clusters = map[string]string{"a": "prod-1", "b": "prod-2"}
		s.ClusterLabels = []string{"cluster"}
	}, am.srv.URL)
	e.poll()
	for cluster, want := range map[string]bool{"prod-1": true, "central": true, "prod-2": false} {
		if got := e.heartbeatAt(t, cluster) != nil; got != want {
			t.Errorf("heartbeat of %s recorded = %t, want %t", cluster, got, want)
		}
	}
}

func TestPollUsesHTTPConfig(t *testing.T) {
	am := newAMFake(t)
	e := newPollEnv(t, func(s *config.Source) {
		s.HTTPConfig = commoncfg.HTTPClientConfig{Authorization: &commoncfg.Authorization{
			Type: "Bearer", Credentials: "tok123",
		}}
	}, am.srv.URL)
	e.poll()
	if _, auth := am.seen(); auth != "Bearer tok123" {
		t.Errorf("Authorization = %q, want Bearer tok123", auth)
	}
}

func TestPollSlowPeerDoesNotDelayOtherSources(t *testing.T) {
	slow := newAMFake(t)
	slow.mu.Lock()
	slow.delay = 1500 * time.Millisecond
	slow.mu.Unlock()
	fast := newAMFake(t, amJSON("0123456789abcdef", "HighCPU", startA, "active"))
	cfg := testConfig()
	cfg.PollInterval, cfg.PollGrace = time.Second, 2*time.Second
	cfg.Sources[0].AlertmanagerURLs = []string{slow.srv.URL}
	cfg.Sources = append(cfg.Sources, config.Source{
		Name: "fast", Cluster: "fast", Clusters: map[string]string{"fast": "fast"}, AlertmanagerURLs: []string{fast.srv.URL},
	})
	s := storetest.New(t)
	p, err := NewPoller(cfg, s, NewMetrics(prometheus.NewRegistry(), cfg.Sources))
	if err != nil {
		t.Fatalf("NewPoller() = %v", err)
	}
	done := make(chan struct{})
	go func() { p.PollOnce(context.Background()); close(done) }()
	deadline := time.Now().Add(1200 * time.Millisecond)
	for {
		c, _ := pgx.ConnectConfig(context.Background(), s.ConnConfig())
		var n int
		_ = c.QueryRow(context.Background(), "SELECT count(*) FROM source_status WHERE source='fast' AND last_poll_ok_at IS NOT NULL").Scan(&n)
		_ = c.Close(context.Background())
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("fast source not recorded while slow peer still pending")
		}
		time.Sleep(50 * time.Millisecond)
	}
	<-done
}

// TestPollSourceOnlyThatSource polls one source after a silence change; the
// other sources wait for the next PollOnce.
func TestPollSourceOnlyThatSource(t *testing.T) {
	am := newAMFake(t, amJSON("0123456789abcdef", "HighCPU", startA, "suppressed", "s1"))
	other := newAMFake(t, amJSON("fedcba9876543210", "Other", startA, "active"))
	e := newPollEnv(t, nil, am.srv.URL)
	e.cfg.Sources = append(e.cfg.Sources, config.Source{
		Name: "other", Cluster: "other", Clusters: map[string]string{"other": "other"}, AlertmanagerURLs: []string{other.srv.URL},
	})
	p, err := NewPoller(e.cfg, e.s, NewMetrics(prometheus.NewRegistry(), e.cfg.Sources))
	if err != nil {
		t.Fatalf("NewPoller() = %v", err)
	}
	p.PollSource(context.Background(), "prod-1")
	if got := e.row(t, "prod-1", "0123456789abcdef"); got.State != "suppressed" || len(got.SilencedBy) != 1 {
		t.Errorf("row = %s %v, want suppressed [s1]", got.State, got.SilencedBy)
	}
	p.PollSource(context.Background(), "nope")
	other.mu.Lock()
	hits := other.hits
	other.mu.Unlock()
	if hits != 0 {
		t.Errorf("other source polled %d times, want 0", hits)
	}
}

// TestPollSourceMergesRequests: a burst of silence writes runs one re-poll at
// a time and queues one more; the others are dropped, since the queued one
// starts after their writes.
func TestPollSourceMergesRequests(t *testing.T) {
	var hits atomic.Int32
	release := make(chan struct{})
	var once sync.Once
	free := func() { once.Do(func() { close(release) }) }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		<-release
		_, _ = io.WriteString(w, `[]`)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(free) // before srv.Close, which waits for the handlers
	e := newPollEnv(t, nil, srv.URL)
	e.cfg.PollInterval = time.Minute
	ctx := context.Background()

	var wg sync.WaitGroup
	wg.Go(func() { e.p.PollSource(ctx, "prod-1") })
	waitFor(t, "the first re-poll to reach the peer", func() bool { return hits.Load() == 1 })
	var returned atomic.Int32
	for range 4 {
		wg.Go(func() {
			e.p.PollSource(ctx, "prod-1")
			returned.Add(1)
		})
	}
	// One of the four queues; the three others return at once.
	for deadline := time.Now().Add(2 * time.Second); returned.Load() < 3 && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if n := returned.Load(); n != 3 {
		t.Errorf("re-polls dropped while one is queued = %d, want 3", n)
	}
	if n := hits.Load(); n != 1 {
		t.Errorf("re-polls in flight = %d, want 1", n)
	}
	free()
	wg.Wait()
	if n := hits.Load(); n != 2 {
		t.Errorf("re-polls run = %d, want 2 (the running one and the queued one)", n)
	}
}

// TestPollSourceDoesNotRecordFailure: a re-poll may run on a replica that is
// not the leader; its failure is logged and counted but must not mark the
// source failed. A success is recorded.
func TestPollSourceDoesNotRecordFailure(t *testing.T) {
	am := newAMFake(t)
	e := newPollEnv(t, nil, am.srv.URL)
	ctx := context.Background()
	e.poll()
	am.setRaw(http.StatusInternalServerError, "boom")
	e.p.PollSource(ctx, "prod-1")
	okAt, text := e.pollStatus(t)
	if text != "" {
		t.Errorf("failed re-poll recorded %q, want no error", text)
	}
	if v := testutil.ToFloat64(e.m.pollErrors.WithLabelValues("prod-1")); v != 1 {
		t.Errorf("poll errors = %v, want 1", v)
	}
	am.setRaw(http.StatusOK, "[]")
	e.p.PollSource(ctx, "prod-1")
	if again, _ := e.pollStatus(t); again == nil || okAt == nil || !again.After(*okAt) {
		t.Errorf("successful re-poll: last_poll_ok_at %v -> %v, want it to move", okAt, again)
	}
}

// waitFor polls cond for up to 5 s.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !cond(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func TestPollSourceNames(t *testing.T) {
	e := newPollEnv(t, nil)
	if got := e.p.SourceNames(); len(got) != 1 || got[0] != "prod-1" {
		t.Errorf("SourceNames() = %v, want [prod-1]", got)
	}
}

func TestPollErrorHidesURLUserinfo(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	u := "http://bob:hunter2@" + closed.Listener.Addr().String()
	closed.Close()
	e := newPollEnv(t, nil, u)
	e.poll()
	_, text := e.pollStatus(t)
	if text == "" {
		t.Fatal("no poll error stored")
	}
	for _, secret := range []string{"bob", "hunter2"} {
		if strings.Contains(text, secret) {
			t.Errorf("stored error %q contains %q", text, secret)
		}
	}
}

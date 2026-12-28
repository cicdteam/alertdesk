// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package ingest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/store"
)

// outcomes tells what becomes of a source in each round of a leader term, a
// letter a round, the last one also for the rounds after it: '.' it is polled,
// 'x' its Alertmanager fails, 'h' does not answer, 'b' breaks off before the
// first alert, 'p' fails at one of its two peers, 'l' lists more alerts than are
// read, 'n' the database does not tell the time, 's' does not store the alerts in
// time, 'c' does not close those gone for poll_grace, 'r' does not record the
// outcome.
type outcomes struct {
	begin time.Time
	by    map[string]string // by source
}

func (o outcomes) now(source string) byte {
	s := o.by[source]
	return s[min(int(time.Since(o.begin)/time.Minute), len(s)-1)]
}

// RoundTrip is the Alertmanager of the source that the host names.
func (o outcomes) RoundTrip(r *http.Request) (*http.Response, error) {
	source, second := strings.CutSuffix(r.URL.Host, ".second")
	body := "[]"
	switch c := o.now(source); {
	case c == 'x', c == 'p' && second:
		return nil, errors.New("no route to host")
	case c == 'h':
		<-r.Context().Done()
		return nil, r.Context().Err()
	case c == 'b':
		body = "["
	case c == 'l':
		body = "[" + strings.Repeat("{},", maxAlerts) + "{}]"
	}
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

// outcomesStore is a database that fails as its outcomes tell.
type outcomesStore struct {
	PollStore
	outcomes
}

func (s outcomesStore) Now(context.Context) (time.Time, error) {
	for source := range s.by {
		if s.now(source) == 'n' {
			return time.Time{}, errors.New("no database")
		}
	}
	return time.Now(), nil
}

func (s outcomesStore) RecordPoll(_ context.Context, source, _ string) error {
	if s.now(source) == 'r' {
		return errors.New("no database")
	}
	return nil
}

func (s outcomesStore) UpsertAlerts(ctx context.Context, _ []store.Alert, _ store.UpsertOptions) ([]store.UpsertResult, error) {
	for source := range s.by {
		if s.now(source) == 's' {
			<-ctx.Done()
			return nil, ctx.Err()
		}
	}
	return nil, nil
}

func (outcomesStore) ResolveRemovedSources(context.Context, []string, time.Time) (int64, error) {
	return 0, nil
}

func (outcomesStore) ResolveByRules(context.Context, string, time.Time) (int64, error) { return 0, nil }

func (s outcomesStore) ResolveStale(_ context.Context, source string, _ time.Time) (int64, error) {
	if s.now(source) == 'c' {
		return 0, errors.New("no database")
	}
	return 0, nil
}

// newOutcomesPoller polls the sources of by every minute from now on.
func newOutcomesPoller(t *testing.T, by map[string]string) *Poller {
	t.Helper()
	cfg := testConfig()
	cfg.PollInterval, cfg.PollGrace, cfg.Sources = time.Minute, 5*time.Minute, nil
	for name := range by {
		cfg.Sources = append(cfg.Sources, config.Source{Name: name, Cluster: name, AlertmanagerURLs: []string{"http://" + name, "http://" + name + ".second"}})
	}
	o := outcomes{begin: time.Now(), by: by}
	p, err := NewPoller(cfg, outcomesStore{outcomes: o}, NewMetrics(prometheus.NewRegistry(), cfg.Sources))
	if err != nil {
		t.Fatalf("NewPoller() = %v", err)
	}
	for name := range by {
		p.clients[name] = &http.Client{Transport: o}
	}
	return p
}

// captureLog returns what is logged until the test ends.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &buf
}

const givesUp = "giving up the lead"

// A replica that reaches none of the sources any more leaves the lead to one
// that may. One whose polls fail though an Alertmanager answers keeps it: no
// other replica can do better.
func TestRunReturnsWhenNoSourceIsReached(t *testing.T) {
	const goesOn = 10 * time.Minute
	for _, tt := range []struct {
		name    string
		sources map[string]string
		want    time.Duration
	}{
		{name: "one source", sources: map[string]string{"a": "x"}, want: 2 * time.Minute},
		{name: "every source", sources: map[string]string{"a": "x", "b": "x"}, want: 2 * time.Minute},
		{name: "fails later", sources: map[string]string{"a": "..x"}, want: 4 * time.Minute},
		{name: "in turn", sources: map[string]string{"a": "x.", "b": ".x"}, want: goesOn},
		{name: "one of two", sources: map[string]string{"a": "x", "b": "."}, want: goesOn},
		{name: "a success between", sources: map[string]string{"a": "xx.x"}, want: 5 * time.Minute},
		{name: "database does not answer", sources: map[string]string{"a": "n"}, want: 2 * time.Minute},
		{name: "outcome not recorded", sources: map[string]string{"a": "r"}, want: 2 * time.Minute},
		{name: "different failures", sources: map[string]string{"a": "xrx"}, want: 2 * time.Minute},
		{name: "no answer", sources: map[string]string{"a": "h"}, want: 3 * time.Minute},
		{name: "answer without an alert breaks off", sources: map[string]string{"a": "b"}, want: 2 * time.Minute},
		{name: "one peer of two", sources: map[string]string{"a": "p"}, want: goesOn},
		{name: "over the limit", sources: map[string]string{"a": "l"}, want: goesOn},
		{name: "storing out of time", sources: map[string]string{"a": "s"}, want: goesOn},
		{name: "no sources", want: goesOn},
	} {
		t.Run(tt.name, func(t *testing.T) {
			log := captureLog(t)
			synctest.Test(t, func(t *testing.T) {
				p := newOutcomesPoller(t, tt.sources)
				ctx, cancel := context.WithTimeout(context.Background(), goesOn)
				defer cancel()
				begin := time.Now()
				p.Run(ctx)
				if got := time.Since(begin); got != tt.want {
					t.Errorf("Run() with rounds %v returned after %v, want %v", tt.sources, got, tt.want)
				}
			})
			if got, want := strings.Contains(log.String(), givesUp), tt.want != goesOn; got != want {
				t.Errorf("logged %q = %t, want %t; log:\n%s", givesUp, got, want, log)
			}
		})
	}
}

// A poll that failed after an Alertmanager answered reached the source, but is
// no success: AlertdeskPollStale goes by the time of the last one.
func TestFailedPollReachedIsNoSuccess(t *testing.T) {
	for _, tt := range []struct {
		name, last       string // how the poll ends
		reached, success bool
	}{
		{name: "polled", last: ".", reached: true, success: true},
		{name: "one peer of two", last: "p", reached: true},
		{name: "over the limit", last: "l", reached: true},
		{name: "storing out of time", last: "s", reached: true},
		{name: "closing fails", last: "c", reached: true},
		{name: "no answer", last: "x"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newOutcomesPoller(t, map[string]string{"a": "....." + tt.last})
				success := func() float64 { return testutil.ToFloat64(p.m.pollLastSuccess.WithLabelValues("a")) }
				p.PollOnce(context.Background())
				before := success()
				time.Sleep(p.cfg.PollGrace) // clean for so long: the next poll closes what is gone
				if got := p.PollOnce(context.Background()); got != tt.reached {
					t.Errorf("PollOnce() = %t, want %t", got, tt.reached)
				}
				if got := success() > before; got != tt.success {
					t.Errorf("last success moved = %t, want %t", got, tt.success)
				}
			})
		})
	}
}

// A round that a handover or a shutdown breaks off says nothing of the sources.
func TestRunCancelledRoundIsNotAFailure(t *testing.T) {
	log := captureLog(t)
	synctest.Test(t, func(t *testing.T) {
		p := newOutcomesPoller(t, map[string]string{"a": "xxh"})
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute+time.Second)
		defer cancel()
		p.Run(ctx)
	})
	if strings.Contains(log.String(), givesUp) {
		t.Errorf("a cancelled third round counted as failed; log:\n%s", log)
	}
}

// Only the scheduled rounds count, not the re-polls after a silence change.
func TestRunDoesNotCountRepolls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newOutcomesPoller(t, map[string]string{"a": "xx."})
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		go func() {
			time.Sleep(time.Second)
			for range 5 {
				p.PollSource(ctx, "a")
			}
		}()
		begin := time.Now()
		p.Run(ctx)
		if got := time.Since(begin); got != 10*time.Minute {
			t.Errorf("Run() returned after %v, want it to go on", got)
		}
	})
}

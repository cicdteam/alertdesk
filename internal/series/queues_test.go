// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package series_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/prom"
	"github.com/cicdteam/alertdesk/internal/series"
	"github.com/cicdteam/alertdesk/internal/store"
)

// queuedAlert is a firing alert and its capture.
type queuedAlert struct {
	cluster string
	arrives time.Duration // since the start
	seen    bool          // EnqueueMetrics found it
	next    time.Time
	saves   []store.MetricsUpdate
	savedAt time.Duration // since the start, the last one
	tries   int
}

// queueFake is the store of alerts, whose ids are their indices.
type queueFake struct {
	mu      sync.Mutex
	begin   time.Time
	alerts  []*queuedAlert
	saveErr map[int64]error
}

func newQueueFake() *queueFake { return &queueFake{begin: time.Now()} }

// add has n alerts of cluster arrive so long after the start.
func (f *queueFake) add(n int, cluster string, arrives time.Duration) {
	for range n {
		f.alerts = append(f.alerts, &queuedAlert{cluster: cluster, arrives: arrives})
	}
}

func (f *queueFake) EnqueueMetrics(context.Context) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, a := range f.alerts {
		if !a.seen && time.Since(f.begin) >= a.arrives {
			a.seen, a.next = true, time.Now()
		}
	}
	return 0, nil
}

func (f *queueFake) due(limit int, in func(cluster string) bool) ([]store.MetricsTask, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now()
	var out []store.MetricsTask
	for id, a := range f.alerts {
		done := len(a.saves) > 0 && a.saves[len(a.saves)-1].Status != store.MetricsPending
		if !a.seen || done || a.next.After(now) || !in(a.cluster) {
			continue
		}
		out = append(out, store.MetricsTask{
			Alert: store.Alert{
				ID: int64(id), Cluster: a.cluster, Alertname: "HighErrors", Status: store.StatusFiring,
				StartsAt: now.Add(-10 * time.Minute), ReceivedAt: now.Add(-10 * time.Minute), Labels: map[string]string{"alertname": "HighErrors"},
			},
			Metrics: store.AlertMetrics{Status: store.MetricsPending, Attempts: a.tries},
			Now:     now, CreatedAt: a.next, RulesRead: 1,
		})
	}
	slices.SortStableFunc(out, func(x, y store.MetricsTask) int { return x.CreatedAt.Compare(y.CreatedAt) })
	return out[:min(limit, len(out))], nil
}

func (f *queueFake) DueMetrics(_ context.Context, cluster string, limit int) ([]store.MetricsTask, error) {
	return f.due(limit, func(c string) bool { return c == cluster })
}

func (f *queueFake) DueMetricsBeside(_ context.Context, clusters []string, limit int) ([]store.MetricsTask, error) {
	return f.due(limit, func(c string) bool { return !slices.Contains(clusters, c) })
}

func (f *queueFake) SaveMetrics(_ context.Context, id int64, u store.MetricsUpdate) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.saveErr[id]; err != nil {
		return err
	}
	a := f.alerts[id]
	a.saves, a.savedAt = append(a.saves, u), time.Since(f.begin)
	if u.RetryAfter > 0 {
		a.next = time.Now().Add(u.RetryAfter)
		a.tries++
	}
	return nil
}

func (f *queueFake) RulesNamed(_ context.Context, cluster, name string) ([]store.Rule, error) {
	return []store.Rule{{Cluster: cluster, Name: name, Expr: "x > 1", Active: []map[string]string{{"alertname": name}}}}, nil
}

// backendFake answers each query after took, the first one after first if that
// is set, with err if that is set.
type backendFake struct {
	took, first time.Duration
	err         error

	mu             sync.Mutex
	queries        int
	running, most  int
	brokenOff      int
	afterBrokenOff time.Duration // it takes so long to notice
}

func (b *backendFake) QueryRange(ctx context.Context, _ string, _, _ time.Time, _ time.Duration) ([]prom.Series, error) {
	b.mu.Lock()
	b.queries++
	b.running++
	b.most = max(b.most, b.running)
	took := b.took
	if b.queries == 1 && b.first > 0 {
		took = b.first
	}
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		b.running--
		b.mu.Unlock()
	}()
	select {
	case <-ctx.Done():
		time.Sleep(b.afterBrokenOff)
		b.mu.Lock()
		b.brokenOff++
		b.mu.Unlock()
		return nil, fmt.Errorf("prom: %w", ctx.Err())
	case <-time.After(took):
	}
	return oneSeries, b.err
}

// hanging does not answer within the timeout of the client.
func hanging() *backendFake {
	return &backendFake{took: 15 * time.Second, err: fmt.Errorf("prom: %w", context.DeadlineExceeded)}
}

// clustersOf is a config of the clusters that qs has a backend of, each at an
// address of its own.
func clustersOf(qs map[string]series.Querier) *config.Config {
	cfg := &config.Config{RulesInterval: time.Minute}
	for name := range qs {
		cfg.Clusters = append(cfg.Clusters, config.Cluster{
			Name: name, Rules: &config.Rules{URLs: []string{"https://vmalert.example.com"}}, Metrics: &config.Metrics{URL: "https://" + name + ".example.com", Concurrency: 2},
		})
	}
	return cfg
}

// runFor runs a Capturer for d and returns how long it took to stop after that.
func runFor(d time.Duration, cfg *config.Config, st series.Store, qs map[string]series.Querier) time.Duration {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	begin := time.Now()
	series.NewCapturer(cfg, st, qs, nil).Run(ctx)
	return time.Since(begin) - d
}

// A metrics backend that hangs delays nothing of another cluster: alerts that
// arrive meanwhile are captured at the next pass.
func TestHangingClusterDelaysNoOther(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := newQueueFake()
		st.add(60, "bad", 0)
		st.add(5, "good", 20*time.Second)
		qs := map[string]series.Querier{"bad": hanging(), "good": &backendFake{took: time.Second}}
		runFor(5*time.Minute, clustersOf(qs), st, qs)
		for id, a := range st.alerts {
			if a.cluster == "good" && (len(a.saves) != 1 || a.saves[0].Status != store.MetricsOK || a.savedAt > 40*time.Second) {
				t.Errorf("alert %d of the healthy cluster: %d saves, the last after %v, want it captured within 40s", id, len(a.saves), a.savedAt)
			}
		}
	})
}

// One capture that cannot be stored does not hold up those behind it.
func TestStoreErrorDoesNotStopQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := newQueueFake()
		st.add(3, "a", 0)
		st.saveErr = map[int64]error{0: errors.New("no database")}
		qs := map[string]series.Querier{"a": &backendFake{}}
		runFor(time.Second, clustersOf(qs), st, qs)
		if len(st.alerts[1].saves) != 1 || len(st.alerts[2].saves) != 1 {
			t.Errorf("saves behind the failed one = %d, %d, want 1, 1", len(st.alerts[1].saves), len(st.alerts[2].saves))
		}
	})
}

// A cluster has as many queries at a time as its concurrency, but at most four,
// and a pass that takes longer than the time between passes is not joined by
// another: no alert is captured twice.
func TestCapturesAtATimePerCluster(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := newQueueFake()
		want := map[string]int{"c1": 1, "c2": 2, "c4": 4, "c8": 4} // by concurrency
		fakes, qs := map[string]*backendFake{}, map[string]series.Querier{}
		for name := range want {
			st.add(20, name, 0)
			fakes[name] = &backendFake{took: 5 * time.Second}
			qs[name] = fakes[name]
		}
		cfg := clustersOf(qs)
		for _, cl := range cfg.Clusters {
			cl.Metrics.Concurrency = int(cl.Name[1] - '0')
		}
		runFor(101*time.Second, cfg, st, qs)
		for name, q := range fakes {
			if q.most != want[name] || q.queries != 20 {
				t.Errorf("cluster %s: %d queries, %d at once, want 20, %d at once", name, q.queries, q.most, want[name])
			}
		}
		for id, a := range st.alerts {
			if len(a.saves) != 1 {
				t.Errorf("alert %d captured %d times, want once", id, len(a.saves))
			}
		}
	})
}

// A query that hangs holds up one of the two workers of its cluster, the other
// goes on with the rest.
func TestHangingQueryLeavesOtherWorker(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := newQueueFake()
		st.add(20, "a", 0)
		qs := map[string]series.Querier{"a": &backendFake{first: time.Minute, took: time.Second}}
		runFor(20*time.Second, clustersOf(qs), st, qs)
		captured := 0
		for _, a := range st.alerts {
			captured += len(a.saves)
		}
		if captured != 19 {
			t.Errorf("captured %d alerts beside a hanging query, want the 19 others", captured)
		}
	})
}

// Clusters whose metrics are at one host and port, as the tenants of a central
// VictoriaMetrics with a path each, share four queries at a time, and all get
// their turn; another host and another port have their own four.
func TestQueriesPerAddress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := newQueueFake()
		addresses := []struct {
			urls []string // of its clusters in turn, each with the number of the cluster
			fake *backendFake
		}{
			{[]string{"https://vm.example.com/select/%d/prometheus", "https://VM.example.com:443/select/%d/prometheus"}, &backendFake{took: time.Second}},
			{[]string{"https://vm.example.com:8481/select/%d/prometheus"}, &backendFake{took: time.Second}},
			{[]string{"http://vm.example.com/select/%d/prometheus", "http://vm.example.com:80/select/%d/prometheus"}, &backendFake{took: time.Second}},
			{[]string{"https://vm-2.example.com/select/%d/prometheus"}, &backendFake{took: time.Second}},
		}
		qs, urls := map[string]series.Querier{}, map[string]string{}
		for i, ad := range addresses {
			for n := range 20 {
				name := fmt.Sprintf("c%d-%d", i, n)
				st.add(5, name, 0)
				qs[name], urls[name] = ad.fake, fmt.Sprintf(ad.urls[n%len(ad.urls)], n)
			}
		}
		cfg := clustersOf(qs)
		for _, cl := range cfg.Clusters {
			cl.Metrics.URL = urls[cl.Name]
		}
		runFor(26*time.Second, cfg, st, qs) // 100 queries of 1s at each address
		for _, ad := range addresses {
			if q := ad.fake; q.most != 4 || q.queries != 100 {
				t.Errorf("%s: %d queries, %d at once, want 100, 4 at once", ad.urls[0], q.queries, q.most)
			}
		}
		for id, a := range st.alerts {
			if len(a.saves) != 1 || a.saves[0].Status != store.MetricsOK || a.tries != 0 {
				t.Errorf("alert %d: %d saves, %d attempts used, want it captured at once", id, len(a.saves), a.tries)
			}
		}
	})
}

// A high concurrency gives a cluster no more than four places in the line for an
// address, so its neighbours there get their share.
func TestHighConcurrencyLeavesNeighbourItsShare(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := newQueueFake()
		four, forty := &backendFake{took: time.Second}, &backendFake{took: time.Second}
		qs := map[string]series.Querier{"four": four, "forty": forty}
		st.add(40, "four", 0)
		st.add(40, "forty", 0)
		cfg := clustersOf(qs)
		for _, cl := range cfg.Clusters {
			cl.Metrics.URL, cl.Metrics.Concurrency = "https://vm.example.com", map[string]int{"four": 4, "forty": 40}[cl.Name]
		}
		runFor(10500*time.Millisecond, cfg, st, qs) // 44 queries of 1s
		if four.queries < 18 || forty.queries < 18 {
			t.Errorf("queries = %d with concurrency 4 and %d with 40, want about 22 each", four.queries, forty.queries)
		}
	})
}

// Run returns after every queue has, also those that wait for their turn at an
// address, and what a shutdown broke off stays due as it was.
func TestRunWaitsForQueues(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := newQueueFake()
		own := &backendFake{took: time.Minute, afterBrokenOff: 3 * time.Second}
		shared := &backendFake{took: time.Minute, afterBrokenOff: 2 * time.Second}
		qs := map[string]series.Querier{"own": own, "a": shared, "b": shared, "c": shared}
		for name := range qs {
			st.add(5, name, 0)
		}
		cfg := clustersOf(qs)
		for _, cl := range cfg.Clusters {
			if cl.Name != "own" {
				cl.Metrics.URL = "https://vm.example.com"
			}
		}
		if late := runFor(10*time.Second, cfg, st, qs); late != 3*time.Second {
			t.Errorf("Run() returned %v after the end, want 3s, with the last query", late)
		}
		if own.brokenOff != 2 || shared.brokenOff != 4 || shared.queries != 4 {
			t.Errorf("queries broken off = %d and %d of %d, want 2 and 4 of 4", own.brokenOff, shared.brokenOff, shared.queries)
		}
		for id, a := range st.alerts {
			if len(a.saves) != 0 {
				t.Errorf("alert %d saved %+v, want nothing", id, a.saves)
			}
		}
	})
}

// The alerts of a cluster without a metrics backend, whether the config has it
// in clusters, only a source names it, or nothing does any more, reach a final
// status beside one that hangs.
func TestEveryClusterReachesFinalStatus(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := newQueueFake()
		st.add(60, "bad", 0)
		want := map[string]store.MetricsStatus{"no-metrics": store.MetricsOK, "of-source": store.MetricsNoRule, "gone-1": store.MetricsNoRule, "gone-2": store.MetricsNoRule}
		for name := range want {
			st.add(1, name, 0)
		}
		qs := map[string]series.Querier{"bad": hanging()}
		cfg := clustersOf(qs)
		cfg.Clusters = append(cfg.Clusters, config.Cluster{Name: "no-metrics", Rules: &config.Rules{URLs: []string{"https://vmalert.example.com"}}})
		cfg.Sources = []config.Source{{Name: "am", Cluster: "bad", Clusters: map[string]string{"x": "of-source"}}}
		runFor(time.Second, cfg, st, qs)
		for _, a := range st.alerts {
			if a.cluster == "bad" {
				continue
			}
			if len(a.saves) != 1 || a.saves[0].Status != want[a.cluster] || !a.saves[0].TailDone {
				t.Errorf("alert of %s saved %+v, want one final %s", a.cluster, a.saves, cmp.Or(want[a.cluster], "?"))
			}
		}
	})
}

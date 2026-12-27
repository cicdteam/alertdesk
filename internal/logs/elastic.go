// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

// Package logs reads application and access logs from Elasticsearch with
// term-only filter queries.
package logs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	commoncfg "github.com/prometheus/common/config"

	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/snapshot"
)

const (
	bodyLimit   = 8 << 20
	maxPods     = 10
	maxMessage  = 2048
	maxErrText  = 512
	accessSize  = 50
	timeFormat  = "strict_date_optional_time"
	lastSeenAge = "now-24h"
)

// ErrNoAccessLogs means no access log index is configured for the reporter,
// or its entry lacks the fields this target needs (a route or a service).
var ErrNoAccessLogs = errors.New("no access logs configured for this reporter")

var errTooLarge = errors.New("elasticsearch: response too large")

// Query selects application log lines of pods of one namespace.
type Query struct {
	Cluster, Namespace string
	Pods               []string // 1..10
	Container          string
	From, To           time.Time
	AllLevels          bool
}

// Line is one application log line.
type Line struct {
	Time      time.Time `json:"time"`
	Level     string    `json:"level,omitempty"`
	Pod       string    `json:"pod,omitempty"`
	Container string    `json:"container,omitempty"`
	Message   string    `json:"message"`
}

// Result is the answer to a Query.
type Result struct {
	Lines         []Line          `json:"lines"`
	Total         int             `json:"total"`
	TotalExact    bool            `json:"total_exact"`         // false when ES says "gte" or Partial
	LevelFiltered bool            `json:"level_filtered"`      // false when no level field or AllLevels
	Partial       bool            `json:"partial,omitempty"`   // Elasticsearch did not search everything: Total is a lower bound
	Truncated     bool            `json:"truncated,omitempty"` // a tenth of limit: the full answer was over the size cap
	Request       json.RawMessage `json:"request"`             // the body sent, for "show query"
	Link          string          `json:"link,omitempty"`
	LastSeen      time.Time       `json:"last_seen,omitzero"` // only when Lines is empty and not Partial: newest line of these pods in 24 h
}

// AccessQuery selects failed (5xx) access log lines.
type AccessQuery struct {
	Reporter           string // "namespace/container" of the reporter pod
	Cluster, Namespace string
	Services           []string // 1..10, with Namespace
	Route              string   // prefix, e.g. "httproute/shop/api/rule/0"
	From, To           time.Time
}

// AccessLine is one access log line.
type AccessLine struct {
	Time           time.Time `json:"time"`
	Status         string    `json:"status"`
	UpstreamStatus string    `json:"upstream_status,omitempty"`
	UpstreamAddr   string    `json:"upstream_addr,omitempty"`
	Request        string    `json:"request,omitempty"`
}

// AccessResult is the answer to an AccessQuery.
type AccessResult struct {
	Lines            []AccessLine    `json:"lines"`
	Total            int             `json:"total"`
	TotalExact       bool            `json:"total_exact"`
	Partial          bool            `json:"partial,omitempty"`           // as in Result, for UpstreamStatuses too
	UpstreamStatuses map[string]int  `json:"upstream_statuses,omitempty"` // top 10
	Request          json.RawMessage `json:"request"`
	Link             string          `json:"link,omitempty"`
}

// Elastic queries one Elasticsearch for application and access logs.
type Elastic struct {
	cfg *config.Logs
	hc  *http.Client
}

// NewElastic builds a client. The cluster names are not needed: a cluster
// without a cluster_values entry is matched by its own name.
func NewElastic(cfg *config.Logs, _ []string) (*Elastic, error) {
	hc, err := commoncfg.NewClientFromConfig(cfg.Elasticsearch.HTTPConfig, "alertdesk")
	if err != nil {
		return nil, fmt.Errorf("elasticsearch: building HTTP client: %w", err)
	}
	return &Elastic{cfg: cfg, hc: hc}, nil
}

type m = map[string]any

type searchResp struct {
	TimedOut bool `json:"timed_out"`
	Shards   *struct {
		Total      int `json:"total"`
		Successful int `json:"successful"` // the skipped ones included
	} `json:"_shards"`
	Clusters struct {
		Skipped int `json:"skipped"`
	} `json:"_clusters"`
	Hits struct {
		Total struct {
			Value    int    `json:"value"`
			Relation string `json:"relation"`
		} `json:"total"`
		Hits []struct {
			Fields map[string][]any `json:"fields"`
		} `json:"hits"`
	} `json:"hits"`
	Aggregations struct {
		Upstream struct {
			Buckets []struct {
				Key   any `json:"key"`
				Count int `json:"doc_count"`
			} `json:"buckets"`
		} `json:"upstream"`
	} `json:"aggregations"`
}

// partial reports whether Elasticsearch answered without some of the data. A
// shard that no node serves counts as neither successful nor failed.
func (r *searchResp) partial() bool {
	return r.TimedOut || r.Clusters.Skipped > 0 || (r.Shards != nil && r.Shards.Successful < r.Shards.Total)
}

// exact reports whether the total is the number of matching lines, not a
// lower bound.
func (r *searchResp) exact() bool {
	return r.Hits.Total.Relation != "gte" && !r.partial()
}

func (e *Elastic) clusterValue(cluster string) string {
	if v, ok := e.cfg.Elasticsearch.ClusterValues[cluster]; ok {
		return v
	}
	return cluster
}

// search sends body to index and decodes the answer. Errors never carry the
// configured URL.
func (e *Elastic) search(ctx context.Context, index string, body m) (searchResp, json.RawMessage, error) {
	var out searchResp
	raw, err := json.Marshal(body)
	if err != nil {
		return out, nil, fmt.Errorf("elasticsearch: encoding request: %w", err)
	}
	cfg := &e.cfg.Elasticsearch
	ctx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()
	u := cfg.URL + "/" + index + "/_search?ignore_unavailable=true&allow_no_indices=true"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(raw))
	if err != nil {
		return out, nil, errors.New("elasticsearch: building request")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := e.hc.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return out, nil, fmt.Errorf("elasticsearch: request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, bodyLimit+1))
	if err != nil {
		return out, nil, fmt.Errorf("elasticsearch: reading response: %w", err)
	}
	if len(data) > bodyLimit {
		return out, nil, errTooLarge
	}
	if resp.StatusCode != http.StatusOK {
		var eb struct {
			Error struct {
				Type   string `json:"type"`
				Reason string `json:"reason"`
			} `json:"error"`
		}
		_ = json.Unmarshal(data, &eb)
		msg := cut(eb.Error.Type+": "+eb.Error.Reason, maxErrText)
		return out, nil, fmt.Errorf("elasticsearch: status %d: %s", resp.StatusCode, msg)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return out, nil, errors.New("elasticsearch: malformed response")
	}
	// allow_no_indices makes it an empty answer, also when the role may read
	// no index of the pattern.
	if out.Shards != nil && out.Shards.Total == 0 && out.Clusters.Skipped == 0 {
		return out, nil, fmt.Errorf("elasticsearch: index not found: %s", index)
	}
	return out, raw, nil
}

// cut shortens s to at most n bytes without splitting a rune.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// first returns the first value of field as text.
func first(f map[string][]any, field string) string {
	if field == "" || len(f[field]) == 0 {
		return ""
	}
	return fmt.Sprint(f[field][0])
}

func parseTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}

func timeRange(field string, from, to time.Time) m {
	return m{"range": m{field: m{
		"gte":    from.UTC().Format(time.RFC3339),
		"lte":    to.UTC().Format(time.RFC3339),
		"format": timeFormat,
	}}}
}

// Logs returns the newest application log lines of the pods, errors only
// unless AllLevels (or no level field is configured). A failed search still
// returns the Kibana link.
func (e *Elastic) Logs(ctx context.Context, q Query) (Result, error) {
	if len(q.Pods) < 1 || len(q.Pods) > maxPods {
		return Result{}, fmt.Errorf("logs: need 1..%d pods, got %d", maxPods, len(q.Pods))
	}
	cfg := &e.cfg.Elasticsearch
	f := cfg.Fields
	filter := []any{timeRange(f.Time, q.From, q.To)}
	filter = append(filter, e.scope(q)...)
	filtered := f.Level != "" && !q.AllLevels
	if filtered {
		filter = append(filter, m{"terms": m{f.Level: cfg.Levels}})
	}
	fields := []string{f.Time, f.Message}
	for _, n := range []string{f.Level, f.Pod, f.Container} {
		if n != "" {
			fields = append(fields, n)
		}
	}
	link := KibanaLink(cfg.KibanaURL, q.From, q.To, e.appKQL(q, filtered))
	body := m{
		"size": cfg.Limit, "sort": []any{m{f.Time: m{"order": "desc"}}},
		"_source": false, "fields": fields,
		"query": m{"bool": m{"filter": filter}},
	}
	resp, raw, err := e.search(ctx, cfg.Index, body)
	// Messages come back whole and are cut only here: long ones (stack
	// traces) can push the answer over the cap. A tenth of them still fits.
	truncated := errors.Is(err, errTooLarge) && cfg.Limit > 1
	if truncated {
		body["size"] = max(1, cfg.Limit/10)
		resp, raw, err = e.search(ctx, cfg.Index, body)
	}
	if err != nil {
		return Result{Lines: []Line{}, Link: link}, err
	}
	res := Result{
		Lines: []Line{}, Total: resp.Hits.Total.Value, TotalExact: resp.exact(), Partial: resp.partial(),
		LevelFiltered: filtered, Truncated: truncated, Request: raw, Link: link,
	}
	for _, h := range resp.Hits.Hits {
		res.Lines = append(res.Lines, Line{
			Time: parseTime(first(h.Fields, f.Time)), Level: first(h.Fields, f.Level),
			Pod: first(h.Fields, f.Pod), Container: first(h.Fields, f.Container),
			Message: cut(snapshot.CleanLog(first(h.Fields, f.Message)), maxMessage),
		})
	}
	if len(res.Lines) > 0 || res.Partial {
		return res, nil // with a partial answer nobody knows that the window is empty
	}
	seen := append([]any{m{"range": m{f.Time: m{"gte": lastSeenAge, "lte": "now"}}}}, e.scope(q)...)
	// track_total_hits false lets Elasticsearch skip segments for the sorted top hit.
	last, _, err := e.search(ctx, cfg.Index, m{
		"size": 1, "sort": []any{m{f.Time: m{"order": "desc"}}}, "track_total_hits": false,
		"_source": false, "fields": []string{f.Time},
		"query": m{"bool": m{"filter": seen}},
	})
	if err == nil && len(last.Hits.Hits) > 0 { // last_seen is a hint: its failure keeps the good empty result
		res.LastSeen = parseTime(first(last.Hits.Hits[0].Fields, f.Time))
	}
	return res, nil
}

// scope is the cluster/namespace/pod/container filter shared by both requests.
func (e *Elastic) scope(q Query) []any {
	f := e.cfg.Elasticsearch.Fields
	var out []any
	if f.Cluster != "" {
		out = append(out, m{"term": m{f.Cluster: e.clusterValue(q.Cluster)}})
	}
	out = append(out, m{"term": m{f.Namespace: q.Namespace}}, m{"terms": m{f.Pod: q.Pods}})
	if q.Container != "" && f.Container != "" {
		out = append(out, m{"term": m{f.Container: q.Container}})
	}
	return out
}

func (e *Elastic) appKQL(q Query, filtered bool) string {
	cfg := &e.cfg.Elasticsearch
	f := cfg.Fields
	var parts []string
	if f.Cluster != "" {
		parts = append(parts, kqlTerm(f.Cluster, e.clusterValue(q.Cluster)))
	}
	parts = append(parts, kqlTerm(f.Namespace, q.Namespace), kqlTerm(f.Pod, q.Pods...))
	if q.Container != "" && f.Container != "" {
		parts = append(parts, kqlTerm(f.Container, q.Container))
	}
	if filtered {
		parts = append(parts, kqlTerm(f.Level, cfg.Levels...))
	}
	return strings.Join(parts, " and ")
}

// reporter finds the access log config for "namespace/container".
func (e *Elastic) reporter(r string) (config.AccessLogs, bool) {
	_, container, _ := strings.Cut(r, "/")
	for _, a := range e.cfg.Access {
		if a.Reporter == r || (!strings.Contains(a.Reporter, "/") && a.Reporter == container) {
			return a, true
		}
	}
	return config.AccessLogs{}, false
}

// accessTarget is the route or services filter of an access query, with its KQL.
func accessTarget(f config.AccessFields, q AccessQuery) ([]any, []string, error) {
	switch {
	case q.Route != "":
		if f.Route == "" {
			return nil, nil, ErrNoAccessLogs
		}
		// Envoy route names go on with "/match/...": the "/" stops rule/1 matching rule/10.
		return []any{m{"prefix": m{f.Route: q.Route + "/"}}},
			[]string{kqlTerm(f.Route, q.Route)}, nil // ponytail: exact in KQL, the prefix needs a wildcard
	case len(q.Services) > 0 && (f.Namespace == "" || f.Service == ""):
		return nil, nil, ErrNoAccessLogs
	case len(q.Services) > 0 && len(q.Services) <= maxPods:
		return []any{m{"term": m{f.Namespace: q.Namespace}}, m{"terms": m{f.Service: q.Services}}},
			[]string{kqlTerm(f.Namespace, q.Namespace), kqlTerm(f.Service, q.Services...)}, nil
	}
	return nil, nil, fmt.Errorf("logs: need a route or 1..%d services", maxPods)
}

// Access returns the newest 5xx access log lines for services or a route,
// with the counts of upstream statuses. A failed search still returns the
// Kibana link.
func (e *Elastic) Access(ctx context.Context, q AccessQuery) (AccessResult, error) {
	a, ok := e.reporter(q.Reporter)
	if !ok {
		return AccessResult{}, ErrNoAccessLogs
	}
	f := a.Fields
	filter := []any{
		timeRange(f.Time, q.From, q.To),
		m{"range": m{f.Status: m{"gte": "500", "lte": "599"}}},
	}
	var kql []string
	if cf := f.Cluster; cf != "" {
		v := e.clusterValue(q.Cluster)
		filter = append(filter, m{"term": m{cf: v}})
		kql = append(kql, kqlTerm(cf, v))
	}
	kql = append(kql, f.Status+" >= 500")
	tf, tk, err := accessTarget(f, q)
	if err != nil {
		return AccessResult{}, err
	}
	filter, kql = append(filter, tf...), append(kql, tk...)
	fields := []string{f.Time, f.Status}
	for _, n := range []string{f.UpstreamStatus, f.UpstreamAddr, f.Request} {
		if n != "" {
			fields = append(fields, n)
		}
	}
	body := m{
		"size": accessSize, "sort": []any{m{f.Time: m{"order": "desc"}}},
		"_source": false, "fields": fields,
		"query": m{"bool": m{"filter": filter}},
	}
	if f.UpstreamStatus != "" {
		body["aggs"] = m{"upstream": m{"terms": m{"field": f.UpstreamStatus, "size": 10}}}
	}
	link := KibanaLink(a.KibanaURL, q.From, q.To, strings.Join(kql, " and "))
	resp, raw, err := e.search(ctx, a.Index, body)
	if err != nil {
		return AccessResult{Lines: []AccessLine{}, Link: link}, err
	}
	res := AccessResult{
		Lines: []AccessLine{}, Total: resp.Hits.Total.Value, TotalExact: resp.exact(), Partial: resp.partial(),
		Request: raw, Link: link,
	}
	for _, h := range resp.Hits.Hits {
		res.Lines = append(res.Lines, AccessLine{
			Time: parseTime(first(h.Fields, f.Time)), Status: first(h.Fields, f.Status),
			UpstreamStatus: first(h.Fields, f.UpstreamStatus), UpstreamAddr: first(h.Fields, f.UpstreamAddr),
			Request: cut(snapshot.CleanLog(first(h.Fields, f.Request)), maxMessage),
		})
	}
	for _, b := range resp.Aggregations.Upstream.Buckets {
		if res.UpstreamStatuses == nil {
			res.UpstreamStatuses = map[string]int{}
		}
		res.UpstreamStatuses[fmt.Sprint(b.Key)] = b.Count
	}
	return res, nil
}

// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

// Package prom is a bounded client for the Prometheus HTTP API (query_range
// and rules). Its guards refuse heavy queries before any I/O.
package prom

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	commoncfg "github.com/prometheus/common/config"
)

const (
	maxSpan        = 7 * time.Hour
	minStep        = 10 * time.Second
	maxPoints      = 1100
	queryBodyLimit = 16 << 20
	rulesBodyLimit = 64 << 20
	maxErrText     = 512
)

// nul replaces an escaped NUL, which Postgres stores in no text, with U+FFFD,
// as ingest does in alerts. An escaped backslash goes first, so that the
// backslash and "u0000" of a text stay as they are.
var nul = strings.NewReplacer(`\\`, `\\`, `\u0000`, `\ufffd`)

// ErrTooHeavy is returned, without sending anything, for a query that could load the TSDB too much.
var ErrTooHeavy = errors.New("query refused: too heavy")

// ErrPartial comes with the series of an answer that lacks some data, as when a
// storage node of a VictoriaMetrics cluster is down.
var ErrPartial = errors.New("partial answer")

// Series is one result series; points are [unix seconds, value], non-finite values dropped.
type Series struct {
	Labels map[string]string `json:"labels"`
	Points [][2]float64      `json:"points"`
}

// RuleGroup is a rule group of the rules API.
type RuleGroup struct {
	Name  string
	File  string
	Rules []APIRule
}

// APIRule is one alerting or recording rule.
type APIRule struct {
	Type           string // "alerting" | "recording"
	Name           string
	Query          string
	Duration       time.Duration // "for"
	Labels         map[string]string
	Annotations    map[string]string
	State          string
	Health         string
	LastError      string
	LastEvaluation time.Time
	Alerts         []APIAlert
}

// APIAlert is an active alert of a rule.
type APIAlert struct {
	Labels map[string]string
	State  string
}

// Options configures a Client.
type Options struct {
	Name        string // cluster, for metrics and errors
	URL         string
	HTTPConfig  commoncfg.HTTPClientConfig
	ExtraLabels []string
	Timeout     time.Duration
	Concurrency int
}

// Client talks to one Prometheus-compatible backend.
type Client struct {
	o   Options
	hc  *http.Client
	sem chan struct{}
	m   *Metrics
}

// New builds a client. m may be nil.
func New(o Options, m *Metrics) (*Client, error) {
	if o.Concurrency < 1 {
		return nil, fmt.Errorf("prom %q: concurrency must be at least 1", o.Name)
	}
	if o.Timeout <= 0 {
		return nil, fmt.Errorf("prom %q: timeout must be positive", o.Name)
	}
	if _, err := url.Parse(o.URL); err != nil {
		return nil, fmt.Errorf("prom %q: invalid url", o.Name)
	}
	hc, err := commoncfg.NewClientFromConfig(o.HTTPConfig, "alertdesk")
	if err != nil {
		return nil, fmt.Errorf("prom %q: building HTTP client: %w", o.Name, err)
	}
	return &Client{o: o, hc: hc, sem: make(chan struct{}, o.Concurrency), m: m}, nil
}

// QueryRange runs a range query. It refuses (ErrTooHeavy) a span over 7 h,
// a step below 10 s, below span/1100 or over the span, before any request.
// A window-less rollup reads one step, so the step bound is a window bound too.
// With ErrPartial it returns the series that the backend does have.
func (c *Client) QueryRange(ctx context.Context, expr string, start, end time.Time, step time.Duration) ([]Series, error) {
	span := end.Sub(start)
	if span <= 0 {
		return nil, fmt.Errorf("prom %q: empty range", c.o.Name)
	}
	// step <= span <= 7h keeps step*maxPoints far from overflow.
	if span > maxSpan || step < minStep || step > span || step*maxPoints < span {
		c.count("query_range", "refused")
		return nil, fmt.Errorf("prom %q: %w (span %s, step %s)", c.o.Name, ErrTooHeavy, span, step)
	}
	q := url.Values{
		"query": {expr},
		"start": {strconv.FormatInt(start.Unix(), 10)},
		"end":   {strconv.FormatInt(end.Unix(), 10)},
		"step":  {strconv.FormatFloat(step.Seconds(), 'f', -1, 64)},
	}
	if len(c.o.ExtraLabels) > 0 {
		q["extra_label"] = c.o.ExtraLabels
	}
	var data struct {
		ResultType string `json:"resultType"`
		Result     []struct {
			Metric map[string]string `json:"metric"`
			Values [][2]any          `json:"values"`
		} `json:"result"`
	}
	partial, err := c.get(ctx, "query_range", "/api/v1/query_range", q, queryBodyLimit, &data)
	if err != nil {
		return nil, err
	}
	if data.ResultType != "matrix" {
		return nil, fmt.Errorf("prom %q: unexpected result type %q", c.o.Name, data.ResultType)
	}
	out := make([]Series, 0, len(data.Result))
	for _, r := range data.Result {
		pts, err := parsePoints(r.Values)
		if err != nil {
			return nil, fmt.Errorf("prom %q: %w", c.o.Name, err)
		}
		out = append(out, Series{Labels: r.Metric, Points: pts})
	}
	if partial {
		return out, fmt.Errorf("prom %q: %w", c.o.Name, ErrPartial)
	}
	return out, nil
}

// parsePoints converts [ts, "value"] samples, dropping NaN and Inf.
func parsePoints(values [][2]any) ([][2]float64, error) {
	pts := make([][2]float64, 0, len(values))
	for _, v := range values {
		ts, ok1 := v[0].(float64)
		str, ok2 := v[1].(string)
		if !ok1 || !ok2 {
			return nil, errors.New("malformed sample")
		}
		val, err := strconv.ParseFloat(str, 64)
		if err != nil {
			return nil, errors.New("malformed sample value")
		}
		if math.IsNaN(val) || math.IsInf(val, 0) {
			continue
		}
		pts = append(pts, [2]float64{ts, val})
	}
	return pts, nil
}

type wireRule struct {
	Type           string            `json:"type"`
	Name           string            `json:"name"`
	Query          string            `json:"query"`
	Duration       float64           `json:"duration"`
	Labels         map[string]string `json:"labels"`
	Annotations    map[string]string `json:"annotations"`
	State          string            `json:"state"`
	Health         string            `json:"health"`
	LastError      string            `json:"lastError"`
	LastEvaluation time.Time         `json:"lastEvaluation"`
	Alerts         []struct {
		Labels map[string]string `json:"labels"`
		State  string            `json:"state"`
	} `json:"alerts"`
}

// Rules lists alerting and recording rules (GET /api/v1/rules?type=alert).
func (c *Client) Rules(ctx context.Context) ([]RuleGroup, error) {
	var data struct {
		Groups []struct {
			Name  string     `json:"name"`
			File  string     `json:"file"`
			Rules []wireRule `json:"rules"`
		} `json:"groups"`
	}
	if _, err := c.get(ctx, "rules", "/api/v1/rules", url.Values{"type": {"alert"}}, rulesBodyLimit, &data); err != nil {
		return nil, err
	}
	out := make([]RuleGroup, 0, len(data.Groups))
	for _, g := range data.Groups {
		rg := RuleGroup{Name: g.Name, File: g.File, Rules: make([]APIRule, 0, len(g.Rules))}
		for _, r := range g.Rules {
			ar := APIRule{
				Type: r.Type, Name: r.Name, Query: r.Query,
				Duration: time.Duration(r.Duration * float64(time.Second)),
				Labels:   r.Labels, Annotations: r.Annotations,
				State: r.State, Health: r.Health, LastError: r.LastError, LastEvaluation: r.LastEvaluation,
			}
			for _, a := range r.Alerts {
				ar.Alerts = append(ar.Alerts, APIAlert{Labels: a.Labels, State: a.State})
			}
			rg.Rules = append(rg.Rules, ar)
		}
		out = append(out, rg)
	}
	return out, nil
}

func (c *Client) count(op, result string) {
	if c.m != nil {
		c.m.requests.WithLabelValues(c.o.Name, op, result).Inc()
	}
}

// get sends one bounded GET and decodes the "data" member of the API envelope
// into data. partial is the isPartial of a VictoriaMetrics cluster.
func (c *Client) get(ctx context.Context, op, path string, q url.Values, limit int64, data any) (partial bool, err error) {
	select {
	case c.sem <- struct{}{}:
		defer func() { <-c.sem }()
	case <-ctx.Done():
		return false, fmt.Errorf("prom %q: waiting for a slot: %w", c.o.Name, ctx.Err())
	}
	began := time.Now()
	defer func() {
		if c.m == nil {
			return
		}
		res := "ok"
		if err != nil {
			res = "error"
		}
		c.count(op, res)
		c.m.duration.WithLabelValues(c.o.Name, op).Observe(time.Since(began).Seconds())
	}()

	ctx, cancel := context.WithTimeout(ctx, c.o.Timeout)
	defer cancel()
	body, code, err := c.fetch(ctx, op, path, q, limit)
	if err != nil {
		return false, err
	}
	if bytes.Contains(body, []byte(`\u0000`)) {
		body = []byte(nul.Replace(string(body)))
	}
	var env struct {
		Status    string          `json:"status"`
		IsPartial bool            `json:"isPartial"`
		ErrorType string          `json:"errorType"`
		Error     string          `json:"error"`
		Data      json.RawMessage `json:"data"`
	}
	jsonErr := json.Unmarshal(body, &env)
	if code/100 != 2 || (jsonErr == nil && env.Status == "error") {
		if jsonErr == nil && env.ErrorType != "" {
			return false, fmt.Errorf("prom %q: %s: HTTP %d: %s: %s", c.o.Name, op, code, env.ErrorType, cut(env.Error))
		}
		return false, fmt.Errorf("prom %q: %s: HTTP %d: %s", c.o.Name, op, code, cut(string(body)))
	}
	if jsonErr != nil {
		return false, fmt.Errorf("prom %q: decoding %s response: %w", c.o.Name, op, jsonErr)
	}
	if err := json.Unmarshal(env.Data, data); err != nil {
		return false, fmt.Errorf("prom %q: decoding %s data: %w", c.o.Name, op, err)
	}
	return env.IsPartial, nil
}

// cut limits backend error text to maxErrText bytes.
func cut(s string) string {
	if len(s) > maxErrText {
		return s[:maxErrText]
	}
	return s
}

// fetch sends the request and reads the capped body.
func (c *Client) fetch(ctx context.Context, op, path string, q url.Values, limit int64) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.o.URL+path+"?"+q.Encode(), nil)
	if err != nil {
		return nil, 0, fmt.Errorf("prom %q: building request: %w", c.o.Name, errors.Unwrap(err))
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.hc.Do(req)
	if err != nil {
		// url.Error carries the full URL with the query: keep only the cause.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, 0, fmt.Errorf("prom %q: %s: %w", c.o.Name, op, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, 0, fmt.Errorf("prom %q: reading %s response: %w", c.o.Name, op, err)
	}
	if int64(len(body)) > limit {
		return nil, 0, fmt.Errorf("prom %q: %s response over %d bytes", c.o.Name, op, limit)
	}
	return body, resp.StatusCode, nil
}

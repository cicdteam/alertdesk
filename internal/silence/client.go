// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

// Package silence is a small Alertmanager v2 client for silences.
package silence

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	commoncfg "github.com/prometheus/common/config"

	"github.com/cicdteam/alertdesk/internal/config"
)

const (
	requestTimeout = 10 * time.Second
	readTimeout    = 4 * time.Second // of a GET: the browser waits 20 s for all peers of a source
	matchTimeout   = 3 * time.Second
	maxBody        = 16 << 20
	errMsgLimit    = 512
)

var uuidRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// ValidID reports whether id has the form of an Alertmanager silence id.
func ValidID(id string) bool { return uuidRE.MatchString(id) }

var (
	// ErrUnknownSource means the source is not configured.
	ErrUnknownSource = errors.New("unknown source")
	// ErrNotFound means Alertmanager has no such silence.
	ErrNotFound = errors.New("silence not found")
	// ErrUnavailable wraps the failure when no peer gave a usable answer:
	// none was reached, a create may have reached one, or every peer an
	// expire or read tried failed.
	ErrUnavailable = errors.New("alertmanager unavailable")
)

// AMError is a 4xx answer from Alertmanager, or a redirect that was not followed.
type AMError struct {
	Status int
	Msg    string // cut to 512 bytes
}

func (e *AMError) Error() string {
	return fmt.Sprintf("alertmanager answered %d: %s", e.Status, e.Msg)
}

// Matcher is one silence matcher.
type Matcher struct {
	Name    string `json:"name"`
	Value   string `json:"value"`
	IsRegex bool   `json:"is_regex"`
	IsEqual bool   `json:"is_equal"`
}

// Silence is an Alertmanager silence of one source.
type Silence struct {
	Source    string    `json:"source"`
	ID        string    `json:"id"`
	Matchers  []Matcher `json:"matchers"`
	StartsAt  time.Time `json:"starts_at"`
	EndsAt    time.Time `json:"ends_at"`
	CreatedBy string    `json:"created_by"`
	Comment   string    `json:"comment"`
	State     string    `json:"state"` // active | pending
}

// Client talks to the Alertmanager peers of the configured sources.
type Client struct {
	sources map[string]config.Source
	clients map[string]*http.Client
	m       *Metrics
}

// NewClient builds one HTTP client per source from its http_config.
func NewClient(cfg *config.Config, m *Metrics) (*Client, error) {
	c := &Client{
		sources: make(map[string]config.Source, len(cfg.Sources)),
		clients: make(map[string]*http.Client, len(cfg.Sources)),
		m:       m,
	}
	for _, src := range cfg.Sources {
		hc, err := commoncfg.NewClientFromConfig(src.HTTPConfig, "alertdesk")
		if err != nil {
			return nil, fmt.Errorf("building HTTP client for source %q: %w", src.Name, err)
		}
		hc.CheckRedirect = keepMethod(hc.CheckRedirect)
		c.sources[src.Name] = src
		c.clients[src.Name] = hc
	}
	return c, nil
}

// keepMethod stops at a redirect that would make a GET of a write, whose
// answer would then say nothing about the silence. Else next decides, or
// without one the limit that net/http has.
func keepMethod(next func(*http.Request, []*http.Request) error) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		switch {
		case req.Method != via[0].Method:
			return http.ErrUseLastResponse
		case next != nil:
			return next(req, via)
		case len(via) >= 10:
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}
}

// amTime is a time in an answer of Alertmanager, which takes and writes years
// past 9999. Neither time.Time nor the JSON of alertdesk holds them: such a
// time is read as the end of 9999.
type amTime struct{ time.Time }

var farYear = regexp.MustCompile(`^"\d{5,}-`)

func (t *amTime) UnmarshalJSON(b []byte) error {
	if farYear.Match(b) {
		t.Time = time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)
		return nil
	}
	return t.Time.UnmarshalJSON(b)
}

// Wire format of Alertmanager v2.
type amMatcher struct {
	Name    string `json:"name"`
	Value   string `json:"value"`
	IsRegex bool   `json:"isRegex"`
	IsEqual bool   `json:"isEqual"`
}

type amSilence struct {
	ID        string      `json:"id,omitempty"`
	Matchers  []amMatcher `json:"matchers"`
	StartsAt  amTime      `json:"startsAt"`
	EndsAt    amTime      `json:"endsAt"`
	CreatedBy string      `json:"createdBy"`
	Comment   string      `json:"comment"`
	Status    *struct {
		State string `json:"state"`
	} `json:"status,omitempty"`
}

// Create creates a silence, or updates the one with s.ID: ErrNotFound when
// another has replaced that already. It returns the id.
func (c *Client) Create(ctx context.Context, source string, s Silence) (string, error) {
	if s.ID != "" && c.replaced(ctx, source, s) {
		return "", ErrNotFound
	}
	body := amSilence{ID: s.ID, StartsAt: amTime{s.StartsAt}, EndsAt: amTime{s.EndsAt}, CreatedBy: s.CreatedBy, Comment: s.Comment}
	body.Matchers = make([]amMatcher, len(s.Matchers))
	for i, m := range s.Matchers {
		body.Matchers[i] = amMatcher(m)
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return "", fmt.Errorf("encoding silence: %w", err)
	}
	var out struct {
		SilenceID string `json:"silenceID"`
	}
	if err := c.do(ctx, "create", source, http.MethodPost, "/api/v2/silences", nil, raw, &out); err != nil {
		return "", err
	}
	return out.SilenceID, nil
}

// replaced reports whether the silence s.ID has ended and another one has its
// matchers, as after an extension by somebody else. Alertmanager takes an
// update of the old id all the same and then keeps both. A list that does not
// come in time tells nothing and does not hold up the update.
func (c *Client) replaced(ctx context.Context, source string, s Silence) bool {
	ctx, cancel := context.WithTimeout(ctx, matchTimeout)
	defer cancel()
	all, err := c.List(ctx, source)
	if err != nil || slices.ContainsFunc(all, func(x Silence) bool { return x.ID == s.ID }) {
		return false
	}
	key := matchersKey(s.Matchers)
	return slices.ContainsFunc(all, func(x Silence) bool { return matchersKey(x.Matchers) == key })
}

// Expire expires the silence with the given id.
func (c *Client) Expire(ctx context.Context, source, id string) error {
	if !ValidID(id) {
		return &AMError{Status: http.StatusBadRequest, Msg: "invalid silence id"}
	}
	return c.do(ctx, "expire", source, http.MethodDelete, "/api/v2/silence/"+id, nil, nil, nil)
}

// List returns the active and pending silences of the source.
func (c *Client) List(ctx context.Context, source string) ([]Silence, error) {
	var got []amSilence
	if err := c.do(ctx, "list", source, http.MethodGet, "/api/v2/silences", nil, nil, &got); err != nil {
		return nil, err
	}
	var out []Silence
	for _, g := range got {
		if g.Status == nil || (g.Status.State != "active" && g.Status.State != "pending") {
			continue
		}
		s := Silence{
			Source: source, ID: g.ID, StartsAt: g.StartsAt.Time, EndsAt: g.EndsAt.Time,
			CreatedBy: g.CreatedBy, Comment: g.Comment, State: g.Status.State,
		}
		for _, m := range g.Matchers {
			s.Matchers = append(s.Matchers, Matcher(m))
		}
		out = append(out, s)
	}
	return out, nil
}

// Matching returns the labels of the alerts the matchers match now: the
// union over every peer that answers, since a peer that has just restarted
// answers an empty list until the alerts are sent again. Each peer has
// matchTimeout, so a blackholed one does not hold up a preview or a create;
// unanswered counts the peers that gave no list. It fails only when no peer
// answers.
func (c *Client) Matching(ctx context.Context, source string, ms []Matcher) (_ []map[string]string, unanswered int, err error) {
	defer func() { c.m.requests.WithLabelValues("matching", resultOf(err)).Inc() }()
	src, ok := c.sources[source]
	if !ok {
		return nil, 0, ErrUnknownSource
	}
	ctx, cancel := context.WithTimeout(ctx, matchTimeout)
	defer cancel()
	q := filterQuery(ms)
	type answer struct {
		alerts []struct {
			Labels map[string]string `json:"labels"`
		}
		retry bool
		err   error
	}
	answers := make([]answer, len(src.AlertmanagerURLs))
	var wg sync.WaitGroup
	for i, base := range src.AlertmanagerURLs {
		wg.Go(func() {
			a := &answers[i]
			target, host, err := peerURL(base, "/api/v2/alerts", q)
			if err != nil {
				a.retry, a.err = true, err
				return
			}
			a.retry, a.err = c.once(ctx, src.Name, host, http.MethodGet, target, nil, &a.alerts)
		})
	}
	wg.Wait()

	var out []map[string]string
	seen := make(map[string]bool)
	answered := 0
	var definite, last error
	for _, a := range answers {
		switch {
		case a.err != nil && !a.retry && definite == nil:
			definite = a.err
		case a.err != nil:
			last = a.err
		default:
			answered++
			for _, al := range a.alerts {
				key, _ := json.Marshal(al.Labels) // sorted keys: one key per label set
				if !seen[string(key)] {
					seen[string(key)] = true
					out = append(out, al.Labels)
				}
			}
		}
	}
	switch {
	case answered > 0:
		return out, len(answers) - answered, nil
	case definite != nil:
		return nil, 0, definite
	}
	return nil, 0, fmt.Errorf("%w: %w", ErrUnavailable, last)
}

// filterQuery is the filter of /api/v2/alerts that selects what ms match.
func filterQuery(ms []Matcher) url.Values {
	q := url.Values{}
	for _, m := range ms {
		op := "="
		switch {
		case m.IsRegex && m.IsEqual:
			op = "=~"
		case m.IsRegex:
			op = "!~"
		case !m.IsEqual:
			op = "!="
		}
		q.Add("filter", m.Name+op+`"`+escapeValue(m.Value)+`"`)
	}
	return q
}

var valueEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

func escapeValue(v string) string { return valueEscaper.Replace(v) }

// do sends the request to the peers in order; the first peer that answers
// with anything but a transport error or 5xx decides. A POST moves on only
// when no connection to the peer was made: one that may have reached a peer
// is never sent again, which could store a second silence. Behind a redirect
// that is not followed nothing was read or written, so the next peer is asked;
// the redirect is the error when no peer answers, but for an expire that also
// failed at another peer in another way: that peer may have carried it out.
// Errors name the peer host only.
func (c *Client) do(ctx context.Context, action, source, method, path string, query url.Values, body []byte, out any) (err error) {
	defer func() { c.m.requests.WithLabelValues(action, resultOf(err)).Inc() }()
	src, ok := c.sources[source]
	if !ok {
		return ErrUnknownSource
	}
	var last, redirect error
	for _, base := range src.AlertmanagerURLs {
		target, host, perr := peerURL(base, path, query)
		if perr != nil {
			last = perr
			continue
		}
		retry, rerr := c.once(ctx, src.Name, host, method, target, body, out)
		if ae, ok := errors.AsType[*AMError](rerr); ok && ae.Status < 400 {
			redirect = rerr
			continue
		}
		if !retry {
			return rerr
		}
		last = rerr
		if ctx.Err() != nil {
			break
		}
	}
	if redirect != nil && (last == nil || method != http.MethodDelete) {
		return redirect
	}
	return fmt.Errorf("%w: %w", ErrUnavailable, last)
}

// peerURL is the URL of path on the peer at base, and the peer's host for
// error texts.
func peerURL(base, path string, query url.Values) (target, host string, err error) {
	u, err := url.Parse(base)
	if err != nil {
		return "", "", errors.New("parsing peer URL")
	}
	u.Path = strings.TrimRight(u.Path, "/") + path
	u.RawPath = ""
	u.RawQuery = query.Encode()
	return u.String(), u.Host, nil
}

// once reports whether the next peer should be tried.
func (c *Client) once(ctx context.Context, source, host, method, target string, body []byte, out any) (retry bool, err error) {
	timeout := requestTimeout
	if method == http.MethodGet {
		timeout = readTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var connected atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) { connected.Store(true) },
	})
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, rd)
	if err != nil {
		return true, fmt.Errorf("%s: building request", host)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.clients[source].Do(req)
	if err != nil {
		if ue, ok := errors.AsType[*url.Error](err); ok {
			err = ue.Err // the url.Error text repeats the URL with userinfo
		}
		err = fmt.Errorf("%s %s: %w", method, host, err)
		if !connected.Load() {
			return true, err // the request never left: any method moves on
		}
		return afterSend(method, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if retry, err := statusError(resp, method, host); err != nil {
		return retry, err
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return afterSend(method, fmt.Errorf("%s %s: reading response: %w", method, host, err))
	}
	if len(raw) > maxBody {
		return afterSend(method, fmt.Errorf("%s %s: response over %d bytes", method, host, maxBody))
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return afterSend(method, fmt.Errorf("%s %s: decoding response: %w", method, host, err))
		}
	}
	return false, nil
}

// afterSend is the outcome of a request that failed after it may have
// reached the peer. A POST is not sent to the next peer, which would store
// a second silence: the peer may have stored it, so the result is unknown.
// Reads and expires (harmless twice) move on.
func afterSend(method string, err error) (retry bool, _ error) {
	if method == http.MethodPost {
		return false, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	return true, err
}

func resultOf(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, ErrNotFound):
		return "not_found"
	case errors.Is(err, ErrUnavailable):
		return "unavailable"
	default:
		return "client_error"
	}
}

// statusError turns a non-2xx answer into an error and says whether the
// next peer should be tried.
func statusError(resp *http.Response, method, host string) (retry bool, err error) {
	code := resp.StatusCode
	switch {
	case code >= 200 && code <= 299:
		return false, nil
	case code == http.StatusNotFound && method == http.MethodDelete:
		return false, ErrNotFound
	case code >= 300 && code < 400:
		return false, &AMError{Status: code, Msg: fmt.Sprintf("a redirect from %s: put the address it leads to in alertmanager_urls", host)}
	case code >= 400 && code < 500:
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, errMsgLimit))
		return false, &AMError{Status: code, Msg: strings.TrimSpace(strings.ToValidUTF8(string(msg), ""))}
	}
	return afterSend(method, fmt.Errorf("%s %s: status %d", method, host, code))
}

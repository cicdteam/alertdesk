// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package auth

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/store"
)

type providerStub struct {
	calls atomic.Int32
	fn    func(login, password string) (User, error)
}

func (p *providerStub) Authenticate(_ context.Context, login, password string) (User, error) {
	p.calls.Add(1)
	return p.fn(login, password)
}

func failWith(err error) *providerStub {
	return &providerStub{fn: func(string, string) (User, error) { return User{}, err }}
}

var aliceUser = User{Login: "alice", Name: "Alice A"}

// sessionStoreFake is an in-memory SessionStore that honours ttl and limits.
type sessionStoreFake struct {
	mu       sync.Mutex
	sessions map[string]store.Session
	counts   map[string]int
	slide    bool // the next Session call slides
}

func newStoreFake() *sessionStoreFake {
	return &sessionStoreFake{sessions: map[string]store.Session{}, counts: map[string]int{}}
}

func (f *sessionStoreFake) CreateSession(_ context.Context, idHash []byte, login, name string, canSilence bool, ttl, maxAge time.Duration) (store.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now()
	s := store.Session{
		Login: login, Name: name, CanSilence: canSilence,
		CreatedAt: now, LastSeenAt: now, ExpiresAt: now.Add(ttl), MaxExpiresAt: now.Add(maxAge),
	}
	f.sessions[string(idHash)] = s
	return s, nil
}

func (f *sessionStoreFake) Session(_ context.Context, idHash []byte, ttl time.Duration) (store.Session, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.sessions[string(idHash)]
	if !ok || !s.ExpiresAt.After(time.Now()) {
		return store.Session{}, false, store.ErrNotFound
	}
	if f.slide {
		now := time.Now()
		s.LastSeenAt = now
		s.ExpiresAt = now.Add(ttl)
		if s.ExpiresAt.After(s.MaxExpiresAt) {
			s.ExpiresAt = s.MaxExpiresAt
		}
		f.sessions[string(idHash)] = s
		return s, true, nil
	}
	return s, false, nil
}

func (f *sessionStoreFake) DeleteSession(_ context.Context, idHash []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.sessions, string(idHash))
	return nil
}

func (f *sessionStoreFake) TakeLoginAttempt(_ context.Context, limits []store.LoginLimit, window time.Duration) (time.Duration, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, l := range limits {
		if f.counts[l.Key]+1 > l.Max {
			return window, nil
		}
	}
	for _, l := range limits {
		f.counts[l.Key]++
	}
	return 0, nil
}

func (f *sessionStoreFake) ReleaseLoginAttempt(_ context.Context, keys []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, k := range keys {
		f.counts[k] = max(f.counts[k]-1, 0)
	}
	return nil
}

func (f *sessionStoreFake) sessionCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sessions)
}

func ldapCfg() config.Auth {
	return config.Auth{Mode: "ldap", SessionTTL: 168 * time.Hour, SessionMaxAge: 720 * time.Hour}
}

func newMux(t *testing.T, cfg config.Auth, p Provider, st SessionStore) *http.ServeMux {
	t.Helper()
	old := slog.Default()
	slog.SetDefault(slog.New(slog.DiscardHandler)) // audit lines are not under test here
	t.Cleanup(func() { slog.SetDefault(old) })
	h := New(cfg, p, st, NewMetrics(prometheus.NewRegistry()))
	mux := http.NewServeMux()
	h.Register(mux)
	return mux
}

func post(mux http.Handler, path, ip, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.RemoteAddr = net.JoinHostPort(ip, "1234")
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}

func login(mux http.Handler, ip, user string) *httptest.ResponseRecorder {
	return post(mux, "/api/v1/auth/login", ip, `{"login":"`+user+`","password":"pw"}`, nil)
}

func errCode(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var b struct{ Error string }
	if err := json.Unmarshal(w.Body.Bytes(), &b); err != nil {
		t.Fatalf("body %q is not JSON: %v", w.Body.String(), err)
	}
	return b.Error
}

func sessionCookie(w *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range w.Result().Cookies() {
		if c.Name == CookieName {
			return c
		}
	}
	return nil
}

func TestLoginOK(t *testing.T) {
	st := newStoreFake()
	mux := newMux(t, ldapCfg(), &providerStub{fn: func(string, string) (User, error) { return aliceUser, nil }}, st)
	w := login(mux, "192.0.2.1", "alice")
	if w.Code != 200 {
		t.Fatalf("login = %d, want 200: %s", w.Code, w.Body)
	}
	var got map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(map[string]string{"login": "alice", "name": "Alice A"}, got); diff != "" {
		t.Errorf("body mismatch (-want +got):\n%s", diff)
	}
	c := sessionCookie(w)
	if c == nil {
		t.Fatal("no session cookie")
	}
	if c.Path != "/" || !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.MaxAge != 604800 {
		t.Errorf("cookie = %+v, want Path=/ Secure HttpOnly Lax Max-Age=604800", c)
	}
	sum := sha256.Sum256([]byte(c.Value))
	if _, ok := st.sessions[string(sum[:])]; !ok || len(st.sessions) != 1 {
		t.Errorf("store lacks sha256(cookie value) as the only key")
	}
	if _, ok := st.sessions[c.Value]; ok {
		t.Error("store has the raw cookie value")
	}
}

// TestLoginInsecureCookie checks the cookie of insecure_cookie: a browser
// that keeps Secure cookies only over https (Safari on 127.0.0.1) keeps it
// over http, and the middleware takes it.
func TestLoginInsecureCookie(t *testing.T) {
	st := newStoreFake()
	cfg := ldapCfg()
	cfg.InsecureCookie = true
	mux := newMux(t, cfg, &providerStub{fn: func(string, string) (User, error) { return aliceUser, nil }}, st)
	w := login(mux, "192.0.2.1", "alice")
	if w.Code != 200 {
		t.Fatalf("login = %d, want 200: %s", w.Code, w.Body)
	}
	var c *http.Cookie
	for _, k := range w.Result().Cookies() {
		if k.Name == InsecureCookieName {
			c = k
		}
	}
	if c == nil {
		t.Fatalf("cookies = %v, want %s", w.Result().Cookies(), InsecureCookieName)
	}
	if c.Secure || !c.HttpOnly || c.Path != "/" || c.SameSite != http.SameSiteLaxMode {
		t.Errorf("cookie = %+v, want Path=/ HttpOnly Lax, not Secure", c)
	}
	if sessionCookie(w) != nil {
		t.Errorf("insecure login also set %s", CookieName)
	}

	h := New(cfg, nil, st, NewMetrics(prometheus.NewRegistry()))
	var seen User
	srv := h.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen, _ = UserFrom(r.Context())
	}))
	for _, k := range []*http.Cookie{{Name: InsecureCookieName, Value: c.Value}, {Name: CookieName, Value: c.Value}} {
		seen = User{}
		r := httptest.NewRequest("GET", "/", nil)
		r.AddCookie(k)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		want := 200
		if k.Name == CookieName {
			want = 401 // only the cookie of the mode counts
		}
		if w.Code != want {
			t.Errorf("request with %s = %d, want %d", k.Name, w.Code, want)
		}
		if want == 200 && seen.Login != "alice" {
			t.Errorf("request with %s: user %+v, want alice", k.Name, seen)
		}
	}
}

func TestLoginErrors(t *testing.T) {
	tests := []struct {
		name     string
		provider *providerStub
		body     string
		wantCode int
		wantErr  string
	}{
		{"invalid", failWith(ErrInvalidCredentials), `{"login":"a","password":"b"}`, 401, "invalid_credentials"},
		{"not in group", failWith(ErrNotInGroup), `{"login":"a","password":"b"}`, 403, "not_in_group"},
		{"unavailable", failWith(ErrUnavailable), `{"login":"a","password":"b"}`, 503, "ldap_unavailable"},
		{"big body", failWith(ErrInvalidCredentials), `{"login":"a","password":"` + strings.Repeat("x", 5000) + `"}`, 401, "invalid_credentials"},
		{"long login", failWith(ErrInvalidCredentials), `{"login":"` + strings.Repeat("a", 300) + `","password":"b"}`, 401, "invalid_credentials"},
		{"malformed", failWith(ErrInvalidCredentials), `{"login":`, 400, "bad_request"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			st := newStoreFake()
			w := post(newMux(t, ldapCfg(), tc.provider, st), "/api/v1/auth/login", "192.0.2.1", tc.body, nil)
			if w.Code != tc.wantCode {
				t.Errorf("status = %d, want %d", w.Code, tc.wantCode)
			}
			if got := errCode(t, w); got != tc.wantErr {
				t.Errorf("error = %q, want %q", got, tc.wantErr)
			}
			if len(w.Result().Cookies()) != 0 {
				t.Error("response sets a cookie")
			}
			if st.sessionCount() != 0 {
				t.Error("a session was created")
			}
		})
	}
}

// captureLog sends the default logger to the returned buffer until the test ends.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &buf
}

func TestLoginAuditLog(t *testing.T) {
	const password = "s3cret-Passw0rd!" // the ! keeps it from passing as a login
	p := &providerStub{fn: func(login, _ string) (User, error) {
		if login == "alice" {
			return aliceUser, nil
		}
		return User{}, ErrInvalidCredentials
	}}
	tests := []struct {
		name, login string
		want        []string
	}{
		{name: "ok", login: "alice", want: []string{`msg="login ok"`, "user=alice", "ip=192.0.2.1"}},
		{name: "failed", login: "bob", want: []string{`msg="login failed"`, "user=bob", "ip=192.0.2.1", "reason=invalid_credentials"}},
		// A password typed into the login field must not reach the log.
		{name: "login not a login", login: password, want: []string{`msg="login failed"`, `user=<invalid>`, "ip=192.0.2.1"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mux := newMux(t, ldapCfg(), p, newStoreFake())
			buf := captureLog(t)
			post(mux, "/api/v1/auth/login", "192.0.2.1", `{"login":"`+tc.login+`","password":"`+password+`"}`, nil)
			for _, w := range tc.want {
				if !strings.Contains(buf.String(), w) {
					t.Errorf("log lacks %s:\n%s", w, buf)
				}
			}
			if strings.Contains(buf.String(), password) {
				t.Errorf("log contains the password:\n%s", buf)
			}
		})
	}
}

func TestLoginUnavailableLogsCause(t *testing.T) {
	mux := newMux(t, ldapCfg(), failWith(fmt.Errorf("%w: dial tcp 192.0.2.9:636: connection refused", ErrUnavailable)), newStoreFake())
	buf := captureLog(t)
	if w := login(mux, "192.0.2.1", "alice"); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("login = %d, want 503", w.Code)
	}
	for _, w := range []string{`msg="ldap unavailable"`, "user=alice", "ip=192.0.2.1", "192.0.2.9:636: connection refused"} {
		if !strings.Contains(buf.String(), w) {
			t.Errorf("log lacks %s:\n%s", w, buf)
		}
	}
}

func TestLoginMalformedConsumesNoAttempt(t *testing.T) {
	st := newStoreFake()
	mux := newMux(t, ldapCfg(), failWith(ErrInvalidCredentials), st)
	post(mux, "/api/v1/auth/login", "192.0.2.1", `{"login":`, nil)
	post(mux, "/api/v1/auth/login", "192.0.2.1", `{"login":"a","password":"`+strings.Repeat("x", 5000)+`"}`, nil)
	if len(st.counts) != 0 {
		t.Errorf("counts = %v, want none", st.counts)
	}
}

func TestLoginRateLimitBurst(t *testing.T) {
	release := make(chan struct{})
	p := &providerStub{fn: func(string, string) (User, error) {
		<-release
		return User{}, ErrInvalidCredentials
	}}
	mux := newMux(t, ldapCfg(), p, newStoreFake())
	codes := make(chan int, 10)
	for range 10 {
		go func() { codes <- login(mux, "192.0.2.1", "alice").Code }()
	}
	for range 5 { // the refused ones answer at once
		if c := <-codes; c != 429 {
			t.Errorf("early status = %d, want 429", c)
		}
	}
	close(release)
	for range 5 {
		if c := <-codes; c != 401 {
			t.Errorf("released status = %d, want 401", c)
		}
	}
	if n := p.calls.Load(); n != 5 {
		t.Errorf("provider calls = %d, want 5", n)
	}
}

func TestLoginRateLimit(t *testing.T) {
	t.Run("per login and ip", func(t *testing.T) {
		p := failWith(ErrInvalidCredentials)
		mux := newMux(t, ldapCfg(), p, newStoreFake())
		for i := range 5 {
			if c := login(mux, "192.0.2.1", "alice").Code; c != 401 {
				t.Fatalf("attempt %d = %d, want 401", i+1, c)
			}
		}
		w := login(mux, "192.0.2.1", "Alice") // case-insensitive key
		if w.Code != 429 || errCode(t, w) != "too_many_attempts" {
			t.Errorf("6th = %d %s, want 429 too_many_attempts", w.Code, w.Body)
		}
		if n, err := strconv.Atoi(w.Header().Get("Retry-After")); err != nil || n <= 0 {
			t.Errorf("Retry-After = %q, want whole seconds > 0", w.Header().Get("Retry-After"))
		}
		if n := p.calls.Load(); n != 5 {
			t.Errorf("provider calls = %d, want 5", n)
		}
		if c := login(mux, "192.0.2.2", "alice").Code; c != 401 {
			t.Errorf("other ip = %d, want 401", c)
		}
	})
	// A peer that is not a trusted proxy cannot dodge the limits with a
	// new address in the header each time.
	t.Run("forged header from an untrusted peer", func(t *testing.T) {
		cfg := ldapCfg()
		cfg.ClientIPHeader = "X-Forwarded-For"
		cfg.TrustedProxyPrefixes = []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
		p := failWith(ErrInvalidCredentials)
		mux := newMux(t, cfg, p, newStoreFake())
		for i := range 200 {
			r := httptest.NewRequest("POST", "/api/v1/auth/login", strings.NewReader(`{"login":"alice","password":"pw"}`))
			r.RemoteAddr = "192.0.2.1:1234"
			r.Header.Set("X-Forwarded-For", fmt.Sprintf("198.51.%d.%d", i/250, i%250+1))
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			want := 401
			if i >= maxPerLoginIP {
				want = 429
			}
			if w.Code != want {
				t.Fatalf("attempt %d = %d, want %d", i+1, w.Code, want)
			}
		}
		if n := p.calls.Load(); n != maxPerLoginIP {
			t.Errorf("provider calls = %d, want %d", n, maxPerLoginIP)
		}
	})
	t.Run("per ip", func(t *testing.T) {
		mux := newMux(t, ldapCfg(), failWith(ErrInvalidCredentials), newStoreFake())
		for i := range 20 {
			if c := login(mux, "192.0.2.1", "user"+strconv.Itoa(i)).Code; c != 401 {
				t.Fatalf("attempt %d = %d, want 401", i+1, c)
			}
		}
		if c := login(mux, "192.0.2.1", "user99").Code; c != 429 {
			t.Errorf("21st = %d, want 429", c)
		}
	})
	t.Run("ipv6 counts the /64", func(t *testing.T) {
		mux := newMux(t, ldapCfg(), failWith(ErrInvalidCredentials), newStoreFake())
		for i := range 5 {
			if c := login(mux, "2001:db8::"+strconv.Itoa(i+1), "alice").Code; c != 401 {
				t.Fatalf("alice attempt %d = %d, want 401", i+1, c)
			}
		}
		if c := login(mux, "2001:db8::ffff:1", "alice").Code; c != 429 {
			t.Errorf("alice from a new address in the /64 = %d, want 429", c)
		}
		for i := range 15 {
			if c := login(mux, "2001:db8::1:"+strconv.Itoa(i+1), "user"+strconv.Itoa(i)).Code; c != 401 {
				t.Fatalf("attempt %d = %d, want 401", i+6, c)
			}
		}
		if c := login(mux, "2001:db8::abcd", "user99").Code; c != 429 {
			t.Errorf("21st from the /64 = %d, want 429", c)
		}
		if c := login(mux, "2001:db8:0:1::1", "alice").Code; c != 401 {
			t.Errorf("alice from another /64 = %d, want 401", c)
		}
	})
	t.Run("unavailable not counted", func(t *testing.T) {
		p := failWith(ErrUnavailable)
		mux := newMux(t, ldapCfg(), p, newStoreFake())
		for range 30 {
			if c := login(mux, "192.0.2.1", "alice").Code; c == 429 {
				t.Fatal("got 429")
			}
		}
		if n := p.calls.Load(); n != 30 {
			t.Errorf("provider calls = %d, want 30", n)
		}
	})
	// A non-member cannot repeat a right password forever, but non-members
	// behind one address do not use up its budget either.
	t.Run("not in group counted per login only", func(t *testing.T) {
		p := failWith(ErrNotInGroup)
		st := newStoreFake()
		mux := newMux(t, ldapCfg(), p, st)
		for i := range 5 {
			if c := login(mux, "192.0.2.1", "alice").Code; c != 403 {
				t.Fatalf("attempt %d = %d, want 403", i+1, c)
			}
		}
		if c := login(mux, "192.0.2.1", "alice").Code; c != 429 {
			t.Errorf("6th = %d, want 429", c)
		}
		if n := p.calls.Load(); n != 5 {
			t.Errorf("provider calls = %d, want 5", n)
		}
		for i := range 25 {
			if c := login(mux, "192.0.2.1", "user"+strconv.Itoa(i)).Code; c != 403 {
				t.Fatalf("other login %d = %d, want 403", i+1, c)
			}
		}
	})
}

func TestLoginSuccessReleasesAttempt(t *testing.T) {
	mux := newMux(t, ldapCfg(), &providerStub{fn: func(string, string) (User, error) { return aliceUser, nil }}, newStoreFake())
	for i := range maxPerLoginIP + 1 {
		if c := login(mux, "192.0.2.1", "alice").Code; c != 200 {
			t.Fatalf("login %d = %d, want 200", i+1, c)
		}
	}
}

func TestClientIP(t *testing.T) {
	lan := []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}
	tests := []struct {
		name, peer, header, value, want string
		trusted                         []netip.Prefix
		wantUntrusted, wantBad          bool
	}{
		{name: "no header configured", header: "", value: "198.51.100.7", trusted: lan, want: "192.0.2.1"},
		{name: "rightmost", header: "X-Forwarded-For", value: "198.51.100.7, 203.0.113.9", trusted: lan, want: "203.0.113.9"},
		{name: "single", header: "X-Real-IP", value: "203.0.113.9", trusted: lan, want: "203.0.113.9"},
		{name: "garbage", header: "X-Forwarded-For", value: "not-an-ip", trusted: lan, want: "192.0.2.1", wantBad: true},
		{name: "two lines", header: "X-Forwarded-For", value: "1.2.3.4\n198.51.100.7, 203.0.113.9", trusted: lan, want: "203.0.113.9"},
		{name: "absent", header: "X-Forwarded-For", value: "", trusted: lan, want: "192.0.2.1"},
		{name: "ipv4 with port", header: "X-Forwarded-For", value: "203.0.113.9, 198.51.100.7:51234", trusted: lan, want: "198.51.100.7"},
		{name: "ipv6 with port", header: "X-Forwarded-For", value: "[2001:db8::7]:51234", trusted: lan, want: "2001:db8::7"},
		{name: "untrusted peer", peer: "198.51.100.1:5555", header: "X-Forwarded-For", value: "203.0.113.9", trusted: lan, want: "198.51.100.1", wantUntrusted: true},
		{name: "untrusted peer garbage", peer: "198.51.100.1:5555", header: "X-Forwarded-For", value: "not-an-ip", trusted: lan, want: "198.51.100.1", wantUntrusted: true},
		{name: "untrusted peer without header", peer: "198.51.100.1:5555", header: "X-Forwarded-For", value: "", trusted: lan, want: "198.51.100.1"},
		{name: "no trusted proxies", header: "X-Forwarded-For", value: "203.0.113.9", want: "192.0.2.1", wantUntrusted: true},
		{
			name: "mapped peer", peer: "[::ffff:10.0.0.5]:5555", header: "X-Forwarded-For", value: "203.0.113.9",
			trusted: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}, want: "203.0.113.9",
		},
		{
			name: "ipv6 peer", peer: "[2001:db8::5]:5555", header: "X-Forwarded-For", value: "203.0.113.9",
			trusted: []netip.Prefix{netip.MustParsePrefix("2001:db8::/32")}, want: "203.0.113.9",
		},
		{
			name: "ipv6 peer outside", peer: "[2001:db9::5]:5555", header: "X-Forwarded-For", value: "203.0.113.9",
			trusted: []netip.Prefix{netip.MustParsePrefix("2001:db8::/32")}, want: "2001:db9::5", wantUntrusted: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/", nil)
			r.RemoteAddr = "192.0.2.1:5555"
			if tc.peer != "" {
				r.RemoteAddr = tc.peer
			}
			if tc.header != "" && tc.value != "" {
				for _, line := range strings.Split(tc.value, "\n") {
					r.Header.Add(tc.header, line)
				}
			}
			got, untrusted, bad := clientIP(r, tc.header, tc.trusted)
			if got != tc.want || untrusted != tc.wantUntrusted || bad != tc.wantBad {
				t.Errorf("clientIP(%s, %q: %q, %v) = %q, %v, %v, want %q, %v, %v",
					r.RemoteAddr, tc.header, tc.value, tc.trusted, got, untrusted, bad, tc.want, tc.wantUntrusted, tc.wantBad)
			}
		})
	}
}

func TestLoginWarnsOnceAboutUnusableIPHeader(t *testing.T) {
	cfg := ldapCfg()
	cfg.ClientIPHeader = "X-Forwarded-For"
	cfg.TrustedProxyPrefixes = []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	mux := newMux(t, cfg, failWith(ErrInvalidCredentials), newStoreFake())
	buf := captureLog(t)
	for _, v := range []string{"203.0.113.9", "unknown", "garbage"} {
		r := httptest.NewRequest("POST", "/api/v1/auth/login", strings.NewReader(`{"login":"alice","password":"pw"}`))
		r.RemoteAddr = "10.0.0.5:5555"
		r.Header.Set("X-Forwarded-For", v)
		mux.ServeHTTP(httptest.NewRecorder(), r)
	}
	if n := strings.Count(buf.String(), "client_ip_header"); n != 1 {
		t.Errorf("log has %d client_ip_header warnings, want 1:\n%s", n, buf)
	}
	if strings.Contains(buf.String(), "garbage") {
		t.Errorf("log repeats the header value:\n%s", buf)
	}
}

// A header from a peer outside trusted_proxies (a wrong CIDR) is ignored,
// so every user behind that proxy shares its login limits: say so once.
func TestLoginWarnsOnceAboutUntrustedIPHeaderPeer(t *testing.T) {
	cfg := ldapCfg()
	cfg.ClientIPHeader = "X-Forwarded-For"
	cfg.TrustedProxyPrefixes = []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	mux := newMux(t, cfg, failWith(ErrInvalidCredentials), newStoreFake())
	buf := captureLog(t)
	for _, tc := range []struct{ peer, header string }{
		{peer: "198.51.100.9:5555"}, // no header: nothing to warn about
		{peer: "192.0.2.1:5555", header: "203.0.113.9"},
		{peer: "192.0.2.1:6666", header: "203.0.113.10"},
		{peer: "192.0.2.2:5555", header: "203.0.113.11"},
	} {
		r := httptest.NewRequest("POST", "/api/v1/auth/login", strings.NewReader(`{"login":"alice","password":"pw"}`))
		r.RemoteAddr = tc.peer
		if tc.header != "" {
			r.Header.Set("X-Forwarded-For", tc.header)
		}
		mux.ServeHTTP(httptest.NewRecorder(), r)
	}
	var warnings []string
	for _, line := range strings.Split(buf.String(), "\n") {
		if strings.Contains(line, "outside trusted_proxies") {
			warnings = append(warnings, line)
		}
	}
	if len(warnings) != 1 {
		t.Fatalf("log has %d untrusted peer warnings, want 1:\n%s", len(warnings), buf)
	}
	if !strings.Contains(warnings[0], "level=WARN") || !strings.Contains(warnings[0], "peer=192.0.2.1") {
		t.Errorf("warning = %q, want a WARN naming peer=192.0.2.1", warnings[0])
	}
}

func TestLimitAddr(t *testing.T) {
	tests := []struct{ in, want string }{
		{"192.0.2.1", "192.0.2.1"},
		{"::ffff:192.0.2.1", "192.0.2.1"},
		{"2001:db8::1", "2001:db8::/64"},
		{"2001:db8::1:2:3:4", "2001:db8::/64"},
		{"2001:db8:0:1:ffff::", "2001:db8:0:1::/64"},
		{"fe80::1%eth0", "fe80::/64"},
		{"not-an-ip", "not-an-ip"},
	}
	for _, tc := range tests {
		if got := limitAddr(tc.in); got != tc.want {
			t.Errorf("limitAddr(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestMiddleware(t *testing.T) {
	st := newStoreFake()
	h := New(ldapCfg(), nil, st, NewMetrics(prometheus.NewRegistry()))
	var seen User
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen, _ = UserFrom(r.Context())
	})
	srv := h.Middleware(next)
	hash := sha256.Sum256([]byte("tok"))
	now := time.Now()
	st.sessions[string(hash[:])] = store.Session{
		Login: "alice", Name: "Alice A", CanSilence: true, CreatedAt: now, LastSeenAt: now,
		ExpiresAt: now.Add(time.Hour), MaxExpiresAt: now.Add(2 * time.Hour),
	}
	do := func(c *http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/", nil)
		if c != nil {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		return w
	}

	w := do(nil)
	if w.Code != 401 || errCode(t, w) != "unauthenticated" {
		t.Errorf("no cookie = %d %s, want 401 unauthenticated", w.Code, w.Body)
	}
	w = do(&http.Cookie{Name: CookieName, Value: "unknown"})
	if c := sessionCookie(w); w.Code != 401 || c == nil || c.MaxAge >= 0 {
		t.Errorf("unknown cookie = %d, cookie %+v, want 401 and a cleared cookie", w.Code, c)
	}
	w = do(&http.Cookie{Name: CookieName, Value: "tok"})
	if want := (User{Login: "alice", Name: "Alice A", CanSilence: true}); w.Code != 200 || seen != want {
		t.Errorf("live = %d user %+v, want 200 %+v", w.Code, seen, want)
	}
	if sessionCookie(w) != nil {
		t.Error("a session that did not slide re-sets the cookie")
	}
	st.slide = true
	w = do(&http.Cookie{Name: CookieName, Value: "tok"})
	c := sessionCookie(w)
	if c == nil || c.MaxAge > 7200 || c.MaxAge < 7100 {
		t.Errorf("slid cookie = %+v, want Max-Age about 7200 (capped by max_expires_at)", c)
	}
}

func TestLogout(t *testing.T) {
	st := newStoreFake()
	mux := newMux(t, ldapCfg(), &providerStub{fn: func(string, string) (User, error) { return aliceUser, nil }}, st)
	c := sessionCookie(login(mux, "192.0.2.1", "alice"))
	w := post(mux, "/api/v1/auth/logout", "192.0.2.1", "", c)
	if w.Code != 204 {
		t.Errorf("logout = %d, want 204", w.Code)
	}
	if got := sessionCookie(w); got == nil || got.MaxAge >= 0 {
		t.Errorf("cookie after logout = %+v, want cleared", got)
	}
	if st.sessionCount() != 0 {
		t.Error("session row still there")
	}
	r := httptest.NewRequest("GET", "/api/v1/auth/logout", nil)
	gw := httptest.NewRecorder()
	mux.ServeHTTP(gw, r)
	if gw.Code != 405 {
		t.Errorf("GET logout = %d, want 405", gw.Code)
	}
}

// TestMe checks that me answers the right to silence the login put into
// the session.
func TestMe(t *testing.T) {
	for _, canSilence := range []bool{true, false} {
		st := newStoreFake()
		u := User{Login: "alice", Name: "Alice A", CanSilence: canSilence}
		mux := newMux(t, ldapCfg(), &providerStub{fn: func(string, string) (User, error) { return u, nil }}, st)
		r := httptest.NewRequest("GET", "/api/v1/auth/me", nil)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != 401 {
			t.Errorf("me without session = %d, want 401", w.Code)
		}
		r = httptest.NewRequest("GET", "/api/v1/auth/me", nil)
		r.AddCookie(sessionCookie(login(mux, "192.0.2.1", "alice")))
		w = httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		want := fmt.Sprintf(`{"login":"alice","name":"Alice A","auth_mode":"ldap","can_silence":%v}`, canSilence)
		if got := strings.TrimSpace(w.Body.String()); w.Code != 200 || got != want {
			t.Errorf("me = %d %s, want %s", w.Code, got, want)
		}
	}
}

func TestModeNone(t *testing.T) {
	for _, canSilence := range []bool{false, true} {
		h := New(config.Auth{Mode: "none", NoneCanSilence: canSilence}, nil, nil, NewMetrics(prometheus.NewRegistry()))
		var seen User
		srv := h.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { seen, _ = UserFrom(r.Context()) }))
		srv.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
		if want := (User{Login: "anonymous", CanSilence: canSilence}); seen != want {
			t.Errorf("none_can_silence %v: user = %+v, want %+v", canSilence, seen, want)
		}
		mux := http.NewServeMux()
		h.Register(mux)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/auth/me", nil))
		want := fmt.Sprintf(`{"login":"anonymous","name":"","auth_mode":"none","can_silence":%v}`, canSilence)
		if got := strings.TrimSpace(w.Body.String()); w.Code != 200 || got != want {
			t.Errorf("me = %d %s, want %s", w.Code, got, want)
		}
		if got := post(mux, "/api/v1/auth/login", "192.0.2.1", `{}`, nil).Code; got != 404 {
			t.Errorf("login in mode none = %d, want 404", got)
		}
	}
}

func TestLoginStoreErrorReleasesAttempt(t *testing.T) {
	st := newStoreFake()
	mux := newMux(t, ldapCfg(), failWith(errors.New("boom")), st)
	if c := login(mux, "192.0.2.1", "alice").Code; c != 503 {
		t.Errorf("unknown provider error = %d, want 503", c)
	}
	for k, n := range st.counts {
		if n != 0 {
			t.Errorf("count %s = %d, want released", k, n)
		}
	}
}

// hangUpFake ends the client's request during the sign-in, then answers user or
// err unless its own context has ended by that.
type hangUpFake struct {
	hangUp context.CancelFunc
	user   User
	err    error
}

func (f hangUpFake) Authenticate(ctx context.Context, _, _ string) (User, error) {
	f.hangUp()
	if ctx.Err() != nil {
		return User{}, ErrUnavailable
	}
	if _, ok := ctx.Deadline(); !ok {
		return User{}, errors.New("no deadline")
	}
	return f.user, f.err
}

// sessionCtxSpy keeps the context that CreateSession got, as it was then.
type sessionCtxSpy struct {
	*sessionStoreFake
	err  error
	left time.Duration
}

func (s *sessionCtxSpy) CreateSession(ctx context.Context, idHash []byte, login, name string, canSilence bool, ttl, maxAge time.Duration) (store.Session, error) {
	s.err = ctx.Err()
	if d, ok := ctx.Deadline(); ok {
		s.left = time.Until(d)
	}
	return s.sessionStoreFake.CreateSession(ctx, idHash, login, name, canSilence, ttl, maxAge)
}

// The session of a good password is written also when the client has gone, with
// time of its own, whatever the bind has used up.
func TestLoginSessionOutlivesClient(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		st := &sessionCtxSpy{sessionStoreFake: newStoreFake()}
		slow := func() {
			cancel()
			time.Sleep(authTimeout - time.Millisecond)
		}
		mux := newMux(t, ldapCfg(), hangUpFake{hangUp: slow, user: User{Login: "alice"}}, st)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "POST", "/api/v1/auth/login", strings.NewReader(`{"login":"alice","password":"pw"}`)))
		if w.Code != http.StatusOK || st.sessionCount() != 1 {
			t.Errorf("code = %d with %d sessions, want 200 with one", w.Code, st.sessionCount())
		}
		if st.err != nil || st.left != writeTimeout {
			t.Errorf("CreateSession() context: error %v, %v left, want none and %v", st.err, st.left, writeTimeout)
		}
	})
}

// A sign-in runs to its end, and counts, also when the client has gone.
func TestLoginOutlivesClient(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st := newStoreFake()
	mux := newMux(t, ldapCfg(), hangUpFake{hangUp: cancel, err: ErrInvalidCredentials}, st)
	r := httptest.NewRequestWithContext(ctx, "POST", "/api/v1/auth/login", strings.NewReader(`{"login":"alice","password":"pw"}`))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("code = %d, want 401", w.Code)
	}
	if len(st.counts) != 2 {
		t.Errorf("counts = %v, want the login and the address", st.counts)
	}
	for k, n := range st.counts {
		if n != 1 {
			t.Errorf("count %s = %d, want 1", k, n)
		}
	}
}

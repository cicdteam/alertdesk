// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/store"
)

// CookieName is the session cookie. The __Host- prefix makes browsers accept
// it only Secure, with Path=/ and no Domain.
const CookieName = "__Host-alertdesk_session"

// InsecureCookieName is the session cookie of auth.insecure_cookie: neither
// Secure nor __Host-, so a browser keeps it over plain http.
const InsecureCookieName = "alertdesk_session"

const (
	maxBody          = 4 << 10
	maxLogin         = 256
	authTimeout      = 15 * time.Second
	writeTimeout     = 5 * time.Second
	loginWindow      = 15 * time.Minute
	maxPerLoginIP    = 5
	maxPerIP         = 20
	anonymousLogin   = "anonymous"
	modeNone         = "none"
	errUnauthed      = "unauthenticated"
	errInvalidCreds  = "invalid_credentials" //nolint:gosec // an error code, not a credential
	errNotInGroup    = "not_in_group"
	errTooMany       = "too_many_attempts"
	errLDAPUnavail   = "ldap_unavailable"
	errInternalError = "internal error"
)

// SessionStore is the part of the store that sessions and login limits use.
type SessionStore interface {
	CreateSession(ctx context.Context, idHash []byte, login, name string, canSilence bool, ttl, maxAge time.Duration) (store.Session, error)
	Session(ctx context.Context, idHash []byte, ttl time.Duration) (sess store.Session, slid bool, err error)
	DeleteSession(ctx context.Context, idHash []byte) error
	TakeLoginAttempt(ctx context.Context, limits []store.LoginLimit, window time.Duration) (retryAfter time.Duration, err error)
	ReleaseLoginAttempt(ctx context.Context, keys []string) error
}

// Handlers serves login, logout and me, and guards the API with the session.
type Handlers struct {
	cfg config.Auth
	p   Provider
	st  SessionStore
	m   *Metrics

	badIPHeader       sync.Once // warns once about an unusable client_ip_header
	untrustedIPHeader sync.Once // warns once about client_ip_header from an untrusted peer
}

// New returns the handlers. p and st may be nil when cfg.Mode is "none".
func New(cfg config.Auth, p Provider, st SessionStore, m *Metrics) *Handlers {
	return &Handlers{cfg: cfg, p: p, st: st, m: m}
}

type userKey struct{}

// WithUser returns ctx carrying u, as Middleware does for a signed-in user.
func WithUser(ctx context.Context, u User) context.Context {
	return context.WithValue(ctx, userKey{}, u)
}

// UserFrom returns the signed-in user put into ctx by Middleware.
func UserFrom(ctx context.Context) (User, bool) {
	u, ok := ctx.Value(userKey{}).(User)
	return u, ok
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Error("writing response", "err", err)
	}
}

func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func hashID(id string) []byte {
	sum := sha256.Sum256([]byte(id))
	return sum[:]
}

// cookieName is the name of the session cookie in the configured mode.
func (h *Handlers) cookieName() string {
	if h.cfg.InsecureCookie {
		return InsecureCookieName
	}
	return CookieName
}

func (h *Handlers) setCookie(w http.ResponseWriter, value string, maxAge int) {
	// Secure is off only by auth.insecure_cookie, for a local stand over http.
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // see above
		Name: h.cookieName(), Value: value, Path: "/", MaxAge: maxAge,
		Secure: !h.cfg.InsecureCookie, HttpOnly: true, SameSite: http.SameSiteLaxMode,
	})
}

func (h *Handlers) clearCookie(w http.ResponseWriter) { h.setCookie(w, "", -1) }

// seconds is d in whole seconds, rounded to the nearest.
func seconds(d time.Duration) int { return int(d.Round(time.Second) / time.Second) }

// Middleware requires a live session and puts its user into the context. In
// mode none it lets everything through as the anonymous user, who may
// silence only with auth.none_can_silence.
func (h *Handlers) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.cfg.Mode == modeNone {
			u := User{Login: anonymousLogin, CanSilence: h.cfg.NoneCanSilence}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), userKey{}, u)))
			return
		}
		c, err := r.Cookie(h.cookieName())
		if err != nil {
			writeError(w, http.StatusUnauthorized, errUnauthed)
			return
		}
		sess, slid, err := h.st.Session(r.Context(), hashID(c.Value), h.cfg.SessionTTL)
		if errors.Is(err, store.ErrNotFound) {
			h.clearCookie(w)
			writeError(w, http.StatusUnauthorized, errUnauthed)
			return
		}
		if err != nil {
			slog.Error("reading session", "err", err)
			writeError(w, http.StatusInternalServerError, errInternalError)
			return
		}
		if slid {
			h.setCookie(w, c.Value, seconds(sess.ExpiresAt.Sub(sess.LastSeenAt)))
		}
		u := User{Login: sess.Login, Name: sess.Name, CanSilence: sess.CanSilence}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), userKey{}, u)))
	})
}

// Register adds POST /api/v1/auth/login and POST /api/v1/auth/logout (no
// session needed) and GET /api/v1/auth/me, wrapped in Middleware. The more
// specific patterns win over the "/api/" catch-all of the API mux. In
// mode none only me exists.
func (h *Handlers) Register(mux *http.ServeMux) {
	mux.Handle("GET /api/v1/auth/me", h.Middleware(http.HandlerFunc(h.me)))
	if h.cfg.Mode == modeNone {
		return
	}
	mux.HandleFunc("POST /api/v1/auth/login", h.login)
	mux.HandleFunc("POST /api/v1/auth/logout", h.logout)
}

func (h *Handlers) me(w http.ResponseWriter, r *http.Request) {
	u, _ := UserFrom(r.Context())
	writeJSON(w, http.StatusOK, struct {
		Login      string `json:"login"`
		Name       string `json:"name"`
		AuthMode   string `json:"auth_mode"`
		CanSilence bool   `json:"can_silence"`
	}{u.Login, u.Name, h.cfg.Mode, u.CanSilence})
}

// clientIP is the address of the client. When the peer is in trusted, it is
// the rightmost entry of the last line of the header named by header (the one
// that proxy appended); otherwise, or when header is empty or absent, it is
// the peer address: any other peer could write any address into the header.
// untrusted reports a header present from a peer outside trusted, which is
// ignored then. badHeader reports a header from a trusted peer that holds no
// address (nor address:port); the peer address is used then.
func clientIP(r *http.Request, header string, trusted []netip.Prefix) (ip string, untrusted, badHeader bool) {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	// A dual-stack listener reports an IPv4 peer as ::ffff:a.b.c.d, which
	// no IPv4 prefix contains. An unparsable host stays the zero Addr,
	// which no prefix contains either.
	peer, _ := netip.ParseAddr(host)
	peer = peer.Unmap()
	vals := r.Header.Values(header)
	if header == "" || len(vals) == 0 {
		return host, false, false
	}
	if !slices.ContainsFunc(trusted, func(p netip.Prefix) bool { return p.Contains(peer) }) {
		return host, true, false
	}
	// A proxy may append its own header line instead of joining: the
	// last line is the proxy's, the first may be the client's.
	v := vals[len(vals)-1]
	if i := strings.LastIndexByte(v, ','); i >= 0 {
		v = v[i+1:]
	}
	v = strings.TrimSpace(v)
	if a, err := netip.ParseAddr(v); err == nil {
		return a.Unmap().String(), false, false
	}
	// Some proxies write address:port.
	if ap, err := netip.ParseAddrPort(v); err == nil {
		return ap.Addr().Unmap().String(), false, false
	}
	return host, false, true
}

// limitAddr is the part of ip that the login limits count. An IPv6 client
// holds at least a /64 and can send every request from a new address in it,
// so the limits count the /64.
func limitAddr(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}
	if a = a.Unmap(); a.Is4() {
		return a.String()
	}
	return netip.PrefixFrom(a, 64).Masked().String()
}

type loginRequest struct {
	Login    string `json:"login"`
	Password string `json:"password"`
}

func (h *Handlers) login(w http.ResponseWriter, r *http.Request) {
	ip, untrusted, badHeader := clientIP(r, h.cfg.ClientIPHeader, h.cfg.TrustedProxyPrefixes)
	if untrusted {
		// Most likely trusted_proxies misses the ingress: every user then
		// shares the ingress's limits and a few typos lock out the team.
		h.untrustedIPHeader.Do(func() {
			slog.Warn("client_ip_header from a peer outside trusted_proxies is ignored, all clients of that peer share the login limits",
				"header", h.cfg.ClientIPHeader, "peer", ip)
		})
	}
	if badHeader {
		// Behind the proxy the peer is the proxy: every user shares its limits.
		h.badIPHeader.Do(func() {
			slog.Warn("client_ip_header holds no address, the login limits use the peer address",
				"header", h.cfg.ClientIPHeader, "peer", ip)
		})
	}
	var req loginRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&req); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			h.fail(w, http.StatusUnauthorized, errInvalidCreds, resultInvalidCredentials, "", ip)
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}
	// A login this long is invalid anyway; keeping it out of the limit keys
	// stops garbage from filling the table.
	if len(req.Login) > maxLogin {
		h.fail(w, http.StatusUnauthorized, errInvalidCreds, resultInvalidCredentials, "", ip)
		return
	}
	addr := limitAddr(ip)
	loginKey := "login:" + strings.ToLower(req.Login) + "|ip:" + addr
	ipKey := "ip:" + addr
	retry, err := h.st.TakeLoginAttempt(r.Context(), []store.LoginLimit{
		{Key: loginKey, Max: maxPerLoginIP}, {Key: ipKey, Max: maxPerIP},
	}, loginWindow)
	if err != nil {
		slog.Error("taking login attempt", "err", err)
		writeError(w, http.StatusInternalServerError, errInternalError)
		return
	}
	if retry > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(retry.Seconds()))))
		h.fail(w, http.StatusTooManyRequests, errTooMany, resultTooManyAttempts, req.Login, ip)
		return
	}

	// A sign-in runs to its end and its result counts, whether or not the
	// client waits for the answer.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), authTimeout)
	defer cancel()
	u, err := h.p.Authenticate(ctx, req.Login, req.Password)
	switch {
	case errors.Is(err, ErrInvalidCredentials):
		// The reserved attempt stays used.
		h.fail(w, http.StatusUnauthorized, errInvalidCreds, resultInvalidCredentials, req.Login, ip)
		return
	case errors.Is(err, ErrNotInGroup):
		// The answer would not change with another try, so the per-login
		// attempt stays used; the address's goes back so that non-members
		// behind one NAT do not use up its budget.
		h.release(r, ipKey)
		h.fail(w, http.StatusForbidden, errNotInGroup, resultNotInGroup, req.Login, ip)
		return
	case err == nil:
	default:
		h.release(r, loginKey, ipKey)
		slog.Error("ldap unavailable", "user", auditLogin(req.Login), "ip", ip, "err", err)
		h.fail(w, http.StatusServiceUnavailable, errLDAPUnavail, resultLDAPUnavailable, req.Login, ip)
		return
	}

	h.release(r, loginKey, ipKey)
	id := rand.Text()
	// Time of its own: a slow bind may have used up that of ctx.
	wctx, wcancel := context.WithTimeout(context.WithoutCancel(r.Context()), writeTimeout)
	defer wcancel()
	sess, err := h.st.CreateSession(wctx, hashID(id), u.Login, u.Name, u.CanSilence, h.cfg.SessionTTL, h.cfg.SessionMaxAge)
	if err != nil {
		slog.Error("creating session", "user", u.Login, "err", err)
		writeError(w, http.StatusInternalServerError, errInternalError)
		return
	}
	h.setCookie(w, id, seconds(sess.ExpiresAt.Sub(sess.CreatedAt)))
	h.m.logins.WithLabelValues(resultOK).Inc()
	slog.Info("login ok", "user", u.Login, "ip", ip)
	writeJSON(w, http.StatusOK, map[string]string{"login": u.Login, "name": u.Name})
}

// release gives back the reserved attempt. It must outlive a client that
// went away, so it does not use the request's cancellation.
func (h *Handlers) release(r *http.Request, keys ...string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), writeTimeout)
	defer cancel()
	if err := h.st.ReleaseLoginAttempt(ctx, keys); err != nil {
		slog.Error("releasing login attempt", "err", err)
	}
}

func (h *Handlers) fail(w http.ResponseWriter, status int, code, result, user, ip string) {
	h.m.logins.WithLabelValues(result).Inc()
	slog.Info("login failed", "user", auditLogin(user), "ip", ip, "reason", result)
	writeError(w, status, code)
}

// auditLogin is login as the log may show it: a typed login that cannot be
// one may be a password typed into the wrong field.
func auditLogin(login string) string {
	if !loginPattern.MatchString(login) {
		return "<invalid>"
	}
	return login
}

func (h *Handlers) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(h.cookieName()); err == nil {
		hash := hashID(c.Value)
		// Reading the session only names the user in the audit line; it may
		// slide the session, which the delete below makes moot.
		if sess, _, err := h.st.Session(r.Context(), hash, h.cfg.SessionTTL); err == nil {
			slog.Info("logout", "user", sess.Login)
		}
		if err := h.st.DeleteSession(r.Context(), hash); err != nil {
			slog.Error("deleting session", "err", err)
			writeError(w, http.StatusInternalServerError, errInternalError)
			return
		}
	}
	h.clearCookie(w)
	w.WriteHeader(http.StatusNoContent)
}

// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package auth

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/url"
	"sync/atomic"
	"time"

	"github.com/go-ldap/ldap/v3"

	"github.com/cicdteam/alertdesk/internal/config"
)

// deadlineConn bounds each write by timeout, once connect has set it, so
// that a server which stops reading cannot block go-ldap's writer forever.
// Reads get no deadline: go-ldap's reader goroutine reads all the time, and
// SetTimeout bounds the wait for each response.
type deadlineConn struct {
	net.Conn
	// timeout is a time.Duration. It stays 0 while connect bounds every
	// read and write by its own deadline.
	timeout atomic.Int64
}

// Write closes the connection when it fails: the next request would
// otherwise continue the stream where this one was cut off.
func (c *deadlineConn) Write(b []byte) (int, error) {
	if d := time.Duration(c.timeout.Load()); d > 0 {
		if err := c.SetWriteDeadline(time.Now().Add(d)); err != nil {
			return 0, err
		}
	}
	n, err := c.Conn.Write(b)
	if err != nil {
		_ = c.Close()
	}
	return n, err
}

// connect opens a connection to c.URL, over LDAPS or upgraded with StartTLS.
// go-ldap's DialURL and StartTLS take no context, so connect dials and does
// the handshakes itself: the dial and both kinds of TLS handshake must finish
// within c.Timeout. On the returned connection each write and each wait for
// a response are bounded by c.Timeout.
func connect(ctx context.Context, c config.LDAP, cfg *tls.Config) (*ldap.Conn, error) {
	u, err := url.Parse(c.URL)
	if err != nil {
		return nil, errors.New("parse url") // the URL may carry a secret
	}
	port := ldap.DefaultLdapPort
	if u.Scheme == "ldaps" {
		port = ldap.DefaultLdapsPort
	}
	if u.Port() != "" {
		port = u.Port()
	}
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	raw, err := new(net.Dialer).DialContext(ctx, "tcp", net.JoinHostPort(u.Hostname(), port))
	if err != nil {
		return nil, err
	}
	dc := &deadlineConn{Conn: raw}
	var nc net.Conn = dc
	isTLS := u.Scheme == "ldaps"
	if isTLS {
		// ctx alone bounds the handshake, so that running out of time
		// always yields ctx.Err().
		tc := tls.Client(dc, cfg)
		if err := tc.HandshakeContext(ctx); err != nil {
			_ = raw.Close()
			return nil, err
		}
		nc = tc
	}
	// The socket deadline bounds StartTLS, which takes no context.
	deadline, _ := ctx.Deadline()
	if err := raw.SetDeadline(deadline); err != nil {
		_ = raw.Close()
		return nil, err
	}
	lc := ldap.NewConn(nc, isTLS)
	lc.Start()
	lc.SetTimeout(c.Timeout)
	if c.StartTLS {
		if err := lc.StartTLS(cfg); err != nil {
			_ = lc.Close()
			return nil, fmt.Errorf("starttls: %w", err)
		}
	}
	// The connect deadline must not outlive connect: the reader would stop
	// once it passed.
	if err := raw.SetDeadline(time.Time{}); err != nil {
		_ = lc.Close()
		return nil, err
	}
	dc.timeout.Store(int64(c.Timeout))
	return lc, nil
}

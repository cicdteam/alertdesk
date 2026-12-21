// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package auth

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/go-ldap/ldap/v3"

	"github.com/cicdteam/alertdesk/internal/config"
)

// loginPattern keeps a typed login from changing the structure of the bind
// DN or UPN it is substituted into.
var loginPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

const (
	userPlaceholder = "{user}"
	maxPassword     = 1024
	// inChainRule is Active Directory's LDAP_MATCHING_RULE_IN_CHAIN, which
	// matches members of nested groups too.
	inChainRule = "1.2.840.113556.1.4.1941"
	// samAttribute is the Active Directory login name, which a WhoAmI
	// answer of the form u:DOMAIN\name carries.
	samAttribute = "sAMAccountName"
)

// conn is the part of *ldap.Conn that Authenticate uses.
type conn interface {
	Bind(username, password string) error
	Search(req *ldap.SearchRequest) (*ldap.SearchResult, error)
	WhoAmI(controls []ldap.Control) (*ldap.WhoAmIResult, error)
	Close() error
}

// LDAP authenticates users by binding as them: there is no service account.
// Everything after the bind is read with the user's own rights.
type LDAP struct {
	cfg  config.LDAP
	tls  *tls.Config
	log  *slog.Logger
	dial func(ctx context.Context) (conn, error)
}

// NewLDAP returns a provider for c. It reads c.CAFile, when set, and fails if
// the file cannot be read or holds no PEM certificate.
func NewLDAP(c config.LDAP) (*LDAP, error) {
	u, err := url.Parse(c.URL)
	if err != nil {
		return nil, errors.New("ldap: parse url") // the URL may carry a secret
	}
	cfg := &tls.Config{ServerName: u.Hostname(), MinVersion: tls.VersionTLS12}
	if c.CAFile != "" {
		pem, err := os.ReadFile(c.CAFile) //nolint:gosec // path comes from the operator's config file
		if err != nil {
			return nil, fmt.Errorf("ldap ca_file: %w", err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("ldap ca_file %s: no PEM certificate", c.CAFile)
		}
		cfg.RootCAs = pool
	}
	l := &LDAP{cfg: c, tls: cfg, log: slog.Default()}
	l.dial = func(ctx context.Context) (conn, error) {
		lc, err := connect(ctx, l.cfg, l.tls)
		if err != nil {
			return nil, err
		}
		return lc, nil
	}
	return l, nil
}

// Authenticate binds as login with password on a fresh connection, reads the
// user's own entry and, unless any directory user may sign in, checks the
// user is in one of the groups. Then it decides CanSilence: true without
// silence groups, otherwise only for a member of one. Errors wrap
// ErrInvalidCredentials, ErrNotInGroup or ErrUnavailable and never carry the
// password.
func (l *LDAP) Authenticate(ctx context.Context, login, password string) (User, error) {
	if password == "" || len(password) > maxPassword || !loginPattern.MatchString(login) {
		return User{}, ErrInvalidCredentials
	}
	lc, err := l.dial(ctx)
	if err != nil {
		return User{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer func() { _ = lc.Close() }()
	// Each request on lc is bounded by the configured timeout; closing lc
	// when ctx ends bounds the whole sign-in too.
	stop := context.AfterFunc(ctx, func() { _ = lc.Close() })
	defer stop()

	if err := lc.Bind(l.bindDN(login), password); err != nil {
		if ldap.IsErrorWithCode(err, ldap.LDAPResultInvalidCredentials) {
			return User{}, fmt.Errorf("%w: %v", ErrInvalidCredentials, err)
		}
		return User{}, fmt.Errorf("%w: bind: %v", ErrUnavailable, err)
	}
	e, err := l.ownEntry(lc, login)
	if err != nil {
		return User{}, err
	}
	if err := l.checkBoundAs(lc, login, e); err != nil {
		return User{}, err
	}
	u := User{
		Login: e.GetEqualFoldAttributeValue(l.cfg.LoginAttribute),
		Name:  e.GetEqualFoldAttributeValue(l.cfg.NameAttribute),
	}
	if u.Login == "" {
		return User{}, l.readFailed(login, fmt.Errorf("entry has no %s", l.cfg.LoginAttribute))
	}
	if u.Name == "" {
		u.Name = u.Login
	}
	if u.CanSilence, err = l.rights(lc, e.DN, u.Login); err != nil {
		return User{}, err
	}
	return u, nil
}

// rights checks that the user with the entry dn may log in and reports
// whether they may silence. A silence group alone does not let anyone in.
func (l *LDAP) rights(lc conn, dn, login string) (bool, error) {
	if !l.cfg.AllowAnyLDAPUser {
		in, err := l.memberOfAny(lc, dn, login, l.cfg.Groups)
		if err != nil {
			return false, err
		}
		if !in {
			return false, ErrNotInGroup
		}
	}
	if len(l.cfg.SilenceGroups) == 0 {
		return true, nil
	}
	return l.memberOfAny(lc, dn, login, l.cfg.SilenceGroups)
}

// bindDN fills the template with login, which already matched loginPattern.
func (l *LDAP) bindDN(login string) string {
	if strings.Contains(l.cfg.BindDNTemplate, "=") {
		// The pattern leaves nothing to escape; escaping keeps the DN safe if it is widened.
		login = ldap.EscapeDN(login)
	}
	return strings.Replace(l.cfg.BindDNTemplate, userPlaceholder, login, 1)
}

// ownEntry finds the user's entry, which must be the only match.
func (l *LDAP) ownEntry(lc conn, login string) (*ldap.Entry, error) {
	attrs := []string{l.cfg.LoginAttribute, l.cfg.NameAttribute}
	if !strings.EqualFold(l.cfg.LoginAttribute, samAttribute) {
		attrs = append(attrs, samAttribute)
	}
	res, err := lc.Search(&ldap.SearchRequest{
		BaseDN:     l.cfg.UserBaseDN,
		Scope:      ldap.ScopeWholeSubtree,
		Filter:     strings.ReplaceAll(l.cfg.UserFilter, userPlaceholder, ldap.EscapeFilter(login)),
		SizeLimit:  2,
		Attributes: attrs,
	})
	switch {
	case ldap.IsErrorWithCode(err, ldap.LDAPResultSizeLimitExceeded):
		return nil, fmt.Errorf("%w: more than one entry", ErrInvalidCredentials)
	case err != nil:
		return nil, l.readFailed(login, err)
	case len(res.Entries) == 0:
		// The bind worked, so the password is right: the ACL hides the entry,
		// or user_base_dn and user_filter miss it.
		return nil, l.readFailed(login, errors.New("own entry not found"))
	case len(res.Entries) != 1:
		return nil, fmt.Errorf("%w: %d entries", ErrInvalidCredentials, len(res.Entries))
	}
	return res.Entries[0], nil
}

// checkBoundAs checks with WhoAmI (RFC 4532) that the bind authenticated
// the owner of e. Without it a UPN template and a filter on another
// attribute could sign one user in as another: the bind as x@example.com
// and the search for sAMAccountName=x may name different people.
func (l *LDAP) checkBoundAs(lc conn, login string, e *ldap.Entry) error {
	res, err := lc.WhoAmI(nil)
	if err == nil && res.AuthzID == "" {
		err = errors.New("empty authzid")
	}
	if err != nil {
		return l.readFailed(login, fmt.Errorf("whoami: %w", err))
	}
	if !l.owns(e, res.AuthzID) {
		l.log.Warn("ldap bound identity differs from the found entry", "user", login)
		return fmt.Errorf("%w: bound identity differs from the found entry", ErrInvalidCredentials)
	}
	return nil
}

// owns reports whether authzID, as WhoAmI answers it, names e: "dn:<dn>"
// (OpenLDAP) or "u:<DOMAIN>\<name>" (Active Directory).
func (l *LDAP) owns(e *ldap.Entry, authzID string) bool {
	if dn, ok := strings.CutPrefix(authzID, "dn:"); ok {
		bound, err := ldap.ParseDN(dn)
		if err != nil {
			return false
		}
		found, err := ldap.ParseDN(e.DN)
		return err == nil && bound.EqualFold(found)
	}
	name, ok := strings.CutPrefix(authzID, "u:")
	if !ok {
		return false
	}
	if i := strings.LastIndexByte(name, '\\'); i >= 0 {
		name = name[i+1:]
	}
	want := e.GetEqualFoldAttributeValue(samAttribute)
	if want == "" {
		want = e.GetEqualFoldAttributeValue(l.cfg.LoginAttribute)
	}
	return want != "" && strings.EqualFold(name, want)
}

// memberOfAny checks groups in order and stops at the first that has the
// user as a member.
func (l *LDAP) memberOfAny(lc conn, dn, login string, groups []string) (bool, error) {
	for _, g := range groups {
		err := l.checkGroup(lc, dn, login, g)
		if err == nil {
			return true, nil
		}
		if !errors.Is(err, ErrNotInGroup) {
			return false, err
		}
	}
	return false, nil
}

// checkGroup reads the entry of groupDN only if the user is its member.
func (l *LDAP) checkGroup(lc conn, dn, login, groupDN string) error {
	attr, value := l.cfg.GroupMemberAttribute, dn
	switch {
	case attr == "memberUid":
		value = login
	case l.cfg.NestedGroups:
		attr += ":" + inChainRule + ":"
	}
	res, err := lc.Search(&ldap.SearchRequest{
		BaseDN:     groupDN,
		Scope:      ldap.ScopeBaseObject,
		Filter:     "(" + attr + "=" + ldap.EscapeFilter(value) + ")",
		SizeLimit:  1,
		Attributes: []string{"1.1"}, // no attributes
	})
	if err != nil {
		return l.readFailed(login, fmt.Errorf("group %s: %w", groupDN, err))
	}
	if len(res.Entries) == 0 {
		return ErrNotInGroup
	}
	return nil
}

// readFailed reports a read that failed after the bind succeeded: most
// likely the directory's ACL keeps users from reading what alertdesk needs.
func (l *LDAP) readFailed(login string, err error) error {
	l.log.Error("ldap read as user failed", "user", login, "err", err)
	return fmt.Errorf("%w: read as user: %v", ErrUnavailable, err)
}

// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package auth

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/pem"
	"errors"
	"log/slog"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-ldap/ldap/v3"
	"github.com/google/go-cmp/cmp"

	"github.com/cicdteam/alertdesk/internal/config"
)

const (
	testPassword = "s3cret-Passw0rd"
	aliceDN      = "uid=alice,ou=people,dc=example,dc=com"
	groupDN      = "cn=oncall,ou=groups,dc=example,dc=com"
	otherDN      = "cn=sre,ou=groups,dc=example,dc=com"
	silenceDN    = "cn=silencers,ou=groups,dc=example,dc=com"
)

func testConfig() config.LDAP {
	return config.LDAP{
		URL:                  "ldaps://ldap.example.com",
		BindDNTemplate:       "uid={user},ou=people,dc=example,dc=com",
		UserBaseDN:           "ou=people,dc=example,dc=com",
		UserFilter:           "(uid={user})",
		LoginAttribute:       "uid",
		NameAttribute:        "cn",
		Groups:               []string{groupDN},
		GroupMemberAttribute: "member",
		Timeout:              5 * time.Second,
	}
}

type bindCall struct{ DN, Password string }

type searchReply struct {
	res *ldap.SearchResult
	err error
}

// connFake records binds and searches and answers searches from replies in
// order; past the end it answers an empty result. WhoAmI answers whoAmI,
// or alice's DN when whoAmI is nil.
type connFake struct {
	bindErr   error
	replies   []searchReply
	whoAmI    *ldap.WhoAmIResult
	whoAmIErr error
	binds     []bindCall
	searches  []*ldap.SearchRequest
	closed    bool
}

func (c *connFake) Bind(dn, password string) error {
	c.binds = append(c.binds, bindCall{DN: dn, Password: password})
	return c.bindErr
}

func (c *connFake) Search(r *ldap.SearchRequest) (*ldap.SearchResult, error) {
	c.searches = append(c.searches, r)
	if len(c.replies) == 0 {
		return &ldap.SearchResult{}, nil
	}
	rep := c.replies[0]
	c.replies = c.replies[1:]
	return rep.res, rep.err
}

func (c *connFake) WhoAmI([]ldap.Control) (*ldap.WhoAmIResult, error) {
	if c.whoAmIErr != nil {
		return nil, c.whoAmIErr
	}
	if c.whoAmI == nil {
		return &ldap.WhoAmIResult{AuthzID: "dn:" + aliceDN}, nil
	}
	return c.whoAmI, nil
}

func (c *connFake) Close() error {
	c.closed = true
	return nil
}

func entries(es ...*ldap.Entry) searchReply {
	return searchReply{res: &ldap.SearchResult{Entries: es}}
}

func alice() *ldap.Entry {
	return ldap.NewEntry(aliceDN, map[string][]string{"uid": {"alice"}, "cn": {"Alice A"}})
}

func group() *ldap.Entry { return ldap.NewEntry(groupDN, nil) }

// harness is an LDAP provider wired to a connFake, with its log captured.
type harness struct {
	l     *LDAP
	fake  *connFake
	dials int
	log   bytes.Buffer
}

func newHarness(t *testing.T, c config.LDAP, fake *connFake) *harness {
	t.Helper()
	l, err := NewLDAP(c)
	if err != nil {
		t.Fatalf("NewLDAP() = %v", err)
	}
	h := &harness{l: l, fake: fake}
	l.dial = func(context.Context) (conn, error) {
		h.dials++
		return fake, nil
	}
	l.log = slog.New(slog.NewTextHandler(&h.log, nil))
	return h
}

// searchView is the part of a search request the tests check.
type searchView struct {
	BaseDN     string
	Scope      int
	Filter     string
	SizeLimit  int
	Attributes []string
}

func view(r *ldap.SearchRequest, withAttrs bool) searchView {
	v := searchView{BaseDN: r.BaseDN, Scope: r.Scope, Filter: r.Filter, SizeLimit: r.SizeLimit}
	if withAttrs {
		v.Attributes = r.Attributes
	}
	return v
}

func TestAuthenticateOK(t *testing.T) {
	fake := &connFake{replies: []searchReply{entries(alice()), entries(group())}}
	h := newHarness(t, testConfig(), fake)
	got, err := h.l.Authenticate(context.Background(), "alice", testPassword)
	if err != nil {
		t.Fatalf("Authenticate() = %v", err)
	}
	if want := (User{Login: "alice", Name: "Alice A", CanSilence: true}); got != want {
		t.Errorf("Authenticate() = %+v, want %+v", got, want)
	}
	if diff := cmp.Diff([]bindCall{{DN: aliceDN, Password: testPassword}}, fake.binds); diff != "" {
		t.Errorf("binds mismatch (-want +got):\n%s", diff)
	}
	if len(fake.searches) != 2 {
		t.Fatalf("ran %d searches, want 2", len(fake.searches))
	}
	wantOwn := searchView{
		BaseDN: "ou=people,dc=example,dc=com", Scope: ldap.ScopeWholeSubtree,
		Filter: "(uid=alice)", SizeLimit: 2, Attributes: []string{"uid", "cn", "sAMAccountName"},
	}
	if diff := cmp.Diff(wantOwn, view(fake.searches[0], true)); diff != "" {
		t.Errorf("own-entry search mismatch (-want +got):\n%s", diff)
	}
	wantGroup := searchView{BaseDN: groupDN, Scope: ldap.ScopeBaseObject, Filter: "(member=" + ldap.EscapeFilter(aliceDN) + ")"}
	gotGroup := view(fake.searches[1], false)
	gotGroup.SizeLimit = 0
	if diff := cmp.Diff(wantGroup, gotGroup); diff != "" {
		t.Errorf("group search mismatch (-want +got):\n%s", diff)
	}
	if !fake.closed {
		t.Error("connection not closed")
	}
}

func TestAuthenticateUPNTemplate(t *testing.T) {
	c := testConfig()
	c.BindDNTemplate = "{user}@example.com"
	fake := &connFake{replies: []searchReply{entries(alice()), entries(group())}}
	h := newHarness(t, c, fake)
	if _, err := h.l.Authenticate(context.Background(), "alice", testPassword); err != nil {
		t.Fatalf("Authenticate() = %v", err)
	}
	if len(fake.binds) != 1 || fake.binds[0].DN != "alice@example.com" {
		t.Errorf("binds = %+v, want one as alice@example.com", fake.binds)
	}
}

// TestAuthenticateBoundIdentity checks the bind authenticated the owner of
// the entry found: a UPN template and a filter on another attribute could
// otherwise sign one user in as another.
func TestAuthenticateBoundIdentity(t *testing.T) {
	withSAM := func(sam string) *ldap.Entry {
		return ldap.NewEntry(aliceDN, map[string][]string{"uid": {"alice"}, "cn": {"Alice A"}, "sAMAccountName": {sam}})
	}
	tests := []struct {
		name    string
		authzID string
		entry   *ldap.Entry
		err     error
		want    error
		wantLog string
	}{
		{name: "dn in another case", authzID: "dn:UID=Alice,OU=People,DC=example,DC=com", entry: alice()},
		{name: "u with domain", authzID: `u:EXAMPLE\Alice`, entry: withSAM("alice")},
		{name: "u without sAMAccountName", authzID: "u:alice", entry: alice()},
		{name: "dn of another entry", authzID: "dn:uid=mallory,ou=people,dc=example,dc=com", entry: alice(), want: ErrInvalidCredentials, wantLog: "ldap bound identity differs from the found entry"},
		{name: "u of another entry", authzID: `u:EXAMPLE\mallory`, entry: withSAM("alice"), want: ErrInvalidCredentials, wantLog: "ldap bound identity differs from the found entry"},
		{name: "u checked against sAMAccountName first", authzID: "u:alice", entry: withSAM("mallory"), want: ErrInvalidCredentials, wantLog: "ldap bound identity differs from the found entry"},
		{name: "unknown form", authzID: "alice", entry: alice(), want: ErrInvalidCredentials, wantLog: "ldap bound identity differs from the found entry"},
		{name: "empty", authzID: "", entry: alice(), want: ErrUnavailable, wantLog: "ldap read as user failed"},
		{name: "whoami fails", err: ldap.NewError(ldap.LDAPResultProtocolError, errors.New("unsupported")), entry: alice(), want: ErrUnavailable, wantLog: "ldap read as user failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &connFake{
				replies:   []searchReply{entries(tt.entry), entries(group())},
				whoAmI:    &ldap.WhoAmIResult{AuthzID: tt.authzID},
				whoAmIErr: tt.err,
			}
			h := newHarness(t, testConfig(), fake)
			got, err := h.l.Authenticate(context.Background(), "alice", testPassword)
			if !errors.Is(err, tt.want) {
				t.Fatalf("Authenticate() = %+v, %v, want %v", got, err, tt.want)
			}
			if tt.wantLog != "" && !strings.Contains(h.log.String(), tt.wantLog) {
				t.Errorf("log lacks %q:\n%s", tt.wantLog, h.log.String())
			}
		})
	}
}

func TestAuthenticateLoginFromEntry(t *testing.T) {
	fake := &connFake{replies: []searchReply{entries(alice()), entries(group())}}
	h := newHarness(t, testConfig(), fake)
	got, err := h.l.Authenticate(context.Background(), "ALICE", testPassword)
	if err != nil {
		t.Fatalf("Authenticate(ALICE) = %v", err)
	}
	if got.Login != "alice" {
		t.Errorf("Authenticate(ALICE).Login = %q, want the entry's uid alice", got.Login)
	}
}

func TestAuthenticateNameDefaultsToLogin(t *testing.T) {
	e := ldap.NewEntry(aliceDN, map[string][]string{"uid": {"alice"}})
	fake := &connFake{replies: []searchReply{entries(e), entries(group())}}
	h := newHarness(t, testConfig(), fake)
	got, err := h.l.Authenticate(context.Background(), "alice", testPassword)
	if err != nil {
		t.Fatalf("Authenticate() = %v", err)
	}
	if got.Name != "alice" {
		t.Errorf("Authenticate().Name = %q, want alice", got.Name)
	}
}

func TestAuthenticateRejectsLogin(t *testing.T) {
	tests := []struct {
		name, login, password string
	}{
		{name: "empty password", login: "alice", password: ""},
		{name: "password too long", login: "alice", password: strings.Repeat("p", 1025)},
		{name: "empty login", login: "", password: testPassword},
		{name: "wildcard", login: "*", password: testPassword},
		{name: "filter injection", login: "a)(uid=*", password: testPassword},
		{name: "dn injection", login: "a,ou=x", password: testPassword},
		{name: "space", login: "a b", password: testPassword},
		{name: "65 characters", login: strings.Repeat("a", 65), password: testPassword},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t, testConfig(), &connFake{})
			_, err := h.l.Authenticate(context.Background(), tt.login, tt.password)
			if !errors.Is(err, ErrInvalidCredentials) {
				t.Errorf("Authenticate(%q) = %v, want ErrInvalidCredentials", tt.login, err)
			}
			if h.dials != 0 {
				t.Errorf("dialed %d times, want 0", h.dials)
			}
		})
	}
}

// TestEscapesLogin calls bindDN and ownEntry directly with a login that
// loginPattern refuses, so that the escaping itself is under test.
func TestEscapesLogin(t *testing.T) {
	const login = `a,+"\<>;=*()`
	tests := []struct {
		template, want string
	}{
		{template: "cn={user},ou=people,dc=example,dc=com", want: `cn=a\,\+\"\\\<\>\;=*(),ou=people,dc=example,dc=com`},
		{template: "{user}@example.com", want: login + "@example.com"},
	}
	for _, tt := range tests {
		c := testConfig()
		c.BindDNTemplate = tt.template
		h := newHarness(t, c, &connFake{})
		if got := h.l.bindDN(login); got != tt.want {
			t.Errorf("bindDN(%q) with template %q = %q, want %q", login, tt.template, got, tt.want)
		}
	}

	fake := &connFake{replies: []searchReply{entries(alice())}}
	h := newHarness(t, testConfig(), fake)
	if _, err := h.l.ownEntry(fake, login); err != nil {
		t.Fatalf("ownEntry(%q) = %v", login, err)
	}
	if want := `(uid=a,+"\5c<>;=\2a\28\29)`; len(fake.searches) != 1 || fake.searches[0].Filter != want {
		t.Errorf("ownEntry(%q) searched %q, want the filter %s", login, filters(fake.searches), want)
	}
}

// TestAuthenticateEscapesGroupFilter checks that the DN the directory
// returns is escaped in the group filter: Active Directory DNs often hold
// commas and parentheses, and an unescaped * would turn the equality into a
// substring match.
func TestAuthenticateEscapesGroupFilter(t *testing.T) {
	const (
		dn      = `CN=Smith\, John (Ext)*,OU=Users,DC=example,DC=com`
		escaped = `CN=Smith\5c, John \28Ext\29\2a,OU=Users,DC=example,DC=com`
	)
	tests := []struct {
		name   string
		nested bool
		want   string
	}{
		{name: "member", want: "(member=" + escaped + ")"},
		{name: "nested", nested: true, want: "(member:1.2.840.113556.1.4.1941:=" + escaped + ")"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := testConfig()
			c.NestedGroups = tt.nested
			e := ldap.NewEntry(dn, map[string][]string{"uid": {"alice"}, "cn": {"Alice A"}})
			fake := &connFake{
				replies: []searchReply{entries(e), entries(group())},
				whoAmI:  &ldap.WhoAmIResult{AuthzID: "dn:" + dn},
			}
			h := newHarness(t, c, fake)
			if _, err := h.l.Authenticate(context.Background(), "alice", testPassword); err != nil {
				t.Fatalf("Authenticate() = %v", err)
			}
			if len(fake.searches) != 2 || fake.searches[1].Filter != tt.want {
				t.Errorf("search filters = %q, want the group filter %s", filters(fake.searches), tt.want)
			}
		})
	}
}

func filters(rs []*ldap.SearchRequest) []string {
	out := make([]string, len(rs))
	for i, r := range rs {
		out[i] = r.Filter
	}
	return out
}

func TestAuthenticateErrors(t *testing.T) {
	tests := []struct {
		name    string
		dialErr error
		bindErr error
		replies []searchReply
		want    error
		wantLog bool
	}{
		{
			name:    "wrong password",
			bindErr: ldap.NewError(ldap.LDAPResultInvalidCredentials, errors.New("invalid credentials")),
			want:    ErrInvalidCredentials,
		},
		{
			name:    "server unavailable",
			bindErr: ldap.NewError(ldap.LDAPResultUnavailable, errors.New("busy")),
			want:    ErrUnavailable,
		},
		{
			name:    "dial fails",
			dialErr: errors.New("connection refused"),
			want:    ErrUnavailable,
		},
		{
			// The bind worked, so the password is right: the entry is hidden
			// by the ACL or user_base_dn and user_filter miss it.
			name:    "no own entry",
			replies: []searchReply{entries()},
			want:    ErrUnavailable,
			wantLog: true,
		},
		{
			name:    "two own entries",
			replies: []searchReply{entries(alice(), alice())},
			want:    ErrInvalidCredentials,
		},
		{
			name:    "own entries over the size limit",
			replies: []searchReply{{res: &ldap.SearchResult{}, err: ldap.NewError(ldap.LDAPResultSizeLimitExceeded, errors.New("size limit"))}},
			want:    ErrInvalidCredentials,
		},
		{
			name:    "own entry not readable",
			replies: []searchReply{{err: ldap.NewError(ldap.LDAPResultInsufficientAccessRights, errors.New("access denied"))}},
			want:    ErrUnavailable,
			wantLog: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &connFake{bindErr: tt.bindErr, replies: tt.replies}
			h := newHarness(t, testConfig(), fake)
			if tt.dialErr != nil {
				h.l.dial = func(context.Context) (conn, error) { return nil, tt.dialErr }
			}
			_, err := h.l.Authenticate(context.Background(), "alice", testPassword)
			if !errors.Is(err, tt.want) {
				t.Fatalf("Authenticate() = %v, want %v", err, tt.want)
			}
			if strings.Contains(err.Error(), testPassword) {
				t.Errorf("Authenticate() error %q contains the password", err)
			}
			if n := strings.Count(h.log.String(), "ldap read as user failed"); n != map[bool]int{false: 0, true: 1}[tt.wantLog] {
				t.Errorf("log has %d \"ldap read as user failed\" lines, wantLog %v:\n%s", n, tt.wantLog, h.log.String())
			}
			if strings.Contains(h.log.String(), testPassword) {
				t.Errorf("log contains the password:\n%s", h.log.String())
			}
		})
	}
}

func TestAuthenticateNotInGroup(t *testing.T) {
	t.Run("no group entry", func(t *testing.T) {
		h := newHarness(t, testConfig(), &connFake{replies: []searchReply{entries(alice()), entries()}})
		if _, err := h.l.Authenticate(context.Background(), "alice", testPassword); !errors.Is(err, ErrNotInGroup) {
			t.Errorf("Authenticate() = %v, want ErrNotInGroup", err)
		}
	})
	t.Run("memberUid", func(t *testing.T) {
		c := testConfig()
		c.GroupMemberAttribute = "memberUid"
		fake := &connFake{replies: []searchReply{entries(alice()), entries()}}
		h := newHarness(t, c, fake)
		if _, err := h.l.Authenticate(context.Background(), "ALICE", testPassword); !errors.Is(err, ErrNotInGroup) {
			t.Errorf("Authenticate() = %v, want ErrNotInGroup", err)
		}
		if len(fake.searches) != 2 || fake.searches[1].Filter != "(memberUid=alice)" {
			t.Errorf("searches = %+v, want the group filter (memberUid=alice)", fake.searches)
		}
	})
	t.Run("group not readable", func(t *testing.T) {
		readErr := searchReply{err: ldap.NewError(ldap.LDAPResultInsufficientAccessRights, errors.New("access denied"))}
		h := newHarness(t, testConfig(), &connFake{replies: []searchReply{entries(alice()), readErr}})
		if _, err := h.l.Authenticate(context.Background(), "alice", testPassword); !errors.Is(err, ErrUnavailable) {
			t.Errorf("Authenticate() = %v, want ErrUnavailable", err)
		}
		if n := strings.Count(h.log.String(), "ldap read as user failed"); n != 1 {
			t.Errorf("log has %d \"ldap read as user failed\" lines, want 1:\n%s", n, h.log.String())
		}
		if !strings.Contains(h.log.String(), groupDN) {
			t.Errorf("log does not name the group %s:\n%s", groupDN, h.log.String())
		}
	})
}

func TestAuthenticatePasswordCheckedFirst(t *testing.T) {
	fake := &connFake{bindErr: ldap.NewError(ldap.LDAPResultInvalidCredentials, errors.New("invalid credentials"))}
	h := newHarness(t, testConfig(), fake)
	if _, err := h.l.Authenticate(context.Background(), "alice", testPassword); !errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("Authenticate() = %v, want ErrInvalidCredentials", err)
	}
	if len(fake.searches) != 0 {
		t.Errorf("ran %d searches before the password was accepted, want 0", len(fake.searches))
	}
	if !fake.closed {
		t.Error("connection not closed")
	}
}

func TestAuthenticateAllowAnyUser(t *testing.T) {
	c := testConfig()
	c.AllowAnyLDAPUser = true
	c.Groups = nil
	fake := &connFake{replies: []searchReply{entries(alice())}}
	h := newHarness(t, c, fake)
	got, err := h.l.Authenticate(context.Background(), "alice", testPassword)
	if err != nil {
		t.Fatalf("Authenticate() = %v", err)
	}
	if !got.CanSilence {
		t.Error("Authenticate().CanSilence = false, want true without silence_groups")
	}
	if len(fake.searches) != 1 {
		t.Errorf("ran %d searches, want only the own entry", len(fake.searches))
	}
}

// TestAuthenticateGroups checks that any of groups lets a user in and that
// silence_groups, checked only for a user let in, decide CanSilence.
func TestAuthenticateGroups(t *testing.T) {
	const peopleDN = "ou=people,dc=example,dc=com"
	readErr := searchReply{err: ldap.NewError(ldap.LDAPResultInsufficientAccessRights, errors.New("access denied"))}
	aliceCan := User{Login: "alice", Name: "Alice A", CanSilence: true}
	aliceCannot := User{Login: "alice", Name: "Alice A"}
	tests := []struct {
		name           string
		groups, silent []string
		anyUser        bool
		replies        []searchReply
		want           User
		wantErr        error
		wantBases      []string
	}{
		{
			name: "member of the second group", groups: []string{otherDN, groupDN},
			replies:   []searchReply{entries(alice()), entries(), entries(group())},
			want:      aliceCan,
			wantBases: []string{peopleDN, otherDN, groupDN},
		},
		{
			name: "member of the first group", groups: []string{groupDN, otherDN},
			replies:   []searchReply{entries(alice()), entries(group())},
			want:      aliceCan,
			wantBases: []string{peopleDN, groupDN},
		},
		{
			name: "member of none", groups: []string{otherDN, groupDN},
			replies:   []searchReply{entries(alice()), entries(), entries()},
			wantErr:   ErrNotInGroup,
			wantBases: []string{peopleDN, otherDN, groupDN},
		},
		{
			name: "member of the second silence group", groups: []string{groupDN}, silent: []string{otherDN, silenceDN},
			replies:   []searchReply{entries(alice()), entries(group()), entries(), entries(group())},
			want:      aliceCan,
			wantBases: []string{peopleDN, groupDN, otherDN, silenceDN},
		},
		{
			name: "not in silence_groups", groups: []string{groupDN}, silent: []string{silenceDN},
			replies:   []searchReply{entries(alice()), entries(group()), entries()},
			want:      aliceCannot,
			wantBases: []string{peopleDN, groupDN, silenceDN},
		},
		{
			// A silence group does not let a user in.
			name: "in silence_groups only", groups: []string{groupDN}, silent: []string{silenceDN},
			replies:   []searchReply{entries(alice()), entries(), entries(group())},
			wantErr:   ErrNotInGroup,
			wantBases: []string{peopleDN, groupDN},
		},
		{
			name: "any user, not in silence_groups", anyUser: true, silent: []string{silenceDN},
			replies:   []searchReply{entries(alice()), entries()},
			want:      aliceCannot,
			wantBases: []string{peopleDN, silenceDN},
		},
		{
			name: "silence group not readable", groups: []string{groupDN}, silent: []string{silenceDN},
			replies:   []searchReply{entries(alice()), entries(group()), readErr},
			wantErr:   ErrUnavailable,
			wantBases: []string{peopleDN, groupDN, silenceDN},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := testConfig()
			c.Groups, c.SilenceGroups, c.AllowAnyLDAPUser = tt.groups, tt.silent, tt.anyUser
			fake := &connFake{replies: tt.replies}
			h := newHarness(t, c, fake)
			got, err := h.l.Authenticate(context.Background(), "alice", testPassword)
			if !errors.Is(err, tt.wantErr) || got != tt.want {
				t.Errorf("Authenticate() = %+v, %v, want %+v, %v", got, err, tt.want, tt.wantErr)
			}
			var bases []string
			for i, r := range fake.searches {
				bases = append(bases, r.BaseDN)
				if want := "(member=" + ldap.EscapeFilter(aliceDN) + ")"; i > 0 && r.Filter != want {
					t.Errorf("search %d of %s has filter %s, want %s", i, r.BaseDN, r.Filter, want)
				}
			}
			if diff := cmp.Diff(tt.wantBases, bases); diff != "" {
				t.Errorf("searched bases mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestAuthenticateNestedGroups(t *testing.T) {
	c := testConfig()
	c.NestedGroups = true
	fake := &connFake{replies: []searchReply{entries(alice()), entries(group())}}
	h := newHarness(t, c, fake)
	if _, err := h.l.Authenticate(context.Background(), "alice", testPassword); err != nil {
		t.Fatalf("Authenticate() = %v", err)
	}
	want := "(member:1.2.840.113556.1.4.1941:=" + ldap.EscapeFilter(aliceDN) + ")"
	if len(fake.searches) != 2 || fake.searches[1].Filter != want {
		t.Errorf("searches = %+v, want the group filter %s", fake.searches, want)
	}
}

// hangingConnFake answers no bind until it is closed.
type hangingConnFake struct {
	connFake
	once sync.Once
	done chan struct{}
}

func (c *hangingConnFake) Bind(string, string) error {
	<-c.done
	return errors.New("ldap: connection closed")
}

func (c *hangingConnFake) Close() error {
	c.once.Do(func() { close(c.done) })
	return nil
}

func TestAuthenticateContextClosesConnection(t *testing.T) {
	fake := &hangingConnFake{done: make(chan struct{})}
	l, err := NewLDAP(testConfig())
	if err != nil {
		t.Fatalf("NewLDAP() = %v", err)
	}
	l.dial = func(context.Context) (conn, error) { return fake, nil }
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := l.Authenticate(ctx, "alice", testPassword)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, ErrUnavailable) {
			t.Errorf("Authenticate() = %v, want ErrUnavailable", err)
		}
	case <-time.After(5 * time.Second):
		_ = fake.Close()
		t.Fatal("Authenticate() still running after its context expired")
	}
}

// TestConnectDeadline dials a server that accepts and never answers.
func TestConnectDeadline(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen() = %v", err)
	}
	defer ln.Close()
	go func() {
		var held []net.Conn
		defer func() {
			for _, c := range held {
				c.Close()
			}
		}()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			held = append(held, c)
		}
	}()
	tests := []struct {
		name     string
		url      string
		startTLS bool
	}{
		{name: "ldaps", url: "ldaps://" + ln.Addr().String()},
		{name: "starttls", url: "ldap://" + ln.Addr().String(), startTLS: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := testConfig()
			c.URL, c.StartTLS, c.Timeout = tt.url, tt.startTLS, time.Second
			l, err := NewLDAP(c)
			if err != nil {
				t.Fatalf("NewLDAP() = %v", err)
			}
			start := time.Now()
			_, err = l.Authenticate(context.Background(), "alice", testPassword)
			if took := time.Since(start); took > c.Timeout+time.Second {
				t.Errorf("Authenticate() took %v, want at most %v", took, c.Timeout+time.Second)
			}
			if !errors.Is(err, ErrUnavailable) {
				t.Errorf("Authenticate() = %v, want ErrUnavailable", err)
			}
		})
	}
}

func TestTLSConfig(t *testing.T) {
	c := testConfig()
	c.URL = "ldaps://ldap.example.com:636"
	// Any parseable certificate will do: the one httptest makes for its TLS servers.
	srv := httptest.NewTLSServer(nil)
	srv.Close()
	caPEM := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caPEM, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	c.CAFile = caPEM
	l, err := NewLDAP(c)
	if err != nil {
		t.Fatalf("NewLDAP() = %v", err)
	}
	if l.tls.ServerName != "ldap.example.com" || l.tls.MinVersion != tls.VersionTLS12 ||
		l.tls.RootCAs == nil || l.tls.InsecureSkipVerify {
		t.Errorf("tls.Config = {ServerName: %q, MinVersion: %#x, RootCAs set: %v, InsecureSkipVerify: %v}, "+
			"want ldap.example.com, TLS 1.2, set, false",
			l.tls.ServerName, l.tls.MinVersion, l.tls.RootCAs != nil, l.tls.InsecureSkipVerify)
	}

	notPEM := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(notPEM, []byte("not a certificate\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{notPEM, filepath.Join(t.TempDir(), "missing.pem")} {
		c.CAFile = f
		if _, err := NewLDAP(c); err == nil {
			t.Errorf("NewLDAP(ca_file %s) = nil error, want an error", f)
		}
	}
}

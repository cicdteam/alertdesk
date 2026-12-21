// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package auth

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/go-ldap/ldap/v3"

	"github.com/cicdteam/alertdesk/internal/config"
)

const (
	envLDAPURL = "ALERTDESK_TEST_LDAP_URL"
	adBase     = "DC=example,DC=test"
	// Test fixtures, not secrets: the throwaway Samba's admin password (as
	// in the Makefile's ldap-up) and the password of the users seeded here.
	adAdminPassword = "Adm1n-Passw0rd!"
	adUserPassword  = "Us3r-Passw0rd!"
	adDavePassword  = "Dav3-Passw0rd!"
)

// TestIntegrationAD seeds users and groups into the Samba AD of make ldap-up
// as the domain admin, then signs in only as those users.
func TestIntegrationAD(t *testing.T) {
	url := os.Getenv(envLDAPURL)
	if url == "" {
		t.Skip(envLDAPURL + " not set; run make ldap-up")
	}
	ctx := context.Background()
	base := config.LDAP{
		URL:                  url,
		CAFile:               "testdata/ca.pem",
		BindDNTemplate:       "{user}@example.test",
		UserFilter:           "(sAMAccountName={user})",
		LoginAttribute:       "sAMAccountName",
		NameAttribute:        "cn",
		GroupMemberAttribute: "member",
		Timeout:              10 * time.Second,
	}
	admin := adminConn(t, base)

	var b [3]byte
	_, _ = rand.Read(b[:])
	sfx := hex.EncodeToString(b[:])
	ou := "OU=alertdesk-" + sfx + "," + adBase
	alice, bob, carol := "alice-"+sfx, "bob-"+sfx, "carol-"+sfx
	dn := func(name string) string { return "CN=" + name + "," + ou }

	adAdd(t, admin, ou, map[string][]string{"objectClass": {"organizationalUnit"}})
	for _, name := range []string{alice, bob, carol} {
		adAdd(t, admin, dn(name), map[string][]string{
			"objectClass":        {"user"},
			"sAMAccountName":     {name},
			"userPrincipalName":  {name + "@example.test"},
			"unicodePwd":         {adPassword(adUserPassword)},
			"userAccountControl": {"512"}, // a normal, enabled account
		})
	}
	// dave's UPN, under the alternative suffix mail.example.test, is erin's
	// sAMAccountName: a bind as erin@mail.example.test with dave's password
	// authenticates dave, and the search for erin finds erin, who is in the
	// group. Samba refuses such a UPN under the domain's own suffix.
	dave, erin := "dave-"+sfx, "erin-"+sfx
	adAdd(t, admin, dn(erin), map[string][]string{
		"objectClass":        {"user"},
		"sAMAccountName":     {erin},
		"userPrincipalName":  {"erin-upn-" + sfx + "@example.test"},
		"unicodePwd":         {adPassword(adUserPassword)},
		"userAccountControl": {"512"},
	})
	adAdd(t, admin, dn(dave), map[string][]string{
		"objectClass":        {"user"},
		"sAMAccountName":     {dave},
		"userPrincipalName":  {erin + "@mail.example.test"},
		"unicodePwd":         {adPassword(adDavePassword)},
		"userAccountControl": {"512"},
	})
	inner, oncall := "inner-"+sfx, "oncall-"+sfx
	adAdd(t, admin, dn(inner), map[string][]string{
		"objectClass": {"group"}, "sAMAccountName": {inner}, "member": {dn(carol)},
	})
	adAdd(t, admin, dn(oncall), map[string][]string{
		"objectClass": {"group"}, "sAMAccountName": {oncall}, "member": {dn(alice), dn(inner), dn(erin)},
	})
	base.UserBaseDN, base.Groups = ou, []string{dn(oncall)}

	tests := []struct {
		name     string
		edit     func(*config.LDAP)
		login    string
		password string
		want     User
		wantErr  error
	}{
		{name: "member", login: alice, password: adUserPassword, want: User{Login: alice, Name: alice, CanSilence: true}},
		{name: "login spelled as in the directory", login: strings.ToUpper(alice), password: adUserPassword, want: User{Login: alice, Name: alice, CanSilence: true}},
		{name: "wrong password", login: alice, password: "Wr0ng-Passw0rd!", wantErr: ErrInvalidCredentials},
		{name: "unknown user", login: "nobody-" + sfx, password: adUserPassword, wantErr: ErrInvalidCredentials},
		{name: "outside the group", login: bob, password: adUserPassword, wantErr: ErrNotInGroup},
		{name: "nested member", login: carol, password: adUserPassword, edit: func(c *config.LDAP) { c.NestedGroups = true }, want: User{Login: carol, Name: carol, CanSilence: true}},
		{name: "nested member without nested_groups", login: carol, password: adUserPassword, wantErr: ErrNotInGroup},
		{name: "any user", login: bob, password: adUserPassword, edit: func(c *config.LDAP) { c.AllowAnyLDAPUser = true }, want: User{Login: bob, Name: bob, CanSilence: true}},
		{name: "member of the second group", login: alice, password: adUserPassword, edit: func(c *config.LDAP) { c.Groups = []string{dn(inner), dn(oncall)} }, want: User{Login: alice, Name: alice, CanSilence: true}},
		{name: "in silence_groups", login: carol, password: adUserPassword, edit: func(c *config.LDAP) { c.NestedGroups, c.SilenceGroups = true, []string{dn(inner)} }, want: User{Login: carol, Name: carol, CanSilence: true}},
		{name: "not in silence_groups", login: alice, password: adUserPassword, edit: func(c *config.LDAP) { c.SilenceGroups = []string{dn(inner)} }, want: User{Login: alice, Name: alice}},
		{
			name: "bound as another user than the one found", login: erin, password: adDavePassword,
			edit: func(c *config.LDAP) { c.BindDNTemplate = "{user}@mail.example.test" }, wantErr: ErrInvalidCredentials,
		},
		{name: "certificate not trusted", login: alice, password: adUserPassword, edit: func(c *config.LDAP) { c.CAFile = "" }, wantErr: ErrUnavailable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := base
			if tt.edit != nil {
				tt.edit(&c)
			}
			l, err := NewLDAP(c)
			if err != nil {
				t.Fatalf("NewLDAP() = %v", err)
			}
			got, err := l.Authenticate(ctx, tt.login, tt.password)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Errorf("Authenticate(%s) = %+v, %v, want %v", tt.login, got, err, tt.wantErr)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Errorf("Authenticate(%s) = %+v, %v, want %+v", tt.login, got, err, tt.want)
			}
		})
	}
}

// adminConn binds as the domain admin, waiting for Samba to finish starting.
func adminConn(t *testing.T, c config.LDAP) *ldap.Conn {
	t.Helper()
	l, err := NewLDAP(c)
	if err != nil {
		t.Fatalf("NewLDAP() = %v", err)
	}
	deadline := time.Now().Add(time.Minute)
	for {
		lc, err := connect(context.Background(), l.cfg, l.tls)
		if err == nil {
			if err = lc.Bind("Administrator@example.test", adAdminPassword); err == nil {
				t.Cleanup(func() { _ = lc.Close() })
				return lc
			}
			_ = lc.Close()
			if ldap.IsErrorWithCode(err, ldap.LDAPResultInvalidCredentials) {
				t.Fatalf("admin bind: %v", err)
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("admin bind to %s: %v; run make ldap-up", c.URL, err)
		}
		time.Sleep(time.Second)
	}
}

// adAdd adds an entry and deletes it when the test ends.
func adAdd(t *testing.T, lc *ldap.Conn, dn string, attrs map[string][]string) {
	t.Helper()
	req := ldap.NewAddRequest(dn, nil)
	for name, values := range attrs {
		req.Attribute(name, values)
	}
	if err := lc.Add(req); err != nil {
		t.Fatalf("add %s: %v", dn, err)
	}
	t.Cleanup(func() {
		if err := lc.Del(ldap.NewDelRequest(dn, nil)); err != nil {
			t.Errorf("delete %s: %v", dn, err)
		}
	})
}

// adPassword encodes password the way Active Directory's unicodePwd takes
// it: quoted, in UTF-16LE.
func adPassword(password string) string {
	units := utf16.Encode([]rune(`"` + password + `"`))
	b := make([]byte, 2*len(units))
	for i, u := range units {
		binary.LittleEndian.PutUint16(b[2*i:], u)
	}
	return string(b)
}

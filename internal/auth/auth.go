// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

// Package auth signs users in against a directory with their own login and
// password.
package auth

import (
	"context"
	"errors"
)

// User is a signed-in user.
type User struct {
	// Login is the directory's spelling of the login, not the typed one.
	Login string
	Name  string
	// CanSilence is the right to create, update and expire silences.
	CanSilence bool
}

// Errors returned by Provider.Authenticate, possibly wrapped.
var (
	ErrInvalidCredentials = errors.New("invalid credentials")
	// ErrNotInGroup is only returned after the password was accepted.
	ErrNotInGroup  = errors.New("not in group")
	ErrUnavailable = errors.New("ldap unavailable")
)

// Provider checks a login and password.
type Provider interface {
	Authenticate(ctx context.Context, login, password string) (User, error)
}

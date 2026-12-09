// Package authtest is the authenticator of tests: it lets a test call an
// application as a user, with roles, without signing in — over HTTP
// (webtest.Auth, Client.As) and over gRPC (rpctest.Client.As) alike.
//
// Every instance has a random key that only the clients of its test know,
// so it signs nobody in even where it is registered by mistake.
package authtest

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"strings"

	"github.com/ifzenelse-team/gosei/auth"
)

// Scheme is the name of the scheme: the Method of the identities it
// establishes.
const Scheme = "test"

// Header is the header (the gRPC metadata key, lower-cased) that carries
// the user a test acts as.
const Header = "X-Gosei-Test-User"

// Authenticator is the authenticator of tests. Add it to the modules of the
// application under test. Like any authenticator, it makes the operations
// and methods that declare no access require a signed-in user, as in the
// application with its real way of signing in.
type Authenticator struct {
	key string
}

var _ auth.Authenticator = (*Authenticator)(nil)

// New returns an authenticator of tests with a key of its own.
func New() *Authenticator {
	key := make([]byte, 16)
	_, _ = rand.Read(key) // never fails
	return &Authenticator{key: hex.EncodeToString(key)}
}

// Name implements gosei.Module.
func (a *Authenticator) Name() string { return "auth-test" }

// Scheme implements auth.Authenticator.
func (a *Authenticator) Scheme() auth.Scheme {
	return auth.Scheme{Name: Scheme, In: auth.InHeader, Param: Header, Description: "Tests only: the user a test acts as."}
}

// Value returns the value of Header that makes a request come from the
// user with the ID and the roles. It fails on a user ID with a semicolon
// or an invalid role.
func (a *Authenticator) Value(userID string, roles ...string) (string, error) {
	if userID == "" || strings.Contains(userID, ";") {
		return "", errors.New("authtest: give a user ID without semicolons")
	}
	if err := auth.CheckRoles(roles); err != nil {
		return "", err
	}
	return a.key + ";" + userID + ";" + strings.Join(roles, ","), nil
}

// Authenticate implements auth.Authenticator.
func (a *Authenticator) Authenticate(_ context.Context, r auth.Request) (*auth.Identity, error) {
	v := r.Header(Header)
	if v == "" {
		return nil, nil
	}
	parts := strings.SplitN(v, ";", 3)
	if len(parts) != 3 || subtle.ConstantTimeCompare([]byte(parts[0]), []byte(a.key)) != 1 {
		return nil, auth.Refuse("the test user does not come from this test")
	}
	var roles []string
	if parts[2] != "" {
		roles = strings.Split(parts[2], ",")
	}
	return &auth.Identity{UserID: parts[1], Roles: roles}, nil
}

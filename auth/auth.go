// Package auth is the identity of the caller of a gosei application: who
// sends a request, carried in its context, and the one interface every way
// of signing in implements.
//
// The HTTP server of package web asks the authenticators of the
// application — the modules that implement Authenticator — who sends each
// request, puts the answer into the context of the request, and enforces
// the access each operation declares (web.Public, web.SignedIn, web.Role).
// Code below the handler reads the identity from the context:
//
//	id, ok := auth.From(ctx)          // ok is false for an anonymous caller
//	id, err := auth.Require(ctx)      // the error is answered with 401
//	id, err := auth.RequireRole(ctx, "admin")
//
// The package depends on the standard library only, so that a module of any
// layer can read the identity without importing the HTTP server.
//
// # Background work
//
// An event handler or a job runs as the system: its context carries no
// identity, even when the event was published by a request of a signed-in
// user. The ID of that user stays in the context for the logs and for
// attribution (logger.UserID); a handler that needs to know who caused the
// event takes the ID from the event itself.
package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/ifzenelse-team/gosei/logger"
	"github.com/ifzenelse-team/gosei/problem"
)

// Identity is who sends a request.
type Identity struct {
	// UserID is the stable ID of the user: what the application stores to
	// refer to them. Applications built with gosei use UUIDs: the gateway
	// (auth/gateway) gives one in its canonical form, lower case with
	// dashes, which uuid.Parse takes, and so do the generated users of an
	// application (auth/session). It is a string because the core module
	// has no UUID type, and because an application may know its users
	// otherwise.
	UserID string
	// Roles are the roles of the user: plain strings the application
	// defines ("admin", "editor"), sorted, without duplicates.
	Roles []string
	// Email and Name are for display only, empty when the way of signing
	// in does not know them. Never decide access by them.
	Email string
	Name  string
	// Method is how the identity was established: the name of the scheme
	// of the authenticator that recognised the request ("session",
	// "gateway"). The server sets it.
	Method string
}

// HasRole reports whether the identity has any of the roles.
func (id Identity) HasRole(roles ...string) bool {
	for _, r := range roles {
		if slices.Contains(id.Roles, r) {
			return true
		}
	}
	return false
}

type ctxKey struct{}

// With returns a context that carries the identity. It also sets the user
// ID of the log records of the context (logger.WithUserID): the identity is
// the one source of both. The server calls it for every request with an
// identity; an application calls it only to act as a user on purpose.
func With(ctx context.Context, id Identity) context.Context {
	id.Roles = NormalizeRoles(id.Roles)
	ctx = context.WithValue(ctx, ctxKey{}, id)
	return logger.WithUserID(ctx, id.UserID)
}

// From returns the identity the context carries, and false for an
// anonymous caller — and in event handlers and jobs, which run as the
// system (see the package documentation).
func From(ctx context.Context) (Identity, bool) {
	if ctx == nil {
		return Identity{}, false
	}
	id, ok := ctx.Value(ctxKey{}).(Identity)
	if ok {
		id.Roles = slices.Clone(id.Roles)
	}
	return id, ok
}

// Require returns the identity the context carries, or ErrUnauthenticated,
// which the server answers with 401 "unauthenticated".
func Require(ctx context.Context) (Identity, error) {
	id, ok := From(ctx)
	if !ok {
		return Identity{}, ErrUnauthenticated
	}
	return id, nil
}

// RequireRole returns the identity the context carries when it has any of
// the roles: ErrUnauthenticated (401) without an identity, ErrForbidden
// (403 "forbidden") without any of the roles.
func RequireRole(ctx context.Context, roles ...string) (Identity, error) {
	id, err := Require(ctx)
	if err != nil {
		return Identity{}, err
	}
	if !id.HasRole(roles...) {
		return Identity{}, ErrForbidden
	}
	return id, nil
}

// Error is a refusal for want of an identity or of a role. It carries
// problem details (problem.Carrier), so every transport answers it alike,
// wherever it is returned — from an operation, a plain route, a gRPC
// method or an authenticator: HTTP with 401/403 and its errorCode, gRPC
// with Unauthenticated/PermissionDenied and the errorCode as the reason.
type Error struct {
	status int
	code   string
	detail string
}

// The refusals. Compare with errors.Is: a refusal with its own detail
// (Refuse, Deny) is still one of these.
var (
	// ErrUnauthenticated: the request has no identity, or one that could
	// not be established. Answered with 401 "unauthenticated".
	ErrUnauthenticated = &Error{status: http.StatusUnauthorized, code: CodeUnauthenticated, detail: "sign in to do this"}
	// ErrForbidden: the identity lacks the role the operation requires.
	// Answered with 403 "forbidden".
	ErrForbidden = &Error{status: http.StatusForbidden, code: CodeForbidden, detail: "you are not allowed to do this"}
)

// The errorCodes of the refusals. CodeUnauthenticated is also the code
// every 401 derives (problem.CodeFor).
const (
	CodeUnauthenticated = "unauthenticated"
	CodeForbidden       = "forbidden"
)

// Refuse returns ErrUnauthenticated with a detail of its own: what an
// authenticator returns for a credential that is present but wrong. The
// detail is sent to the client, so it must not contain the credential.
func Refuse(detail string) error {
	return &Error{status: http.StatusUnauthorized, code: CodeUnauthenticated, detail: detail}
}

// Deny returns ErrForbidden with a detail of its own.
func Deny(detail string) error {
	return &Error{status: http.StatusForbidden, code: CodeForbidden, detail: detail}
}

// Error implements error: the detail.
func (e *Error) Error() string { return e.detail }

// Code is the errorCode of the refusal: "unauthenticated" or "forbidden".
func (e *Error) Code() string { return e.code }

// Status is the HTTP status of the refusal: 401 or 403.
func (e *Error) Status() int { return e.status }

// ProblemDetails implements problem.Carrier.
func (e *Error) ProblemDetails() problem.Details {
	return problem.Details{Status: e.status, Code: e.code, Detail: e.detail}
}

// Is makes every refusal with the same code match its sentinel.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.code == e.code
}

// Request is what an authenticator sees of a request. It is independent
// of the transport: the HTTP server adapts its requests to it, and a server
// of another protocol (gRPC with its metadata) can do the same.
type Request interface {
	// Header returns the first value of the header, case-insensitively,
	// or "".
	Header(name string) string
	// Cookie returns the value of the cookie, or "" when the request has
	// none (a protocol without cookies always answers "").
	Cookie(name string) string
	// RemoteAddr is the IP address of the peer that sent the request —
	// the direct connection, never a forwarding header — without the port.
	RemoteAddr() string
}

// Authenticator is a way of signing in: it recognises the credential of a
// request and tells who sent it. Modules that implement it are found by the
// server of the application; their registration order is the order they
// are asked in.
//
// Authenticate returns:
//
//   - an identity: the request carries a valid credential of this kind —
//     the authenticator recognises it;
//   - nil and nil: the request carries no credential of this kind, or one
//     that is merely stale (an expired session) — to this authenticator
//     the caller is anonymous;
//   - an error from Refuse: the request carries a credential of this kind
//     that must not be ignored — malformed, or from an untrusted source.
//     The request is refused with 401 whatever it asks for;
//   - another error: the authenticator could not decide (the database is
//     down). The request fails with 500; it is never treated as anonymous.
//
// Every authenticator is asked. The first identity in registration order
// wins; two identities with different user IDs in one request are refused
// rather than one being chosen.
type Authenticator interface {
	// Scheme describes the credential, for the OpenAPI document and for
	// the protection against cross-site requests.
	Scheme() Scheme
	Authenticate(ctx context.Context, r Request) (*Identity, error)
}

// Where a credential is sent.
const (
	InHeader = "header"
	InCookie = "cookie"
)

// Scheme describes the credential of an authenticator.
type Scheme struct {
	// Name identifies the scheme in the OpenAPI document and is the Method
	// of the identities it establishes: "session", "gateway". Lower-case
	// letters, digits and dashes; unique within the application.
	Name string
	// In is InCookie or InHeader. An application with a cookie scheme
	// refuses unsafe cross-site requests from browsers (CSRF), except
	// those whose identity comes from a header scheme: a browser sends a
	// cookie by itself, but never a header.
	In string
	// Param is the name of the cookie or of the (main) header.
	Param string
	// Description says how to get the credential, for the documentation.
	Description string
}

var schemeName = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// Validate reports what is wrong with the scheme, naming it.
func (s Scheme) Validate() error {
	if !schemeName.MatchString(s.Name) {
		return fmt.Errorf("auth: scheme name %q must be lower-case letters, digits and dashes", s.Name)
	}
	if s.In != InHeader && s.In != InCookie {
		return fmt.Errorf("auth: scheme %q: In must be %q or %q, not %q", s.Name, InHeader, InCookie, s.In)
	}
	if s.Param == "" {
		return fmt.Errorf("auth: scheme %q has no Param: name the header or the cookie", s.Name)
	}
	return nil
}

var rolePattern = regexp.MustCompile(`^[a-z][a-z0-9_.:-]{0,63}$`)

// ValidRole reports whether s can be a role: lower-case letters, digits
// and "_", ".", ":", "-", starting with a letter, at most 64 characters.
// No spaces and no commas, so that a list of roles can travel in a header.
func ValidRole(s string) bool { return rolePattern.MatchString(s) }

// CheckRoles returns an error naming the first role that is not valid.
func CheckRoles(roles []string) error {
	for _, r := range roles {
		if !ValidRole(r) {
			return fmt.Errorf("role %q is not valid: lower-case letters, digits and _ . : -, starting with a letter", r)
		}
	}
	return nil
}

// NormalizeRoles returns the roles sorted, without duplicates and empty
// strings. It does not change its argument.
func NormalizeRoles(roles []string) []string {
	out := make([]string, 0, len(roles))
	for _, r := range roles {
		if r = strings.TrimSpace(r); r != "" {
			out = append(out, r)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Resolve asks every authenticator, in order, who sends the request, and
// returns the identity of the first that recognises it, with its Method
// set, and the scheme of that authenticator. It returns nil and nil for an
// anonymous request. It is what a server calls for every request; it is
// exported so that a server of another protocol decides exactly alike.
//
// It returns an error, never an identity, when an authenticator refuses
// the request or fails, and a refusal when two authenticators recognise
// different users: a request is never silently resolved to one of them.
func Resolve(ctx context.Context, authenticators []Authenticator, r Request) (*Identity, Scheme, error) {
	var (
		found  *Identity
		scheme Scheme
	)
	for _, a := range authenticators {
		s := a.Scheme()
		id, err := a.Authenticate(ctx, r)
		if err != nil {
			var refusal *Error
			if errors.As(err, &refusal) {
				return nil, Scheme{}, err
			}
			return nil, Scheme{}, fmt.Errorf("auth: authenticator %q: %w", s.Name, err)
		}
		if id == nil {
			continue
		}
		if id.UserID == "" {
			return nil, Scheme{}, fmt.Errorf("auth: authenticator %q returned an identity without a user ID", s.Name)
		}
		if found == nil {
			out := *id
			out.Method = s.Name
			out.Roles = NormalizeRoles(id.Roles)
			found, scheme = &out, s
			continue
		}
		if found.UserID != id.UserID {
			return nil, Scheme{}, Refuse(fmt.Sprintf("the request carries the credentials of two different users (%s and %s); send one", scheme.Name, s.Name))
		}
	}
	return found, scheme, nil
}

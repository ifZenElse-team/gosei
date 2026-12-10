// Package servicekey signs in the other services of a system: a service
// calling this one sends its key, and this authenticator turns the key into
// the identity of that service.
//
//	app.Use(servicekey.New(cfg.Services)) // in main.go of the service called
//
// The service called lists the services that may call it with a key each,
// SERVICES__KEYS=orders:<key>,shipping:<key>; the caller sends its key with
// every call — the Key of its rpc.ClientConfig or httpclient.Config
// (BILLING__KEY) — in the X-Service-Key header or gRPC metadata. A call
// with a known key has the identity
//
//	auth.Identity{UserID: "service:orders", Roles: []string{"service", "service:orders"}, Name: "orders"}
//
// so a method or an operation declares the services that may call it like
// any other access: rpc.Role(servicekey.Role) for every service of the
// system, rpc.Role("service:orders") for one of them. The user ID is not a
// UUID, so it never equals the ID of a user.
//
// A call carrying an unknown key is refused (401), never anonymous. A key
// is compared in constant time, is never logged, never in an error and
// never in a response; the authenticator does not start without a key
// (Start refuses; the commands of the binary run without). A key grants
// the identity of one service, never the one of a user: a service acts for
// a user by naming the user in its request, which the service called
// trusts because it trusts the caller.
package servicekey

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/auth"
	"github.com/ifzenelse-team/gosei/config"
)

// Header is the header — and, in lower case, the gRPC metadata — that
// carries the key of the calling service.
const Header = "X-Service-Key"

// Role is the role of every service signed in with a key. A service also
// has the role "service:<name>".
const Role = "service"

// SchemeName is the name of the scheme: the Method of its identities.
const SchemeName = "service-key"

// MinKeyLength is the length a key has at least.
const MinKeyLength = 32

// CheckKey says what is wrong with a key, or "" when it is empty or
// well-formed. The key is never quoted.
func CheckKey(key string) string {
	switch {
	case key == "":
		return ""
	case len(key) < MinKeyLength:
		return fmt.Sprintf("is shorter than %d characters; use a long random value (openssl rand -hex 32)", MinKeyLength)
	case strings.ContainsAny(key, " \t\r\n,:"):
		return "holds a space, a comma or a colon; use a long random value (openssl rand -hex 32)"
	}
	return ""
}

// Config is the configuration of the authenticator. Embed it as a section
// of the application config, named Services:
//
//	type Config struct {
//		Services servicekey.Config // SERVICES__KEYS
//	}
type Config struct {
	// Keys are the services that may call this one: name:key pairs. A
	// name may have two keys while its key is replaced: give the new one
	// to the server, then to the caller, then remove the old one.
	Keys []string `secret:"true" doc:"the services that may call this one, comma-separated name:key pairs; a key is at least 32 characters (openssl rand -hex 32)" example:"orders:0123456789abcdef0123456789abcdef"`
}

// Validate implements config.Validator: the shape of the pairs. That there
// is a key at all is checked by Start.
func (c *Config) Validate() error {
	_, err := c.parse()
	return err
}

type caller struct {
	name string
	key  []byte
}

func (c Config) parse() ([]caller, error) {
	var (
		out  []caller
		errs []error
		seen = map[string]string{}
	)
	for i, pair := range c.Keys {
		name, key, ok := strings.Cut(strings.TrimSpace(pair), ":")
		if !ok || strings.Contains(name, ":") || !auth.ValidRole(Role+":"+name) {
			// The pair is never quoted: it holds a key.
			errs = append(errs, config.Invalid("Keys", fmt.Sprintf("pair %d is not name:key with the name of a service in lower-case letters, digits and _ . - (at most 56)", i+1)))
			continue
		}
		if key == "" {
			errs = append(errs, config.Invalid("Keys", fmt.Sprintf("the key of %s is empty", name)))
			continue
		}
		if problem := CheckKey(key); problem != "" {
			errs = append(errs, config.Invalid("Keys", fmt.Sprintf("the key of %s %s", name, problem)))
			continue
		}
		if other, dup := seen[key]; dup && other != name {
			errs = append(errs, config.Invalid("Keys", fmt.Sprintf("%s and %s have the same key; every service has its own", other, name)))
			continue
		}
		seen[key] = name
		out = append(out, caller{name: name, key: []byte(key)})
	}
	return out, errors.Join(errs...)
}

// Authenticator is the authenticator module.
type Authenticator struct {
	callers []caller
	cfgErr  error
	log     *slog.Logger
}

var (
	_ auth.Authenticator = (*Authenticator)(nil)
	_ gosei.Initializer  = (*Authenticator)(nil)
	_ gosei.Starter      = (*Authenticator)(nil)
)

// New creates the authenticator. Register it with app.Use, before the
// servers.
func New(cfg Config) *Authenticator {
	a := &Authenticator{log: slog.New(slog.DiscardHandler)}
	a.callers, a.cfgErr = cfg.parse()
	return a
}

// Name implements gosei.Module.
func (a *Authenticator) Name() string { return "auth-servicekey" }

// Init checks the shape of the configuration (see Config.Validate), which
// config.Load has already done for a loaded one.
func (a *Authenticator) Init(app *gosei.App) error {
	a.log = app.Logger()
	if a.cfgErr != nil {
		return fmt.Errorf("servicekey: %w", a.cfgErr)
	}
	return nil
}

// Start refuses to serve without a key: an authenticator that knows no
// service would refuse every one of them.
func (a *Authenticator) Start(ctx context.Context) error {
	if len(a.callers) == 0 {
		return errors.New("servicekey: no service has a key; set SERVICES__KEYS to name:key pairs of the services that may call this one (a key: openssl rand -hex 32), or remove servicekey.New from main.go")
	}
	var names []string
	for _, c := range a.callers {
		names = append(names, c.name)
	}
	a.log.InfoContext(ctx, "auth.servicekey.callers", "services", strings.Join(auth.NormalizeRoles(names), ","))
	return nil
}

// Scheme implements auth.Authenticator.
func (a *Authenticator) Scheme() auth.Scheme {
	return auth.Scheme{
		Name:  SchemeName,
		In:    auth.InHeader,
		Param: Header,
		Description: "For other services of the system, never for a user: the key of the calling service in " + Header +
			". The service has the role " + Role + " and the role " + Role + ":<name>.",
	}
}

// Authenticate implements auth.Authenticator. Every key is compared, in
// constant time, whatever matches.
func (a *Authenticator) Authenticate(ctx context.Context, r auth.Request) (*auth.Identity, error) {
	got := r.Header(Header)
	if got == "" {
		return nil, nil
	}
	name := ""
	for _, c := range a.callers {
		if subtle.ConstantTimeCompare([]byte(got), c.key) == 1 {
			name = c.name
		}
	}
	if name == "" {
		a.log.WarnContext(ctx, "auth.servicekey.unknown", "peer", r.RemoteAddr())
		return nil, auth.Refuse("the key of the service is not known here")
	}
	return &auth.Identity{UserID: Role + ":" + name, Roles: []string{Role, Role + ":" + name}, Name: name}, nil
}

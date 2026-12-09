// Package gateway signs in the callers of a service behind a trusted
// gateway: the gateway authenticates the user and passes the identity in
// request headers, which this authenticator turns into the identity of the
// request.
//
//	app.Use(gateway.New(cfg.Gateway)) // in main.go, explicitly
//
// It trusts those headers only from the gateway: a request that carries
// them is refused (401) unless it comes from one of TrustedNetworks
// (GATEWAY__TRUSTED_NETWORKS) and, when Secret is set (GATEWAY__SECRET),
// carries the secret in SecretHeader. At least one of the two must be
// configured, or the application does not start (Start refuses; commands
// such as routes and openapi, which serve nothing, run without). The
// gateway must also
// remove the identity headers from every request a client sends — the
// checks stop a forged header from reaching the service directly, not one
// the gateway passes on.
//
// The user ID must be a UUID, in any of its usual spellings; it is
// normalised to lower case with dashes. A malformed one, or an invalid
// role, is refused (401) — never treated as anonymous: the header is set by
// the gateway, so a malformed one is a fault to see. A request without the
// headers is anonymous.
package gateway

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"net/textproto"
	"slices"
	"strings"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/auth"
	"github.com/ifzenelse-team/gosei/config"
)

// Config is the configuration of the authenticator. Embed it as a section
// of the application config, named Gateway:
//
//	type Config struct {
//		Gateway gateway.Config // GATEWAY__TRUSTED_NETWORKS, GATEWAY__SECRET, …
//	}
//
// The header names have defaults. Trust has none: set TrustedNetworks or
// Secret, or both — the application does not start without (Start checks
// it, so that commands run without it); config.Load checks the shape of
// what is given (Validate).
type Config struct {
	TrustedNetworks []netip.Prefix `doc:"networks the gateway connects from, comma-separated; identity headers from other addresses are refused" example:"10.0.0.0/8,fd00::/8"`
	Secret          string         `secret:"true" doc:"a secret the gateway sends in the secret header, at least 16 characters; identity headers without it are refused"`

	UserHeader   string `default:"X-User-ID" doc:"header with the ID (a UUID) of the user"`
	RolesHeader  string `default:"X-User-Roles" doc:"header with the roles of the user, comma-separated"`
	EmailHeader  string `default:"X-User-Email" doc:"header with the e-mail address of the user, for display"`
	NameHeader   string `default:"X-User-Name" doc:"header with the name of the user, for display"`
	SecretHeader string `default:"X-Gateway-Secret" doc:"header with the secret of the gateway"`

	// RoleMap maps the roles the gateway sends to the application's,
	// "gateway:application" pairs: with
	// GATEWAY__ROLE_MAP=system_user:admin,passport.admin:admin a user the
	// gateway calls system_user or passport.admin has the role admin. A
	// gateway role may map to several roles (x:a,x:b). With a map, a user
	// has only the roles it gives: a role of the gateway that is not in it
	// is dropped, so that a gateway role that happens to share a name with
	// one of the application grants nothing. Without a map, the roles are
	// the gateway's as they are.
	RoleMap []string `doc:"the gateway's roles as the application's, comma-separated gateway:application pairs; with a map, a role not in it is dropped" example:"system_user:admin,passport.admin:admin"`
}

func (c Config) withDefaults() Config {
	def := func(v *string, d string) {
		if *v == "" {
			*v = d
		}
	}
	def(&c.UserHeader, "X-User-ID")
	def(&c.RolesHeader, "X-User-Roles")
	def(&c.EmailHeader, "X-User-Email")
	def(&c.NameHeader, "X-User-Name")
	def(&c.SecretHeader, "X-Gateway-Secret")
	return c
}

// Validate implements config.Validator: the shape of what is given — the
// networks, the length of the secret, distinct header names, the pairs of
// the role map. That trust is configured at all is checked by Start.
func (c *Config) Validate() error {
	_, err := c.check()
	return err
}

// check returns the role map of the configuration and its problems, each
// one an Invalid of its field.
func (c Config) check() (map[string][]string, error) {
	c = c.withDefaults()
	var errs []error
	for _, p := range c.TrustedNetworks {
		if !p.IsValid() {
			errs = append(errs, config.Invalid("TrustedNetworks", fmt.Sprintf("holds an invalid network %q", p)))
		}
	}
	if c.Secret != "" && len(c.Secret) < 16 {
		errs = append(errs, config.Invalid("Secret", "is shorter than 16 characters; use a long random value"))
	}
	headers := map[string]string{}
	for _, h := range []struct{ field, name string }{
		{"UserHeader", c.UserHeader}, {"RolesHeader", c.RolesHeader}, {"EmailHeader", c.EmailHeader},
		{"NameHeader", c.NameHeader}, {"SecretHeader", c.SecretHeader},
	} {
		key := textproto.CanonicalMIMEHeaderKey(h.name)
		if other, dup := headers[key]; dup {
			errs = append(errs, config.Invalid(h.field, fmt.Sprintf("(%s) is the header of %s too; every header of the gateway has its own name", h.name, other)))
			continue
		}
		headers[key] = h.field
	}
	roles := map[string][]string{}
	for _, pair := range c.RoleMap {
		from, to, ok := strings.Cut(strings.TrimSpace(pair), ":")
		from, to = strings.TrimSpace(from), strings.TrimSpace(to)
		if !ok || strings.Contains(to, ":") || !auth.ValidRole(from) || !auth.ValidRole(to) {
			errs = append(errs, config.Invalid("RoleMap", fmt.Sprintf("holds %q, which is not gateway:application with two roles of lower-case letters, digits and _ . - (a role with a colon cannot be mapped)", pair)))
			continue
		}
		if !slices.Contains(roles[from], to) {
			roles[from] = append(roles[from], to)
		}
	}
	if len(roles) == 0 {
		roles = nil
	}
	return roles, errors.Join(errs...)
}

// SchemeName is the name of the scheme: the Method of its identities.
const SchemeName = "gateway"

// Gateway is the authenticator module.
type Gateway struct {
	cfg    Config
	roles  map[string][]string // the role map, nil without one
	cfgErr error
	log    *slog.Logger
}

var (
	_ auth.Authenticator = (*Gateway)(nil)
	_ gosei.Initializer  = (*Gateway)(nil)
	_ gosei.Starter      = (*Gateway)(nil)
)

// New creates the authenticator. Register it with app.Use, before the HTTP
// server.
func New(cfg Config) *Gateway {
	g := &Gateway{cfg: cfg.withDefaults(), log: slog.New(slog.DiscardHandler)}
	g.roles, g.cfgErr = g.cfg.check()
	return g
}

// Name implements gosei.Module.
func (g *Gateway) Name() string { return "auth-gateway" }

// Init checks the shape of the configuration (see Config.Validate), which
// config.Load has already done for a loaded one.
func (g *Gateway) Init(app *gosei.App) error {
	g.log = app.Logger()
	if g.cfgErr != nil {
		return fmt.Errorf("gateway: %w", g.cfgErr)
	}
	return nil
}

// Start refuses to serve without a way to tell the gateway from anybody
// else, and announces, loudly, that the application trusts identity
// headers.
func (g *Gateway) Start(ctx context.Context) error {
	if len(g.cfg.TrustedNetworks) == 0 && g.cfg.Secret == "" {
		return errors.New("gateway: nothing tells the gateway from a client sending the same headers; " +
			"set GATEWAY__TRUSTED_NETWORKS to the networks the gateway connects from (e.g. 10.0.0.0/8), " +
			"or GATEWAY__SECRET to a secret the gateway sends in the " + g.cfg.SecretHeader + " header, or both")
	}
	networks := make([]string, len(g.cfg.TrustedNetworks))
	for i, p := range g.cfg.TrustedNetworks {
		networks[i] = p.String()
	}
	g.log.WarnContext(ctx, "auth.gateway.trusted",
		"message", "the identity of a request is taken from the headers of the gateway; the gateway must remove them from every request of a client",
		"user_header", g.cfg.UserHeader, "roles_header", g.cfg.RolesHeader,
		"trusted_networks", strings.Join(networks, ","), "secret_required", g.cfg.Secret != "",
		"role_map", strings.Join(g.cfg.RoleMap, ","))
	return nil
}

// Scheme implements auth.Authenticator.
func (g *Gateway) Scheme() auth.Scheme {
	return auth.Scheme{
		Name:  SchemeName,
		In:    auth.InHeader,
		Param: g.cfg.UserHeader,
		Description: "Set by the gateway in front of the service, never by a client: the UUID of the user in " +
			g.cfg.UserHeader + ", the roles in " + g.cfg.RolesHeader + " (comma-separated). " +
			"The gateway removes these headers from the requests of clients.",
	}
}

// Authenticate implements auth.Authenticator.
func (g *Gateway) Authenticate(ctx context.Context, r auth.Request) (*auth.Identity, error) {
	user := strings.TrimSpace(r.Header(g.cfg.UserHeader))
	roles := strings.TrimSpace(r.Header(g.cfg.RolesHeader))
	email := strings.TrimSpace(r.Header(g.cfg.EmailHeader))
	name := strings.TrimSpace(r.Header(g.cfg.NameHeader))
	if user == "" && roles == "" && email == "" && name == "" {
		return nil, nil
	}
	if err := g.trusted(ctx, r); err != nil {
		return nil, err
	}
	if user == "" {
		return nil, auth.Refuse(fmt.Sprintf("the gateway sent identity headers without %s", g.cfg.UserHeader))
	}
	id, ok := ParseUUID(user)
	if !ok {
		g.log.WarnContext(ctx, "auth.gateway.malformed", "header", g.cfg.UserHeader)
		return nil, auth.Refuse(fmt.Sprintf("%s is not a UUID", g.cfg.UserHeader))
	}
	var list []string
	for _, role := range strings.Split(roles, ",") {
		if role = strings.TrimSpace(role); role == "" {
			continue
		}
		if !auth.ValidRole(role) {
			g.log.WarnContext(ctx, "auth.gateway.malformed", "header", g.cfg.RolesHeader)
			return nil, auth.Refuse(fmt.Sprintf("%s holds an invalid role; roles are lower-case letters, digits and _ . : -", g.cfg.RolesHeader))
		}
		list = append(list, role)
	}
	return &auth.Identity{UserID: id, Roles: g.mapRoles(list), Email: email, Name: name}, nil
}

// mapRoles turns the gateway's roles into the application's (Config.RoleMap).
func (g *Gateway) mapRoles(roles []string) []string {
	if g.roles == nil {
		return roles
	}
	var out []string
	for _, role := range roles {
		for _, to := range g.roles[role] {
			if !slices.Contains(out, to) {
				out = append(out, to)
			}
		}
	}
	return out
}

// trusted refuses identity headers that do not come from the gateway.
func (g *Gateway) trusted(ctx context.Context, r auth.Request) error {
	peer := r.RemoteAddr()
	if len(g.cfg.TrustedNetworks) > 0 {
		addr, err := netip.ParseAddr(peer)
		inside := false
		if err == nil {
			addr = addr.Unmap()
			for _, p := range g.cfg.TrustedNetworks {
				if p.Contains(addr) {
					inside = true
					break
				}
			}
		}
		if !inside {
			g.log.WarnContext(ctx, "auth.gateway.untrusted", "reason", "address", "peer", peer)
			return auth.Refuse("identity headers are accepted from the gateway only")
		}
	}
	if g.cfg.Secret != "" {
		got := r.Header(g.cfg.SecretHeader)
		if subtle.ConstantTimeCompare([]byte(got), []byte(g.cfg.Secret)) != 1 {
			g.log.WarnContext(ctx, "auth.gateway.untrusted", "reason", "secret", "peer", peer)
			return auth.Refuse("identity headers are accepted from the gateway only")
		}
	}
	return nil
}

// ParseUUID returns the canonical form — lower case, with dashes — of a
// UUID in any of its usual spellings: with or without dashes, in braces,
// with the urn:uuid: prefix, in any case. The nil UUID is not accepted.
func ParseUUID(s string) (string, bool) {
	switch {
	case len(s) == 45 && strings.EqualFold(s[:9], "urn:uuid:"):
		s = s[9:]
	case len(s) == 38 && s[0] == '{' && s[37] == '}':
		s = s[1:37]
	}
	var hex []byte
	switch len(s) {
	case 36:
		if s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
			return "", false
		}
		hex = []byte(s[0:8] + s[9:13] + s[14:18] + s[19:23] + s[24:])
	case 32:
		hex = []byte(s)
	default:
		return "", false
	}
	zero := true
	for i, c := range hex {
		switch {
		case c >= '0' && c <= '9':
		case c >= 'a' && c <= 'f':
		case c >= 'A' && c <= 'F':
			hex[i] = c + 'a' - 'A'
		default:
			return "", false
		}
		if c != '0' {
			zero = false
		}
	}
	if zero {
		return "", false
	}
	h := string(hex)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:], true
}

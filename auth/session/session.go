// Package session is the application's own accounts: users who sign in
// with an e-mail address and a password, and server-side sessions in a
// cookie.
//
//	db := data.New(cfg.Database, data.WithMigrations(migrations.Files()))
//	app.Use(db)
//	userAccounts := session.New(db, cfg.Auth)  // AUTH__IDLE_TIMEOUT, …
//	app.Use(userAccounts)
//	app.Use(orders.New(db))
//	app.Use(web.New(cfg.Web))
//
// What the module is:
//
//   - an auth.Authenticator: the session cookie of a request establishes
//     its identity, so that web.SignedIn and web.Role apply to it;
//   - the operations under /v1/auth: sign in, sign out, the current user
//     ("me"), changing one's password, listing and revoking one's
//     sessions, and the administration of users for the admin role;
//   - the "users" command of the application binary (create, list,
//     disable, enable, set-password, set-roles), which creates the first
//     administrator;
//   - the tables gosei_auth_* (data.BaseMigrator), applied before the
//     project's migrations, so that a table of the project may refer to
//     gosei_auth_users (id);
//   - single-use tokens (IssueToken, RedeemToken) and events, for the
//     flows an application builds with its mail: password reset, e-mail
//     verification, invitations.
//
// Passwords are hashed with argon2id; sessions are 256-bit random IDs of
// which only the SHA-256 is stored, with an idle timeout renewed as the
// user works and an absolute lifetime; signing out, changing a password and
// disabling a user end sessions at once. Failed sign-ins are limited per
// account and per address, across instances. See docs/auth.md.
package session

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/auth"
	"github.com/ifzenelse-team/gosei/config"
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/events"
	"github.com/ifzenelse-team/gosei/web"
)

// Config is the configuration of the accounts. Embed it as a section of the
// application config, named Auth:
//
//	type Config struct {
//		Auth session.Config // AUTH__IDLE_TIMEOUT, AUTH__LIFETIME, …
//	}
//
// The zero value is usable: every field left at zero takes its default.
type Config struct {
	IdleTimeout   time.Duration `default:"24h" doc:"a session not used for this long ends"`
	Lifetime      time.Duration `default:"336h" doc:"a session ends this long after sign-in, however much it is used"`
	RenewInterval time.Duration `default:"5m" doc:"the idle timeout of a session in use is renewed at most this often (one write)"`

	MinPasswordLength int    `default:"15" doc:"the shortest password accepted; at least 15"`
	AdminRole         string `default:"admin" doc:"the role that administers users through the API"`

	MaxFailures   int           `default:"5" doc:"failed sign-ins of one account within the window before it waits"`
	MaxIPFailures int           `default:"50" doc:"failed sign-ins from one address within the window before it waits"`
	FailureWindow time.Duration `default:"15m" doc:"the window failed sign-ins are counted in"`
	MaxLockout    time.Duration `default:"15m" doc:"the longest wait after failed sign-ins; nothing is locked for longer"`

	LocalHTTP bool `default:"false" doc:"development only: on plain HTTP to localhost, the session cookie is sent without Secure"`
}

// Validate implements config.Validator: the shape of what is given.
func (c *Config) Validate() error {
	if c.AdminRole != "" && !auth.ValidRole(c.AdminRole) {
		return config.Invalid("AdminRole", fmt.Sprintf("%q is not a valid role: lower-case letters, digits and _ . : -", c.AdminRole))
	}
	return nil
}

func (c Config) withDefaults() Config {
	if c.IdleTimeout <= 0 {
		c.IdleTimeout = 24 * time.Hour
	}
	if c.Lifetime <= 0 {
		c.Lifetime = 14 * 24 * time.Hour
	}
	c.IdleTimeout = min(c.IdleTimeout, c.Lifetime)
	if c.RenewInterval <= 0 {
		c.RenewInterval = 5 * time.Minute
	}
	c.RenewInterval = min(c.RenewInterval, c.IdleTimeout/2)
	c.MinPasswordLength = max(c.MinPasswordLength, MinPasswordLength)
	if c.AdminRole == "" {
		c.AdminRole = "admin"
	}
	if c.MaxFailures <= 0 {
		c.MaxFailures = 5
	}
	if c.MaxIPFailures <= 0 {
		c.MaxIPFailures = 50
	}
	if c.FailureWindow <= 0 {
		c.FailureWindow = 15 * time.Minute
	}
	if c.MaxLockout <= 0 {
		c.MaxLockout = 15 * time.Minute
	}
	return c
}

// The session cookie. A secure one carries the __Host- prefix: the browser
// accepts it only from this host, over HTTPS, for the whole site, so that
// no other host of the domain can set or overwrite it.
const (
	CookieName       = "__Host-gosei_session"
	LocalCookieName  = "gosei_session"
	SchemeName       = "session"
	sessionIDBytes   = 32
	sessionIDEncoded = 43 // base64url of 32 bytes, without padding
)

// Module is the module of the accounts.
type Module struct {
	db     *data.DB
	cfg    Config
	log    *slog.Logger
	pub    events.Publisher
	now    func() time.Time
	stdin  io.Reader
	hasher *hasher
	pages  bool
}

var (
	_ auth.Authenticator    = (*Module)(nil)
	_ data.BaseMigrator     = (*Module)(nil)
	_ web.RouteProvider     = (*Module)(nil)
	_ gosei.CommandProvider = (*Module)(nil)
	_ gosei.Initializer     = (*Module)(nil)
	_ gosei.Runner          = (*Module)(nil)
)

// Option customises the module.
type Option func(*Module)

// WithPublisher publishes the events of the accounts (UserCreated,
// SignedIn, PasswordChanged, …) through p — the outbox or the bus of the
// application — so that the application reacts to them: a welcome mail, a
// notice of a new sign-in.
func WithPublisher(p events.Publisher) Option {
	return func(m *Module) { m.pub = p }
}

// WithClock replaces time.Now: what the expiry of sessions, tokens and
// waits is measured with.
func WithClock(now func() time.Time) Option {
	return func(m *Module) { m.now = now }
}

// WithInput replaces the standard input the "users" command reads a
// password from (--password-stdin).
func WithInput(r io.Reader) Option {
	return func(m *Module) { m.stdin = r }
}

// WithPages serves the sign-in page of a site rendered on the server (see
// the view package): GET and POST SignInPath render the template
// SignInTemplate of the application with a SignInPage and sign in, POST
// SignOutPath signs out. Give the server web.WithSignInPage(SignInPath), so
// that a person refused a page is sent there.
func WithPages() Option {
	return func(m *Module) { m.pages = true }
}

// New creates the module on the database module.
func New(db *data.DB, cfg Config, opts ...Option) *Module {
	m := &Module{db: db, cfg: cfg.withDefaults(), log: slog.New(slog.DiscardHandler), now: time.Now, stdin: os.Stdin}
	for _, opt := range opts {
		opt(m)
	}
	m.hasher = newHasher(currentParams)
	return m
}

// Name implements gosei.Module. It is also the suffix of the table that
// records its migrations, gosei_migrations_auth.
func (m *Module) Name() string { return "auth" }

//go:embed migrations/*.sql
var migrations embed.FS

// Migrations implements data.Migrator: the tables gosei_auth_*.
func (m *Module) Migrations() fs.FS {
	sub, err := fs.Sub(migrations, "migrations")
	if err != nil {
		panic(err) // the directory is embedded above
	}
	return sub
}

// MigrateBeforeProject implements data.BaseMigrator: the tables of the
// accounts exist before the project's migrations refer to them.
func (m *Module) MigrateBeforeProject() {}

// Init checks the shape of the configuration (see Config.Validate), which
// config.Load has already done for a loaded one.
func (m *Module) Init(app *gosei.App) error {
	m.log = app.Logger()
	if err := m.cfg.Validate(); err != nil {
		return fmt.Errorf("session: %w", err)
	}
	return nil
}

// Run deletes expired sessions, tokens and counts of failed sign-ins once
// an hour, until ctx is cancelled. It runs only while the application
// serves, so it is where a server says that AUTH__LOCAL_HTTP is on — not
// every command of the binary.
func (m *Module) Run(ctx context.Context) error {
	if m.cfg.LocalHTTP {
		m.log.WarnContext(ctx, "auth.session.local_http",
			"message", "AUTH__LOCAL_HTTP is on: on plain HTTP to localhost the session cookie is sent without Secure; never set it in production")
	}
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		if err := m.purge(ctx); err != nil && ctx.Err() == nil {
			m.log.WarnContext(ctx, "auth.purge.failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

func (m *Module) purge(ctx context.Context) error {
	now := m.now()
	q := m.db.Conn(ctx)
	if _, err := q.Exec(ctx, `DELETE FROM gosei_auth_sessions WHERE expires_at <= $1 OR idle_expires_at <= $1`, now); err != nil {
		return err
	}
	if _, err := q.Exec(ctx, `DELETE FROM gosei_auth_tokens WHERE expires_at <= $1`, now); err != nil {
		return err
	}
	_, err := q.Exec(ctx, `DELETE FROM gosei_auth_attempts WHERE window_start <= $1 AND (locked_until IS NULL OR locked_until <= $2)`,
		now.Add(-m.cfg.FailureWindow), now)
	return err
}

// Scheme implements auth.Authenticator.
func (m *Module) Scheme() auth.Scheme {
	return auth.Scheme{
		Name:  SchemeName,
		In:    auth.InCookie,
		Param: CookieName,
		Description: "The session cookie, set by POST /v1/auth/sign-in and sent by the browser by itself. " +
			"Unsafe requests from other sites are refused.",
	}
}

// Authenticate implements auth.Authenticator: the session of the cookie,
// when it is live and its user is neither disabled nor deleted. A missing,
// malformed, unknown or expired session is anonymous. The idle timeout of
// a session in use is renewed at most every RenewInterval.
func (m *Module) Authenticate(ctx context.Context, r auth.Request) (*auth.Identity, error) {
	id := m.cookie(r)
	if id == "" {
		return nil, nil
	}
	s, err := m.liveSession(ctx, hashID(id))
	if errors.Is(err, errNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &auth.Identity{UserID: s.userID, Roles: s.roles, Email: s.email}, nil
}

// cookie is the session ID a request carries, or "". The cookie without
// the __Host- prefix is read only where LocalHTTP lets it be set: on a
// request to localhost.
func (m *Module) cookie(r auth.Request) string {
	id := r.Cookie(CookieName)
	if id == "" && m.cfg.LocalHTTP && loopbackHost(r.Header("Host")) {
		id = r.Cookie(LocalCookieName)
	}
	if len(id) != sessionIDEncoded {
		return ""
	}
	if _, err := base64.RawURLEncoding.DecodeString(id); err != nil {
		return ""
	}
	return id
}

// newSessionID returns a new session ID: 256 random bits, base64url.
func newSessionID() string {
	b := make([]byte, sessionIDBytes)
	_, _ = rand.Read(b) // never fails
	return base64.RawURLEncoding.EncodeToString(b)
}

// hashID is what is stored of a session ID or a token.
func hashID(id string) []byte {
	sum := sha256.Sum256([]byte(id))
	return sum[:]
}

// loopbackHost reports whether the Host of a request names this machine.
func loopbackHost(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(strings.ToLower(host), "[]")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// cookieFor is the Set-Cookie header of a session, or of its removal when
// id is "". The cookie is Secure, with the __Host- prefix, unless LocalHTTP
// is on and the request is plain HTTP to localhost.
func (m *Module) cookieFor(id string, insecureOK bool, expires time.Time) string {
	c := http.Cookie{
		Name:     CookieName,
		Value:    id,
		Path:     "/",
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	}
	if insecureOK {
		c.Name, c.Secure = LocalCookieName, false
	}
	if id == "" {
		c.MaxAge = -1
	} else {
		c.MaxAge = max(1, int(expires.Sub(m.now()).Seconds()))
	}
	return c.String()
}

// insecureOK reports whether a request may get the cookie without Secure.
func (m *Module) insecureOK(tls bool, host string) bool {
	return m.cfg.LocalHTTP && !tls && loopbackHost(host)
}

// publish publishes events through the publisher, when there is one.
func (m *Module) publish(ctx context.Context, evs ...events.Event) error {
	if m.pub == nil {
		return nil
	}
	return m.pub.Publish(ctx, evs...)
}

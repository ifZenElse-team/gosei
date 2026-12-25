// Package session keeps people signed in: a session is a cookie in the
// browser and a row in PostgreSQL.
//
// The users are the application's: their table, their roles, and how they
// prove who they are — a password, a code, another service. One of its
// modules implements Users, which tells who the user of a session is, and
// starts a session once a person has proved it:
//
//	sessions := session.New(db, cfg.Session) // SESSION__IDLE_TIMEOUT, …
//	app.Use(db, sessions, users.New(db, sessions), web.New(cfg.Web))
//
//	// in the module users
//	func (m *Module) Identity(ctx context.Context, userID string) (*auth.Identity, error)
//	err := m.sessions.Start(ctx, user.ID.String()) // in an operation or a handler of a page
//	err := m.sessions.End(ctx)
//
// The module is an auth.Authenticator: the cookie of a request establishes
// its identity, so web.SignedIn and web.Role apply to it. The user is asked
// of Users at every request, so a role taken away, and a user who is gone,
// count from the next one.
//
// The ID of a session is 256 random bits, of which only the SHA-256 is
// stored; it changes at every sign-in. A session ends after an idle
// timeout, renewed as it is used, and an absolute lifetime. See
// docs/auth.md.
package session

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/auth"
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/web"
)

// Users is the application's side of the sessions: the module of the
// application that knows its users implements it, and the sessions find it
// among the registered modules. An application has exactly one.
type Users interface {
	// Identity tells who the user with the ID given to Start is now: the
	// roles, and the name and the address for display. nil and nil is
	// nobody — the user is gone, or may not sign in any more — and the
	// request is anonymous. It is called for every request with a live
	// session. The UserID of the identity may be left empty: it is userID.
	Identity(ctx context.Context, userID string) (*auth.Identity, error)
}

// Config is the configuration of the sessions. Embed it as a section of the
// application config:
//
//	type Config struct {
//		Session session.Config // SESSION__IDLE_TIMEOUT, SESSION__LIFETIME, …
//	}
//
// The zero value is usable: every field left at zero takes its default.
type Config struct {
	IdleTimeout   time.Duration `default:"24h" doc:"a session not used for this long ends"`
	Lifetime      time.Duration `default:"336h" doc:"a session ends this long after sign-in, however much it is used"`
	RenewInterval time.Duration `default:"5m" doc:"the idle timeout of a session in use is renewed at most this often (one write)"`
	LocalHTTP     bool          `default:"false" doc:"development only: on plain HTTP to localhost, the session cookie is sent without Secure"`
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
	maxUserAgent     = 512
)

// ErrSessionNotFound: the user has no session with the ID. Returned from
// an operation it is answered with 404 "session_not_found".
var ErrSessionNotFound = web.NotFound("session_not_found", "you have no such session")

// Module is the module of the sessions.
type Module struct {
	db    *data.DB
	cfg   Config
	log   *slog.Logger
	now   func() time.Time
	users Users
}

var (
	_ auth.Authenticator = (*Module)(nil)
	_ data.Migrator      = (*Module)(nil)
	_ gosei.Initializer  = (*Module)(nil)
	_ gosei.Runner       = (*Module)(nil)
)

// Option customises the module.
type Option func(*Module)

// WithClock replaces time.Now: what the expiry of sessions is measured
// with.
func WithClock(now func() time.Time) Option {
	return func(m *Module) { m.now = now }
}

// New creates the module on the database module.
func New(db *data.DB, cfg Config, opts ...Option) *Module {
	m := &Module{db: db, cfg: cfg.withDefaults(), log: slog.New(slog.DiscardHandler), now: time.Now}
	for _, opt := range opts {
		opt(m)
	}
	return m
}

// Name implements gosei.Module.
func (m *Module) Name() string { return "session" }

//go:embed migrations/*.sql
var migrations embed.FS

// Migrations implements data.Migrator: the table gosei_sessions.
func (m *Module) Migrations() fs.FS {
	sub, err := fs.Sub(migrations, "migrations")
	if err != nil {
		panic(err) // the directory is embedded above
	}
	return sub
}

// Init finds the module that knows the users.
func (m *Module) Init(app *gosei.App) error {
	m.log = app.Logger()
	switch users := gosei.Find[Users](app); len(users) {
	case 1:
		m.users = users[0]
		return nil
	case 0:
		return errors.New("session: no module of the application knows its users: implement session.Users — Identity(ctx, userID) — on one, and register it in main.go")
	default:
		return fmt.Errorf("session: %d modules of the application implement session.Users; one must", len(users))
	}
}

// Run deletes expired sessions once an hour, until ctx is cancelled. It
// runs only while the application serves, so it is where a server says that
// LocalHTTP is on — not every command of the binary.
func (m *Module) Run(ctx context.Context) error {
	if m.cfg.LocalHTTP {
		m.log.WarnContext(ctx, "session.local_http",
			"message", "LOCAL_HTTP is on: on plain HTTP to localhost the session cookie is sent without Secure; never set it in production")
	}
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		// idle_expires_at is never after expires_at.
		if _, err := m.db.Conn(ctx).Exec(ctx, `DELETE FROM gosei_sessions WHERE idle_expires_at <= $1`, m.now()); err != nil && ctx.Err() == nil {
			m.log.WarnContext(ctx, "session.purge.failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// --- the authenticator --------------------------------------------------------

// Scheme implements auth.Authenticator.
func (m *Module) Scheme() auth.Scheme {
	return auth.Scheme{
		Name:  SchemeName,
		In:    auth.InCookie,
		Param: CookieName,
		Description: "The session cookie, set by signing in and sent by the browser by itself. " +
			"Unsafe requests from other sites are refused.",
	}
}

// Authenticate implements auth.Authenticator: the user of the live session
// of the cookie, as Users knows them now. A missing, malformed, unknown or
// expired session, and one of a user who is gone, is anonymous. The idle
// timeout of a session in use is renewed at most every RenewInterval.
func (m *Module) Authenticate(ctx context.Context, r auth.Request) (*auth.Identity, error) {
	id := m.cookie(r)
	if id == "" {
		return nil, nil
	}
	var (
		now      = m.now()
		userID   string
		lastSeen time.Time
	)
	err := m.db.Conn(ctx).QueryRow(ctx, `SELECT user_id, last_seen_at FROM gosei_sessions WHERE id_hash = $1 AND idle_expires_at > $2`,
		hashID(id), now).Scan(&userID, &lastSeen)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	user, err := m.users.Identity(ctx, userID)
	if err != nil || user == nil {
		return nil, err
	}
	if user.UserID != "" && user.UserID != userID {
		return nil, fmt.Errorf("session: Identity returned the user %q for the ID %q", user.UserID, userID)
	}
	if now.Sub(lastSeen) >= m.cfg.RenewInterval {
		if _, err := m.db.Conn(ctx).Exec(ctx, `UPDATE gosei_sessions SET last_seen_at = $2, idle_expires_at = least($3, expires_at) WHERE id_hash = $1`,
			hashID(id), now, now.Add(m.cfg.IdleTimeout)); err != nil {
			return nil, err
		}
	}
	identity := *user
	identity.UserID = userID
	return &identity, nil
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

// --- signing in and out ---------------------------------------------------------

// errNoRequest is a call outside a request, which no caller can mend at run
// time.
var errNoRequest = errors.New("session: the context belongs to no HTTP request: pass the one of the operation, or c.Context() of a plain route")

// Start signs the user in: it starts a session of theirs and sets its
// cookie on the answer to the request ctx belongs to — in an operation or
// in the handler of a page alike. The application has made sure who the
// person is; Start asks nothing. userID is what Identity is given back.
//
// The session the request carried ends: the ID changes at every sign-in.
// In a transaction of ctx, the session is part of it; an answer with an
// error sets no cookie. The request itself stays as anonymous as it came:
// the session counts from the next one.
func (m *Module) Start(ctx context.Context, userID string) error {
	r, ok := web.RequestOf(ctx)
	if !ok {
		return errNoRequest
	}
	if userID == "" {
		return errors.New("session: Start needs the ID of the user")
	}
	var (
		id      = newSessionID()
		now     = m.now()
		expires = now.Add(m.cfg.Lifetime)
	)
	err := m.db.Tx(ctx, func(ctx context.Context) error {
		if err := m.delete(ctx, m.cookie(r)); err != nil {
			return err
		}
		_, err := m.db.Conn(ctx).Exec(ctx, `INSERT INTO gosei_sessions (id_hash, user_id, created_at, last_seen_at, idle_expires_at, expires_at, user_agent, ip)
			VALUES ($1, $2, $3, $3, $4, $5, $6, $7)`,
			hashID(id), userID, now, now.Add(m.cfg.IdleTimeout), expires, storable(r.Header("User-Agent"), maxUserAgent), web.ClientIP(ctx))
		return err
	})
	if err != nil {
		return err
	}
	if err := r.SetCookie(m.cookieFor(r, id, int(m.cfg.Lifetime.Seconds()))); err != nil {
		return err
	}
	m.log.InfoContext(ctx, "session.started", "target_user", userID)
	return nil
}

// End signs out: it ends the session of the request ctx belongs to, if it
// has one, and removes the cookie.
func (m *Module) End(ctx context.Context) error {
	r, ok := web.RequestOf(ctx)
	if !ok {
		return errNoRequest
	}
	if err := m.delete(ctx, m.cookie(r)); err != nil {
		return err
	}
	return r.SetCookie(m.cookieFor(r, "", -1))
}

func (m *Module) delete(ctx context.Context, id string) error {
	if id == "" {
		return nil
	}
	_, err := m.db.Conn(ctx).Exec(ctx, `DELETE FROM gosei_sessions WHERE id_hash = $1`, hashID(id))
	return err
}

// EndAll ends every session of the user, at once and everywhere: call it
// when the user is blocked or deleted.
func (m *Module) EndAll(ctx context.Context, userID string) error {
	_, err := m.db.Conn(ctx).Exec(ctx, `DELETE FROM gosei_sessions WHERE user_id = $1`, userID)
	return err
}

// EndOthers ends the sessions of the user but the one of the request ctx
// belongs to: call it when they change what they sign in with.
func (m *Module) EndOthers(ctx context.Context, userID string) error {
	_, err := m.db.Conn(ctx).Exec(ctx, `DELETE FROM gosei_sessions WHERE user_id = $1 AND id_hash <> $2`, userID, m.current(ctx))
	return err
}

// Session is a live session of a user, as they see it in the list of their
// sessions.
type Session struct {
	ID         string    `json:"id" format:"uuid" doc:"Names the session in the list; not the secret session ID"`
	CreatedAt  time.Time `json:"createdAt" doc:"When the user signed in"`
	LastSeenAt time.Time `json:"lastSeenAt" doc:"When the session was last used, within the renewal interval"`
	ExpiresAt  time.Time `json:"expiresAt" doc:"When it ends unless used again"`
	UserAgent  string    `json:"userAgent"`
	IP         string    `json:"ip"`
	Current    bool      `json:"current" doc:"The session of this request"`
}

// List returns the live sessions of the user, newest first, the one of the
// request ctx belongs to marked as current.
func (m *Module) List(ctx context.Context, userID string) ([]Session, error) {
	rows, err := m.db.Conn(ctx).Query(ctx, `SELECT public_id::text, created_at, last_seen_at, idle_expires_at, user_agent, ip, id_hash = $3
		FROM gosei_sessions WHERE user_id = $1 AND idle_expires_at > $2 ORDER BY created_at DESC, public_id`, userID, m.now(), m.current(ctx))
	if err != nil {
		return nil, err
	}
	sessions, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Session])
	if err != nil {
		return nil, err
	}
	if sessions == nil {
		sessions = []Session{}
	}
	return sessions, nil
}

// EndOne ends the session of the user with an ID of List, or returns
// ErrSessionNotFound.
func (m *Module) EndOne(ctx context.Context, userID, sessionID string) error {
	tag, err := m.db.Conn(ctx).Exec(ctx, `DELETE FROM gosei_sessions WHERE user_id = $1 AND public_id::text = lower($2)`, userID, sessionID)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrSessionNotFound
	}
	return err
}

// current is the stored form of the session ID of the request ctx belongs
// to; of none, one no session has.
func (m *Module) current(ctx context.Context) []byte {
	if r, ok := web.RequestOf(ctx); ok {
		if id := m.cookie(r); id != "" {
			return hashID(id)
		}
	}
	return []byte{}
}

// --- the cookie -----------------------------------------------------------------

// newSessionID returns a new session ID: 256 random bits, base64url.
func newSessionID() string {
	b := make([]byte, sessionIDBytes)
	_, _ = rand.Read(b) // never fails
	return base64.RawURLEncoding.EncodeToString(b)
}

// hashID is what is stored of a session ID.
func hashID(id string) []byte {
	sum := sha256.Sum256([]byte(id))
	return sum[:]
}

// cookieFor is the cookie of a session, or its removal with a negative
// maxAge. It is Secure, with the __Host- prefix, unless LocalHTTP is on and
// the request is plain HTTP to localhost.
func (m *Module) cookieFor(r *web.Request, id string, maxAge int) *http.Cookie {
	c := &http.Cookie{
		Name:     CookieName,
		Value:    id,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	}
	if m.cfg.LocalHTTP && !r.TLS() && loopbackHost(r.Header("Host")) {
		c.Name, c.Secure = LocalCookieName, false
	}
	return c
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

// storable is at most n bytes of a header, as PostgreSQL takes a text:
// valid UTF-8 without NUL.
func storable(s string, n int) string {
	s = s[:min(n, len(s))]
	return strings.ReplaceAll(strings.ToValidUTF8(s, ""), "\x00", "")
}

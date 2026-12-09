package session

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ifzenelse-team/gosei/auth"
	"github.com/ifzenelse-team/gosei/web"
)

// User is a user of the accounts, as the operations and the Go API return
// it. It never carries the password or its hash.
type User struct {
	ID        string    `json:"id" format:"uuid" doc:"The ID of the user: what the application stores to refer to them"`
	Email     string    `json:"email" doc:"The e-mail address the user signs in with"`
	Roles     []string  `json:"roles" doc:"The roles of the user, sorted"`
	Disabled  bool      `json:"disabled" doc:"A disabled user cannot sign in and has no session"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// The errors of the accounts. They are problems: returned from an
// operation, they are answered with their status and errorCode.
var (
	// ErrInvalidCredentials: no live, enabled user has this e-mail address
	// and password. The same answer whichever it is.
	ErrInvalidCredentials = web.Error(http.StatusUnauthorized, "invalid_credentials", "the e-mail address or the password is wrong")
	// ErrTooManyAttempts: too many failed sign-ins for the account or from
	// the address; try again later.
	ErrTooManyAttempts = web.Error(http.StatusTooManyRequests, "too_many_attempts", "too many failed sign-ins; wait a few minutes and try again")
	// ErrEmailTaken: a live user already has the e-mail address.
	ErrEmailTaken = web.Conflict("email_taken", "a user with this e-mail address already exists")
	// ErrUserNotFound: no live user has the ID or the e-mail address.
	ErrUserNotFound = web.NotFound("user_not_found", "there is no such user")
	// ErrSessionNotFound: the user has no live session with the ID.
	ErrSessionNotFound = web.NotFound("session_not_found", "there is no such session")
	// ErrInvalidToken: the token is unknown, expired, used, of another
	// purpose, or its user is gone.
	ErrInvalidToken = web.BadRequest("invalid_token", "the link is invalid or has expired")
	// ErrNoAccount: the signed-in user has no account here — they signed
	// in another way, through a gateway, say.
	ErrNoAccount = web.Forbidden("no_account", "you signed in another way and have no password here")
)

// PasswordError is a password that the rules refuse: too short, too long.
// Reason says why, for the person who chose it.
type PasswordError struct{ Reason string }

func (e *PasswordError) Error() string { return "the password " + e.Reason }

// InputError is an e-mail address or a role that is not valid.
type InputError struct{ Field, Reason string }

func (e *InputError) Error() string { return e.Field + " " + e.Reason }

var errNotFound = errors.New("not found")

const userColumns = `id::text, email, roles, disabled_at IS NOT NULL, created_at, updated_at`

func scanUser(row pgx.Row) (User, error) {
	var u User
	err := row.Scan(&u.ID, &u.Email, &u.Roles, &u.Disabled, &u.CreatedAt, &u.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrUserNotFound
	}
	if u.Roles == nil {
		u.Roles = []string{}
	}
	return u, err
}

// checkEmail returns the address as it is stored, or why it is refused.
func checkEmail(email string) (string, error) {
	email = strings.TrimSpace(email)
	a, err := mail.ParseAddress(email)
	if err != nil || a.Address != email || a.Name != "" || len(email) > 254 || !strings.Contains(email, "@") {
		return "", &InputError{Field: "email", Reason: "is not an e-mail address"}
	}
	return email, nil
}

func uniqueViolation(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505"
}

func invalidUUID(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "22P02"
}

// CreateUser creates a user who signs in with the e-mail address and the
// password, with the roles. The address is unique among live users,
// compared without case. It publishes UserCreated.
func (m *Module) CreateUser(ctx context.Context, email, password string, roles []string) (User, error) {
	email, err := checkEmail(email)
	if err != nil {
		return User{}, err
	}
	if err := auth.CheckRoles(roles); err != nil {
		return User{}, &InputError{Field: "roles", Reason: err.Error()}
	}
	if reason := checkPassword(password, m.cfg.MinPasswordLength); reason != "" {
		return User{}, &PasswordError{Reason: reason}
	}
	hash, err := m.hasher.hash(ctx, password)
	if err != nil {
		return User{}, err
	}
	now := m.now()
	var u User
	err = m.db.Tx(ctx, func(ctx context.Context) error {
		u, err = scanUser(m.db.Conn(ctx).QueryRow(ctx, `INSERT INTO gosei_auth_users (email, password_hash, roles, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $4) RETURNING `+userColumns, email, hash, auth.NormalizeRoles(roles), now))
		if uniqueViolation(err) {
			return ErrEmailTaken
		}
		if err != nil {
			return err
		}
		return m.publish(ctx, UserCreated{UserID: u.ID, Email: u.Email, Roles: u.Roles})
	})
	if err != nil {
		return User{}, err
	}
	m.log.InfoContext(ctx, "auth.user.created", "target_user", u.ID, "roles", u.Roles)
	return u, nil
}

// User returns the live user with the ID, or ErrUserNotFound.
func (m *Module) User(ctx context.Context, id string) (User, error) {
	u, err := scanUser(m.db.Conn(ctx).QueryRow(ctx, `SELECT `+userColumns+` FROM gosei_auth_users WHERE id = $1 AND deleted_at IS NULL`, id))
	if invalidUUID(err) {
		return User{}, ErrUserNotFound
	}
	return u, err
}

// UserByEmail returns the live user with the e-mail address, compared
// without case, or ErrUserNotFound.
func (m *Module) UserByEmail(ctx context.Context, email string) (User, error) {
	return scanUser(m.db.Conn(ctx).QueryRow(ctx, `SELECT `+userColumns+` FROM gosei_auth_users WHERE lower(email) = lower($1) AND deleted_at IS NULL`, strings.TrimSpace(email)))
}

// Users returns a page of the live users, by e-mail address.
func (m *Module) Users(ctx context.Context, q web.PageQuery) (web.Page[User], error) {
	conn := m.db.Conn(ctx)
	var total int64
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM gosei_auth_users WHERE deleted_at IS NULL`).Scan(&total); err != nil {
		return web.Page[User]{}, err
	}
	rows, err := conn.Query(ctx, `SELECT `+userColumns+` FROM gosei_auth_users WHERE deleted_at IS NULL
		ORDER BY lower(email), id LIMIT $1 OFFSET $2`, q.Limit(), q.Offset())
	if err != nil {
		return web.Page[User]{}, err
	}
	defer rows.Close()
	var users []User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return web.Page[User]{}, err
		}
		users = append(users, u)
	}
	if err := rows.Err(); err != nil {
		return web.Page[User]{}, err
	}
	return web.NewPage(users, total, q), nil
}

// SetRoles replaces the roles of a user. They apply to the next request
// of every session of the user. It publishes RolesChanged.
func (m *Module) SetRoles(ctx context.Context, id string, roles []string) (User, error) {
	if err := auth.CheckRoles(roles); err != nil {
		return User{}, &InputError{Field: "roles", Reason: err.Error()}
	}
	var u User
	err := m.db.Tx(ctx, func(ctx context.Context) error {
		var err error
		u, err = scanUser(m.db.Conn(ctx).QueryRow(ctx, `UPDATE gosei_auth_users SET roles = $2, updated_at = $3
			WHERE id = $1 AND deleted_at IS NULL RETURNING `+userColumns, id, auth.NormalizeRoles(roles), m.now()))
		if invalidUUID(err) {
			return ErrUserNotFound
		}
		if err != nil {
			return err
		}
		return m.publish(ctx, RolesChanged{UserID: u.ID, Roles: u.Roles})
	})
	if err == nil {
		m.log.InfoContext(ctx, "auth.user.roles_changed", "target_user", u.ID, "roles", u.Roles)
	}
	return u, err
}

// SetDisabled disables or enables a user. Disabling ends every session of
// the user at once; a disabled user cannot sign in. It publishes
// UserDisabled or UserEnabled when the state changes.
func (m *Module) SetDisabled(ctx context.Context, id string, disabled bool) (User, error) {
	var u User
	err := m.db.Tx(ctx, func(ctx context.Context) error {
		conn := m.db.Conn(ctx)
		var was bool
		err := conn.QueryRow(ctx, `SELECT disabled_at IS NOT NULL FROM gosei_auth_users WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`, id).Scan(&was)
		if errors.Is(err, pgx.ErrNoRows) || invalidUUID(err) {
			return ErrUserNotFound
		}
		if err != nil {
			return err
		}
		u, err = scanUser(conn.QueryRow(ctx, `UPDATE gosei_auth_users
			SET disabled_at = CASE WHEN $2 THEN coalesce(disabled_at, $3) ELSE NULL END,
			    updated_at = CASE WHEN (disabled_at IS NOT NULL) = $2 THEN updated_at ELSE $3 END
			WHERE id = $1 RETURNING `+userColumns, id, disabled, m.now()))
		switch {
		case err != nil:
			return err
		case was == disabled:
			return nil
		case !disabled:
			return m.publish(ctx, UserEnabled{UserID: u.ID})
		}
		if _, err := conn.Exec(ctx, `DELETE FROM gosei_auth_sessions WHERE user_id = $1`, id); err != nil {
			return err
		}
		return m.publish(ctx, UserDisabled{UserID: u.ID})
	})
	if err == nil {
		m.log.InfoContext(ctx, "auth.user.disabled_changed", "target_user", u.ID, "disabled", u.Disabled)
	}
	return u, err
}

// SetPassword sets the password of a user — what an administrator, the
// command, or a flow of the application (a reset link) does. It ends every
// session of the user. It publishes PasswordChanged with ByAdmin set.
func (m *Module) SetPassword(ctx context.Context, id, password string) error {
	return m.setPassword(ctx, id, password, nil, true)
}

// setPassword replaces the hash and ends the sessions of the user but the
// one whose hash is keep.
func (m *Module) setPassword(ctx context.Context, id, password string, keep []byte, byAdmin bool) error {
	if reason := checkPassword(password, m.cfg.MinPasswordLength); reason != "" {
		return &PasswordError{Reason: reason}
	}
	hash, err := m.hasher.hash(ctx, password)
	if err != nil {
		return err
	}
	err = m.db.Tx(ctx, func(ctx context.Context) error {
		conn := m.db.Conn(ctx)
		tag, err := conn.Exec(ctx, `UPDATE gosei_auth_users SET password_hash = $2, updated_at = $3 WHERE id = $1 AND deleted_at IS NULL`, id, hash, m.now())
		if invalidUUID(err) || err == nil && tag.RowsAffected() == 0 {
			return ErrUserNotFound
		}
		if err != nil {
			return err
		}
		if _, err := conn.Exec(ctx, `DELETE FROM gosei_auth_sessions WHERE user_id = $1 AND ($2::bytea IS NULL OR id_hash <> $2)`, id, keep); err != nil {
			return err
		}
		return m.publish(ctx, PasswordChanged{UserID: id, ByAdmin: byAdmin})
	})
	if err == nil {
		m.log.InfoContext(ctx, "auth.user.password_changed", "target_user", id, "by_admin", byAdmin)
	}
	return err
}

// --- sessions ---------------------------------------------------------------

type liveSession struct {
	userID string
	email  string
	roles  []string
}

// liveSession loads a live session of an enabled, live user — one query —
// and renews its idle timeout when RenewInterval has passed since it was
// last renewed.
func (m *Module) liveSession(ctx context.Context, hash []byte) (liveSession, error) {
	now := m.now()
	var (
		s        liveSession
		lastSeen time.Time
	)
	err := m.db.Conn(ctx).QueryRow(ctx, `SELECT s.user_id::text, u.email, u.roles, s.last_seen_at
		FROM gosei_auth_sessions s JOIN gosei_auth_users u ON u.id = s.user_id
		WHERE s.id_hash = $1 AND s.expires_at > $2 AND s.idle_expires_at > $2
		  AND u.disabled_at IS NULL AND u.deleted_at IS NULL`, hash, now).Scan(&s.userID, &s.email, &s.roles, &lastSeen)
	if errors.Is(err, pgx.ErrNoRows) {
		return liveSession{}, errNotFound
	}
	if err != nil {
		return liveSession{}, err
	}
	if now.Sub(lastSeen) >= m.cfg.RenewInterval {
		if _, err := m.db.Conn(ctx).Exec(ctx, `UPDATE gosei_auth_sessions
			SET last_seen_at = $2, idle_expires_at = least($2::timestamptz + $3::bigint * interval '1 microsecond', expires_at)
			WHERE id_hash = $1`, hash, now, m.cfg.IdleTimeout.Microseconds()); err != nil {
			return liveSession{}, err
		}
	}
	return s, nil
}

// client is what is known of the client of a sign-in.
type client struct {
	ip, userAgent string
	previous      string // the session ID the request already carried
}

// signIn checks the e-mail address and the password and starts a session:
// the session ID and its absolute expiry. The session the request carried
// is ended (a new ID at every sign-in: no fixation).
func (m *Module) signIn(ctx context.Context, email, password string, cl client) (User, string, time.Time, error) {
	key := "account:" + strings.ToLower(strings.TrimSpace(email))
	keys := []string{key}
	if cl.ip != "" {
		keys = append(keys, "ip:"+cl.ip)
	}
	if err := m.checkAttempts(ctx, keys); err != nil {
		m.log.WarnContext(ctx, "auth.sign_in.limited", "ip", cl.ip)
		return User{}, "", time.Time{}, err
	}

	var (
		userID, hash string
		disabled     bool
	)
	err := m.db.Conn(ctx).QueryRow(ctx, `SELECT id::text, password_hash, disabled_at IS NOT NULL FROM gosei_auth_users
		WHERE lower(email) = lower($1) AND deleted_at IS NULL`, strings.TrimSpace(email)).Scan(&userID, &hash, &disabled)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return User{}, "", time.Time{}, err
	}
	// An unknown user is verified against the dummy hash: the same work,
	// the same time, the same answer as a wrong password.
	ok, outdated, err := m.hasher.verify(ctx, password, hash)
	if err != nil {
		return User{}, "", time.Time{}, err
	}
	if !ok || disabled || userID == "" {
		if err := m.fail(ctx, key, m.cfg.MaxFailures); err != nil {
			return User{}, "", time.Time{}, err
		}
		if cl.ip != "" {
			if err := m.fail(ctx, "ip:"+cl.ip, m.cfg.MaxIPFailures); err != nil {
				return User{}, "", time.Time{}, err
			}
		}
		m.log.WarnContext(ctx, "auth.sign_in.failed", "ip", cl.ip)
		return User{}, "", time.Time{}, ErrInvalidCredentials
	}

	var newHash string
	if outdated {
		if newHash, err = m.hasher.hash(ctx, password); err != nil {
			return User{}, "", time.Time{}, err
		}
	}
	id := newSessionID()
	now := m.now()
	expires := now.Add(m.cfg.Lifetime)
	var u User
	err = m.db.Tx(ctx, func(ctx context.Context) error {
		conn := m.db.Conn(ctx)
		if _, err := conn.Exec(ctx, `DELETE FROM gosei_auth_attempts WHERE key = $1`, key); err != nil {
			return err
		}
		if newHash != "" {
			if _, err := conn.Exec(ctx, `UPDATE gosei_auth_users SET password_hash = $2 WHERE id = $1`, userID, newHash); err != nil {
				return err
			}
		}
		if cl.previous != "" {
			if _, err := conn.Exec(ctx, `DELETE FROM gosei_auth_sessions WHERE id_hash = $1`, hashID(cl.previous)); err != nil {
				return err
			}
		}
		if _, err := conn.Exec(ctx, `INSERT INTO gosei_auth_sessions (id_hash, user_id, created_at, last_seen_at, idle_expires_at, expires_at, user_agent, ip)
			VALUES ($1, $2, $3, $3, $4, $5, $6, $7)`, hashID(id), userID, now, now.Add(m.cfg.IdleTimeout), expires, truncate(cl.userAgent, 512), cl.ip); err != nil {
			return err
		}
		var err error
		if u, err = scanUser(conn.QueryRow(ctx, `SELECT `+userColumns+` FROM gosei_auth_users WHERE id = $1`, userID)); err != nil {
			return err
		}
		return m.publish(ctx, SignedIn{UserID: userID, IP: cl.ip, UserAgent: truncate(cl.userAgent, 512)})
	})
	if err != nil {
		return User{}, "", time.Time{}, err
	}
	m.log.InfoContext(ctx, "auth.sign_in.succeeded", "target_user", userID, "ip", cl.ip, "rehashed", newHash != "")
	return u, id, expires, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// endSession deletes the session with the ID, if any.
func (m *Module) endSession(ctx context.Context, id string) error {
	if id == "" {
		return nil
	}
	_, err := m.db.Conn(ctx).Exec(ctx, `DELETE FROM gosei_auth_sessions WHERE id_hash = $1`, hashID(id))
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

// Sessions returns the live sessions of a user, newest first; current is
// the ID of the session of the request ("" for none).
func (m *Module) Sessions(ctx context.Context, userID, current string) ([]Session, error) {
	var currentHash []byte
	if current != "" {
		currentHash = hashID(current)
	}
	now := m.now()
	rows, err := m.db.Conn(ctx).Query(ctx, `SELECT public_id::text, created_at, last_seen_at, least(idle_expires_at, expires_at), user_agent, ip, id_hash = $3
		FROM gosei_auth_sessions WHERE user_id = $1 AND expires_at > $2 AND idle_expires_at > $2
		ORDER BY created_at DESC, public_id`, userID, now, currentHash)
	if invalidUUID(err) {
		return []Session{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Session{}
	for rows.Next() {
		var s Session
		var cur *bool
		if err := rows.Scan(&s.ID, &s.CreatedAt, &s.LastSeenAt, &s.ExpiresAt, &s.UserAgent, &s.IP, &cur); err != nil {
			return nil, err
		}
		s.Current = cur != nil && *cur
		out = append(out, s)
	}
	return out, rows.Err()
}

// RevokeSession ends a session of the user by the ID of the list.
func (m *Module) RevokeSession(ctx context.Context, userID, sessionID string) error {
	tag, err := m.db.Conn(ctx).Exec(ctx, `DELETE FROM gosei_auth_sessions WHERE user_id = $1 AND public_id = $2`, userID, sessionID)
	if invalidUUID(err) || err == nil && tag.RowsAffected() == 0 {
		return ErrSessionNotFound
	}
	return err
}

// EndSessions ends every session of a user.
func (m *Module) EndSessions(ctx context.Context, userID string) error {
	_, err := m.db.Conn(ctx).Exec(ctx, `DELETE FROM gosei_auth_sessions WHERE user_id = $1`, userID)
	if invalidUUID(err) {
		return nil
	}
	return err
}

// --- failed sign-ins ------------------------------------------------------

// checkAttempts refuses a sign-in while one of the keys waits.
func (m *Module) checkAttempts(ctx context.Context, keys []string) error {
	var locked bool
	err := m.db.Conn(ctx).QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM gosei_auth_attempts WHERE key = ANY($1) AND locked_until > $2)`, keys, m.now()).Scan(&locked)
	if err != nil {
		return err
	}
	if locked {
		return ErrTooManyAttempts
	}
	return nil
}

// fail counts a failed sign-in for the key within the window. From the
// threshold on, the key waits: 30 seconds, doubled with every further
// failure, at most MaxLockout. Nothing waits for longer.
func (m *Module) fail(ctx context.Context, key string, threshold int) error {
	now := m.now()
	var failures int
	err := m.db.Conn(ctx).QueryRow(ctx, `INSERT INTO gosei_auth_attempts AS a (key, failures, window_start) VALUES ($1, 1, $2)
		ON CONFLICT (key) DO UPDATE SET
		  failures = CASE WHEN a.window_start <= $3 THEN 1 ELSE a.failures + 1 END,
		  window_start = CASE WHEN a.window_start <= $3 THEN $2 ELSE a.window_start END
		RETURNING failures`, key, now, now.Add(-m.cfg.FailureWindow)).Scan(&failures)
	if err != nil {
		return err
	}
	if failures < threshold {
		return nil
	}
	wait := 30 * time.Second
	for i := threshold; i < failures && wait < m.cfg.MaxLockout; i++ {
		wait *= 2
	}
	wait = min(wait, m.cfg.MaxLockout)
	_, err = m.db.Conn(ctx).Exec(ctx, `UPDATE gosei_auth_attempts SET locked_until = $2 WHERE key = $1`, key, now.Add(wait))
	return err
}

// --- tokens -----------------------------------------------------------------

var purposePattern = regexp.MustCompile(`^[a-z][a-z0-9_.:-]{0,63}$`)

// MaxTokenLifetime is the longest a token may live.
const MaxTokenLifetime = 30 * 24 * time.Hour

// IssueToken returns a new single-use token for the user and the purpose
// ("password_reset", "verify_email", "invite"), valid for ttl (at most
// MaxTokenLifetime). Only its SHA-256 is stored: send the token to the user
// — in a link, by mail — and forget it. It is what an application builds
// its flows on; see docs/auth.md for a password reset.
func (m *Module) IssueToken(ctx context.Context, userID, purpose string, ttl time.Duration) (string, error) {
	if !purposePattern.MatchString(purpose) {
		return "", fmt.Errorf("session: token purpose %q: lower-case letters, digits and _ . : -, starting with a letter", purpose)
	}
	if ttl <= 0 || ttl > MaxTokenLifetime {
		return "", fmt.Errorf("session: a token lives more than nothing and at most %s, not %s", MaxTokenLifetime, ttl)
	}
	token := newSessionID()
	now := m.now()
	tag, err := m.db.Conn(ctx).Exec(ctx, `INSERT INTO gosei_auth_tokens (hash, user_id, purpose, created_at, expires_at)
		SELECT $1, id, $3, $4, $5 FROM gosei_auth_users WHERE id = $2 AND deleted_at IS NULL`, hashID(token), userID, purpose, now, now.Add(ttl))
	if invalidUUID(err) || err == nil && tag.RowsAffected() == 0 {
		return "", ErrUserNotFound
	}
	if err != nil {
		return "", err
	}
	return token, nil
}

// RedeemToken uses up a token of the purpose and returns the ID of its
// user, or ErrInvalidToken when it is unknown, expired, already used, of
// another purpose, or its user is deleted. A token is redeemed once, also
// when two requests race for it.
func (m *Module) RedeemToken(ctx context.Context, purpose, token string) (string, error) {
	var userID string
	now := m.now()
	err := m.db.Conn(ctx).QueryRow(ctx, `UPDATE gosei_auth_tokens t SET used_at = $3
		FROM gosei_auth_users u
		WHERE t.hash = $1 AND t.purpose = $2 AND t.used_at IS NULL AND t.expires_at > $3
		  AND u.id = t.user_id AND u.deleted_at IS NULL
		RETURNING t.user_id::text`, hashID(token), purpose, now).Scan(&userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrInvalidToken
	}
	return userID, err
}

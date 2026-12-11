package session

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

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
	Name      string    `json:"name" doc:"The display name the user chose; empty when they chose none"`
	Roles     []string  `json:"roles" doc:"The roles of the user, sorted"`
	Disabled  bool      `json:"disabled" doc:"A disabled user cannot sign in and has no session"`
	Pending   bool      `json:"pending" doc:"An account of the open sign-up whose address is not verified yet: it cannot sign in"`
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
	// ErrNotVerified: the e-mail address and the password are right, but the
	// account of the open sign-up waits for its address to be verified.
	// Only somebody who knows the password gets it.
	ErrNotVerified = web.Forbidden("email_not_verified", "the e-mail address is not verified yet: follow the link that was sent to it")
	// ErrInvitationNotFound: no live invitation has the ID.
	ErrInvitationNotFound = web.NotFound("invitation_not_found", "there is no such invitation")
	// ErrLastAdmin refuses to take the role that administers users
	// (Config.AdminRole) from its last enabled holder, or to disable them:
	// the application would have nobody left to administer it.
	ErrLastAdmin = web.Conflict("last_admin", "this is the last user with the role that administers users: give the role to another user first")
)

// DisplayName is how the user is shown to others: the name they chose, or
// their e-mail address when they chose none.
func (u User) DisplayName() string {
	if u.Name != "" {
		return u.Name
	}
	return u.Email
}

// PasswordError is a password that the rules refuse: too short, too long.
// Reason says why, for the person who chose it.
type PasswordError struct{ Reason string }

func (e *PasswordError) Error() string { return "the password " + e.Reason }

// InputError is an e-mail address or a role that is not valid.
type InputError struct{ Field, Reason string }

func (e *InputError) Error() string { return e.Field + " " + e.Reason }

var errNotFound = errors.New("not found")

const userColumns = `id::text, email, name, roles, disabled_at IS NOT NULL, pending, created_at, updated_at`

func scanUser(row pgx.Row) (User, error) {
	var u User
	err := row.Scan(&u.ID, &u.Email, &u.Name, &u.Roles, &u.Disabled, &u.Pending, &u.CreatedAt, &u.UpdatedAt)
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
	return m.createUser(ctx, email, "", password, roles)
}

// createUser creates a user with a display name: CreateUser, the command
// and the operation of the administrators.
func (m *Module) createUser(ctx context.Context, email, name, password string, roles []string) (User, error) {
	email, err := checkEmail(email)
	if err != nil {
		return User{}, err
	}
	if name, err = checkName(name); err != nil {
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
	var u User
	err = m.db.Tx(ctx, func(ctx context.Context) error {
		u, err = m.insertUser(ctx, email, name, hash, roles, false)
		if err != nil {
			return err
		}
		return m.publish(ctx, UserCreated{UserID: u.ID, Email: u.Email, Name: u.Name, Roles: u.Roles, Source: SourceAdmin})
	})
	if err != nil {
		return User{}, err
	}
	m.log.InfoContext(ctx, "auth.user.created", "target_user", u.ID, "roles", u.Roles)
	return u, nil
}

// insertUser inserts a user with a password hash: ErrEmailTaken when a
// live user has the address.
func (m *Module) insertUser(ctx context.Context, email, name, hash string, roles []string, pending bool) (User, error) {
	now := m.now()
	u, err := scanUser(m.db.Conn(ctx).QueryRow(ctx, `INSERT INTO gosei_auth_users (email, name, password_hash, roles, pending, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $6) RETURNING `+userColumns, email, name, hash, auth.NormalizeRoles(roles), pending, now))
	if uniqueViolation(err) {
		return User{}, ErrEmailTaken
	}
	return u, err
}

// MaxNameLength is the longest display name, in characters.
const MaxNameLength = 100

// checkName returns the display name as it is stored, or why it is refused:
// trimmed, at most MaxNameLength characters, no control characters. An
// empty name is a user without one.
func checkName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if !utf8.ValidString(name) || utf8.RuneCountInString(name) > MaxNameLength {
		return "", &InputError{Field: "name", Reason: fmt.Sprintf("must be at most %d characters long", MaxNameLength)}
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return "", &InputError{Field: "name", Reason: "must not contain control characters"}
		}
	}
	return name, nil
}

// SetName sets the display name of a user ("" for none). It is shown by
// the layout (the Name of the identity) and returned by every lookup.
func (m *Module) SetName(ctx context.Context, id, name string) (User, error) {
	name, err := checkName(name)
	if err != nil {
		return User{}, err
	}
	u, err := scanUser(m.db.Conn(ctx).QueryRow(ctx, `UPDATE gosei_auth_users SET name = $2, updated_at = CASE WHEN name = $2 THEN updated_at ELSE $3 END
		WHERE id = $1 AND deleted_at IS NULL RETURNING `+userColumns, id, name, m.now()))
	if invalidUUID(err) {
		return User{}, ErrUserNotFound
	}
	return u, err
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

// UsersByID returns the live users with the IDs, in one query, by ID: what
// a module shows next to the IDs it stores — the authors of a list of
// issues — without loading anybody else. An ID that is not a live user's,
// or not a UUID at all, is not in the map; disabled and pending users are.
//
//	authors, err := m.people.UsersByID(ctx, authorIDs)
//	name := authors[issue.AuthorID].DisplayName()
func (m *Module) UsersByID(ctx context.Context, ids []string) (map[string]User, error) {
	valid := make([]string, 0, len(ids))
	for _, id := range ids {
		if uuidPattern.MatchString(id) {
			valid = append(valid, id)
		}
	}
	out := make(map[string]User, len(valid))
	if len(valid) == 0 {
		return out, nil
	}
	rows, err := m.db.Conn(ctx).Query(ctx, `SELECT `+userColumns+` FROM gosei_auth_users WHERE id = ANY($1::uuid[]) AND deleted_at IS NULL`, valid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out[u.ID] = u
	}
	return out, rows.Err()
}

var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-?[0-9a-fA-F]{4}-?[0-9a-fA-F]{4}-?[0-9a-fA-F]{4}-?[0-9a-fA-F]{12}$`)

// MaxFound is the most users FindUsers returns.
const MaxFound = 100

// FindUsers returns at most limit users (at most MaxFound; 20 when limit is
// not positive) who can sign in — live, enabled, not pending — whose
// display name or e-mail address contains text, without case, by display
// name: the choices of a picker (an assignee, a reviewer), which a person
// narrows by typing. An empty text finds the first ones. It reads at most
// the users it returns, never everybody.
func (m *Module) FindUsers(ctx context.Context, text string, limit int) ([]User, error) {
	if limit <= 0 {
		limit = 20
	}
	limit = min(limit, MaxFound)
	pattern := "%" + likeEscaper.Replace(strings.ToLower(strings.TrimSpace(text))) + "%"
	rows, err := m.db.Conn(ctx).Query(ctx, `SELECT `+userColumns+` FROM gosei_auth_users
		WHERE deleted_at IS NULL AND disabled_at IS NULL AND NOT pending
		  AND (lower(name) LIKE $1 OR lower(email) LIKE $1)
		ORDER BY lower(CASE WHEN name = '' THEN email ELSE name END), id LIMIT $2`, pattern, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []User{}
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// likeEscaper escapes the wildcards of LIKE in a text searched for.
var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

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
// of every session of the user. It publishes RolesChanged. It refuses
// with ErrLastAdmin to take Config.AdminRole from the last enabled user
// who has it.
func (m *Module) SetRoles(ctx context.Context, id string, roles []string) (User, error) {
	if err := auth.CheckRoles(roles); err != nil {
		return User{}, &InputError{Field: "roles", Reason: err.Error()}
	}
	var u User
	err := m.db.Tx(ctx, func(ctx context.Context) error {
		if !slices.Contains(auth.NormalizeRoles(roles), m.cfg.AdminRole) {
			if err := m.keepAnAdmin(ctx, id); err != nil {
				return err
			}
		}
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

// keepAnAdmin refuses, with ErrLastAdmin, a change that takes the user id
// out of the administrators when they are the last: the enabled, signed-up
// users with Config.AdminRole. It locks their rows for the transaction, so
// that two concurrent changes are decided one after the other.
func (m *Module) keepAnAdmin(ctx context.Context, id string) error {
	rows, err := m.db.Conn(ctx).Query(ctx, `SELECT id::text FROM gosei_auth_users
		WHERE $1 = ANY(roles) AND deleted_at IS NULL AND disabled_at IS NULL AND NOT pending
		ORDER BY id FOR UPDATE`, m.cfg.AdminRole)
	if err != nil {
		return err
	}
	admins, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	if len(admins) == 1 && admins[0] == id {
		return ErrLastAdmin
	}
	return nil
}

// SetDisabled disables or enables a user. Disabling ends every session of
// the user at once; a disabled user cannot sign in. It publishes
// UserDisabled or UserEnabled when the state changes. It refuses with
// ErrLastAdmin to disable the last enabled user with Config.AdminRole.
func (m *Module) SetDisabled(ctx context.Context, id string, disabled bool) (User, error) {
	var u User
	err := m.db.Tx(ctx, func(ctx context.Context) error {
		if disabled {
			if err := m.keepAnAdmin(ctx, id); err != nil {
				return err
			}
		}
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
		if err := m.dropLinks(ctx, id); err != nil {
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
	return m.storePassword(ctx, id, hash, keep, byAdmin)
}

// storePassword replaces the hash, ends the sessions of the user but the one
// whose hash is keep, and ends the links of the module's flows sent to the
// user.
func (m *Module) storePassword(ctx context.Context, id, hash string, keep []byte, byAdmin bool) error {
	err := m.db.Tx(ctx, func(ctx context.Context) error {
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
		// A link that sets a password dies with the password it was sent for.
		if err := m.dropLinks(ctx, id); err != nil {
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
	name   string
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
	err := m.db.Conn(ctx).QueryRow(ctx, `SELECT s.user_id::text, u.email, u.name, u.roles, s.last_seen_at
		FROM gosei_auth_sessions s JOIN gosei_auth_users u ON u.id = s.user_id
		WHERE s.id_hash = $1 AND s.expires_at > $2 AND s.idle_expires_at > $2
		  AND u.disabled_at IS NULL AND u.deleted_at IS NULL AND NOT u.pending`, hash, now).Scan(&s.userID, &s.email, &s.name, &s.roles, &lastSeen)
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
		userID, hash      string
		disabled, pending bool
	)
	err := m.db.Conn(ctx).QueryRow(ctx, `SELECT id::text, password_hash, disabled_at IS NOT NULL, pending FROM gosei_auth_users
		WHERE lower(email) = lower($1) AND deleted_at IS NULL`, strings.TrimSpace(email)).Scan(&userID, &hash, &disabled, &pending)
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
	if pending {
		m.log.InfoContext(ctx, "auth.sign_in.not_verified", "target_user", userID, "ip", cl.ip)
		return User{}, "", time.Time{}, ErrNotVerified
	}

	var newHash string
	if outdated {
		if newHash, err = m.hasher.hash(ctx, password); err != nil {
			return User{}, "", time.Time{}, err
		}
	}
	var (
		u       User
		id      string
		expires time.Time
	)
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
		var err error
		u, id, expires, err = m.startSession(ctx, userID, cl)
		return err
	})
	if err != nil {
		return User{}, "", time.Time{}, err
	}
	m.log.InfoContext(ctx, "auth.sign_in.succeeded", "target_user", userID, "ip", cl.ip, "rehashed", newHash != "")
	return u, id, expires, nil
}

// startSession starts a session of the user, in the transaction of ctx,
// and returns the user, the session ID and its absolute expiry. The
// session the request carried is ended (a new ID at every sign-in: no
// fixation). It publishes SignedIn.
func (m *Module) startSession(ctx context.Context, userID string, cl client) (User, string, time.Time, error) {
	conn := m.db.Conn(ctx)
	id := newSessionID()
	now := m.now()
	expires := now.Add(m.cfg.Lifetime)
	if cl.previous != "" {
		if _, err := conn.Exec(ctx, `DELETE FROM gosei_auth_sessions WHERE id_hash = $1`, hashID(cl.previous)); err != nil {
			return User{}, "", time.Time{}, err
		}
	}
	if _, err := conn.Exec(ctx, `INSERT INTO gosei_auth_sessions (id_hash, user_id, created_at, last_seen_at, idle_expires_at, expires_at, user_agent, ip)
		VALUES ($1, $2, $3, $3, $4, $5, $6, $7)`, hashID(id), userID, now, now.Add(m.cfg.IdleTimeout), expires, truncate(cl.userAgent, 512), cl.ip); err != nil {
		return User{}, "", time.Time{}, err
	}
	u, err := scanUser(conn.QueryRow(ctx, `SELECT `+userColumns+` FROM gosei_auth_users WHERE id = $1`, userID))
	if err != nil {
		return User{}, "", time.Time{}, err
	}
	if err := m.publish(ctx, SignedIn{UserID: userID, IP: cl.ip, UserAgent: truncate(cl.userAgent, 512)}); err != nil {
		return User{}, "", time.Time{}, err
	}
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
	if strings.HasPrefix(purpose, ownPurpose) {
		return "", fmt.Errorf("session: token purpose %q: the purposes starting with %q are the module's own", purpose, ownPurpose)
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
	if strings.HasPrefix(purpose, ownPurpose) {
		return "", ErrInvalidToken
	}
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

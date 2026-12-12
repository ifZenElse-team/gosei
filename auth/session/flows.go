package session

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/jackc/pgx/v5"

	"github.com/ifzenelse-team/gosei/auth"
	"github.com/ifzenelse-team/gosei/web"
)

// How people get an account: the values of Config.SignUp (AUTH__SIGN_UP).
// Each one allows what the one before it does.
const (
	// SignUpClosed: administrators create the accounts — the users command,
	// the operations of AUTH__ADMIN_ROLE, CreateUser. The default.
	SignUpClosed = "closed"
	// SignUpInvitation: administrators also invite an address with roles;
	// the person who follows the link sets a password and is signed in.
	SignUpInvitation = "invitation"
	// SignUpOpen: anybody also signs up with an address and a password; the
	// account signs in once the address is verified by a link.
	SignUpOpen = "open"
)

// The lifetimes of the links of the flows.
const (
	InvitationLifetime   = 7 * 24 * time.Hour
	VerificationLifetime = 24 * time.Hour
	ResetLifetime        = time.Hour
)

// The kinds of a Link.
const (
	// LinkInvitation: an administrator invited the address; the link opens
	// InvitationPath, where the person sets a password and a name.
	LinkInvitation = "invitation"
	// LinkVerification: somebody signed up with the address; the link opens
	// VerifyPath, which verifies it, after which the account signs in.
	LinkVerification = "verification"
	// LinkReset: somebody asked to reset the password of the account of the
	// address; the link opens ResetPasswordPath.
	LinkReset = "reset"
	// LinkAccountExists: somebody signed up with an address that has an
	// account already. Tell its owner so, without changing anything; the
	// link is one of LinkReset when AUTH__PASSWORD_RESET is on — they may
	// have forgotten the password — and the sign-in page otherwise.
	LinkAccountExists = "account_exists"
)

// The paths of the pages the links lead to, and of the other pages of the
// flows. The pages of WithPages are served there; a single-page frontend
// that switches a flow on has its pages at the same paths.
const (
	SignUpPath         = "/sign-up"
	VerifyPath         = "/verify"
	InvitationPath     = "/invitation"
	ForgotPasswordPath = "/forgot-password"
	ResetPasswordPath  = "/reset-password"
	AccountPath        = "/account"
)

// Link is a link of a flow of the accounts to deliver to an e-mail address
// — by mail, which is the application's. URL carries a single-use token:
// it is the one secret the module ever hands out, and it goes to the
// sender and nowhere else (to the log too, only with AUTH__LOG_LINKS).
type Link struct {
	Kind      string    // LinkInvitation, LinkVerification, LinkReset, LinkAccountExists
	To        string    // the e-mail address to deliver it to
	Name      string    // the display name of the person, when known
	URL       string    // AUTH__BASE_URL, the path of the page and ?token=…
	ExpiresAt time.Time // when the link stops working; zero for a link without a token
}

// WithSender delivers the links of the flows — invitations, verifications
// of an address, password resets — with the application's mail. send is
// called in the transaction that issues the link: enqueue a job of the
// application's queue there, which commits with it, and the mail goes out
// if and only if the link exists. An error rolls the flow back. The
// inviting identity, when an administrator invites, is in ctx (auth.From).
//
//	session.WithSender(func(ctx context.Context, l session.Link) error {
//		return mailer.Mail(ctx, l.To, subjects[l.Kind], "Follow this link: "+l.URL)
//	})
//
// A flow that sends links does not start without a sender, unless
// AUTH__LOG_LINKS writes them to the log (development).
func WithSender(send func(ctx context.Context, link Link) error) Option {
	return func(m *Module) { m.send = send }
}

// The purposes of the tokens of the module's own flows. IssueToken and
// RedeemToken refuse them.
const (
	ownPurpose          = "auth."
	purposeVerification = "auth.verification"
	purposeReset        = "auth.reset"
)

// linkInterval is the shortest time between two links of one purpose sent
// to one account: asking again sooner sends nothing and answers alike.
const linkInterval = time.Minute

// errFlowOff is the error of a flow called from Go while it is switched off.
func errFlowOff(flow, setting string) error {
	return fmt.Errorf("session: %s is switched off; switch it on with %s", flow, setting)
}

// invitations reports whether administrators may invite.
func (m *Module) invitations() bool {
	return m.cfg.SignUp == SignUpInvitation || m.cfg.SignUp == SignUpOpen
}

// delivers reports whether a flow that sends links is on.
func (m *Module) delivers() bool { return m.invitations() || m.cfg.PasswordReset }

// linkURL is the link to the page at path with the token.
func (m *Module) linkURL(path, token string) string {
	u := strings.TrimRight(m.cfg.BaseURL, "/") + path
	if token != "" {
		u += "?token=" + url.QueryEscape(token)
	}
	return u
}

// deliver hands a link to the sender, and writes it to the log with
// AUTH__LOG_LINKS.
func (m *Module) deliver(ctx context.Context, l Link) error {
	if m.cfg.LogLinks {
		m.log.InfoContext(ctx, "auth.link", "kind", l.Kind, "to", l.To, "url", l.URL,
			"message", "AUTH__LOG_LINKS is on: the link is written here instead of being mailed; never set it in production")
	}
	if m.send == nil {
		return nil
	}
	return m.send(ctx, l)
}

// dropLinks ends the unused links of the module's flows sent to a user:
// when the password changes, a link that would set it is stale.
func (m *Module) dropLinks(ctx context.Context, userID string) error {
	_, err := m.db.Conn(ctx).Exec(ctx, `DELETE FROM gosei_auth_tokens WHERE user_id = $1 AND purpose LIKE 'auth.%' AND used_at IS NULL`, userID)
	return err
}

// issueLink issues a token of a purpose of the module for a user, in the
// transaction of ctx, ending the user's earlier tokens of that purpose:
// the newest link is the only one that works. It issues none when one was
// issued within linkInterval, and then returns "".
func (m *Module) issueLink(ctx context.Context, userID, purpose string, ttl time.Duration) (string, time.Time, error) {
	token := newSessionID()
	now := m.now()
	expires := now.Add(ttl)
	var n int
	err := m.db.Conn(ctx).QueryRow(ctx, `WITH ins AS (
			INSERT INTO gosei_auth_tokens (hash, user_id, purpose, created_at, expires_at)
			SELECT $1, $2::uuid, $3, $4, $5
			WHERE NOT EXISTS (SELECT 1 FROM gosei_auth_tokens WHERE user_id = $2::uuid AND purpose = $3 AND used_at IS NULL AND created_at > $6)
			RETURNING user_id),
		del AS (DELETE FROM gosei_auth_tokens t USING ins WHERE t.user_id = ins.user_id AND t.purpose = $3 AND t.hash <> $1)
		SELECT count(*) FROM ins`, hashID(token), userID, purpose, now, expires, now.Add(-linkInterval)).Scan(&n)
	if err != nil || n == 0 {
		return "", time.Time{}, err
	}
	return token, expires, nil
}

// redeem uses up a token of a purpose of the module whose user is live and
// enabled, and returns the user's ID; ErrInvalidToken otherwise.
func (m *Module) redeem(ctx context.Context, purpose, token string) (string, error) {
	var userID string
	now := m.now()
	err := m.db.Conn(ctx).QueryRow(ctx, `UPDATE gosei_auth_tokens t SET used_at = $3
		FROM gosei_auth_users u
		WHERE t.hash = $1 AND t.purpose = $2 AND t.used_at IS NULL AND t.expires_at > $3
		  AND u.id = t.user_id AND u.deleted_at IS NULL AND u.disabled_at IS NULL
		RETURNING t.user_id::text`, hashID(token), purpose, now).Scan(&userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrInvalidToken
	}
	return userID, err
}

// --- sign-up ------------------------------------------------------------------

// errRaced is a sign-up that lost the race for its address to another one:
// answered like any other.
var errRaced = errors.New("raced")

// SignUp signs a person up, with AUTH__SIGN_UP=open: it creates an account
// that waits for its address to be verified, and sends a LinkVerification
// to it. It answers alike — nil — whether the address is new, waits for
// its verification (the link is sent again), has an account (its owner is
// told: LinkAccountExists) or belongs to a disabled user (nothing is sent),
// and does the same work for each: a password is hashed every time. It
// refuses only what is wrong with the input, whoever owns the address:
// *InputError, *PasswordError.
func (m *Module) SignUp(ctx context.Context, email, password, name string) error {
	if m.cfg.SignUp != SignUpOpen {
		return errFlowOff("sign-up", "AUTH__SIGN_UP=open")
	}
	email, err := checkEmail(email)
	if err != nil {
		return err
	}
	if name, err = checkName(name); err != nil {
		return err
	}
	if reason := checkPassword(password, m.cfg.MinPasswordLength); reason != "" {
		return &PasswordError{Reason: reason}
	}
	hash, err := m.hasher.hash(ctx, password)
	if err != nil {
		return err
	}
	outcome := ""
	err = m.db.Tx(ctx, func(ctx context.Context) error {
		var (
			id, held          string
			pending, disabled bool
		)
		err := m.db.Conn(ctx).QueryRow(ctx, `SELECT id::text, name, pending, disabled_at IS NOT NULL FROM gosei_auth_users
			WHERE lower(email) = lower($1) AND deleted_at IS NULL FOR UPDATE`, email).Scan(&id, &held, &pending, &disabled)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			outcome = "created"
			u, err := m.insertUser(ctx, email, name, hash, nil, true)
			if errors.Is(err, ErrEmailTaken) {
				return errRaced
			}
			if err != nil {
				return err
			}
			return m.sendVerification(ctx, u.ID, email, name)
		case err != nil:
			return err
		case disabled:
			outcome = "disabled"
			return nil
		case pending:
			// The password of the first sign-up stays: whoever follows the
			// link signs in with it, and a second sign-up must not choose it.
			outcome = "resent"
			return m.sendVerification(ctx, id, email, held)
		}
		outcome = "exists"
		return m.sendAccountExists(ctx, id, email, held)
	})
	if errors.Is(err, errRaced) {
		outcome, err = "raced", nil
	}
	if err != nil {
		return err
	}
	m.log.InfoContext(ctx, "auth.sign_up", "outcome", outcome)
	return nil
}

func (m *Module) sendVerification(ctx context.Context, userID, email, name string) error {
	token, expires, err := m.issueLink(ctx, userID, purposeVerification, VerificationLifetime)
	if err != nil || token == "" {
		return err
	}
	return m.deliver(ctx, Link{Kind: LinkVerification, To: email, Name: name, URL: m.linkURL(VerifyPath, token), ExpiresAt: expires})
}

func (m *Module) sendAccountExists(ctx context.Context, userID, email, name string) error {
	if !m.cfg.PasswordReset {
		return m.deliver(ctx, Link{Kind: LinkAccountExists, To: email, Name: name, URL: m.linkURL(SignInPath, "")})
	}
	token, expires, err := m.issueLink(ctx, userID, purposeReset, ResetLifetime)
	if err != nil || token == "" {
		return err
	}
	return m.deliver(ctx, Link{Kind: LinkAccountExists, To: email, Name: name, URL: m.linkURL(ResetPasswordPath, token), ExpiresAt: expires})
}

// Verify verifies the address of an account of the open sign-up with the
// token of its LinkVerification; the account signs in from then on, and
// UserCreated is published. ErrInvalidToken when the token is unknown,
// used, expired or its account gone.
func (m *Module) Verify(ctx context.Context, token string) (User, error) {
	if m.cfg.SignUp != SignUpOpen {
		return User{}, errFlowOff("sign-up", "AUTH__SIGN_UP=open")
	}
	var u User
	err := m.db.Tx(ctx, func(ctx context.Context) error {
		id, err := m.redeem(ctx, purposeVerification, token)
		if err != nil {
			return err
		}
		if u, err = m.verified(ctx, id); err != nil {
			return err
		}
		return nil
	})
	if err == nil {
		m.log.InfoContext(ctx, "auth.sign_up.verified", "target_user", u.ID)
	}
	return u, err
}

// verified marks the account of the user as verified — the person proved
// the address, by a link sent to it — and publishes UserCreated when it was
// pending.
func (m *Module) verified(ctx context.Context, id string) (User, error) {
	u, err := scanUser(m.db.Conn(ctx).QueryRow(ctx, `UPDATE gosei_auth_users SET pending = false, updated_at = $2
		WHERE id = $1 AND pending RETURNING `+userColumns, id, m.now()))
	if errors.Is(err, ErrUserNotFound) {
		return m.User(ctx, id) // verified before
	}
	if err != nil {
		return User{}, err
	}
	return u, m.publish(ctx, UserCreated{UserID: u.ID, Email: u.Email, Name: u.Name, Roles: u.Roles, Source: SourceSignUp})
}

// --- password reset -------------------------------------------------------

// RequestPasswordReset sends a LinkReset to the address, with
// AUTH__PASSWORD_RESET, when a live, enabled account has it. It answers
// alike — nil — whatever the address, and does the same work for each:
// one statement that issues the token only for an account. A second
// request within a minute sends nothing; the newest link is the only one
// that works.
func (m *Module) RequestPasswordReset(ctx context.Context, email string) error {
	if !m.cfg.PasswordReset {
		return errFlowOff("password reset", "AUTH__PASSWORD_RESET=true")
	}
	token := newSessionID()
	now := m.now()
	expires := now.Add(ResetLifetime)
	return m.db.Tx(ctx, func(ctx context.Context) error {
		var id, to, name string
		err := m.db.Conn(ctx).QueryRow(ctx, `WITH u AS (
				SELECT id, email, name FROM gosei_auth_users
				WHERE lower(email) = lower($1) AND deleted_at IS NULL AND disabled_at IS NULL),
			ins AS (
				INSERT INTO gosei_auth_tokens (hash, user_id, purpose, created_at, expires_at)
				SELECT $2, u.id, $3, $4, $5 FROM u
				WHERE NOT EXISTS (SELECT 1 FROM gosei_auth_tokens t WHERE t.user_id = u.id AND t.purpose = $3 AND t.used_at IS NULL AND t.created_at > $6)
				RETURNING user_id),
			del AS (DELETE FROM gosei_auth_tokens t USING ins WHERE t.user_id = ins.user_id AND t.purpose = $3 AND t.hash <> $2)
			SELECT u.id::text, u.email, u.name FROM u JOIN ins ON ins.user_id = u.id`,
			strings.TrimSpace(email), hashID(token), purposeReset, now, expires, now.Add(-linkInterval)).Scan(&id, &to, &name)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		m.log.InfoContext(ctx, "auth.password_reset.sent", "target_user", id)
		return m.deliver(ctx, Link{Kind: LinkReset, To: to, Name: name, URL: m.linkURL(ResetPasswordPath, token), ExpiresAt: expires})
	})
}

// ResetPassword sets a new password with the token of a LinkReset, from a
// page of the application, and signs the person in: every other session
// of the user ends, every other link sent to them dies, and an account
// still waiting for its verification is verified — the link went to its
// address. ErrInvalidToken when the token is unknown, used, expired, of
// another purpose or its user disabled; *PasswordError before the token
// is used up.
func (m *Module) ResetPassword(c fiber.Ctx, token, password string) (User, error) {
	f := m.fiberFacts(c)
	u, id, expires, err := m.resetPassword(c.Context(), token, password, client{ip: f.ip, userAgent: f.userAgent, previous: m.validID(f)})
	if err != nil {
		return User{}, err
	}
	c.Response().Header.Add("Set-Cookie", m.cookieFor(id, m.insecureOK(f.tls, f.host), expires))
	return u, nil
}

func (m *Module) resetPassword(ctx context.Context, token, password string, cl client) (User, string, time.Time, error) {
	if !m.cfg.PasswordReset {
		return User{}, "", time.Time{}, errFlowOff("password reset", "AUTH__PASSWORD_RESET=true")
	}
	if reason := checkPassword(password, m.cfg.MinPasswordLength); reason != "" {
		return User{}, "", time.Time{}, &PasswordError{Reason: reason}
	}
	hash, err := m.hasher.hash(ctx, password)
	if err != nil {
		return User{}, "", time.Time{}, err
	}
	var (
		u       User
		sid     string
		expires time.Time
	)
	err = m.db.Tx(ctx, func(ctx context.Context) error {
		userID, err := m.redeem(ctx, purposeReset, token)
		if err != nil {
			return err
		}
		if err := m.storePassword(ctx, userID, hash, nil, false); err != nil {
			return err
		}
		if _, err := m.verified(ctx, userID); err != nil {
			return err
		}
		u, sid, expires, err = m.startSession(ctx, userID, cl)
		return err
	})
	if err != nil {
		return User{}, "", time.Time{}, err
	}
	m.log.InfoContext(ctx, "auth.password_reset.done", "target_user", u.ID, "ip", cl.ip)
	return u, sid, expires, nil
}

// --- change of one's password ----------------------------------------------

// ChangePassword changes the password of the user signed in by the session
// of the request — the handler of the form of a page — after checking
// their current one: their other sessions end, this one stays. The
// refusals are those of PUT /v1/auth/me/password: 422 with the field
// error at body.currentPassword (not the current password) or
// body.newPassword (the rules), ErrTooManyAttempts after failures, 401
// for nobody, ErrNoAccount for a user signed in another way.
func (m *Module) ChangePassword(c fiber.Ctx, current, newPassword string) error {
	return m.changePassword(c.Context(), current, newPassword, m.validID(m.fiberFacts(c)))
}

// changePassword changes the password of the user of ctx and ends their
// sessions but the one with the ID keep.
func (m *Module) changePassword(ctx context.Context, current, newPassword, keep string) error {
	id, err := auth.Require(ctx)
	if err != nil {
		return err
	}
	var hash string
	err = m.db.Conn(ctx).QueryRow(ctx, `SELECT password_hash FROM gosei_auth_users WHERE id = $1 AND deleted_at IS NULL`, id.UserID).Scan(&hash)
	if err != nil {
		if invalidUUID(err) || errors.Is(err, pgx.ErrNoRows) {
			return ErrNoAccount
		}
		return err
	}
	key := "account:" + id.UserID
	if err := m.checkAttempts(ctx, []string{key}); err != nil {
		return err
	}
	ok, _, err := m.hasher.verify(ctx, current, hash)
	if err != nil {
		return err
	}
	if !ok {
		if err := m.fail(ctx, key, m.cfg.MaxFailures); err != nil {
			return err
		}
		return web.Invalid(web.FieldError("body.currentPassword", "is not your current password", nil))
	}
	var keepHash []byte
	if keep != "" {
		keepHash = hashID(keep)
	}
	err = m.setPassword(ctx, id.UserID, newPassword, keepHash, false)
	return fieldErrors(err, map[string]string{"password": "body.newPassword"})
}

// --- invitations --------------------------------------------------------------

// Invitation is an invitation that waits for its link to be followed. It
// never carries the token of the link.
type Invitation struct {
	ID        string    `json:"id" format:"uuid" doc:"Names the invitation: to revoke it"`
	Email     string    `json:"email" doc:"The address invited"`
	Name      string    `json:"name" doc:"The display name the person is offered; they may change it"`
	Roles     []string  `json:"roles" doc:"The roles the person gets, sorted"`
	InvitedBy string    `json:"invitedBy,omitempty" format:"uuid" doc:"The user who invited, when a user did"`
	CreatedAt time.Time `json:"createdAt" doc:"When it was sent, last"`
	ExpiresAt time.Time `json:"expiresAt" doc:"When its link stops working"`
}

const invitationColumns = `id::text, email, name, roles, coalesce(invited_by::text, ''), created_at, expires_at`

func scanInvitation(row pgx.Row) (Invitation, error) {
	var in Invitation
	err := row.Scan(&in.ID, &in.Email, &in.Name, &in.Roles, &in.InvitedBy, &in.CreatedAt, &in.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Invitation{}, ErrInvitationNotFound
	}
	if in.Roles == nil {
		in.Roles = []string{}
	}
	return in, err
}

// Invite invites an address with roles, with AUTH__SIGN_UP=invitation or
// open: it sends a LinkInvitation to it, which works once, for
// InvitationLifetime. Inviting an address again replaces its invitation —
// the roles, the name, the link: the old link dies. The holder of
// AUTH__ADMIN_ROLE signed in in ctx grants any role, as CreateUser does;
// another user signed in in ctx only roles they have themselves
// (*InputError at "roles"); with nobody in ctx — the command, a job — any.
// ErrEmailTaken when a user has the address.
func (m *Module) Invite(ctx context.Context, email, name string, roles []string) (Invitation, error) {
	in, _, err := m.invite(ctx, email, name, roles, true)
	return in, err
}

// invite invites an address and returns the URL of the link; send hands
// the link to the sender.
func (m *Module) invite(ctx context.Context, email, name string, roles []string, send bool) (Invitation, string, error) {
	if !m.invitations() {
		return Invitation{}, "", errFlowOff("invitations", "AUTH__SIGN_UP=invitation")
	}
	email, err := checkEmail(email)
	if err != nil {
		return Invitation{}, "", err
	}
	if name, err = checkName(name); err != nil {
		return Invitation{}, "", err
	}
	if err := auth.CheckRoles(roles); err != nil {
		return Invitation{}, "", &InputError{Field: "roles", Reason: err.Error()}
	}
	roles = auth.NormalizeRoles(roles)
	inviter, signedIn := auth.From(ctx)
	if signedIn && !inviter.HasRole(m.cfg.AdminRole) {
		// The administrator grants any role, as when creating a user;
		// another user — application code inviting on their behalf —
		// only the roles they have.
		for _, r := range roles {
			if !inviter.HasRole(r) {
				return Invitation{}, "", &InputError{Field: "roles", Reason: fmt.Sprintf("may not grant %q: you do not have that role yourself", r)}
			}
		}
	}
	var invitedBy *string
	if signedIn && uuidPattern.MatchString(inviter.UserID) {
		invitedBy = &inviter.UserID
	}
	token := newSessionID()
	now := m.now()
	expires := now.Add(InvitationLifetime)
	link := m.linkURL(InvitationPath, token)
	var in Invitation
	err = m.db.Tx(ctx, func(ctx context.Context) error {
		conn := m.db.Conn(ctx)
		var taken bool
		if err := conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM gosei_auth_users WHERE lower(email) = lower($1) AND deleted_at IS NULL AND NOT pending)`, email).Scan(&taken); err != nil {
			return err
		}
		if taken {
			return ErrEmailTaken
		}
		var err error
		in, err = scanInvitation(conn.QueryRow(ctx, `INSERT INTO gosei_auth_invitations (email, name, roles, invited_by, token_hash, created_at, expires_at)
			VALUES ($1, $2, $3, (SELECT id FROM gosei_auth_users WHERE id = $4::uuid), $5, $6, $7)
			ON CONFLICT ((lower(email))) DO UPDATE SET email = EXCLUDED.email, name = EXCLUDED.name, roles = EXCLUDED.roles,
			  invited_by = EXCLUDED.invited_by, token_hash = EXCLUDED.token_hash, created_at = EXCLUDED.created_at, expires_at = EXCLUDED.expires_at
			RETURNING `+invitationColumns, email, name, roles, invitedBy, hashID(token), now, expires))
		if err != nil || !send {
			return err
		}
		return m.deliver(ctx, Link{Kind: LinkInvitation, To: email, Name: name, URL: link, ExpiresAt: expires})
	})
	if err != nil {
		return Invitation{}, "", err
	}
	m.log.InfoContext(ctx, "auth.invitation.sent", "invitation", in.ID, "roles", in.Roles)
	return in, link, nil
}

// Invitations returns the invitations whose links still work, newest first.
func (m *Module) Invitations(ctx context.Context) ([]Invitation, error) {
	rows, err := m.db.Conn(ctx).Query(ctx, `SELECT `+invitationColumns+` FROM gosei_auth_invitations
		WHERE expires_at > $1 ORDER BY created_at DESC, id`, m.now())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Invitation{}
	for rows.Next() {
		in, err := scanInvitation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, in)
	}
	return out, rows.Err()
}

// RevokeInvitation deletes an invitation: its link dies.
// ErrInvitationNotFound when there is no such invitation.
func (m *Module) RevokeInvitation(ctx context.Context, id string) error {
	tag, err := m.db.Conn(ctx).Exec(ctx, `DELETE FROM gosei_auth_invitations WHERE id = $1`, id)
	if invalidUUID(err) || err == nil && tag.RowsAffected() == 0 {
		return ErrInvitationNotFound
	}
	if err == nil {
		m.log.InfoContext(ctx, "auth.invitation.revoked", "invitation", id)
	}
	return err
}

// invitationByToken is the live invitation of a token, without using it
// up: what the page of the link shows.
func (m *Module) invitationByToken(ctx context.Context, token string) (Invitation, error) {
	in, err := scanInvitation(m.db.Conn(ctx).QueryRow(ctx, `SELECT `+invitationColumns+` FROM gosei_auth_invitations
		WHERE token_hash = $1 AND expires_at > $2`, hashID(token), m.now()))
	if errors.Is(err, ErrInvitationNotFound) {
		return Invitation{}, ErrInvalidToken
	}
	return in, err
}

// AcceptInvitation accepts an invitation with the token of its link, from
// a page of the application: it creates the user with the address and the
// roles of the invitation, the password and the display name ("" keeps the
// one of the invitation), and signs them in. UserCreated is published.
// ErrInvalidToken when the token is unknown, used, revoked or expired;
// ErrEmailTaken when the address got an account meanwhile (the invitation
// stays); *PasswordError and *InputError before the token is used up.
func (m *Module) AcceptInvitation(c fiber.Ctx, token, name, password string) (User, error) {
	f := m.fiberFacts(c)
	u, id, expires, err := m.acceptInvitation(c.Context(), token, name, password, client{ip: f.ip, userAgent: f.userAgent, previous: m.validID(f)})
	if err != nil {
		return User{}, err
	}
	c.Response().Header.Add("Set-Cookie", m.cookieFor(id, m.insecureOK(f.tls, f.host), expires))
	return u, nil
}

func (m *Module) acceptInvitation(ctx context.Context, token, name, password string, cl client) (User, string, time.Time, error) {
	if !m.invitations() {
		return User{}, "", time.Time{}, errFlowOff("invitations", "AUTH__SIGN_UP=invitation")
	}
	name, err := checkName(name)
	if err != nil {
		return User{}, "", time.Time{}, err
	}
	if reason := checkPassword(password, m.cfg.MinPasswordLength); reason != "" {
		return User{}, "", time.Time{}, &PasswordError{Reason: reason}
	}
	hash, err := m.hasher.hash(ctx, password)
	if err != nil {
		return User{}, "", time.Time{}, err
	}
	var (
		u       User
		sid     string
		expires time.Time
	)
	err = m.db.Tx(ctx, func(ctx context.Context) error {
		conn := m.db.Conn(ctx)
		in, err := scanInvitation(conn.QueryRow(ctx, `DELETE FROM gosei_auth_invitations WHERE token_hash = $1 AND expires_at > $2
			RETURNING `+invitationColumns, hashID(token), m.now()))
		if errors.Is(err, ErrInvitationNotFound) {
			return ErrInvalidToken
		}
		if err != nil {
			return err
		}
		if name == "" {
			name = in.Name
		}
		// An account of the open sign-up that never verified the address
		// gives way: the invitation went to the same address.
		if _, err := conn.Exec(ctx, `UPDATE gosei_auth_users SET deleted_at = $2 WHERE lower(email) = lower($1) AND deleted_at IS NULL AND pending`, in.Email, m.now()); err != nil {
			return err
		}
		created, err := m.insertUser(ctx, in.Email, name, hash, in.Roles, false)
		if err != nil {
			return err
		}
		if err := m.publish(ctx, UserCreated{UserID: created.ID, Email: created.Email, Name: created.Name, Roles: created.Roles, Source: SourceInvitation}); err != nil {
			return err
		}
		u, sid, expires, err = m.startSession(ctx, created.ID, cl)
		return err
	})
	if err != nil {
		return User{}, "", time.Time{}, err
	}
	m.log.InfoContext(ctx, "auth.invitation.accepted", "target_user", u.ID, "roles", u.Roles, "ip", cl.ip)
	return u, sid, expires, nil
}

// --- the pages and the rest of the module ---------------------------------

// checkFlows is what Start checks: a flow that sends links needs the
// address of the site and a way to deliver them, and its pages need their
// templates.
func (m *Module) checkFlows() error {
	if !m.delivers() {
		return nil
	}
	var on []string
	if m.invitations() {
		on = append(on, "AUTH__SIGN_UP="+m.cfg.SignUp)
	}
	if m.cfg.PasswordReset {
		on = append(on, "AUTH__PASSWORD_RESET")
	}
	flows := strings.Join(on, " and ")
	if m.cfg.BaseURL == "" {
		return fmt.Errorf("session: %s send links, which start with the address of the site: set AUTH__BASE_URL (the address people open, such as https://app.example.com)", flows)
	}
	if m.send == nil && !m.cfg.LogLinks {
		return fmt.Errorf("session: %s send links, and nothing delivers them: give session.New the option session.WithSender with a function that mails them (see \"Delivering the links\" in docs/auth.md), or, in development, set AUTH__LOG_LINKS=true to have them written to the log", flows)
	}
	if !m.pages || m.views == nil {
		return nil
	}
	var missing []string
	// A site of the earlier layout has its sign-in at the top of its
	// templates, and is told where its own are.
	earlier := !m.views.Has(templateDir+SignInTemplate) && m.views.Has(SignInTemplate)
	for _, p := range m.flowPages() {
		if m.has(p.template) {
			continue
		}
		if earlier {
			missing = append(missing, "internal/site/templates/"+p.template+".html")
		} else {
			missing = append(missing, "templates/"+templateDir+p.template+".html")
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("session: %s serve pages (session.WithPages) whose templates the site does not have: add %s (see \"Pages\" in docs/auth.md)", flows, strings.Join(missing, ", "))
	}
	return nil
}

// Start implements gosei.Starter: see checkFlows.
func (m *Module) Start(context.Context) error { return m.checkFlows() }

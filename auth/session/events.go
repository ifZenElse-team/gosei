package session

// The events of the accounts, published through the publisher given with
// WithPublisher, in the transaction of the change when the publisher is the
// outbox. None carries a password, a session ID or a token.

// UserCreated is published when a user is created and can sign in: by an
// administrator or the command, by accepting an invitation, or by
// verifying the address of a sign-up (not when the sign-up is made: an
// account that never verifies its address is never a user).
type UserCreated struct {
	UserID string   `json:"userId"`
	Email  string   `json:"email"`
	Name   string   `json:"name"`
	Roles  []string `json:"roles"`
	Source string   `json:"source"` // SourceAdmin, SourceInvitation or SourceSignUp
}

// The ways a user comes to be: UserCreated.Source.
const (
	SourceAdmin      = "admin"
	SourceInvitation = "invitation"
	SourceSignUp     = "sign_up"
)

// EventName implements events.Event.
func (UserCreated) EventName() string { return "auth.user_created" }

// SignedIn is published when a user signs in.
type SignedIn struct {
	UserID    string `json:"userId"`
	IP        string `json:"ip"`
	UserAgent string `json:"userAgent"`
}

// EventName implements events.Event.
func (SignedIn) EventName() string { return "auth.signed_in" }

// PasswordChanged is published when the password of a user changes: by the
// user (ByAdmin false) or by an administrator or the command (true).
type PasswordChanged struct {
	UserID  string `json:"userId"`
	ByAdmin bool   `json:"byAdmin"`
}

// EventName implements events.Event.
func (PasswordChanged) EventName() string { return "auth.password_changed" }

// RolesChanged is published when the roles of a user change.
type RolesChanged struct {
	UserID string   `json:"userId"`
	Roles  []string `json:"roles"`
}

// EventName implements events.Event.
func (RolesChanged) EventName() string { return "auth.roles_changed" }

// UserDisabled is published when a user is disabled; their sessions have
// ended.
type UserDisabled struct {
	UserID string `json:"userId"`
}

// EventName implements events.Event.
func (UserDisabled) EventName() string { return "auth.user_disabled" }

// UserEnabled is published when a disabled user is enabled again.
type UserEnabled struct {
	UserID string `json:"userId"`
}

// EventName implements events.Event.
func (UserEnabled) EventName() string { return "auth.user_enabled" }

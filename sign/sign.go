// Package sign issues and verifies signed tokens: compact, tamper-proof
// values an application hands out and takes back without storing them —
// the link to unsubscribe in an e-mail, a one-click confirmation, the URL
// of a download, the reference in a tracked link.
//
//	signer := sign.New(cfg.Sign) // SIGN__SECRET, SIGN__PREVIOUS_SECRETS
//	app.Use(signer, newsletter.New(db, signer))
//
//	// in the module
//	token := signer.Issue("newsletter.unsubscribe", subscriberID[:])
//	link := baseURL + "/unsubscribe?token=" + token
//
//	payload, err := signer.Verify("newsletter.unsubscribe", token)
//	if err != nil { … } // sign.ErrInvalid, or sign.ErrExpired
//
// A token is bound to its purpose: one issued for "newsletter.unsubscribe"
// never verifies for "orders.download", so one secret serves every kind of
// token of the application. It carries its payload in the clear — signed,
// not encrypted: never put into it what the holder of the link must not
// read. It may expire (ExpiresIn); without an expiry it is valid for as
// long as its secret is, which is what a link in an old e-mail needs.
//
// The secret rotates: tokens are signed with Config.Secret and verified
// with it and with Config.PreviousSecrets, so moving the secret to the
// previous ones keeps every token issued with it working.
//
// A token is base64url without padding (safe in a URL, a path segment, a
// header or a cookie): a version byte, the expiry (when there is one), the
// payload and 16 bytes of HMAC-SHA256 — 128 bits, so a token cannot be
// forged or altered without the secret but by a guess with a chance of
// 2⁻¹²⁸. The MAC covers the version, the purpose, the expiry and the
// payload, under a key derived from the secret for this package alone,
// and is compared in constant time. A token of 16 bytes of payload (a
// UUID) without expiry is 44 characters.
package sign

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/config"
)

// Config is the configuration of a Signer. Embed it as a section of the
// application config, marked required where the application cannot do
// without it:
//
//	type Config struct {
//		Sign sign.Config `required:"SECRET"` // SIGN__SECRET, SIGN__PREVIOUS_SECRETS
//	}
//
// The values are secrets: they are marked so, and never appear in an
// error, a log record or the output of the env command.
type Config struct {
	// Secret signs the tokens, and verifies them. Changing it invalidates
	// every token issued with it, unless the old value moves to
	// PreviousSecrets.
	Secret string `secret:"true" doc:"key that signs the tokens of the application (links in e-mail, confirmations, downloads): at least 32 random characters (openssl rand -base64 32)"`
	// PreviousSecrets verify the tokens they signed, while those are in
	// use.
	PreviousSecrets []string `secret:"true" doc:"earlier keys of the secret, comma-separated: the tokens they signed keep working"`
}

// MinSecretLen is the shortest secret Config accepts, in bytes.
const MinSecretLen = 32

// Validate implements config.Validator: a secret that is set has at least
// MinSecretLen characters. An empty secret is not a problem of the shape;
// Start refuses it.
func (c *Config) Validate() error {
	var problems []error
	if c.Secret != "" && len(c.Secret) < MinSecretLen {
		problems = append(problems, config.Invalid("Secret", fmt.Sprintf("must be at least %d characters", MinSecretLen)))
	}
	for i, p := range c.PreviousSecrets {
		if len(p) < MinSecretLen {
			problems = append(problems, config.Invalid("PreviousSecrets", fmt.Sprintf("has a key (number %d) shorter than %d characters", i+1, MinSecretLen)))
		}
	}
	return errors.Join(problems...)
}

// Errors of Verify. A token that fails is either: nothing tells an invalid
// token apart further, so that a client learns nothing by altering one.
var (
	// ErrInvalid is returned for a token that was not issued by this
	// application for this purpose: malformed, cut, altered, issued for
	// another purpose or with a secret that is no longer known.
	ErrInvalid = errors.New("sign: the token is not valid")
	// ErrExpired is returned for a token that was issued by this
	// application for this purpose and whose expiry has passed. Only a
	// token with a valid signature can be expired.
	ErrExpired = errors.New("sign: the token has expired")
)

// Limits of a token.
const (
	// MaxPayload is the largest payload of a token, in bytes.
	MaxPayload = 2048
	// MaxPurpose is the longest purpose, in bytes.
	MaxPurpose = 255
)

const (
	macSize = 16
	// The versions of the format: the first byte of a token.
	versionPlain   = 1 // payload | MAC
	versionExpires = 2 // expiry (uvarint, Unix seconds) | payload | MAC
	// keyContext derives the key of this package from the secret, so that
	// a secret also used for something else never yields the same MACs.
	keyContext = "gosei/sign v1"
)

// Signer issues and verifies tokens. It is a gosei module named "sign":
// registered with app.Use, its Start refuses to start the application
// without a secret, so that a missing setting is found at start rather
// than at the first link. Not registered — in a test — it works the same.
// It is safe for concurrent use.
type Signer struct {
	keys     [][]byte // derived; the first signs, all verify
	cfgErr   error    // an invalid Config: fails Init
	noSecret error    // no secret: fails Start
	now      func() time.Time
}

// Option configures a Signer.
type Option func(*Signer)

// WithClock replaces time.Now as the clock of expiries, so that a test
// moves time on instead of sleeping.
func WithClock(now func() time.Time) Option {
	return func(s *Signer) { s.now = now }
}

// New returns the signer of cfg. An invalid Config fails Init, and Issue
// panics while the signer has no valid secret; Verify then refuses every
// token.
func New(cfg Config, opts ...Option) *Signer {
	s := &Signer{now: time.Now}
	for _, opt := range opts {
		opt(s)
	}
	if err := cfg.Validate(); err != nil {
		s.cfgErr = fmt.Errorf("sign: %w", err)
		return s
	}
	if cfg.Secret == "" {
		s.noSecret = errors.New("sign: no secret to sign tokens with: set the Secret of its sign.Config section to at least 32 random characters")
		return s
	}
	for _, secret := range append([]string{cfg.Secret}, cfg.PreviousSecrets...) {
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(keyContext))
		s.keys = append(s.keys, mac.Sum(nil))
	}
	return s
}

// Name implements gosei.Module.
func (s *Signer) Name() string { return "sign" }

// Init fails when the configuration is invalid (a secret too short). An
// empty secret does not fail it: the commands of the binary run without.
func (s *Signer) Init(*gosei.App) error { return s.cfgErr }

// Start refuses to start without a secret.
func (s *Signer) Start(context.Context) error { return s.noSecret }

// IssueOption configures a token.
type IssueOption func(*issue)

type issue struct {
	in time.Duration
	at time.Time
}

// ExpiresIn makes the token expire d after it is issued (d > 0). The
// expiry is kept in whole seconds, rounded up.
func ExpiresIn(d time.Duration) IssueOption {
	if d <= 0 {
		panic(fmt.Sprintf("sign.ExpiresIn(%s): give a positive duration", d))
	}
	return func(i *issue) { i.in, i.at = d, time.Time{} }
}

// ExpiresAt makes the token expire at t, in whole seconds rounded up.
func ExpiresAt(t time.Time) IssueOption {
	return func(i *issue) { i.in, i.at = 0, t }
}

// Issue returns a token of the payload for the purpose. The purpose is a
// constant of the code — "newsletter.unsubscribe" — 1 to MaxPurpose bytes;
// the payload is at most MaxPayload bytes, possibly empty. Issue panics on
// a purpose or a payload out of those bounds, and while the signer has no
// valid secret: mistakes of the code or of the configuration, which a
// registered signer reports at start.
func (s *Signer) Issue(purpose string, payload []byte, opts ...IssueOption) string {
	if err := cmp.Or(s.cfgErr, s.noSecret); err != nil {
		panic(err.Error())
	}
	checkPurpose(purpose)
	if len(payload) > MaxPayload {
		panic(fmt.Sprintf("sign: a payload of %d bytes for %q; a token carries at most %d", len(payload), purpose, MaxPayload))
	}
	var o issue
	for _, opt := range opts {
		opt(&o)
	}
	b := make([]byte, 0, 1+binary.MaxVarintLen64+len(payload)+macSize)
	at := o.at
	if o.in > 0 {
		at = s.now().Add(o.in)
	}
	if at.IsZero() {
		b = append(b, versionPlain)
	} else {
		unix := at.Unix()
		if at.Nanosecond() > 0 {
			unix++
		}
		b = append(b, versionExpires)
		b = binary.AppendUvarint(b, uint64(max(unix, 0)))
	}
	b = append(b, payload...)
	b = append(b, mac(s.keys[0], purpose, b)...)
	return base64.RawURLEncoding.EncodeToString(b)
}

// Verify returns the payload of a token issued for the purpose by this
// application with one of its secrets: ErrExpired for one whose expiry
// has passed, ErrInvalid for anything else that does not verify. A token
// longer than any token can be is refused before it is decoded.
func (s *Signer) Verify(purpose, token string) ([]byte, error) {
	if len(s.keys) == 0 {
		return nil, ErrInvalid
	}
	checkPurpose(purpose)
	if base64.RawURLEncoding.DecodedLen(len(token)) > 1+binary.MaxVarintLen64+MaxPayload+macSize {
		return nil, ErrInvalid
	}
	b, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(b) < 1+macSize {
		return nil, ErrInvalid
	}
	signed, sum := b[:len(b)-macSize], b[len(b)-macSize:]
	var (
		payload []byte
		expires int64 = -1
	)
	switch signed[0] {
	case versionPlain:
		payload = signed[1:]
	case versionExpires:
		v, n := binary.Uvarint(signed[1:])
		if n <= 0 || v > 1<<62 {
			return nil, ErrInvalid
		}
		expires, payload = int64(v), signed[1+n:]
	default:
		return nil, ErrInvalid
	}
	valid := false
	for _, key := range s.keys {
		if hmac.Equal(sum, mac(key, purpose, signed)) {
			valid = true
			break
		}
	}
	if !valid {
		return nil, ErrInvalid
	}
	if expires >= 0 && s.now().Unix() >= expires {
		return nil, ErrExpired
	}
	return bytes.Clone(payload), nil
}

// mac is the MAC of a token: the purpose, length-prefixed so that no
// purpose and payload can be read as another, then what the token holds
// before the MAC.
func mac(key []byte, purpose string, signed []byte) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte{byte(len(purpose))})
	h.Write([]byte(purpose))
	h.Write(signed)
	return h.Sum(nil)[:macSize]
}

func checkPurpose(purpose string) {
	if purpose == "" || len(purpose) > MaxPurpose {
		panic(fmt.Sprintf("sign: the purpose %q must be 1 to %d bytes, a constant of the code such as \"newsletter.unsubscribe\"", purpose, MaxPurpose))
	}
}

// Token is the typed view of the tokens of one purpose: the payload is a
// value of T, encoded to JSON. Build it with Of.
type Token[T any] struct {
	signer  *Signer
	purpose string
}

// Of returns the tokens of the purpose carrying values of T:
//
//	type unsubscribe struct {
//		Subscriber uuid.UUID `json:"s"`
//		Mailing    uuid.UUID `json:"m"`
//	}
//	links := sign.Of[unsubscribe](signer, "newsletter.unsubscribe")
//	token, err := links.Issue(unsubscribe{Subscriber: id, Mailing: mailing})
//	ref, err := links.Verify(token)
//
// JSON is longer than bytes laid out by hand — short field names help —
// and the value must encode to at most MaxPayload bytes. Of panics on an
// invalid purpose.
func Of[T any](s *Signer, purpose string) Token[T] {
	checkPurpose(purpose)
	return Token[T]{signer: s, purpose: purpose}
}

// Issue returns a token of v. It fails when v does not encode to JSON or
// is longer than MaxPayload; it panics like Signer.Issue without a secret.
func (t Token[T]) Issue(v T, opts ...IssueOption) (string, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("sign: a value of %q does not encode to JSON: %w", t.purpose, err)
	}
	if len(data) > MaxPayload {
		return "", fmt.Errorf("sign: a value of %q encodes to %d bytes; a token carries at most %d", t.purpose, len(data), MaxPayload)
	}
	return t.signer.Issue(t.purpose, data, opts...), nil
}

// Verify returns the value of a token, with the errors of Signer.Verify;
// a token whose payload does not decode into T is ErrInvalid.
func (t Token[T]) Verify(token string) (T, error) {
	var v T
	data, err := t.signer.Verify(t.purpose, token)
	if err != nil {
		return v, err
	}
	if err := json.Unmarshal(data, &v); err != nil {
		var zero T
		return zero, ErrInvalid
	}
	return v, nil
}

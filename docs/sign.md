# Signed tokens

Package `github.com/ifzenelse-team/gosei/sign` (core, standard library
only): compact, tamper-proof tokens an application hands out and takes
back **without storing them** — the link to unsubscribe in an e-mail, a
one-click confirmation, the URL of a download, the reference in a tracked
link. A campaign of a million e-mails costs no row per link.

```go
// main.go
import "github.com/ifzenelse-team/gosei/sign"

signer := sign.New(cfg.Sign)                 // SIGN__SECRET, SIGN__PREVIOUS_SECRETS
app.Use(signer, newsletter.New(db, signer))  // a module: Start checks the secret

token := signer.Issue("newsletter.unsubscribe", subscriberID[:])
payload, err := signer.Verify("newsletter.unsubscribe", token)
```

What it is not: a session or a password reset. A token of `sign` is valid
for as long as its secret (or its expiry); it cannot be revoked one by one
and can be used any number of times. For a single-use token that a user
can end — a password reset, an invitation — store it, as `auth/session`
does for its flows and with `IssueToken`.

## Configuration

`sign.Config`, a section of the application config, required where the
application cannot do without it:

```go
type Config struct {
	App  gosei.Config
	Web  web.Config
	Sign sign.Config `required:"SECRET"`
}
```

| Variable | Meaning |
|----------|---------|
| `SIGN__SECRET` | the key that signs: at least 32 random characters (`openssl rand -base64 32`) |
| `SIGN__PREVIOUS_SECRETS` | earlier keys, comma-separated: the tokens they signed keep verifying |

Both are marked secret: `gosei env` and the logs never show them, and no
error quotes them. `Validate` checks the length of what is given; the
signer, registered with `app.Use`, refuses to start without a secret —
the commands of the binary (`routes`, `openapi`) run without one.

**Rotation.** Tokens are signed with `SECRET` and verified with it and
with `PREVIOUS_SECRETS`. To rotate: move the current value to
`PREVIOUS_SECRETS`, set a new `SECRET`, deploy; drop the old one once its
tokens no longer matter (never, for links in e-mails that must keep
working; after the longest expiry, for tokens that expire).

## Issue and verify

| | |
|---|---|
| `signer.Issue(purpose, payload, opts...) string` | a token of the payload (up to 2048 bytes) for the purpose |
| `signer.Verify(purpose, token) ([]byte, error)` | the payload; `sign.ErrInvalid` or `sign.ErrExpired` |
| `sign.ExpiresIn(d)`, `sign.ExpiresAt(t)` | an expiry, in whole seconds rounded up; without one, a token is valid for as long as its secret |
| `sign.Compact[T](signer, purpose)` | the typed view of a value of fixed size — IDs, numbers — laid out in bytes, a `sign.CompactToken[T]`: `Issue(v T) string` (it cannot fail), `Verify(token) (T, error)` |
| `sign.Of[T](signer, purpose)` | the same view of any value, encoded to JSON |

- **The purpose binds a token.** A token issued for
  `"newsletter.unsubscribe"` never verifies for `"orders.download"`, so one
  secret serves every kind of token of the application. The purpose is a
  constant of the code, `<module>.<what>`.
- **The payload is signed, not encrypted.** Whoever holds the link can
  decode it. Put IDs into it, never what the holder must not read.
- **`ErrExpired` only for a valid token.** A token that was altered, cut,
  issued for another purpose or with an unknown secret is `ErrInvalid` —
  nothing more is told, so a client learns nothing by trying. An expired
  token is one this application issued: the page can say "this link has
  expired, ask for a new one".
- **The format.** base64url without padding — safe in a path segment, a
  query, a header, a cookie: a version byte, the expiry when there is one,
  the payload and 16 bytes of HMAC-SHA256 over the purpose, the expiry and
  the payload, under a key derived from the secret for this package alone.
  128 bits: a token cannot be forged or altered without the secret but by
  a guess with a chance of 2⁻¹²⁸. A token of a UUID without expiry is 44
  characters.
- Verification compares in constant time, refuses a token longer than any
  token can be before decoding it, and returns a payload the caller may
  keep.

## Typed payloads: Compact or Of

A link usually names rows: a subscriber and a mailing, an order, a file.
`sign.Compact[T]` carries such a value laid out in bytes; `sign.Of[T]`
carries any value as JSON.

```go
type unsubscribeRef struct {
	Subscriber uuid.UUID
	Mailing    uuid.UUID
}
links := sign.Compact[unsubscribeRef](signer, "newsletter.unsubscribe")
token := links.Issue(unsubscribeRef{Subscriber: id, Mailing: mailing})
ref, err := links.Verify(token)
```

| Payload | `Compact` | `Of` (JSON) |
|---------|-----------|-------------|
| one UUID | 44 characters | 74 |
| two UUIDs | 66 | 139 (`json:"s"`, `json:"m"`) |
| two UUIDs and a `uint16` | 68 | 147–152 |

- **`Compact` takes a value of fixed size**: a struct or an array of
  `uuid.UUID` (or any `[16]byte`), integers of a fixed size (`uint16`,
  `int64` — not `int`), bools, floats, and arrays and structs of them,
  every field exported. The layout is that of `encoding/binary`,
  big-endian: the fields in their order, without names — what a payload
  packed by hand is (a `MarshalBinary` of the type is not used).
  `Compact` panics on any other type (a string, a slice, a pointer, `int`):
  a mistake of the code, found when the module is built. So every value
  of the type encodes, and its `Issue` returns the token alone, with no
  error to handle. An optional ID is the zero UUID.
- **`Of` takes anything JSON encodes** — strings, slices, optional fields —
  up to 2048 bytes, and is about twice as long; keep its field names short.
  Its `Issue` returns an error: a value that does not encode, or one too
  long, is known only when it is issued.
- **The type is the format.** Adding or resizing a field of a `Compact`
  type makes the tokens issued before invalid (a payload of another size
  never decodes); swapping two fields of one size would read them into the
  wrong fields. For links that must keep working, give the changed type a
  new purpose (`newsletter.unsubscribe.v2`) and verify both while the old
  links matter. A field added to a type of `Of` is absent from the tokens
  issued before and decodes as its zero value.
- **A token of one encoding never verifies as another**, even for the same
  purpose: a token of `Compact` is refused by `Of` and by
  `signer.Verify`, and their tokens by `Compact`; the encoding is part of
  what the MAC covers. (A token of `Of` is a token of
  `signer.Issue(purpose, jsonOfV)`.)

## An unsubscribe link

The newsletter module puts a link into every e-mail; the link works
without a session, for ever, and names the subscriber and the mailing:

```go
// internal/newsletter/internal/core/links.go
const purposeUnsubscribe = "newsletter.unsubscribe"

type unsubscribeRef struct {
	Subscriber uuid.UUID
	Mailing    uuid.UUID
}

type Links struct {
	tokens  sign.CompactToken[unsubscribeRef]
	baseURL string
}

func NewLinks(signer *sign.Signer, baseURL string) *Links {
	return &Links{tokens: sign.Compact[unsubscribeRef](signer, purposeUnsubscribe), baseURL: baseURL}
}

// Unsubscribe is the URL of the link in an e-mail of the mailing.
func (l *Links) Unsubscribe(subscriber, mailing uuid.UUID) string {
	return l.baseURL + "/v1/newsletter/unsubscribe/" + l.tokens.Issue(unsubscribeRef{Subscriber: subscriber, Mailing: mailing})
}

// internal/newsletter/internal/core/handler.go
type UnsubscribeInput struct {
	Token string `path:"token" maxLength:"512"`
}

func (h *Handler) Unsubscribe(ctx context.Context, in *UnsubscribeInput) (*struct{}, error) {
	ref, err := h.links.tokens.Verify(in.Token)
	if err != nil {
		return nil, web.NotFound(CodeLinkNotFound, "this link is not known: open it again from the e-mail")
	}
	return nil, h.service.Unsubscribe(ctx, ref.Subscriber, ref.Mailing)
}

// internal/newsletter/module.go
huma.Post(api, "/unsubscribe/{token}", m.handler.Unsubscribe, func(op *huma.Operation) {
	op.OperationID, op.Summary = "newsletter-unsubscribe", "Unsubscribe by the link of an e-mail"
	op.DefaultStatus = http.StatusNoContent
}, web.Public(), web.RateLimit(30, time.Minute, web.ByIP()),
	web.ErrorCodes(http.StatusNotFound, core.CodeLinkNotFound))
```

The operation is public — the reader of an e-mail has no account — and
the token is its proof; the rate limit keeps a client from trying tokens
by the thousand (each try is one HMAC, no query). A link that is opened
by a mail scanner should not change anything by a `GET`: the e-mail links
to a page whose button sends the `POST` (and RFC 8058's
`List-Unsubscribe-Post` lets the mail client send it).

A confirmation link that expires is the same with an option:

```go
token := signer.Issue("accounts.confirm-email", userID[:], sign.ExpiresIn(24*time.Hour))
```

## Moving from tokens of your own

An application that signed its links by hand before it took `sign` has
links in mail people keep: an unsubscribe link must work for 30 days after
its mail at least (CAN-SPAM), and a person may click one a year later. Such
an application **issues only tokens of `sign` and verifies both**, the
earlier format after `sign`'s, until the earlier links no longer matter.
Here, a mailing application whose earlier unsubscribe token was the
subscriber's ID and an HMAC-SHA256 of it under its own key, cut to 16
bytes:

```go
// internal/subscribers/internal/core/token.go
type Tokens struct {
	tokens sign.Token[unsubscribe]
	legacy [][]byte // SUBSCRIBERS__TOKEN_SECRET and its previous keys; none: no earlier token verifies
}

func (t *Tokens) Verify(token string) (id, mailing uuid.UUID, err error) {
	u, err := t.tokens.Verify(token)
	if errors.Is(err, sign.ErrInvalid) {
		return t.verifyLegacy(token) // the earlier format: remove with it (below)
	}
	if err != nil {
		return uuid.Nil, uuid.Nil, ErrInvalidToken
	}
	return u.Subscriber, u.Mailing, nil
}

// The earlier format, verified only, for the links of mail sent before
// sign: the subscriber's ID and an HMAC-SHA256 of it under
// SUBSCRIBERS__TOKEN_SECRET, cut to 128 bits. Remove this — the function,
// the call above and the setting — no earlier than a year after the last
// mailing sent before the move (2026-12-10).
func (t *Tokens) verifyLegacy(token string) (id, mailing uuid.UUID, err error) {
	if base64.RawURLEncoding.DecodedLen(len(token)) != 32 {
		return uuid.Nil, uuid.Nil, ErrInvalidToken // before decoding: a long string costs nothing
	}
	b, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(b) != 32 {
		return uuid.Nil, uuid.Nil, ErrInvalidToken
	}
	for _, key := range t.legacy {
		h := hmac.New(sha256.New, key)
		h.Write([]byte("mailer.subscribers.unsubscribe.v1:"))
		h.Write(b[:16])
		if hmac.Equal(b[16:], h.Sum(nil)[:16]) {
			return uuid.UUID(b[:16]), uuid.Nil, nil
		}
	}
	return uuid.Nil, uuid.Nil, ErrInvalidToken
}
```

What keeps the earlier format from becoming a way around `sign`:

- **Only on `sign.ErrInvalid`.** An expired token is one `sign` issued: it
  is `ErrExpired`, never handed to the earlier verifier.
- **The earlier verifier answers yes only where a MAC compared equal**,
  with `hmac.Equal`, under a key of its own setting. Every other path —
  a length, a decoding, no key at all — is `ErrInvalidToken`; with the
  setting empty, no earlier token verifies.
- **One verifier per purpose**, called from the module that owns the
  purpose, with the context string of the earlier format: an earlier token
  of one kind never verifies as another.
- **The length is checked before decoding**, and the payload it returns is
  read like `sign`'s, so the code after `Verify` does not know which format
  it came from.
- **Its tests make earlier tokens by hand** and prove that they verify
  under each key, and that one altered, of an unknown key or without the
  setting does not.

The removal is one function, the line that calls it and the setting, on
the date the comment names.

`sign` has no option for this: the earlier verifier is the application's
code whatever the API (the call above is the whole saving), and `sign`
cannot tell an earlier token from its own by its shape — an earlier format
may begin with the byte `1`, as `sign`'s tokens do — so a hook could only
run after `ErrInvalid`, which the three lines above already say.

## Testing

```go
signer := sign.New(sign.Config{Secret: "a secret of the tests, at least 32 chars"},
	sign.WithClock(clock.Now))
```

`sign.WithClock` gives the signer the clock of the test
(`cachetest.NewClock()`), so that an expiry is tested by moving the clock,
not by sleeping. A test checks the refusals through the API of the module:
an altered token (one character changed) is a 404, an expired one too.

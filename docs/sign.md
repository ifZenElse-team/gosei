# Signed tokens

Package `github.com/ifzenelse-team/gosei/sign` (core, standard library
only): compact, tamper-proof tokens an application hands out and takes
back **without storing them** — the link to unsubscribe in an e-mail, a
one-click confirmation, the URL of a download, the reference in a tracked
link. A campaign of a million e-mails costs no row per link.

```go
signer := sign.New(cfg.Sign)                 // SIGN__SECRET, SIGN__PREVIOUS_SECRETS
app.Use(signer, newsletter.New(db, signer))  // a module: Start checks the secret

token := signer.Issue("newsletter.unsubscribe", subscriberID[:])
payload, err := signer.Verify("newsletter.unsubscribe", token)
```

What it is not: a session or a password reset. A token of `sign` is valid
for as long as its secret (or its expiry); it cannot be revoked one by one
and can be used any number of times. For a single-use token that a user
can end — a password reset, an invitation — store it, as `auth/session`
does with `IssueToken`.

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
| `sign.Of[T](signer, purpose)` | the typed view: `Issue(v T) (string, error)`, `Verify(token) (T, error)`; the payload is the JSON of `v` |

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
  characters; the typed view's JSON is longer, so keep its field names
  short (`json:"s"`).
- Verification compares in constant time, refuses a token longer than any
  token can be before decoding it, and returns a payload the caller may
  keep.

## An unsubscribe link

The newsletter module puts a link into every e-mail; the link works
without a session, for ever, and names the subscriber and the mailing:

```go
// internal/newsletter/internal/core/links.go
const purposeUnsubscribe = "newsletter.unsubscribe"

type unsubscribeRef struct {
	Subscriber uuid.UUID `json:"s"`
	Mailing    uuid.UUID `json:"m"`
}

type Links struct {
	tokens  sign.Token[unsubscribeRef]
	baseURL string
}

func NewLinks(signer *sign.Signer, baseURL string) *Links {
	return &Links{tokens: sign.Of[unsubscribeRef](signer, purposeUnsubscribe), baseURL: baseURL}
}

// Unsubscribe is the URL of the link in an e-mail of the mailing.
func (l *Links) Unsubscribe(subscriber, mailing uuid.UUID) (string, error) {
	token, err := l.tokens.Issue(unsubscribeRef{Subscriber: subscriber, Mailing: mailing})
	if err != nil {
		return "", err
	}
	return l.baseURL + "/v1/newsletter/unsubscribe/" + token, nil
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
	return nil, mapErr(h.service.Unsubscribe(ctx, ref.Subscriber, ref.Mailing))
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

## Testing

```go
signer := sign.New(sign.Config{Secret: "a secret of the tests, at least 32 chars"},
	sign.WithClock(clock.Now))
```

`sign.WithClock` gives the signer the clock of the test
(`cachetest.NewClock()`), so that an expiry is tested by moving the clock,
not by sleeping. A test checks the refusals through the API of the module:
an altered token (one character changed) is a 404, an expired one too.

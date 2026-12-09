package sign_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei/cache/cachetest"
	"github.com/ifzenelse-team/gosei/config"
	"github.com/ifzenelse-team/gosei/goseitest"
	"github.com/ifzenelse-team/gosei/sign"
)

const (
	secret    = "the secret of the application, 32+"
	oldSecret = "the secret of last year, also 32+ long"
)

func newSigner(t *testing.T, cfg sign.Config, opts ...sign.Option) *sign.Signer {
	t.Helper()
	s := sign.New(cfg, opts...)
	if err := s.Init(goseitest.New()); err != nil {
		t.Fatal(err)
	}
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestATokenCarriesItsPayload(t *testing.T) {
	s := newSigner(t, sign.Config{Secret: secret})
	payload := []byte{0, 1, 2, 0xff, 'x'}
	token := s.Issue("newsletter.unsubscribe", payload)
	if strings.ContainsAny(token, "+/=") {
		t.Errorf("the token %q is not base64url without padding", token)
	}
	got, err := s.Verify("newsletter.unsubscribe", token)
	if err != nil || string(got) != string(payload) {
		t.Fatalf("Verify = %v, %v; want the payload", got, err)
	}
	got[0] = 'Y'
	again, _ := s.Verify("newsletter.unsubscribe", token)
	if again[0] != 0 {
		t.Error("Verify returned a slice it keeps")
	}
	if empty, err := s.Verify("p", s.Issue("p", nil)); err != nil || len(empty) != 0 {
		t.Errorf("an empty payload = %v, %v", empty, err)
	}
	// 16 bytes, no expiry: 44 characters.
	if n := len(s.Issue("p", make([]byte, 16))); n != 44 {
		t.Errorf("a token of a UUID is %d characters; want 44", n)
	}
}

func TestATokenIsBoundToItsPurpose(t *testing.T) {
	s := newSigner(t, sign.Config{Secret: secret})
	token := s.Issue("newsletter.unsubscribe", []byte("42"))
	for _, other := range []string{"orders.download", "newsletter.unsubscribe2", "newsletter.unsubscrib", "Newsletter.unsubscribe"} {
		if _, err := s.Verify(other, token); !errors.Is(err, sign.ErrInvalid) {
			t.Errorf("Verify for %q = %v; want ErrInvalid", other, err)
		}
	}
	// The purpose and the payload are not concatenated ambiguously.
	a := s.Issue("ab", []byte("c"))
	if _, err := s.Verify("a", a); !errors.Is(err, sign.ErrInvalid) {
		t.Errorf("a token of purpose ab verifies for a: %v", err)
	}
}

func TestAnAlteredTokenIsInvalid(t *testing.T) {
	s := newSigner(t, sign.Config{Secret: secret})
	other := newSigner(t, sign.Config{Secret: "somebody else's secret, 32+ long"})
	token := s.Issue("p", []byte("subscriber-1"))
	raw, _ := base64.RawURLEncoding.DecodeString(token)
	flip := func(i int) string {
		b := append([]byte{}, raw...)
		b[i] ^= 1
		return base64.RawURLEncoding.EncodeToString(b)
	}
	for name, bad := range map[string]string{
		"another secret":       other.Issue("p", []byte("subscriber-1")),
		"a payload changed":    flip(3),
		"a MAC changed":        flip(len(raw) - 1),
		"the version changed":  flip(0),
		"cut":                  token[:len(token)-4],
		"empty":                "",
		"not base64url":        token[:10] + "+/" + token[12:],
		"padded":               token + "==",
		"too long to be token": strings.Repeat("A", 4000),
		"only a MAC":           base64.RawURLEncoding.EncodeToString(raw[len(raw)-16:]),
	} {
		if _, err := s.Verify("p", bad); !errors.Is(err, sign.ErrInvalid) {
			t.Errorf("%s: Verify = %v; want ErrInvalid", name, err)
		}
	}
}

func TestATokenExpires(t *testing.T) {
	clock := cachetest.NewClock()
	s := newSigner(t, sign.Config{Secret: secret}, sign.WithClock(clock.Now))
	token := s.Issue("account.confirm", []byte("u1"), sign.ExpiresIn(time.Hour))
	clock.Advance(time.Hour - time.Second)
	if _, err := s.Verify("account.confirm", token); err != nil {
		t.Fatalf("Verify before the expiry: %v", err)
	}
	clock.Advance(time.Second)
	if _, err := s.Verify("account.confirm", token); !errors.Is(err, sign.ErrExpired) {
		t.Fatalf("Verify at the expiry = %v; want ErrExpired", err)
	}
	// Expired is said only of a valid token.
	raw, _ := base64.RawURLEncoding.DecodeString(token)
	raw[len(raw)-1] ^= 1
	if _, err := s.Verify("account.confirm", base64.RawURLEncoding.EncodeToString(raw)); !errors.Is(err, sign.ErrInvalid) {
		t.Errorf("an altered expired token = %v; want ErrInvalid", err)
	}
	at := s.Issue("p", nil, sign.ExpiresAt(clock.Now().Add(90*time.Second+time.Millisecond)))
	clock.Advance(90 * time.Second)
	if _, err := s.Verify("p", at); err != nil {
		t.Errorf("ExpiresAt rounds up to the second: %v", err)
	}
	clock.Advance(time.Second)
	if _, err := s.Verify("p", at); !errors.Is(err, sign.ErrExpired) {
		t.Errorf("ExpiresAt after the time = %v", err)
	}
	// A token without expiry never expires.
	forever := s.Issue("p", nil)
	clock.Advance(100 * 365 * 24 * time.Hour)
	if _, err := s.Verify("p", forever); err != nil {
		t.Errorf("a token without expiry: %v", err)
	}
}

func TestTheSecretRotates(t *testing.T) {
	before := newSigner(t, sign.Config{Secret: oldSecret})
	token := before.Issue("p", []byte("x"))
	after := newSigner(t, sign.Config{Secret: secret, PreviousSecrets: []string{oldSecret}})
	if _, err := after.Verify("p", token); err != nil {
		t.Fatalf("a token of the previous secret: %v", err)
	}
	if _, err := before.Verify("p", after.Issue("p", []byte("x"))); !errors.Is(err, sign.ErrInvalid) {
		t.Errorf("new tokens are not signed with the current secret: %v", err)
	}
	dropped := newSigner(t, sign.Config{Secret: secret})
	if _, err := dropped.Verify("p", token); !errors.Is(err, sign.ErrInvalid) {
		t.Errorf("a token of a dropped secret = %v; want ErrInvalid", err)
	}
}

type ref struct {
	Subscriber string `json:"s"`
	Mailing    string `json:"m,omitempty"`
}

func TestTypedTokens(t *testing.T) {
	s := newSigner(t, sign.Config{Secret: secret})
	links := sign.Of[ref](s, "newsletter.unsubscribe")
	token, err := links.Issue(ref{Subscriber: "s-1", Mailing: "m-1"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := links.Verify(token)
	if err != nil || got != (ref{"s-1", "m-1"}) {
		t.Fatalf("Verify = %+v, %v", got, err)
	}
	if _, err := sign.Of[ref](s, "other").Verify(token); !errors.Is(err, sign.ErrInvalid) {
		t.Errorf("a typed token for another purpose: %v", err)
	}
	notJSON := s.Issue("newsletter.unsubscribe", []byte("{"))
	if _, err := links.Verify(notJSON); !errors.Is(err, sign.ErrInvalid) {
		t.Errorf("a payload that does not decode = %v; want ErrInvalid", err)
	}
	if _, err := sign.Of[chan int](s, "p").Issue(make(chan int)); err == nil {
		t.Error("a value that does not encode was issued")
	}
}

// id is what uuid.UUID is: a named [16]byte.
type id [16]byte

// click is the payload of a tracked link: two IDs and a small number.
type click struct {
	Mailing    id
	Subscriber id
	Link       uint16
}

func TestCompactTokens(t *testing.T) {
	clock := cachetest.NewClock()
	s := newSigner(t, sign.Config{Secret: secret}, sign.WithClock(clock.Now))
	links := sign.Compact[click](s, "tracking.click")
	v := click{Mailing: id{1, 2, 3}, Subscriber: id{15: 0xff}, Link: 513}
	token, err := links.Issue(v)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := links.Verify(token); err != nil || got != v {
		t.Fatalf("Verify = %+v, %v; want %+v", got, err, v)
	}
	// The layout is the fields in order, big-endian, nothing else: what a
	// payload packed by hand is.
	raw, _ := base64.RawURLEncoding.DecodeString(token)
	want := append(append(append([]byte{}, v.Mailing[:]...), v.Subscriber[:]...), 2, 1)
	if !bytes.Equal(raw[1:len(raw)-16], want) {
		t.Errorf("the payload is %x; want %x", raw[1:len(raw)-16], want)
	}
	for name, c := range map[string]struct {
		token string
		want  int
	}{
		"one ID":            {must(sign.Compact[id](s, "p").Issue(id{1})), 44},
		"two IDs":           {must(sign.Compact[[2]id](s, "p").Issue([2]id{})), 66},
		"two IDs, a number": {token, 68},
	} {
		if len(c.token) != c.want {
			t.Errorf("a token of %s is %d characters; want %d", name, len(c.token), c.want)
		}
	}

	expiring := must(links.Issue(v, sign.ExpiresIn(time.Hour)))
	if got, err := links.Verify(expiring); err != nil || got != v {
		t.Fatalf("Verify of an expiring token = %+v, %v", got, err)
	}
	clock.Advance(time.Hour)
	if _, err := links.Verify(expiring); !errors.Is(err, sign.ErrExpired) {
		t.Errorf("Verify after the expiry = %v; want ErrExpired", err)
	}
	if _, err := sign.Compact[click](s, "tracking.open").Verify(token); !errors.Is(err, sign.ErrInvalid) {
		t.Errorf("a compact token for another purpose = %v; want ErrInvalid", err)
	}
	// A payload of another size — T changed, or another T of the purpose —
	// never decodes.
	short := must(sign.Compact[[2]id](s, "tracking.click").Issue([2]id{}))
	if got, err := links.Verify(short); !errors.Is(err, sign.ErrInvalid) || got != (click{}) {
		t.Errorf("a payload of 32 bytes for a T of 34 = %+v, %v; want ErrInvalid", got, err)
	}
	if _, err := sign.Compact[id](s, "tracking.click").Verify(token); !errors.Is(err, sign.ErrInvalid) {
		t.Errorf("a payload of 34 bytes for a T of 16 = %v; want ErrInvalid", err)
	}
	for i := range raw {
		b := bytes.Clone(raw)
		b[i] ^= 0x10
		if _, err := links.Verify(base64.RawURLEncoding.EncodeToString(b)); !errors.Is(err, sign.ErrInvalid) {
			t.Errorf("byte %d altered: %v; want ErrInvalid", i, err)
		}
	}
}

// TestTheEncodingIsBoundToTheToken: a token of one encoding never verifies
// as another, even for one purpose and payloads of the same bytes.
func TestTheEncodingIsBoundToTheToken(t *testing.T) {
	s := newSigner(t, sign.Config{Secret: secret})
	const purpose = "orders.download"
	asJSON := sign.Of[string](s, purpose)
	asBytes := sign.Compact[uint32](s, purpose)
	// "ab" is the 4 bytes "ab" in JSON, a uint32 is 4 bytes.
	fromJSON := must(asJSON.Issue("ab"))
	fromRaw := s.Issue(purpose, []byte(`"ab"`))
	fromRawExpiring := s.Issue(purpose, []byte(`"ab"`), sign.ExpiresIn(time.Hour))
	if fromJSON != fromRaw {
		t.Fatal("a token of Of is no longer the token of its JSON")
	}
	for name, token := range map[string]string{"of Of": fromJSON, "of Issue": fromRaw, "of Issue with an expiry": fromRawExpiring} {
		if got, err := asBytes.Verify(token); !errors.Is(err, sign.ErrInvalid) {
			t.Errorf("a token %s verifies as compact: %d, %v", name, got, err)
		}
	}
	compact := must(asBytes.Issue(0x22616222)) // the bytes of `"ab"`
	compactExpiring := must(asBytes.Issue(0x22616222, sign.ExpiresIn(time.Hour)))
	for name, token := range map[string]string{"compact": compact, "compact with an expiry": compactExpiring} {
		if got, err := asJSON.Verify(token); !errors.Is(err, sign.ErrInvalid) {
			t.Errorf("a %s token verifies for Of: %q, %v", name, got, err)
		}
		if got, err := s.Verify(purpose, token); !errors.Is(err, sign.ErrInvalid) {
			t.Errorf("a %s token verifies for Signer.Verify: %q, %v", name, got, err)
		}
	}
	// The version byte moved from one encoding to the other, the MAC kept.
	raw, _ := base64.RawURLEncoding.DecodeString(compact)
	raw[0] = 1
	if _, err := s.Verify(purpose, base64.RawURLEncoding.EncodeToString(raw)); !errors.Is(err, sign.ErrInvalid) {
		t.Errorf("a compact token with the version of Issue = %v; want ErrInvalid", err)
	}
	raw, _ = base64.RawURLEncoding.DecodeString(fromRaw)
	raw[0] = 3
	if _, err := asBytes.Verify(base64.RawURLEncoding.EncodeToString(raw)); !errors.Is(err, sign.ErrInvalid) {
		t.Errorf("a token of Issue with the version of Compact = %v; want ErrInvalid", err)
	}
}

// TestTokensOfEarlierReleasesVerify: tokens made by the code before
// Compact existed (Issue, and Of's JSON) keep verifying.
func TestTokensOfEarlierReleasesVerify(t *testing.T) {
	s := newSigner(t, sign.Config{Secret: secret})
	links := sign.Of[ref](s, "newsletter.unsubscribe")
	if got, err := links.Verify("AXsicyI6InMtMSIsIm0iOiJtLTEifbY5O0UqMDRpenp56J8R0_k"); err != nil || got != (ref{"s-1", "m-1"}) {
		t.Errorf("a token of Of = %+v, %v", got, err)
	}
	if got, err := links.Verify("AoCumaQPeyJzIjoicy0xIn343WT7ANEk4p-k67jybBLE"); err != nil || got != (ref{Subscriber: "s-1"}) {
		t.Errorf("a token of Of with an expiry in 2100 = %+v, %v", got, err)
	}
	if got, err := s.Verify("p", "AQECA7DkVmqC4Mjb4Y8gHXgx3sE"); err != nil || !bytes.Equal(got, []byte{1, 2, 3}) {
		t.Errorf("a token of Issue = %v, %v", got, err)
	}
}

func must(token string, err error) string {
	if err != nil {
		panic(err)
	}
	return token
}

func TestTheConfigurationIsChecked(t *testing.T) {
	short := "too short"
	err := (&sign.Config{Secret: short, PreviousSecrets: []string{secret, short}}).Validate()
	var invalid *config.InvalidError
	if !errors.As(err, &invalid) || invalid.Field != "Secret" {
		t.Fatalf("Validate = %v; want the field Secret", err)
	}
	if !strings.Contains(err.Error(), "PreviousSecrets") || strings.Contains(err.Error(), short) {
		t.Errorf("Validate = %v; want PreviousSecrets named and no secret quoted", err)
	}
	if err := (&sign.Config{}).Validate(); err != nil {
		t.Errorf("an empty secret is not a problem of the shape: %v", err)
	}

	s := sign.New(sign.Config{Secret: short})
	if err := s.Init(goseitest.New()); err == nil || strings.Contains(err.Error(), short) {
		t.Errorf("Init with a short secret = %v; want an error without the secret", err)
	}

	// Without a secret: the commands (Init) run, the start fails, nothing
	// verifies, and issuing is a mistake.
	none := sign.New(sign.Config{})
	if err := none.Init(goseitest.New()); err != nil {
		t.Errorf("Init without a secret: %v", err)
	}
	if err := none.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "Secret") {
		t.Errorf("Start without a secret = %v; want a refusal naming Secret", err)
	}
	if _, err := none.Verify("p", newSigner(t, sign.Config{Secret: secret}).Issue("p", nil)); !errors.Is(err, sign.ErrInvalid) {
		t.Errorf("Verify without a secret = %v; want ErrInvalid", err)
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("Issue without a secret did not panic")
			}
		}()
		none.Issue("p", nil)
	}()
}

func TestTheSecretIsMarkedSecret(t *testing.T) {
	var cfg struct{ Sign sign.Config }
	vars, err := config.Describe(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, v := range vars {
		if strings.HasPrefix(v.Name, "SIGN__") {
			seen++
			if !v.Secret {
				t.Errorf("%s is not marked secret", v.Name)
			}
		}
	}
	if seen != 2 {
		t.Errorf("described %d variables of sign.Config; want 2", seen)
	}
}

func TestMistakesOfTheCodePanic(t *testing.T) {
	s := newSigner(t, sign.Config{Secret: secret})
	for name, fn := range map[string]func(){
		"no purpose":                     func() { s.Issue("", nil) },
		"a long purpose":                 func() { s.Issue(strings.Repeat("p", sign.MaxPurpose+1), nil) },
		"a large payload":                func() { s.Issue("p", make([]byte, sign.MaxPayload+1)) },
		"no purpose to Of":               func() { sign.Of[int](s, "") },
		"a negative expiry":              func() { sign.ExpiresIn(-time.Second) },
		"verify no purpose":              func() { _, _ = s.Verify("", "x") },
		"no purpose to Compact":          func() { sign.Compact[id](s, "") },
		"Compact of int":                 func() { sign.Compact[int](s, "p") },
		"Compact of a string":            func() { sign.Compact[string](s, "p") },
		"Compact of a slice":             func() { sign.Compact[[]byte](s, "p") },
		"Compact of a pointer":           func() { sign.Compact[*click](s, "p") },
		"Compact of an interface":        func() { sign.Compact[any](s, "p") },
		"Compact of a struct with int":   func() { sign.Compact[struct{ N int }](s, "p") },
		"Compact of unexported fields":   func() { sign.Compact[struct{ n uint16 }](s, "p") },
		"Compact of a payload too large": func() { sign.Compact[[sign.MaxPayload + 1]byte](s, "p") },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("no panic")
				}
			}()
			fn()
		})
	}
}

func FuzzVerifyNeverAcceptsWhatItDidNotIssue(f *testing.F) {
	s := sign.New(sign.Config{Secret: secret})
	f.Add(s.Issue("p", []byte("x")))
	f.Add(s.Issue("p", []byte("x"), sign.ExpiresIn(time.Hour)))
	f.Add(must(sign.Compact[click](s, "p").Issue(click{Link: 1})))
	f.Add("")
	f.Fuzz(func(t *testing.T, token string) {
		payload, err := s.Verify("p", token)
		if err == nil && s.Issue("p", payload) != token {
			// A token that verifies must be one Issue makes (with or
			// without an expiry).
			raw, _ := base64.RawURLEncoding.DecodeString(token)
			if len(raw) == 0 || raw[0] != 2 {
				t.Fatalf("Verify accepted %q", token)
			}
		}
	})
}

func FuzzCompactVerifyNeverAcceptsWhatItDidNotIssue(f *testing.F) {
	s := sign.New(sign.Config{Secret: secret})
	links := sign.Compact[click](s, "p")
	f.Add(must(links.Issue(click{Link: 1})))
	f.Add(must(links.Issue(click{Link: 1}, sign.ExpiresIn(time.Hour))))
	f.Add(s.Issue("p", make([]byte, 34)))
	f.Add(must(sign.Of[click](s, "p").Issue(click{})))
	f.Add("")
	f.Fuzz(func(t *testing.T, token string) {
		v, err := links.Verify(token)
		if err == nil && must(links.Issue(v)) != token {
			raw, _ := base64.RawURLEncoding.DecodeString(token)
			if len(raw) == 0 || raw[0] != 4 {
				t.Fatalf("Verify accepted %q", token)
			}
		}
	})
}

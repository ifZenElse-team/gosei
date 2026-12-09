package web

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/gofiber/fiber/v3"
)

// CodeInvalidSignature is the errorCode of a request to a Signed operation
// or route whose signature is missing, wrong or outside its time window
// (401).
const CodeInvalidSignature = "invalid_signature"

// RequestVerifier checks the signature of a request: what Signed declares.
// HMAC is the scheme of gosei; VerifierFunc makes one of a function, for
// the scheme of a provider.
type RequestVerifier interface {
	// VerifyRequest returns nil for a request that carries a valid
	// signature, and an error saying what is wrong otherwise. The error is
	// logged (web.signature.refused), never sent to the client, and must
	// not contain a secret.
	VerifyRequest(r *SignedRequest) error
}

// VerifierFunc is a RequestVerifier made of a function:
//
//	web.Signed(web.VerifierFunc(func(r *web.SignedRequest) error {
//		mac := hmac.New(sha256.New, secret)
//		mac.Write(r.Body())
//		want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
//		if !hmac.Equal([]byte(r.Header("X-Hub-Signature-256")), []byte(want)) {
//			return errors.New("the signature does not match")
//		}
//		return nil
//	}))
type VerifierFunc func(r *SignedRequest) error

// VerifyRequest implements RequestVerifier.
func (f VerifierFunc) VerifyRequest(r *SignedRequest) error { return f(r) }

// SignedRequest is a request as a RequestVerifier sees it, before its
// input is decoded.
type SignedRequest struct {
	c   fiber.Ctx
	now time.Time
}

// Method returns the method of the request.
func (r *SignedRequest) Method() string { return r.c.Method() }

// URI returns the path of the request with its query, as it was sent.
func (r *SignedRequest) URI() string { return string(r.c.Request().RequestURI()) }

// Header returns the value of a header of the request, "" without it.
func (r *SignedRequest) Header(name string) string { return r.c.Get(name) }

// Body returns the bytes of the body, as the operation's RawBody gets them
// (a Content-Encoding decoded). They are valid while VerifyRequest runs;
// do not modify them.
func (r *SignedRequest) Body() []byte { return r.c.Body() }

// Now returns the time of the server (see WithClock): what a time window
// is checked against.
func (r *SignedRequest) Now() time.Time { return r.now }

// Signed declares an operation or a plain route that only a holder of a
// shared secret may call — a webhook of a provider, a call of another
// system — and checks the signature of every request with v before
// anything else of the request is read: before its body is decoded and
// validated, so an unsigned request gets 401 "invalid_signature", never a
// 422 that tells what the body should be.
//
//	huma.Post(api, "/webhook", m.handler.Webhook, func(op *huma.Operation) {
//		op.OperationID, op.Summary = "billing-webhook", "Take an event of the provider"
//	}, web.Signed(web.HMAC{Secret: cfg.WebhookSecret}), web.RateLimit(600, time.Minute, web.ByIP()))
//
// It is the access of the operation, like Public: it needs no signed-in
// user (the handler still sees one with auth.From), it is listed as
// "signed" by the routes command, and the OpenAPI document gives the
// operation the 401 response and the extension x-gosei-signature. A rate
// limit of the operation is checked before the signature.
//
// The handler reads both the bytes that were signed and the decoded body
// by declaring both in its input: Body is decoded and validated after the
// signature was checked, RawBody holds the same bytes as they came.
//
//	type webhookInput struct {
//		Body    Event
//		RawBody []byte
//	}
//
// Signed panics on a nil verifier.
func Signed(v RequestVerifier) Access {
	if v == nil {
		panic("web.Signed: give the verifier of the signature, such as web.HMAC{Secret: …}")
	}
	return declare(accessRule{kind: accessSigned, verifier: v})
}

// verifySignature runs the verifier of a Signed operation or route.
func (s *Server) verifySignature(c fiber.Ctx, v RequestVerifier) error {
	if err := v.VerifyRequest(&SignedRequest{c: c, now: s.now()}); err != nil {
		s.log.InfoContext(c.Context(), "web.signature.refused", "path", c.Path(), "reason", err.Error())
		return Unauthorized(CodeInvalidSignature, "the signature of the request is missing, wrong or too old")
	}
	return nil
}

// Defaults of HMAC.
const (
	// DefaultSignatureHeader is the header of the signature of HMAC.
	DefaultSignatureHeader = "Webhook-Signature"
	// DefaultSignatureTolerance is how far from the time of the server the
	// time of a signature of HMAC may be.
	DefaultSignatureTolerance = 5 * time.Minute
)

// maxSignatureHeader is the longest signature header HMAC reads.
const maxSignatureHeader = 4096

// HMAC is the scheme of signed requests of gosei: the sender puts the time
// and an HMAC-SHA256 of the time and the body under the shared secret into
// one header,
//
//	Webhook-Signature: t=1767225600,v1=5257a869e7ecebeda32affa62cdca3fa51cad7e77a0e56ff536d0ce8e108d8bd
//
// where t is the time of signing in Unix seconds and v1 the hex of
// HMAC-SHA256(secret, t + "." + body). Sign computes it.
//
// A request is accepted when t is within Tolerance of the time of the
// server and a v1 matches under Secret or one of PreviousSecrets, compared
// in constant time. Several v1 are accepted, so that a sender rotating its
// secret can sign with both. A request captured on the way cannot be
// replayed after the tolerance; within it, the same request is accepted
// again: take each event once by its ID (a unique key), as a provider
// retries too.
//
// The server refuses to start (Start) while a Signed operation has an HMAC
// with a secret shorter than 16 bytes — an unset secret included — so a
// missing setting never opens a webhook; the commands of the binary run
// without it.
type HMAC struct {
	// Secret is the secret shared with the sender: it signs, and verifies.
	Secret string
	// PreviousSecrets still verify, while senders move to Secret.
	PreviousSecrets []string
	// Header is the header of the signature, DefaultSignatureHeader when
	// empty.
	Header string
	// Tolerance is how far from the time of the server the time of a
	// signature may be, DefaultSignatureTolerance when zero.
	Tolerance time.Duration
}

func (h HMAC) header() string {
	if h.Header == "" {
		return DefaultSignatureHeader
	}
	return h.Header
}

func (h HMAC) tolerance() time.Duration {
	if h.Tolerance <= 0 {
		return DefaultSignatureTolerance
	}
	return h.Tolerance
}

// minSecret is the shortest secret HMAC accepts.
const minSecret = 16

// ready reports whether the verifier can serve: the check of Start.
func (h HMAC) ready() error {
	if len(h.Secret) < minSecret {
		return fmt.Errorf("its HMAC secret is %s; set it to the secret shared with the sender, at least %d characters", describeLength(len(h.Secret)), minSecret)
	}
	for _, p := range h.PreviousSecrets {
		if len(p) < minSecret {
			return fmt.Errorf("a previous secret of its HMAC is shorter than %d characters", minSecret)
		}
	}
	return nil
}

func describeLength(n int) string {
	if n == 0 {
		return "not set"
	}
	return "only " + strconv.Itoa(n) + " characters long"
}

// String describes the scheme, for the OpenAPI document.
func (h HMAC) String() string {
	return "HMAC-SHA256: header " + h.header() + ": t=<unix seconds>,v1=<hex of HMAC-SHA256(secret, t + \".\" + body)>; t within " +
		shortDuration(h.tolerance()) + " of the time of the server"
}

// Sign returns the value of the signature header of body signed at the
// time at with Secret: what a sender sends (and what a test sends, see
// webtest.Client.SignedWith).
func (h HMAC) Sign(at time.Time, body []byte) string {
	t := strconv.FormatInt(at.Unix(), 10)
	return "t=" + t + ",v1=" + hex.EncodeToString(signatureMAC([]byte(h.Secret), t, body))
}

func signatureMAC(secret []byte, t string, body []byte) []byte {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(t))
	mac.Write([]byte("."))
	mac.Write(body)
	return mac.Sum(nil)
}

// Errors of HMAC.VerifyRequest, for the log.
var (
	errNoSignature       = errors.New("no signature header")
	errMalformed         = errors.New("the signature header is not t=<unix seconds>,v1=<hex>")
	errSignatureTime     = errors.New("the time of the signature is outside the tolerance")
	errSignatureMismatch = errors.New("no signature matches the body under the secret")
)

// VerifyRequest implements RequestVerifier.
func (h HMAC) VerifyRequest(r *SignedRequest) error {
	if h.ready() != nil {
		return errors.New("the HMAC has no secret") // Start refuses this; never accept
	}
	value := r.Header(h.header())
	switch {
	case value == "":
		return errNoSignature
	case len(value) > maxSignatureHeader:
		return errMalformed
	}
	var (
		t    string
		sums [][]byte
	)
	for part := range strings.SplitSeq(value, ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(part), "=")
		switch k {
		case "t":
			t = v
		case "v1":
			if sum, err := hex.DecodeString(v); err == nil && len(sum) == sha256.Size {
				sums = append(sums, sum)
			}
		}
	}
	unix, err := strconv.ParseInt(t, 10, 64)
	if err != nil || len(sums) == 0 {
		return errMalformed
	}
	// Compared in seconds: no overflow for any t a client sends.
	now, tol := r.Now().Unix(), int64(h.tolerance()/time.Second)
	if unix < now-tol || unix > now+tol {
		return errSignatureTime
	}
	body := r.Body()
	for _, secret := range append([]string{h.Secret}, h.PreviousSecrets...) {
		want := signatureMAC([]byte(secret), t, body)
		for _, sum := range sums {
			if hmac.Equal(sum, want) {
				return nil
			}
		}
	}
	return errSignatureMismatch
}

// signedRoute is a Signed operation or route, for the check of Start.
type signedRoute struct {
	name     string
	verifier RequestVerifier
}

// readyChecker is a verifier that can tell, in Start, that it cannot
// accept any request.
type readyChecker interface{ ready() error }

// documentSigned gives a Signed operation its 401 and the description of
// its scheme.
func documentSigned(op *huma.Operation, v RequestVerifier, codes map[int][]string) {
	codes[401] = append(codes[401], CodeInvalidSignature)
	description := "a scheme of the application"
	if d, ok := v.(fmt.Stringer); ok {
		description = d.String()
	}
	if op.Extensions == nil {
		op.Extensions = map[string]any{}
	}
	op.Extensions["x-gosei-signature"] = description
}

// refuseRawJSON panics on an operation whose RawBody is tagged with a JSON
// content type: Huma then validates every JSON body against the schema of
// RawBody, a binary string, and answers 422 to every request.
func refuseRawJSON(op *huma.Operation) {
	if op.RequestBody == nil {
		return
	}
	for ct, mt := range op.RequestBody.Content {
		media, _, err := mime.ParseMediaType(ct)
		if err != nil || mt == nil || mt.Schema == nil {
			continue
		}
		isJSON := media == "application/json" || strings.HasSuffix(media, "+json")
		if isJSON && mt.Schema.Type == huma.TypeString && mt.Schema.Format == "binary" {
			panic(fmt.Sprintf("web: operation %s %s has a RawBody tagged contentType:%q: Huma would validate every JSON body against the schema of RawBody, a binary string, and answer 422 to every request. "+
				"Drop the tag: declare Body (the decoded, validated body, which the document shows) next to RawBody []byte (the same bytes as they came), or RawBody alone to take any body", op.Method, op.Path, ct))
		}
	}
}

package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/gofiber/fiber/v3"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/auth"
	"github.com/ifzenelse-team/gosei/idempotency"
)

// The header of a request that makes an operation declared Idempotent run
// once, and the header of the answer given again to a repeat.
const (
	HeaderIdempotencyKey      = "Idempotency-Key"
	HeaderIdempotencyReplayed = "Idempotency-Replayed"
)

// The errorCodes of the refusals of an idempotent operation.
const (
	// CodeIdempotencyKeyInUse (409): a request with the key has not ended.
	CodeIdempotencyKeyInUse = "idempotency_key_in_use"
	// CodeIdempotencyKeyReused (422): the key was used for another request.
	CodeIdempotencyKeyReused = "idempotency_key_reused"
	// CodeIdempotencyAnswerLost (409): the request with the key was applied,
	// but its answer was not kept (a crash between the two). Repeating it
	// does not help; read what it made.
	CodeIdempotencyAnswerLost = "idempotency_answer_lost"
)

// idempotentKey is the key of Operation.Metadata under which Idempotent
// records the TTL.
const idempotentKey = "gosei.idempotent"

// maxIdempotencyKey is the longest key a client may send.
const maxIdempotencyKey = 255

// Idempotent declares that a request of the operation with an
// Idempotency-Key header is applied once: its first answer is kept for ttl
// and given again — with the header Idempotency-Replayed: true — to a
// repeat with the same key, without running the handler. It is how a
// client retries a POST it does not know the fate of (a timeout, a
// connection broken): with the key of the first attempt, which
// httpclient sends when a request carries one.
//
//		huma.Post(api, "", m.handler.Create, func(op *huma.Operation) {
//			op.OperationID, op.Summary = "orders-create", "Place an order"
//		}, web.SignedIn(), web.Idempotent(24*time.Hour))
//
//	  - A key belongs to the caller — the signed-in user, or the client
//	    address of an anonymous one — and to the operation: no caller ever
//	    gets the answer of another, nor of another operation.
//	  - A repeat with the same key and another request — method, path,
//	    query or body — is refused, 422 idempotency_key_reused; a repeat while
//	    the first has not ended, 409 idempotency_key_in_use.
//	  - A 2xx answer is kept. Another one is not, and a repeat runs the
//	    handler again — unless the handler had committed something in the
//	    database of the store: then that answer is kept too, so that the
//	    repeat does not write it twice.
//	  - The answer is kept by the idempotency store of the application (a
//	    module implementing idempotency.Store: data/idemstore on
//	    PostgreSQL). It holds no transaction while the handler runs: what
//	    the handler commits is recorded as applied in the handler's own
//	    transaction, the answer right after the handler. A crash between the
//	    two leaves an effect without an answer: a repeat is refused, 409
//	    idempotency_answer_lost, and never applied again. Write the effect
//	    in one transaction. Without a store each instance keeps answers in
//	    its memory, after the effect, which the server logs at start
//	    (web.idempotency.local).
//	  - A request without the header runs as any other.
//
// It is checked after the rate limits and the access, before the input
// is read. The header is in the OpenAPI document of the operation, with
// the refusals. A streamed answer is not kept: do not declare it on a
// streaming operation. It panics on a ttl shorter than a minute.
func Idempotent(ttl time.Duration) func(*huma.Operation) {
	if ttl < time.Minute {
		panic(fmt.Sprintf("web.Idempotent(%s): keep an answer at least a minute — as long as a client retries", ttl))
	}
	return func(op *huma.Operation) {
		if op.Metadata == nil {
			op.Metadata = map[string]any{}
		}
		op.Metadata[idempotentKey] = ttl
		op.Parameters = append(op.Parameters, &huma.Param{
			Name: HeaderIdempotencyKey, In: "header",
			Description: "A key of the client, unique per effect (a UUID): a repeat with the same key gets the first answer, without being applied again.",
			Schema:      &huma.Schema{Type: huma.TypeString, MaxLength: new(maxIdempotencyKey)},
		})
	}
}

// idempotentTTL is the TTL declared on an operation, 0 for none.
func idempotentTTL(op *huma.Operation) time.Duration {
	ttl, _ := op.Metadata[idempotentKey].(time.Duration)
	return ttl
}

// findIdempotencyStore is the store of the application: the first module
// implementing idempotency.Store, or the memory of this instance.
func findIdempotencyStore(app *gosei.App, now func() time.Time) (idempotency.Store, bool) {
	if found := gosei.Find[idempotency.Store](app); len(found) > 0 {
		return found[0], true
	}
	return idempotency.NewMemory(now), false
}

// idempotent returns what runs the handler of an operation declared
// Idempotent, or nil for another operation.
func (s *Server) idempotent(op *huma.Operation) func(c fiber.Ctx, run func()) error {
	ttl := idempotentTTL(op)
	if ttl == 0 {
		return nil
	}
	s.idempotentOps = true
	route := op.Method + " " + op.Path
	return func(c fiber.Ctx, run func()) error {
		key := c.Get(HeaderIdempotencyKey)
		if key == "" {
			run()
			return nil
		}
		if len(key) > maxIdempotencyKey || !printable(key) {
			return Error(http.StatusBadRequest, codeForStatus(http.StatusBadRequest),
				fmt.Sprintf("the %s header is at most %d printable characters", HeaderIdempotencyKey, maxIdempotencyKey))
		}
		ctx := c.Context()
		caller := "ip:" + ClientIP(ctx)
		if id, ok := auth.From(ctx); ok {
			caller = "user:" + id.UserID
		} else if ClientIP(ctx) == "" {
			caller = "ip:" + s.clientIP(c)
		}
		req := idempotency.Request{
			Key:         hash(route, caller, key),
			Fingerprint: hash(c.Method(), c.OriginalURL(), string(c.Body())),
			TTL:         ttl,
		}
		res, replayed, err := s.idempotency.Once(ctx, req, func(runCtx context.Context) (idempotency.Response, bool) {
			c.SetContext(context.WithValue(runCtx, idempotencyKeyOf{}, key))
			defer c.SetContext(ctx)
			run()
			r := c.Response()
			status := r.StatusCode()
			out := idempotency.Response{Status: status, Header: http.Header{}, Body: append([]byte(nil), r.Body()...)}
			for _, name := range keptHeaders {
				if v := r.Header.Peek(name); len(v) > 0 {
					out.Header.Set(name, string(v))
				}
			}
			return out, status >= 200 && status < 300
		})
		switch {
		case errors.Is(err, idempotency.ErrInProgress):
			return Error(http.StatusConflict, CodeIdempotencyKeyInUse, "a request with this "+HeaderIdempotencyKey+" has not ended; repeat it later")
		case errors.Is(err, idempotency.ErrMismatch):
			return Error(http.StatusUnprocessableEntity, CodeIdempotencyKeyReused, "this "+HeaderIdempotencyKey+" was used for another request; use a new key for a new request")
		case errors.Is(err, idempotency.ErrAnswerLost):
			return Error(http.StatusConflict, CodeIdempotencyAnswerLost, "the request with this "+HeaderIdempotencyKey+" was applied, but its answer was lost; read the result instead of repeating it")
		case err != nil:
			// The store failed: nothing the handler answered counts.
			c.Response().ResetBody()
			return err
		case replayed:
			for name, v := range res.Header {
				c.Set(name, v[0])
			}
			c.Set(HeaderIdempotencyReplayed, "true")
			return c.Status(res.Status).Send(res.Body)
		}
		return nil
	}
}

type idempotencyKeyOf struct{}

// IdempotencyKey returns the Idempotency-Key the handler of an operation
// declared Idempotent runs for, and "" without one. It names the effect of
// the request: a handler that asks another service for an effect of its
// own gives that service a key made of it — with the caller, since the key
// is the caller's —, so that a repeat after a crash, which runs the
// handler again, asks for the same effect:
//
//	key := "orders:" + customer + ":" + web.IdempotencyKey(ctx)
func IdempotencyKey(ctx context.Context) string {
	key, _ := ctx.Value(idempotencyKeyOf{}).(string)
	return key
}

// keptHeaders are the headers of an answer that are kept with it: what an
// operation says of its answer, never a cookie.
var keptHeaders = []string{"Content-Type", "Content-Language", "Location", "ETag", "Last-Modified"}

func printable(s string) bool {
	for i := range len(s) {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

func hash(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// documentIdempotency gives an operation declared Idempotent, as it is
// added to the document, its refusals.
func documentIdempotency(op *huma.Operation, codes map[int][]string) {
	if idempotentTTL(op) == 0 {
		return
	}
	codes[http.StatusConflict] = append(codes[http.StatusConflict], CodeIdempotencyKeyInUse, CodeIdempotencyAnswerLost)
	codes[http.StatusUnprocessableEntity] = append(codes[http.StatusUnprocessableEntity], CodeIdempotencyKeyReused)
	codes[http.StatusBadRequest] = append(codes[http.StatusBadRequest], codeForStatus(http.StatusBadRequest))
}

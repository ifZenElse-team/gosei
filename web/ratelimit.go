package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/gofiber/fiber/v3"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/auth"
	"github.com/ifzenelse-team/gosei/cache"
)

// CodeRateLimited is the errorCode of a request refused by a rate limit
// (429).
const CodeRateLimited = "rate_limited"

// Limit is a rate limit of an operation or a plain route, made by
// RateLimit. Declare it where the access is declared:
//
//	huma.Post(api, "/subscribe", m.handler.Subscribe, func(op *huma.Operation) {
//		op.OperationID, op.Summary = "newsletter-subscribe", "Subscribe"
//	}, web.Public(), web.RateLimit(10, time.Minute, web.ByIP()))
//
//	r.Fiber().Post("/contact", web.Public(), web.RateLimit(5, time.Hour, web.ByIP()), m.handler.Contact)
//
// An operation or a route may declare several limits (a burst and a day,
// by IP and by user); each is counted on its own and a request must be
// within all of them. A Limit among the handlers of a Group applies to
// every route of the group, counted per route.
type Limit func(*huma.Operation)

// limitsKey is the key of Operation.Metadata under which RateLimit records
// the limits.
const limitsKey = "gosei.rateLimits"

type limitBy int

const (
	byIP limitBy = iota + 1
	byUser
	byHeader
)

// LimitKey is what a rate limit counts by: ByIP, ByUser or ByHeader.
type LimitKey struct {
	by     limitBy
	header string
}

// ByIP counts the requests of each client address — the peer, or with
// WEB__TRUST_PROXY the address the proxy reports (see Config.TrustProxy):
// the key of a public endpoint.
func ByIP() LimitKey { return LimitKey{by: byIP} }

// ByUser counts the requests of each signed-in user (auth.From), and those
// of a caller without an identity by its client address, like ByIP.
func ByUser() LimitKey { return LimitKey{by: byUser} }

// ByHeader counts by the value of a request header — the key of a client
// of an API that sends its own ID — and a request without the header by
// its client address, like ByIP. A client chooses the value of a header:
// count by one only where something else (an authenticator, a signature)
// checks it, or a client sends a new value with every request.
func ByHeader(name string) LimitKey {
	if name == "" || strings.ContainsAny(name, " \t\r\n:") {
		panic(fmt.Sprintf("web.ByHeader(%q): name a header", name))
	}
	return LimitKey{by: byHeader, header: http.CanonicalHeaderKey(name)}
}

func (k LimitKey) String() string {
	switch k.by {
	case byIP:
		return "ip"
	case byUser:
		return "user"
	case byHeader:
		return "header:" + k.header
	}
	return "?"
}

// rateLimit is what a Limit declares.
type rateLimit struct {
	n   int
	per time.Duration
	by  LimitKey
}

func (l rateLimit) String() string {
	return strconv.Itoa(l.n) + "/" + shortDuration(l.per) + "(" + l.by.String() + ")"
}

// shortDuration writes 1m, 90s, 1h30m, 24h: a duration without the zero
// units time.Duration.String keeps.
func shortDuration(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// RateLimit declares that an operation or a plain route serves at most n
// requests per window of the length per to each client, as the key tells
// clients apart (ByIP, ByUser, ByHeader).
//
// The algorithm is a fixed window. The time is cut into windows of the
// length per, aligned on the Unix epoch (a limit per minute counts from
// :00 to :59 of each minute), and each request counts in the window it
// arrives in. The guarantee: in each window, at most n requests of a
// client are served; across the edge of two windows a client may get up
// to 2n in a time shorter than per (n at the end of one, n at the start of
// the next). A refused request counts too, so a client that keeps sending
// stays refused until the window ends — and no longer. The answer to a
// request over the limit is 429 with errorCode "rate_limited" and a
// Retry-After header of the seconds until the window ends.
//
// The count is in the cache store of the application (a module
// implementing cache.Store, through cache.CounterOf): with the Redis store
// every instance shares it; with the in-memory store, or without a store
// (which the server logs once at start, web.ratelimit.local), each
// instance counts on its own and n is per instance. A store that fails
// does not take the API down: while it fails each instance counts in its
// own memory (fail open, to the limit per instance), which is logged and
// counted in the metrics of the cache.
//
// The limit is checked before the access, the signature and the input of
// the operation: a refused request costs no authentication of a signature,
// no decoding and no validation (the identity of ByUser is established
// earlier, for every request). It is in the OpenAPI document — the 429
// response and the extension x-gosei-rate-limits — and in the routes
// command. RateLimit panics on n < 1, on per shorter than a second and on
// the same limit declared twice.
func RateLimit(n int, per time.Duration, by LimitKey) Limit {
	if n < 1 {
		panic(fmt.Sprintf("web.RateLimit(%d, …): allow at least one request", n))
	}
	if per < time.Second {
		panic(fmt.Sprintf("web.RateLimit(%d, %s, …): the window is at least a second (Retry-After counts seconds)", n, per))
	}
	if by.by == 0 {
		panic("web.RateLimit: say what to count by: web.ByIP(), web.ByUser() or web.ByHeader(name)")
	}
	l := rateLimit{n: n, per: per, by: by}
	return func(op *huma.Operation) {
		if op.Metadata == nil {
			op.Metadata = map[string]any{}
		}
		limits, _ := op.Metadata[limitsKey].([]rateLimit)
		if slices.Contains(limits, l) {
			panic(fmt.Sprintf("web: operation %s %s declares the rate limit %s twice", op.Method, op.Path, l))
		}
		op.Metadata[limitsKey] = append(slices.Clone(limits), l)
	}
}

// limitsOf is the limits declared on an operation.
func limitsOf(op *huma.Operation) []rateLimit {
	l, _ := op.Metadata[limitsKey].([]rateLimit)
	return l
}

// limitOf is the limit a Limit declares.
func limitOf(l Limit) rateLimit {
	var op huma.Operation
	l(&op)
	return limitsOf(&op)[0]
}

// limiter counts the requests of the rate limits.
type limiter struct {
	now    func() time.Time
	shared *cache.Counter // nil without a store
	local  *cache.Counter // the memory of this instance: without a store, and while it fails
	store  string         // the module of the shared store
}

// counterNamespace is the namespace of the counts in the cache store.
const counterNamespace = "ratelimit"

func newLimiter(app *gosei.App, now func() time.Time) *limiter {
	l := &limiter{
		now:   now,
		local: cache.CounterOf(cache.NewMemory(cache.MemoryConfig{}, cache.WithClock(now)), counterNamespace),
	}
	for _, m := range app.Modules() {
		if s, ok := m.(cache.Store); ok {
			l.shared, l.store = cache.CounterOf(s, counterNamespace), m.Name()
			break
		}
	}
	return l
}

// check counts a request against the limits of its route and refuses it
// when it is over one of them, with Retry-After. route names the operation
// or the route: its method and path pattern.
func (s *Server) checkLimits(c fiber.Ctx, route string, limits []rateLimit) error {
	if len(limits) == 0 {
		return nil
	}
	ctx := c.Context()
	now := s.limiter.now()
	var wait time.Duration
	for _, l := range limits {
		window := now.UnixNano() / int64(l.per)
		left := time.Unix(0, (window+1)*int64(l.per)).Sub(now)
		key := limitKey(route, l, s.limitSubject(ctx, c, l.by)) + ":" + strconv.FormatInt(window, 10)
		n, err := s.limiter.count(ctx, key, left)
		if err != nil {
			continue // not even the memory of the instance: fail open
		}
		if n > int64(l.n) {
			wait = max(wait, left)
		}
	}
	if wait == 0 {
		return nil
	}
	seconds := int64((wait + time.Second - 1) / time.Second)
	c.Set(fiber.HeaderRetryAfter, strconv.FormatInt(seconds, 10))
	return Error(http.StatusTooManyRequests, CodeRateLimited, "too many requests: try again in "+strconv.FormatInt(seconds, 10)+" s")
}

func (l *limiter) count(ctx context.Context, key string, window time.Duration) (int64, error) {
	if l.shared != nil {
		if n, err := l.shared.Increment(ctx, key, window); err == nil {
			return n, nil
		}
		// The store failed — counted and logged by its monitor — or is left
		// alone: this instance counts on its own until it works again.
	}
	return l.local.Increment(ctx, key, window)
}

// limitSubject is who a request counts for.
func (s *Server) limitSubject(ctx context.Context, c fiber.Ctx, by LimitKey) string {
	switch by.by {
	case byUser:
		if id, ok := auth.From(ctx); ok {
			return "user:" + id.UserID
		}
	case byHeader:
		if v := c.Get(by.header); v != "" {
			return "header:" + v
		}
	}
	ip := ClientIP(ctx)
	if ip == "" {
		ip = s.clientIP(c)
	}
	return "ip:" + ip
}

// limitKey is the key of a count: a hash, so that a key has a bounded
// length whatever the path or the header, and the store holds no value of
// a header (an API key) in the clear.
func limitKey(route string, l rateLimit, subject string) string {
	sum := sha256.Sum256([]byte(route + "\x00" + l.String() + "\x00" + subject))
	return hex.EncodeToString(sum[:16])
}

// splitLimits takes the Limits out of the arguments of a route.
func splitLimits(args []any) ([]rateLimit, []any) {
	var (
		limits []rateLimit
		rest   = make([]any, 0, len(args))
	)
	for _, a := range args {
		l, ok := a.(Limit)
		if !ok {
			rest = append(rest, a)
			continue
		}
		r := limitOf(l)
		if slices.Contains(limits, r) {
			panic(fmt.Sprintf("web: a route declares the rate limit %s twice", r))
		}
		limits = append(limits, r)
	}
	return limits, rest
}

// documentLimits gives an operation that declares rate limits, as it is
// added to the document, the 429 response with its Retry-After header and
// the extension x-gosei-rate-limits.
func documentLimits(op *huma.Operation, codes map[int][]string) {
	limits := limitsOf(op)
	if len(limits) == 0 {
		return
	}
	codes[http.StatusTooManyRequests] = append(codes[http.StatusTooManyRequests], CodeRateLimited)
	described := make([]map[string]any, len(limits))
	for i, l := range limits {
		described[i] = map[string]any{"limit": l.n, "perSeconds": int64(l.per / time.Second), "by": l.by.String()}
	}
	if op.Extensions == nil {
		op.Extensions = map[string]any{}
	}
	op.Extensions["x-gosei-rate-limits"] = described
}

// retryAfterHeader is the header of the 429 response in the document.
var retryAfterHeader = &huma.Param{
	Description: "Seconds until the window of the rate limit ends.",
	Schema:      &huma.Schema{Type: huma.TypeInteger, Minimum: new(float64(1))},
}

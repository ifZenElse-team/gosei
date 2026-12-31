package webtest_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/gofiber/fiber/v3"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/auth"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

// failing answers with a 500 whose cause only the log knows.
type failing struct{}

func (failing) Name() string { return "failing" }

func (failing) Routes(r *web.Router) {
	huma.Post(r.Group("/v1/failing"), "", func(context.Context, *struct{}) (*struct{}, error) {
		return nil, errors.New(`insert into orders: violates foreign key constraint "orders_user_id_fkey"`)
	})
}

// fatal is a test whose Fatal is recorded and ends the goroutine, as
// testing.T's does.
type fatal struct {
	testing.TB
	message string
}

func (f *fatal) Helper() {}
func (f *fatal) Fatal(args ...any) {
	f.message = fmt.Sprint(args...)
	runtime.Goexit()
}
func (f *fatal) Fatalf(format string, args ...any) { f.Fatal(fmt.Sprintf(format, args...)) }

// failure runs fn with a test of its own and returns the message it failed
// with.
func failure(t *testing.T, fn func(tb testing.TB)) string {
	f := &fatal{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn(f)
	}()
	<-done
	return f.message
}

func TestAnUnexpected5xxShowsItsCause(t *testing.T) {
	for name, require := range map[string]func(r *webtest.Response){
		"RequireStatus":  func(r *webtest.Response) { r.RequireStatus(http.StatusCreated) },
		"RequireProblem": func(r *webtest.Response) { r.RequireProblem(http.StatusInternalServerError, "order_not_found") },
	} {
		msg := failure(t, func(tb testing.TB) {
			c := webtest.New(tb, []gosei.Module{failing{}})
			require(c.Post("/v1/failing", map[string]any{}))
		})
		if !strings.Contains(msg, "status 500") && !strings.Contains(msg, "errorCode") {
			t.Fatalf("%s: %s", name, msg)
		}
		if !strings.Contains(msg, "orders_user_id_fkey") || !strings.Contains(msg, "http.request.failed") {
			t.Fatalf("%s: the failure must show what the application logged for the request:\n%s", name, msg)
		}
	}
}

// whoami answers who sends the request, to administrators only, and a
// plain route an error that is not a problem.
type whoami struct{}

func (whoami) Name() string { return "whoami" }

func (whoami) Routes(r *web.Router) {
	huma.Get(r.Group("/v1/whoami"), "", func(ctx context.Context, _ *struct{}) (*struct{ Body string }, error) {
		id, _ := auth.From(ctx)
		return &struct{ Body string }{Body: id.UserID}, nil
	}, web.Role("admin"))
	r.Fiber().Get("/plain-error", func(c fiber.Ctx) error {
		return c.Status(http.StatusNotFound).JSON(map[string]any{"status": 404, "errorCode": "not_found"})
	}, web.Public())
}

func TestARequestOfTheTestActsAsTheUser(t *testing.T) {
	c := webtest.New(t, []gosei.Module{webtest.Auth(), whoami{}})
	const user = "0b0e5d2e-0000-4000-8000-000000000001"
	send := func(header http.Header) (int, string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, c.URL("/v1/whoami"), nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header = header
		hc := &http.Client{Transport: &http.Transport{}}
		t.Cleanup(hc.CloseIdleConnections)
		res, err := hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		body, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(body)
	}
	if status, body := send(c.As(user, "admin").With("X-Extra", "1").Header()); status != http.StatusOK || !strings.Contains(body, user) {
		t.Errorf("as an administrator: %d %s", status, body)
	}
	if status, _ := send(c.As(user).Header()); status != http.StatusForbidden {
		t.Errorf("as a user without the role: %d", status)
	}
	if status, _ := send(c.Header()); status != http.StatusUnauthorized {
		t.Errorf("anonymous: %d", status)
	}
	// The copy is the test's: changing it changes nothing of the client.
	h := c.As(user, "admin").Header()
	h.Del("X-Gosei-Test-User")
	c.Get("/v1/whoami").RequireUnauthenticated()
}

func TestRequireProblemChecksTheMediaType(t *testing.T) {
	c := webtest.New(t, []gosei.Module{whoami{}})
	msg := failure(t, func(tb testing.TB) {
		webtest.New(tb, []gosei.Module{whoami{}}).Get("/plain-error").RequireProblem(http.StatusNotFound, "not_found")
	})
	if !strings.Contains(msg, `Content-Type "application/json`) || !strings.Contains(msg, "want application/problem+json") {
		t.Errorf("a JSON error that is not a problem passed, or the failure does not say why: %q", msg)
	}
	// A problem of the framework passes.
	c.Get("/v1/nothing-here").RequireProblem(http.StatusNotFound, "not_found")
}

// perAddress allows one request a minute per client address.
type perAddress struct{}

func (perAddress) Name() string { return "per-address" }

func (perAddress) Routes(r *web.Router) {
	huma.Get(r.Group("/v1/once"), "", func(context.Context, *struct{}) (*struct{}, error) { return nil, nil },
		web.Public(), web.RateLimit(1, time.Minute, web.ByIP()))
}

// Behind the proxy that the test is, the client is the rightmost address of
// X-Forwarded-For; without it, every request comes from the test.
func TestAServerBehindAProxy(t *testing.T) {
	c := webtest.NewBehindProxy(t, []gosei.Module{perAddress{}})
	visitor := c.With("X-Forwarded-For", "203.0.113.7")
	visitor.Get("/v1/once").RequireStatus(http.StatusNoContent)
	visitor.Get("/v1/once").RequireProblem(http.StatusTooManyRequests, web.CodeRateLimited)
	// What a client writes to the left is not its address.
	c.With("X-Forwarded-For", "198.51.100.1, 203.0.113.7").Get("/v1/once").
		RequireProblem(http.StatusTooManyRequests, web.CodeRateLimited)
	// Another address is another client, and so is the proxy itself.
	c.With("X-Forwarded-For", "203.0.113.8").Get("/v1/once").RequireStatus(http.StatusNoContent)
	c.Get("/v1/once").RequireStatus(http.StatusNoContent)

	// New trusts no proxy: the header changes nothing.
	plain := webtest.New(t, []gosei.Module{perAddress{}})
	plain.With("X-Forwarded-For", "203.0.113.7").Get("/v1/once").RequireStatus(http.StatusNoContent)
	plain.With("X-Forwarded-For", "203.0.113.8").Get("/v1/once").
		RequireProblem(http.StatusTooManyRequests, web.CodeRateLimited)
}

// TestAQueryThatIsNotEscapedFailsTheTest: Go sends a query as it is given,
// and the server cannot read a request line with a space in it; the client
// says so rather than handing over the server's refusal.
func TestAQueryThatIsNotEscapedFailsTheTest(t *testing.T) {
	msg := failure(t, func(tb testing.TB) {
		webtest.New(tb, []gosei.Module{whoami{}}).Get("/v1/whoami?q=first or second")
	})
	if !strings.Contains(msg, "sends escaped") || !strings.Contains(msg, "url.Values") {
		t.Fatalf("%q", msg)
	}
	// A path is escaped by Go; an escaped query goes through.
	c := webtest.New(t, []gosei.Module{whoami{}})
	c.Get("/v1/nothing here?"+url.Values{"q": {"first or second"}}.Encode()).RequireProblem(http.StatusNotFound, "not_found")
}

// TestNewWithConfig: a test of an upload over the default limit raises it.
func TestNewWithConfig(t *testing.T) {
	big := strings.Repeat("x", 5<<20)
	c := webtest.NewWithConfig(t, web.Config{BodyLimit: 6 << 20, Host: "192.0.2.1", Port: 1}, []gosei.Module{sized{}})
	if got := string(c.Do(http.MethodPost, "/size", big).RequireStatus(http.StatusOK).Body); got != "5242880" {
		t.Fatalf("%s bytes", got)
	}
}

type sized struct{}

func (sized) Name() string { return "sized" }

func (sized) Routes(r *web.Router) {
	r.Fiber().Post("/size", func(c fiber.Ctx) error { return c.SendString(fmt.Sprint(len(c.Body()))) })
}

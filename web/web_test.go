package web_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/gofiber/fiber/v3"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/logger"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/internal/testmods/alpha"
	"github.com/ifzenelse-team/gosei/web/internal/testmods/beta"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

// errShared is returned by reference from several requests, like a sentinel.
var errShared = web.Conflict("name_taken", "this name is already taken")

type note struct {
	ID   int    `json:"id"`
	Text string `json:"text"`
}

type getInput struct {
	ID int `path:"id" minimum:"1"`
}

type createInput struct {
	Body struct {
		Text string `json:"text" minLength:"1" maxLength:"20"`
	}
}

type noteOutput struct {
	Body note
}

// notes is a module with one route for every way a request can end.
type notes struct {
	seenRequestID string
}

func (*notes) Name() string { return "notes" }

func (n *notes) Routes(r *web.Router) {
	api := r.Group("/v1/notes")

	huma.Get(api, "/{id}", func(ctx context.Context, in *getInput) (*noteOutput, error) {
		n.seenRequestID = logger.RequestID(ctx)
		switch in.ID {
		case 404:
			return nil, web.NotFound("note_not_found", "no such note")
		case 409:
			return nil, errShared
		case 500:
			return nil, errors.New("pq: password authentication failed for user admin")
		case 666:
			panic("nil pointer in handler")
		}
		return &noteOutput{Body: note{ID: in.ID, Text: "hello"}}, nil
	})

	huma.Post(api, "", func(_ context.Context, in *createInput) (*noteOutput, error) {
		return &noteOutput{Body: note{ID: 1, Text: in.Body.Text}}, nil
	}, func(op *huma.Operation) { op.Tags = []string{"custom"} })

	r.Fiber().Get("/plain", func(c fiber.Ctx) error { return c.SendString("plain") })
	r.Fiber().Get("/teapot", func(fiber.Ctx) error { return fiber.NewError(http.StatusTeapot, "short and stout") })
}

func TestSuccessfulOperation(t *testing.T) {
	n := &notes{}
	c := webtest.New(t, []gosei.Module{n})

	res := c.With(web.HeaderRequestID, "client-supplied-id").Get("/v1/notes/7").RequireStatus(http.StatusOK)
	var got note
	res.JSON(&got)
	if got != (note{ID: 7, Text: "hello"}) {
		t.Fatalf("got %+v", got)
	}
	if strings.Contains(string(res.Body), "$schema") {
		t.Errorf("response must not carry $schema: %s", res.Body)
	}
	if id := res.Header.Get(web.HeaderRequestID); id != "client-supplied-id" || n.seenRequestID != id {
		t.Errorf("request id: header %q, handler context %q", id, n.seenRequestID)
	}

	res = c.With(web.HeaderRequestID, "bad id!").Get("/v1/notes/7")
	if id := res.Header.Get(web.HeaderRequestID); len(id) != 36 || n.seenRequestID != id {
		t.Errorf("an invalid request id must be replaced with a generated one, got %q", id)
	}

	c.Get("/plain").RequireStatus(http.StatusOK)
}

func TestEveryErrorIsAProblem(t *testing.T) {
	c := webtest.New(t, []gosei.Module{&notes{}})

	cases := []struct {
		name   string
		res    *webtest.Response
		status int
		code   string
		detail string
	}{
		{"domain error", c.Get("/v1/notes/404"), 404, "note_not_found", "no such note"},
		{"shared error value", c.Get("/v1/notes/409"), 409, "name_taken", "this name is already taken"},
		{"unexpected error", c.Get("/v1/notes/500"), 500, "internal_error", "unexpected error occurred"},
		{"panic", c.Get("/v1/notes/666"), 500, "internal_error", "internal error"},
		{"path validation", c.Get("/v1/notes/0"), 422, "invalid_argument", "validation failed"},
		{"body validation", c.Post("/v1/notes", map[string]any{"text": ""}), 422, "invalid_argument", "validation failed"},
		{"unknown field", c.Post("/v1/notes", map[string]any{"text": "a", "extra": 1}), 422, "invalid_argument", "validation failed"},
		{"malformed body", c.Post("/v1/notes", "{"), 400, "bad_request", ""},
		{"unknown route", c.Get("/nowhere"), 404, "not_found", ""},
		{"wrong method", c.Delete("/v1/notes/1"), 405, "method_not_allowed", ""},
		{"fiber error", c.Get("/teapot"), 418, "http_418", "short and stout"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.res.RequireStatus(tc.status)
			if ct := tc.res.Header.Get("Content-Type"); !strings.HasPrefix(ct, web.ProblemContentType) {
				t.Errorf("Content-Type = %q", ct)
			}
			p := tc.res.Problem()
			if p.Status != tc.status || p.Code != tc.code || p.Title != http.StatusText(tc.status) {
				t.Errorf("problem = %s", tc.res.Body)
			}
			if tc.detail != "" && p.Detail != tc.detail {
				t.Errorf("detail = %q, want %q", p.Detail, tc.detail)
			}
			if p.RequestID == "" || p.RequestID != tc.res.Header.Get(web.HeaderRequestID) {
				t.Errorf("requestId %q must repeat the header %q", p.RequestID, tc.res.Header.Get(web.HeaderRequestID))
			}
			if tc.status >= 500 && (len(p.Errors) > 0 || strings.Contains(string(tc.res.Body), "password")) {
				t.Errorf("a server error must not expose its cause: %s", tc.res.Body)
			}
			if tc.status == 422 && (len(p.Errors) == 0 || p.Errors[0].Location == "") {
				t.Errorf("a validation error must say where: %s", tc.res.Body)
			}
		})
	}

	// The shared error value must stay untouched between requests.
	var shared *web.Problem
	if !errors.As(errShared, &shared) || shared.RequestID != "" {
		t.Errorf("the handler's error value was modified: %+v", shared)
	}
}

func TestErrorCode(t *testing.T) {
	for want, err := range map[string]error{
		"":                nil,
		"email_taken":     web.Conflict("email_taken", "x"),
		"forbidden":       web.Forbidden("", "x"),
		"unauthenticated": huma.Error401Unauthorized("x"),
		"bad_request":     web.BadRequest("", "x"),
		"internal_error":  errors.New("boom"),
	} {
		if got := web.ErrorCode(err); got != want {
			t.Errorf("ErrorCode(%v) = %q, want %q", err, got, want)
		}
	}
	wrapped := errors.Join(errors.New("context"), web.Unauthorized("token_expired", "x"))
	if got := web.ErrorCode(wrapped); got != "token_expired" {
		t.Errorf("a wrapped Problem must be found, got %q", got)
	}
}

func TestPagination(t *testing.T) {
	c := webtest.New(t, []gosei.Module{alpha.Module{}, beta.Module{}})

	var page web.Page[alpha.Item]
	c.Get("/v1/alpha/items").RequireStatus(http.StatusOK).JSON(&page)
	if page.Page != 1 || page.PageSize != web.DefaultPageSize || page.Total != 41 || page.Items[0].ID != 0 {
		t.Errorf("defaults: %+v", page)
	}

	c.Get("/v1/beta/items?page=3&pageSize=10").RequireStatus(http.StatusOK).JSON(&page)
	if page.Page != 3 || page.PageSize != 10 || page.Items[0].ID != 20 || page.Items[0].Name != "beta" {
		t.Errorf("page 3: %+v", page)
	}

	c.Get("/v1/alpha/items?pageSize=1000").RequireStatus(http.StatusUnprocessableEntity)
	c.Get("/v1/alpha/items?page=0").RequireStatus(http.StatusUnprocessableEntity)

	empty := web.NewPage[int](nil, 0, web.PageQuery{})
	if empty.Items == nil || empty.Page != 1 || empty.PageSize != web.DefaultPageSize {
		t.Errorf("NewPage of nothing: %+v", empty)
	}
	if got := (web.PageQuery{Page: 1 << 62, PageSize: 100}).Offset(); got < 0 {
		t.Errorf("Offset overflowed: %d", got)
	}
}

type dependency struct {
	name string
	err  error
}

func (d dependency) Name() string                      { return d.name }
func (d dependency) CheckHealth(context.Context) error { return d.err }

func TestProbes(t *testing.T) {
	c := webtest.New(t, []gosei.Module{dependency{name: "db"}, &notes{}})
	c.Get(web.PathLive).RequireStatus(http.StatusOK)
	c.Get(web.PathReady).RequireStatus(http.StatusOK)

	c = webtest.New(t, []gosei.Module{dependency{name: "db"}, dependency{name: "broker", err: errors.New("connection refused")}})
	c.Get(web.PathLive).RequireStatus(http.StatusOK)
	var report struct {
		Status string
		Checks map[string]struct{ Status, Error string }
	}
	c.Get(web.PathReady).RequireStatus(http.StatusServiceUnavailable).JSON(&report)
	if report.Status != "down" || report.Checks["db"].Status != "up" ||
		report.Checks["broker"].Status != "down" || report.Checks["broker"].Error != "connection refused" {
		t.Errorf("report: %+v", report)
	}
}

func TestMetrics(t *testing.T) {
	c := webtest.New(t, []gosei.Module{&notes{}})
	c.Get("/v1/notes/7")
	c.Get("/v1/notes/404")
	c.Get("/random/scanner/url")
	c.Get(web.PathReady)

	body := string(c.Get(web.PathMetrics).RequireStatus(http.StatusOK).Body)
	for _, want := range []string{
		`http_requests_total{method="GET",path="/v1/notes/:id",service="test",status="200"} 1`,
		`http_requests_total{method="GET",path="/v1/notes/:id",service="test",status="404"} 1`,
		`http_requests_total{method="GET",path="unknown",service="test",status="404"} 1`,
		`http_request_duration_seconds_count{method="GET",path="/v1/notes/:id",service="test"} 2`,
		"go_goroutines",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics lack %q", want)
		}
	}
	if strings.Contains(body, web.PathReady) || strings.Contains(body, "scanner") {
		t.Error("probes and raw URLs must not appear in metric labels")
	}
}

func TestMiddlewareDoesNotGuardProbes(t *testing.T) {
	deny := func(c fiber.Ctx) error { return fiber.ErrUnauthorized }
	c := webtest.New(t, []gosei.Module{&notes{}}, web.WithMiddleware(deny))

	c.Get("/v1/notes/7").RequireStatus(http.StatusUnauthorized)
	c.Get(web.PathLive).RequireStatus(http.StatusOK)
	c.Get(web.PathReady).RequireStatus(http.StatusOK)
	c.Get(web.PathMetrics).RequireStatus(http.StatusOK)
	c.Do(http.MethodHead, web.PathLive, nil).RequireStatus(http.StatusOK)

	// Another method on the path of a probe is not a probe: no route
	// answers it, so it goes through the middleware like any other request.
	c.Post(web.PathLive, nil).RequireStatus(http.StatusUnauthorized)
	c.Do(http.MethodDelete, web.PathMetrics, nil).RequireStatus(http.StatusUnauthorized)
}

func TestBusyPortFailsStartup(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	port := ln.Addr().(*net.TCPAddr).Port

	app := gosei.New(gosei.Config{Name: "test"}, gosei.WithLogger(logger.Discard()))
	app.Use(web.New(web.Config{Host: "127.0.0.1", Port: port}))
	err = app.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "start web") {
		t.Fatalf("want a startup error for port %s, got %v", strconv.Itoa(port), err)
	}
}

// keeper stores what requests bring, the way an in-memory repository does.
type keeper struct {
	mu   sync.Mutex
	kept []string
}

func (*keeper) Name() string { return "keeper" }

func (k *keeper) Routes(r *web.Router) {
	keep := func(value string) {
		k.mu.Lock()
		defer k.mu.Unlock()
		k.kept = append(k.kept, value)
	}
	r.Fiber().Post("/form", func(c fiber.Ctx) error { keep(c.FormValue("name")); return nil })
	r.Fiber().Get("/path/:name", func(c fiber.Ctx) error { keep(c.Params("name")); return nil })
	r.Fiber().Get("/query", func(c fiber.Ctx) error { keep(c.Query("name")); return nil })
	huma.Get(r.API(), "/typed/{name}", func(_ context.Context, in *struct {
		Name string `path:"name"`
		Tag  string `query:"tag"`
	}) (*struct{}, error) {
		keep(in.Name)
		keep(in.Tag)
		return nil, nil
	})
}

func TestValuesOfARequestSurviveTheRequest(t *testing.T) {
	k := &keeper{}
	c := webtest.New(t, []gosei.Module{k})
	form := c.With("Content-Type", "application/x-www-form-urlencoded")

	// Each value is followed by a request that would overwrite the buffer
	// it came in.
	form.Post("/form", "name=first-value")
	form.Post("/form", "name=SECOND")
	c.Get("/path/first-value")
	c.Get("/path/SECOND")
	c.Get("/query?name=first-value")
	c.Get("/query?name=SECOND")
	c.Get("/typed/first-value?tag=first-tag")
	c.Get("/typed/SECOND?tag=OTHER")
	for range 20 {
		c.Get("/query?name=XXXXXXXXXXXXXXXXXXXXXXXX")
	}

	k.mu.Lock()
	defer k.mu.Unlock()
	want := []string{"first-value", "SECOND", "first-value", "SECOND", "first-value", "SECOND", "first-value", "first-tag", "SECOND", "OTHER"}
	if got := k.kept[:len(want)]; !reflect.DeepEqual(got, want) {
		t.Fatalf("a value kept after its request was changed by a later one:\n got  %q\n want %q", got, want)
	}
}

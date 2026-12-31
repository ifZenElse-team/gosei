package httpclient_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/httpclient"
	"github.com/ifzenelse-team/gosei/httpclient/httpclienttest"
	"github.com/ifzenelse-team/gosei/problem"
)

func post(t *testing.T, c *httpclient.Client, out any) error {
	t.Helper()
	req, err := httpclient.NewJSONRequest(context.Background(), http.MethodPost, "/v1/quotes", map[string]int{"n": 1})
	if err != nil {
		t.Fatal(err)
	}
	return c.DoJSON(req, out)
}

// refusal is an answer of a gosei service: a problem.
func refusal(status int, body any) httpclienttest.Response {
	res := httpclienttest.JSON(status, body)
	res.Header.Set("Content-Type", "application/problem+json")
	return res
}

// TestTheProblemOfTheOtherServiceIsRead: the errorCode and the field errors
// come after a detail longer than the excerpt of the body.
func TestTheProblemOfTheOtherServiceIsRead(t *testing.T) {
	remote := httpclienttest.New(t)
	detail := strings.Repeat("a line names a product that is not sold; ", 50)
	remote.On("POST /v1/quotes", refusal(http.StatusConflict, map[string]any{
		"title": "Conflict", "status": 409, "detail": detail, "errorCode": "sku_unknown",
		"errors": []map[string]any{{"message": "not sold", "location": "body.lines[2].sku", "value": "lamp", "code": "unknown"}},
	}))
	err := post(t, httpclient.New("billing", remote.Config()), nil)
	var se *httpclient.StatusError
	if !errors.As(err, &se) || se.Code() != "sku_unknown" {
		t.Fatalf("the code of the refusal: %v", err)
	}
	if len(se.Body) != 512 {
		t.Errorf("the excerpt has %d bytes", len(se.Body))
	}
	want := problem.Field{Location: "body.lines[2].sku", Message: "not sold", Value: "lamp", Code: "unknown"}
	if se.Problem.Status != 409 || se.Problem.Detail != detail || !slices.Equal(se.Problem.Fields, []problem.Field{want}) {
		t.Errorf("the problem: %+v", se.Problem)
	}
	// Passed on, without the value this service sent.
	d, ok := problem.From(err)
	want.Value = nil
	if !ok || d.Status != 409 || d.Code != "sku_unknown" || d.Detail != detail || !slices.Equal(d.Fields, []problem.Field{want}) {
		t.Errorf("what the caller answers: %+v", d)
	}
	if se.Problem.Fields[0].Value != "lamp" {
		t.Error("passing the problem on changed it")
	}
}

// TestWhatTheCallerAnswersAndWhatIsTriedAgain: for every kind of answer,
// the problem a handler answers by returning the error as it is, and
// whether a job that returns it is tried again.
func TestWhatTheCallerAnswersAndWhatIsTriedAgain(t *testing.T) {
	gosei4xx := func(status int, code string) httpclienttest.Response {
		return refusal(status, map[string]any{"status": status, "errorCode": code, "detail": "secret of billing"})
	}
	later := func(res httpclienttest.Response) httpclienttest.Response {
		res.Header.Set("Retry-After", "60")
		return res
	}
	for name, tc := range map[string]struct {
		answer    httpclienttest.Response
		status    int
		code      string
		passes    bool // the detail of the other service
		permanent bool
	}{
		"a refusal":                             {gosei4xx(422, "invalid_argument"), 422, "invalid_argument", true, true},
		"a status of the application":           {gosei4xx(402, "payment_declined"), 402, "payment_declined", true, true},
		"something not there":                   {gosei4xx(404, "quote_not_found"), 404, "quote_not_found", true, true},
		"a limit":                               {gosei4xx(429, "too_many_requests"), 429, "too_many_requests", true, false},
		"a refusal for now":                     {later(gosei4xx(409, "busy")), 409, "busy", true, false},
		"no such route":                         {gosei4xx(404, "not_found"), 502, "internal_error", false, false},
		"the wrong method":                      {gosei4xx(405, "method_not_allowed"), 502, "internal_error", false, false},
		"no key":                                {gosei4xx(401, "unauthenticated"), 502, "internal_error", false, false},
		"not allowed":                           {gosei4xx(403, "forbidden"), 502, "internal_error", false, false},
		"the idempotency key is in use":         {gosei4xx(409, "idempotency_key_in_use"), 503, "unavailable", false, false},
		"the idempotency key was for another":   {gosei4xx(422, "idempotency_key_reused"), 502, "internal_error", false, true},
		"a refusal that is no problem":          {httpclienttest.JSON(404, map[string]string{"errorCode": "secret"}), 502, "internal_error", false, true},
		"a limit that is no problem":            {httpclienttest.Status(429), 503, "unavailable", false, false},
		"too slow a request":                    {httpclienttest.Status(408), 504, "internal_error", false, false},
		"its own fault":                         {gosei4xx(500, "secret"), 502, "internal_error", false, false},
		"down":                                  {httpclienttest.Status(503), 503, "unavailable", false, false},
		"down, says who":                        {gosei4xx(503, "ledger_unavailable"), 503, "ledger_unavailable", false, false},
		"a service behind it too slow":          {gosei4xx(504, "provider_timeout"), 504, "provider_timeout", false, false},
		"a redirect":                            {httpclienttest.Status(302), 502, "internal_error", false, false},
		"a problem without an errorCode (4xx)":  {refusal(400, map[string]any{"detail": "secret"}), 502, "internal_error", false, true},
		"a problem that is no JSON, whatsoever": {httpclienttest.Response{Status: 400, Header: http.Header{"Content-Type": {"application/problem+json"}}, Body: []byte("{")}, 502, "internal_error", false, true},
	} {
		t.Run(name, func(t *testing.T) {
			remote := httpclienttest.New(t)
			remote.On("POST /v1/quotes", tc.answer)
			err := post(t, httpclient.New("billing", remote.Config()), nil)
			d, ok := problem.From(err)
			if !ok || d.Status != tc.status || d.Code != tc.code || strings.Contains(d.Detail, "secret") != tc.passes {
				t.Errorf("answers %+v, want %d %s", d, tc.status, tc.code)
			}
			if got := gosei.IsPermanent(err); got != tc.permanent {
				t.Errorf("permanent = %v", got)
			}
		})
	}
}

func TestACallWithoutAnAnswerIsAProblemTooAndIsTriedAgain(t *testing.T) {
	remote := httpclienttest.New(t)
	remote.On("POST /v1/quotes", httpclienttest.Response{Delay: time.Hour})
	cfg := remote.Config()
	cfg.Timeout = 50 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	given, _ := httpclient.NewJSONRequest(ctx, http.MethodPost, "/v1/quotes", nil)
	for name, tc := range map[string]struct {
		err    error
		status int
		code   string
	}{
		"nobody listens":        {post(t, httpclient.New("billing", httpclient.Config{BaseURL: "http://127.0.0.1:1", MaxAttempts: 1}), nil), 503, "unavailable"},
		"no answer in time":     {post(t, httpclient.New("billing", cfg), nil), 504, "internal_error"},
		"the caller gave it up": {httpclient.New("billing", remote.Config()).DoJSON(given, nil), 499, "client_closed_request"},
	} {
		d, ok := problem.From(tc.err)
		if !ok || d.Status != tc.status || d.Code != tc.code || strings.Contains(d.Detail, "127.0.0.1") {
			t.Errorf("%s: answers %+v, want %d %s (%v)", name, d, tc.status, tc.code, tc.err)
		}
		if gosei.IsPermanent(tc.err) {
			t.Errorf("%s: permanent", name)
		}
	}
}

type line struct {
	SKU       string `json:"sku"`
	UnitPrice int64  `json:"unitPrice,omitempty"`
}

type quote struct {
	page
	*Extra
	Total    int64           `json:"total"`
	Lines    []line          `json:"lines"`
	Note     *string         `json:"note"`
	Discount int64           `json:"discount,omitzero"`
	By       map[string]line `json:"by"`
	At       time.Time
	Raw      json.RawMessage `json:"raw"`
	Hidden   int             `json:"-"`
	internal int
}

type page struct {
	Number int    `json:"number"`
	Total  string `json:"total"` // hidden by quote's
}

type Extra struct {
	Source string `json:"source"`
}

// TestAnAnswerWithoutAMemberIsAnError: a member the caller needs is never
// left at zero silently — and what is optional, or null, is.
func TestAnAnswerWithoutAMemberIsAnError(t *testing.T) {
	const whole = `{"number":1,"total":2500,"lines":[{"sku":"lamp"}],"by":{"a":{"sku":"lamp"}},"at":"2026-12-31T00:00:00Z","raw":null}`
	for name, tc := range map[string]struct {
		body string
		want []string
	}{
		"all it needs, one in another case": {whole, nil},
		"more than it needs":                {strings.Replace(whole, "{", `{"new":{"a":1},"note":"x",`, 1), nil},
		"null is there":                     {strings.Replace(whole, `[{"sku":"lamp"}]`, "null", 1), nil},
		"renamed":                           {strings.Replace(whole, `"total"`, `"totalAmount"`, 1), []string{"total"}},
		"in a list and in a map":            {strings.ReplaceAll(whole, `"sku"`, `"code"`), []string{"lines[0].sku", `by["a"].sku`}},
		"nothing":                           {`{}`, []string{"total", "lines", "by", "At", "raw", "number"}},
		"no body":                           {``, nil},
	} {
		t.Run(name, func(t *testing.T) {
			remote := httpclienttest.New(t)
			remote.On("POST /v1/quotes", httpclienttest.Response{Status: 201, Body: []byte(tc.body)})
			var q quote
			err := post(t, httpclient.New("billing", remote.Config()), &q)
			if tc.want == nil {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			var ae *httpclient.AnswerError
			if !errors.As(err, &ae) || !slices.Equal(ae.Missing, tc.want) {
				t.Fatalf("err = %v, want the members %q named", err, tc.want)
			}
			for _, part := range []string{"billing: POST " + remote.URL + "/v1/quotes answered 201", `"` + tc.want[0] + `"`, "*httpclient_test.quote"} {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("%q does not say %q", err, part)
				}
			}
			if d, _ := problem.From(err); d.Status != 502 || !gosei.IsPermanent(err) {
				t.Errorf("answers %+v, permanent %v", d, gosei.IsPermanent(err))
			}
		})
	}
	_ = quote{internal: 0}
}

// TestAnAnswerCutOffIsNotAWrongAnswer: a connection that breaks in the
// middle of the body is a failure of the call, to be tried again.
func TestAnAnswerCutOffIsNotAWrongAnswer(t *testing.T) {
	remote := httpclienttest.New(t)
	remote.On("POST /v1/quotes", httpclienttest.Response{Status: 201, Header: http.Header{"Content-Length": {"1000"}}, Body: []byte(`{"total":`)})
	err := post(t, httpclient.New("billing", remote.Config()), &struct{ Total int }{})
	d, _ := problem.From(err)
	if err == nil || gosei.IsPermanent(err) || d.Status != 503 {
		t.Errorf("%v: answers %+v, permanent %v", err, d, gosei.IsPermanent(err))
	}
}

func TestCallsAreCounted(t *testing.T) {
	remote := httpclienttest.New(t)
	remote.On("GET /v1/quotes", httpclienttest.Status(503), httpclienttest.Status(200), httpclienttest.Status(404))
	client := httpclient.New("billing", remote.Config())
	for range 2 {
		get(t, context.Background(), client, "/v1/quotes")
	}
	s := client.CallStats()
	if s.Client != "billing" || s.Outcomes["2xx"] != 1 || s.Outcomes["4xx"] != 1 || s.Outcomes["5xx"] != 0 || s.Retries != 1 || s.Count != 2 || s.Sum <= 0 {
		t.Errorf("%+v", s)
	}
	down := httpclient.New("down", httpclient.Config{BaseURL: "http://127.0.0.1:1", MaxAttempts: 1})
	_ = post(t, down, nil)
	if s := down.CallStats(); s.Outcomes["unreachable"] != 1 {
		t.Errorf("%+v", s)
	}
}

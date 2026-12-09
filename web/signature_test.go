package web_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/gofiber/fiber/v3"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/cache/cachetest"
	"github.com/ifzenelse-team/gosei/goseitest"
	"github.com/ifzenelse-team/gosei/logger"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

const (
	hookSecret    = "a secret shared with the provider"
	oldHookSecret = "the secret the provider had before"
)

var hook = web.HMAC{Secret: hookSecret, PreviousSecrets: []string{oldHookSecret}}

// hooks receives signed requests; with a limit, rate-limited by IP.
type hooks struct {
	verifier web.RequestVerifier
	limit    int
}

func (hooks) Name() string { return "hooks" }

type event struct {
	ID   string `json:"id" minLength:"1"`
	Kind string `json:"kind" enum:"bounce,complaint"`
}

type hookInput struct {
	Body    event
	RawBody []byte
}

type hookOutput struct {
	Status int
	Body   struct {
		ID  string `json:"id"`
		Raw string `json:"raw"`
	}
}

func (h hooks) Routes(r *web.Router) {
	limit := h.limit
	if limit == 0 {
		limit = 1000
	}
	api := r.Group("/v1/hooks")
	huma.Post(api, "/events", func(_ context.Context, in *hookInput) (*hookOutput, error) {
		out := &hookOutput{Status: http.StatusAccepted}
		out.Body.ID, out.Body.Raw = in.Body.ID, string(in.RawBody)
		return out, nil
	}, func(op *huma.Operation) {
		op.OperationID, op.DefaultStatus = "hooks-events", http.StatusAccepted
	}, web.Signed(h.verifier), web.RateLimit(limit, time.Minute, web.ByIP()))
	r.Fiber().Post("/hooks/plain", web.Signed(h.verifier), func(c fiber.Ctx) error {
		return c.Send(c.Body())
	})
}

func hookApp(t *testing.T, v web.RequestVerifier, modules ...gosei.Module) (*webtest.Client, *cachetest.Clock) {
	t.Helper()
	return limitedHookApp(t, hooks{verifier: v}, modules...)
}

func limitedHookApp(t *testing.T, h hooks, modules ...gosei.Module) (*webtest.Client, *cachetest.Clock) {
	t.Helper()
	clock := cachetest.NewClock()
	server := web.New(web.Config{Host: "127.0.0.1"}, web.WithClock(clock.Now))
	app := goseitest.New()
	app.Use(modules...).Use(h, server)
	return webtest.Run(t, app, server), clock
}

const bounce = `{"id":"evt_1","kind":"bounce"}`

func TestASignedRequestIsTakenWithItsRawAndDecodedBody(t *testing.T) {
	c, clock := hookApp(t, hook)
	res := c.With(web.DefaultSignatureHeader, hook.Sign(clock.Now(), []byte(bounce))).
		With("Content-Type", "application/json").
		Do(http.MethodPost, "/v1/hooks/events", bounce).RequireStatus(http.StatusAccepted)
	var out struct{ ID, Raw string }
	res.JSON(&out)
	if out.ID != "evt_1" || out.Raw != bounce {
		t.Errorf("the handler got %+v; want the decoded body and the raw bytes", out)
	}
	// A plain route.
	if body := c.With(web.DefaultSignatureHeader, hook.Sign(clock.Now(), []byte("x"))).Do(http.MethodPost, "/hooks/plain", "x").RequireStatus(http.StatusOK).Body; string(body) != "x" {
		t.Errorf("plain route answered %q", body)
	}
}

func TestABadSignatureIsRefusedBeforeTheBody(t *testing.T) {
	c, clock := hookApp(t, web.HMAC{Secret: hookSecret})
	now := clock.Now()
	other := web.HMAC{Secret: "somebody else's secret, long enough"}
	mac := hook.Sign(now, []byte(bounce))
	for name, header := range map[string]string{
		"no signature":       "",
		"another secret":     other.Sign(now, []byte(bounce)),
		"another body":       hook.Sign(now, []byte(`{"id":"evt_2","kind":"bounce"}`)),
		"no time":            mac[strings.Index(mac, ",")+1:],
		"no MAC":             "t=" + strings.TrimPrefix(mac[:strings.Index(mac, ",")], "t="),
		"a MAC cut short":    mac[:len(mac)-2],
		"not hex":            strings.Replace(mac, "v1=", "v1=zz", 1),
		"garbage":            "nonsense",
		"a huge header":      mac + strings.Repeat(",v1=00", 1000),
		"a time far ahead":   hook.Sign(now.Add(6*time.Minute), []byte(bounce)),
		"a negative time":    strings.Replace(mac, mac[:strings.Index(mac, ",")], "t=-9223372036854775808", 1),
		"another time label": strings.Replace(mac, "t=", "ts=", 1),
	} {
		t.Run(name, func(t *testing.T) {
			req := c
			if header != "" {
				req = c.With(web.DefaultSignatureHeader, header)
			}
			req.Do(http.MethodPost, "/v1/hooks/events", bounce).RequireProblem(http.StatusUnauthorized, web.CodeInvalidSignature)
		})
	}
	// An unsigned request with a body that would not validate learns
	// nothing about the body: 401, not 422.
	c.Post("/v1/hooks/events", map[string]any{"kind": "nonsense"}).RequireProblem(http.StatusUnauthorized, web.CodeInvalidSignature)
	c.Do(http.MethodPost, "/hooks/plain", "x").RequireProblem(http.StatusUnauthorized, web.CodeInvalidSignature)
	if logs := strings.Join(goseitest.Logs(c.App, ""), "\n"); !strings.Contains(logs, "web.signature.refused") || strings.Contains(logs, hookSecret) {
		t.Errorf("the refusals are not logged, or the log holds the secret:\n%s", logs)
	}
}

func TestAReplayOutsideTheToleranceIsRefused(t *testing.T) {
	c, clock := hookApp(t, hook)
	signed := c.With(web.DefaultSignatureHeader, hook.Sign(clock.Now(), []byte(bounce)))
	signed.Do(http.MethodPost, "/v1/hooks/events", bounce).RequireStatus(http.StatusAccepted)
	clock.Advance(web.DefaultSignatureTolerance)
	signed.Do(http.MethodPost, "/v1/hooks/events", bounce).RequireStatus(http.StatusAccepted) // the edge is within
	clock.Advance(time.Second)
	signed.Do(http.MethodPost, "/v1/hooks/events", bounce).RequireProblem(http.StatusUnauthorized, web.CodeInvalidSignature)
}

func TestTheSecretRotates(t *testing.T) {
	c, clock := hookApp(t, hook)
	old := web.HMAC{Secret: oldHookSecret}
	c.With(web.DefaultSignatureHeader, old.Sign(clock.Now(), []byte(bounce))).
		Do(http.MethodPost, "/v1/hooks/events", bounce).RequireStatus(http.StatusAccepted)
	// A sender signing with a secret unknown and the current one.
	stranger := web.HMAC{Secret: "a secret nobody here knows of"}
	both := stranger.Sign(clock.Now(), []byte(bounce)) + "," + strings.SplitN(hook.Sign(clock.Now(), []byte(bounce)), ",", 2)[1]
	c.With(web.DefaultSignatureHeader, both).Do(http.MethodPost, "/v1/hooks/events", bounce).RequireStatus(http.StatusAccepted)
}

func TestWebtestSignsRequests(t *testing.T) {
	clock := cachetest.NewClock()
	clock.Advance(time.Since(clock.Now())) // the real time: SignedWith signs at time.Now
	server := web.New(web.Config{Host: "127.0.0.1"})
	app := goseitest.New()
	custom := web.HMAC{Secret: hookSecret, Header: "X-Shop-Signature"}
	app.Use(hooks{verifier: custom}, server)
	c := webtest.Run(t, app, server)
	c.SignedWith(custom).Post("/v1/hooks/events", map[string]string{"id": "evt_1", "kind": "bounce"}).RequireStatus(http.StatusAccepted)
	c.SignedWith(web.HMAC{Secret: hookSecret}).Post("/v1/hooks/events", map[string]string{"id": "evt_1", "kind": "bounce"}).
		RequireProblem(http.StatusUnauthorized, web.CodeInvalidSignature) // the default header, which this one does not read
}

// TestAVerifierOfTheApplication: the scheme of a provider, written as a
// function.
func TestAVerifierOfTheApplication(t *testing.T) {
	github := web.VerifierFunc(func(r *web.SignedRequest) error {
		mac := hmac.New(sha256.New, []byte(hookSecret))
		mac.Write(r.Body())
		want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
		if !hmac.Equal([]byte(r.Header("X-Hub-Signature-256")), []byte(want)) {
			return errors.New("the signature does not match")
		}
		return nil
	})
	c, _ := hookApp(t, github)
	mac := hmac.New(sha256.New, []byte(hookSecret))
	mac.Write([]byte(bounce))
	c.With("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil))).Do(http.MethodPost, "/v1/hooks/events", bounce).RequireStatus(http.StatusAccepted)
	c.With("X-Hub-Signature-256", "sha256=00").Do(http.MethodPost, "/v1/hooks/events", bounce).RequireProblem(http.StatusUnauthorized, web.CodeInvalidSignature)
}

// TestASignedOperationNeedsNoUser: Signed is the access of the operation;
// the default of an application with an authenticator does not apply.
func TestASignedOperationNeedsNoUser(t *testing.T) {
	c, clock := hookApp(t, hook, webtest.Auth())
	c.With(web.DefaultSignatureHeader, hook.Sign(clock.Now(), []byte(bounce))).Do(http.MethodPost, "/v1/hooks/events", bounce).RequireStatus(http.StatusAccepted)
	c.As("11111111-1111-1111-1111-111111111111").Do(http.MethodPost, "/v1/hooks/events", bounce).RequireProblem(http.StatusUnauthorized, web.CodeInvalidSignature)
}

func TestTheRateLimitComesBeforeTheSignature(t *testing.T) {
	c, _ := limitedHookApp(t, hooks{verifier: hook, limit: 5})
	for range 5 {
		c.Do(http.MethodPost, "/v1/hooks/events", bounce).RequireProblem(http.StatusUnauthorized, web.CodeInvalidSignature)
	}
	c.Do(http.MethodPost, "/v1/hooks/events", bounce).RequireProblem(http.StatusTooManyRequests, web.CodeRateLimited)
}

// TestAWebhookWithoutASecretDoesNotStart: a missing setting never opens a
// webhook; the commands run without it.
func TestAWebhookWithoutASecretDoesNotStart(t *testing.T) {
	for name, h := range map[string]web.HMAC{
		"no secret":            {},
		"a short secret":       {Secret: "short"},
		"a short previous one": {Secret: hookSecret, PreviousSecrets: []string{"short"}},
	} {
		t.Run(name, func(t *testing.T) {
			app := gosei.New(gosei.Config{Name: "shop"}, gosei.WithLogger(logger.Discard()), gosei.WithStdout(&strings.Builder{}))
			app.Use(hooks{verifier: h}, web.New(web.Config{Host: "127.0.0.1"}))
			if err := app.Execute(context.Background(), []string{"routes"}); err != nil {
				t.Fatalf("routes: %v", err)
			}
			app = gosei.New(gosei.Config{Name: "shop"}, gosei.WithLogger(logger.Discard()))
			app.Use(hooks{verifier: h}, web.New(web.Config{Host: "127.0.0.1"}))
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			err := app.Run(ctx)
			if err == nil || !strings.Contains(err.Error(), "POST /v1/hooks/events is Signed") {
				t.Fatalf("Run = %v; want a refusal naming the operation", err)
			}
			if strings.Contains(err.Error(), "short") && strings.Contains(err.Error(), `"short"`) {
				t.Errorf("the error quotes the secret: %v", err)
			}
		})
	}
}

func TestSignedOperationsAreDocumentedAndListed(t *testing.T) {
	var out strings.Builder
	app := gosei.New(gosei.Config{Name: "shop"}, gosei.WithLogger(logger.Discard()), gosei.WithStdout(&out))
	app.Use(webtest.Auth(), hooks{verifier: hook}, web.New(web.Config{}))
	if err := app.Execute(context.Background(), []string{"openapi", "-json"}); err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			Signature string                `json:"x-gosei-signature"`
			Security  []map[string][]string `json:"security"`
			Responses map[string]struct {
				Content map[string]struct {
					Schema struct {
						AllOf []struct {
							Properties map[string]struct {
								Enum []string `json:"enum"`
							} `json:"properties"`
						} `json:"allOf"`
					} `json:"schema"`
				} `json:"content"`
			} `json:"responses"`
		} `json:"paths"`
	}
	if err := json.Unmarshal([]byte(out.String()), &doc); err != nil {
		t.Fatal(err)
	}
	op := doc.Paths["/v1/hooks/events"]["post"]
	if !strings.Contains(op.Signature, "HMAC-SHA256") || !strings.Contains(op.Signature, web.DefaultSignatureHeader) || strings.Contains(op.Signature, hookSecret) {
		t.Errorf("x-gosei-signature = %q", op.Signature)
	}
	if len(op.Security) == 0 || len(op.Security[0]) != 0 {
		t.Errorf("security = %v; want anonymous allowed first", op.Security)
	}
	enum := op.Responses["401"].Content[web.ProblemContentType].Schema.AllOf[1].Properties["errorCode"].Enum
	if !strings.Contains(strings.Join(enum, ","), web.CodeInvalidSignature) {
		t.Errorf("the 401 codes = %v; want invalid_signature", enum)
	}

	out.Reset()
	app = gosei.New(gosei.Config{Name: "shop"}, gosei.WithLogger(logger.Discard()), gosei.WithStdout(&out))
	app.Use(webtest.Auth(), hooks{verifier: hook}, web.New(web.Config{}))
	if err := app.Execute(context.Background(), []string{"routes"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "signed") {
		t.Errorf("routes do not show the access signed:\n%s", out.String())
	}
}

type rawJSONInput struct {
	RawBody []byte `contentType:"application/json"`
}

// TestARawBodyTaggedJSONIsRefused: Huma would answer 422 to every request
// of such an operation.
func TestARawBodyTaggedJSONIsRefused(t *testing.T) {
	app := gosei.New(gosei.Config{Name: "shop"}, gosei.WithLogger(logger.Discard()), gosei.WithStdout(&strings.Builder{}))
	app.Use(routesOf(func(r *web.Router) {
		huma.Post(r.Group("/v1/raw"), "", func(context.Context, *rawJSONInput) (*struct{}, error) { return nil, nil }, web.Public())
	}), web.New(web.Config{}))
	err := app.Execute(context.Background(), []string{"routes"})
	if err == nil || !strings.Contains(err.Error(), "RawBody tagged") || !strings.Contains(err.Error(), "POST /v1/raw") {
		t.Fatalf("registering a RawBody tagged JSON = %v; want the explanation", err)
	}
}

func TestSignedRefusesNoVerifier(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("no panic")
		}
	}()
	web.Signed(nil)
}

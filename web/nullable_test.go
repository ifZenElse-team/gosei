package web_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/logger"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

type submissionContext struct {
	Page string `json:"page"`
}

type submitInput struct {
	Body struct {
		Context *submissionContext `json:"context,omitempty" doc:"Where the form was sent from; null is the same as absent"`
	}
}

type submitOutput struct {
	Body struct {
		HasContext bool `json:"hasContext"`
	}
}

// submissions takes an optional object.
type submissions struct{}

func (submissions) Name() string { return "submissions" }

func (submissions) Routes(r *web.Router) {
	huma.Post(r.Group("/v1/submissions"), "", func(_ context.Context, in *submitInput) (*submitOutput, error) {
		out := &submitOutput{}
		out.Body.HasContext = in.Body.Context != nil
		return out, nil
	})
}

// A pointer to a struct takes null as absent, without nullable:"true"
// (docs/http.md, Operations).
func TestAnOptionalObjectTakesNull(t *testing.T) {
	c := webtest.New(t, []gosei.Module{submissions{}})
	for body, want := range map[string]bool{
		`{}`:                           false,
		`{"context":null}`:             false,
		`{"context":{"page":"/home"}}`: true,
	} {
		var out submitOutput
		c.With("Content-Type", "application/json").Post("/v1/submissions", body).RequireStatus(http.StatusOK).JSON(&out.Body)
		if out.Body.HasContext != want {
			t.Errorf("%s: hasContext %v", body, out.Body.HasContext)
		}
	}
}

// The shape of the feedback pilot: an optional object member that says
// nullable:"true", which Huma refuses on an object.
type pilotContextRequest struct {
	CourseSessionID string `json:"courseSessionId,omitempty"`
	Placement       string `json:"placement,omitempty" pattern:"^$|^[a-zA-Z][a-zA-Z0-9_-]{0,63}$"`
}

type pilotCreateRequest struct {
	FormID  uuid.UUID                  `json:"formId"`
	Answers map[string]json.RawMessage `json:"answers" nullable:"false"`
	Context *pilotContextRequest       `json:"context,omitempty" nullable:"true"`
}

type pilot struct{}

func (pilot) Name() string { return "pilot" }

func (pilot) Routes(r *web.Router) {
	huma.Post(r.Group("/v1/pilot"), "", func(context.Context, *struct{ Body pilotCreateRequest }) (*struct{}, error) {
		return nil, nil
	})
}

// nullable:"true" on a member whose type is an object is not a panic of
// Huma's but an error of the start that names the member, the type that
// declares it and the way that works (docs/http.md, "An object that may be
// null").
func TestANullableObjectMemberStopsTheStartWithTheWayThatWorks(t *testing.T) {
	app := gosei.New(gosei.Config{Name: "shop"}, gosei.WithLogger(logger.Discard()), gosei.WithStdout(io.Discard))
	app.Use(pilot{}, web.New(web.Config{}))
	err := app.Execute(context.Background(), []string{"openapi"})
	if err == nil {
		t.Fatal("the application started")
	}
	var panicked *gosei.PanicError
	if errors.As(err, &panicked) {
		t.Fatalf("a panic, not an error: %v", err)
	}
	for _, want := range []string{
		`module "pilot"`,
		"the member Context of web_test.pilotCreateRequest",
		"web_test.pilotContextRequest is an object",
		"_ struct{} `nullable:\"true\"` in pilotContextRequest",
		`docs/http.md, "An object that may be null"`,
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the error lacks %q:\n%v", want, err)
		}
	}
}

// placeRequest is an object that may be null wherever it is used: its
// blank field says so.
type placeRequest struct {
	_         struct{} `nullable:"true"`
	Placement string   `json:"placement,omitempty" pattern:"^[a-z_]{1,16}$"`
}

type visitInput struct {
	Body struct {
		Context *placeRequest `json:"context,omitempty" doc:"Where the visit came from, or null"`
		Origin  *placeRequest `json:"origin" doc:"Required, and may be null"`
	}
}

type visitOutput struct {
	Body struct {
		Context *placeRequest `json:"context"`
		Origin  *placeRequest `json:"origin"`
	}
}

// visits echoes what it was given.
type visits struct{}

func (visits) Name() string { return "visits" }

func (visits) Routes(r *web.Router) {
	huma.Post(r.Group("/v1/visits"), "", func(_ context.Context, in *visitInput) (*visitOutput, error) {
		out := &visitOutput{}
		out.Body.Context, out.Body.Origin = in.Body.Context, in.Body.Origin
		return out, nil
	})
}

// An object whose struct says `_ struct{} nullable:"true"` is "object or
// null" in the document, takes null whether its member is required or
// not, keeps the locations of errors inside it, and is sent as null when
// the pointer is nil.
func TestAnObjectThatMayBeNull(t *testing.T) {
	c := webtest.New(t, []gosei.Module{visits{}})
	for body, want := range map[string]string{
		`{"origin":null}`:                             `{"context":null,"origin":null}`,
		`{"context":null,"origin":null}`:              `{"context":null,"origin":null}`,
		`{"context":{"placement":"end"},"origin":{}}`: `{"context":{"placement":"end"},"origin":{}}`,
	} {
		res := c.With("Content-Type", "application/json").Post("/v1/visits", body).RequireStatus(http.StatusOK)
		if got := strings.TrimSpace(string(res.Body)); got != want {
			t.Errorf("%s: %s, want %s", body, got, want)
		}
	}
	// Required: absent is refused, null is not.
	p := c.With("Content-Type", "application/json").Post("/v1/visits", `{}`).RequireProblem(http.StatusUnprocessableEntity, web.CodeInvalidArgument)
	if len(p.Errors) != 1 || p.Errors[0].Location != "body.origin" {
		t.Errorf("absent origin: %+v", p.Errors)
	}
	// An error inside the object is reported at its own location.
	p = c.With("Content-Type", "application/json").Post("/v1/visits", `{"origin":null,"context":{"placement":"No!"}}`).
		RequireProblem(http.StatusUnprocessableEntity, web.CodeInvalidArgument)
	if len(p.Errors) != 1 || p.Errors[0].Location != "body.context.placement" {
		t.Errorf("a wrong placement: %+v", p.Errors)
	}
	c.With("Content-Type", "application/json").Post("/v1/visits", `{"origin":"here"}`).
		RequireProblem(http.StatusUnprocessableEntity, web.CodeInvalidArgument)

	// The document says "object or null" on the schema of the object, which
	// the members refer to.
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Type       any            `json:"type"`
				Properties map[string]any `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	spec, err := c.Server.API().OpenAPI().MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(spec, &doc); err != nil {
		t.Fatal(err)
	}
	s, ok := doc.Components.Schemas["Web_testPlaceRequest"]
	if !ok {
		t.Fatalf("no schema of the object: %v", doc.Components.Schemas)
	}
	if fmt.Sprint(s.Type) != "[object null]" {
		t.Errorf("type %v, want [object null]", s.Type)
	}
	if _, ok := s.Properties["_"]; ok {
		t.Error("the blank field is in the document")
	}
}

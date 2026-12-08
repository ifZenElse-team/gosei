package web_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

// links takes UUIDs in every part of a request.
type links struct{}

func (links) Name() string { return "links" }

type LinkRequest struct {
	TargetID uuid.UUID   `json:"targetId"`
	Related  []uuid.UUID `json:"related,omitempty"`
	ParentID *uuid.UUID  `json:"parentId,omitempty"`
}

type LinkResponse struct {
	ID       uuid.UUID `json:"id"`
	TargetID uuid.UUID `json:"targetId"`
}

type linkInput struct {
	ID    uuid.UUID `path:"id"`
	Owner uuid.UUID `query:"owner"`
	Body  LinkRequest
}

type linkOutput struct {
	Body LinkResponse
}

func (links) Routes(r *web.Router) {
	huma.Put(r.Group("/v1/links"), "/{id}", func(_ context.Context, in *linkInput) (*linkOutput, error) {
		return &linkOutput{Body: LinkResponse{ID: in.ID, TargetID: in.Body.TargetID}}, nil
	})
}

// A uuid.UUID is a string of format uuid in the document, wherever it is.
func TestUUIDIsAStringOfFormatUUID(t *testing.T) {
	doc := document(t, links{})
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	request := schemas["Web_testLinkRequest"].(map[string]any)["properties"].(map[string]any)
	response := schemas["Web_testLinkResponse"].(map[string]any)["properties"].(map[string]any)
	for name, s := range map[string]any{
		"request targetId":  request["targetId"],
		"request parentId":  request["parentId"],
		"request related[]": request["related"].(map[string]any)["items"],
		"response id":       response["id"],
	} {
		m := s.(map[string]any)
		if m["type"] != "string" || m["format"] != "uuid" {
			t.Errorf("%s: %v, want a string of format uuid", name, m)
		}
	}

	params := doc["paths"].(map[string]any)["/v1/links/{id}"].(map[string]any)["put"].(map[string]any)["parameters"].([]any)
	for _, p := range params {
		p := p.(map[string]any)
		s := p["schema"].(map[string]any)
		if s["type"] != "string" || s["format"] != "uuid" {
			t.Errorf("parameter %s: %v, want a string of format uuid", p["name"], s)
		}
	}
}

// A malformed UUID is invalid input at the member that holds it.
func TestMalformedUUIDIsReportedAtItsMember(t *testing.T) {
	c := webtest.New(t, []gosei.Module{links{}})
	good := uuid.NewString()

	res := c.Put("/v1/links/"+good+"?owner="+good, map[string]any{"targetId": good})
	res.RequireStatus(http.StatusOK)

	for _, tc := range []struct {
		path     string
		body     map[string]any
		location string
	}{
		{"/v1/links/" + good + "?owner=" + good, map[string]any{"targetId": "nope"}, "body.targetId"},
		{"/v1/links/" + good + "?owner=" + good, map[string]any{"targetId": good, "related": []string{good, "x"}}, "body.related[1]"},
		{"/v1/links/" + good + "?owner=" + good, map[string]any{"targetId": good, "parentId": "12"}, "body.parentId"},
		{"/v1/links/nope?owner=" + good, map[string]any{"targetId": good}, "path.id"},
		{"/v1/links/" + good + "?owner=nope", map[string]any{"targetId": good}, "query.owner"},
	} {
		p := c.Put(tc.path, tc.body).RequireStatus(http.StatusUnprocessableEntity).Problem()
		if p.Code != web.CodeInvalidArgument || len(p.Errors) != 1 || p.Errors[0].Location != tc.location {
			t.Errorf("%s %v: %+v, want one error at %s", tc.path, tc.body, p, tc.location)
			continue
		}
		if !strings.Contains(strings.ToLower(p.Errors[0].Message), "uuid") {
			t.Errorf("%s: the message %q does not say a UUID is expected", tc.location, p.Errors[0].Message)
		}
	}
}

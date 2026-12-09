package sessiontest_test

import (
	"context"
	"net/http"
	"testing"
	"testing/fstest"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/auth"
	"github.com/ifzenelse-team/gosei/auth/session"
	"github.com/ifzenelse-team/gosei/auth/session/sessiontest"
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/data/datatest"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

// migrations is the project of the test: a table that refers to the users,
// as docs/auth.md recommends.
var migrations = fstest.MapFS{"00001_create_notes.sql": {Data: []byte(`-- +goose Up
CREATE TABLE notes (
    id serial PRIMARY KEY,
    created_by uuid NOT NULL REFERENCES gosei_auth_users (id)
);
-- +goose Down
DROP TABLE notes;
`)}}

// notes records who created a note.
type notes struct{ db *data.DB }

func (notes) Name() string { return "notes" }

type createdOutput struct {
	Body struct {
		CreatedBy string `json:"createdBy"`
	}
}

func (n notes) Routes(r *web.Router) {
	huma.Post(r.Group("/v1/notes"), "", func(ctx context.Context, _ *struct{}) (*createdOutput, error) {
		who, _ := auth.From(ctx)
		out := &createdOutput{}
		err := n.db.Conn(ctx).QueryRow(ctx, `INSERT INTO notes (created_by) VALUES ($1) RETURNING created_by::text`,
			who.UserID).Scan(&out.Body.CreatedBy)
		return out, err
	}, web.SignedIn())
}

func client(t *testing.T) *webtest.Client {
	db := datatest.DB(t, migrations)
	return webtest.New(t, []gosei.Module{webtest.Auth(), db, session.New(db, session.Config{}), notes{db}})
}

func TestARealUserSatisfiesTheForeignKey(t *testing.T) {
	c := client(t)
	user := sessiontest.User(t, c.App, "admin")
	if user.ID == "" || len(user.Roles) != 1 || user.Roles[0] != "admin" {
		t.Fatalf("user: %+v", user)
	}

	var out struct {
		CreatedBy string `json:"createdBy"`
	}
	c.As(user.ID, user.Roles...).Post("/v1/notes", map[string]any{}).RequireStatus(http.StatusOK).JSON(&out)
	if out.CreatedBy != user.ID {
		t.Fatalf("created by %q, want %q", out.CreatedBy, user.ID)
	}

	// Every call is another user.
	other := sessiontest.User(t, c.App)
	if other.ID == user.ID || other.Email == user.Email {
		t.Fatalf("two calls gave one user: %+v, %+v", user, other)
	}

	// What it replaces: a made-up user breaks the key.
	c.As("0b0e5d2e-0000-4000-8000-000000000001").Post("/v1/notes", map[string]any{}).
		RequireStatus(http.StatusInternalServerError)
}

// Package sessiontest gives a test of an application with its own accounts
// (package session) a real user to act as.
//
// A table of the application may refer to the users — created_by uuid
// REFERENCES gosei_auth_users (id) — and then a request made as a user
// who does not exist breaks the key. User creates a user in the accounts
// of the application under test; the test acts as them with As, over HTTP
// and over gRPC alike:
//
//	db := datatest.DB(t, migrations.Files())
//	c := webtest.New(t, []gosei.Module{webtest.Auth(), db, session.New(db, session.Config{}), orders.New(db)})
//	user := sessiontest.User(t, c.App, "admin")
//	c.As(user.ID, user.Roles...).Post("/v1/orders", body).RequireStatus(http.StatusCreated)
package sessiontest

import (
	"crypto/rand"
	"encoding/hex"
	"testing"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/auth/session"
)

// User creates a user with the roles in the accounts of app — a running
// application with a session.Module among its modules, such as the App of
// a webtest or rpctest client — and returns them. Every call creates
// another user, with an e-mail address and a password of its own; the
// password is never needed, since a test acts as the user without signing
// in. It fails the test when the application has no accounts or the user
// cannot be created.
func User(t testing.TB, app *gosei.App, roles ...string) session.User {
	t.Helper()
	accounts := gosei.Find[*session.Module](app)
	if len(accounts) == 0 {
		t.Fatalf("sessiontest: User needs the accounts: add session.New(db, session.Config{}) to the modules of the application")
	}
	user, err := accounts[0].CreateUser(t.Context(), "user-"+random()+"@example.test", random()+random(), roles)
	if err != nil {
		t.Fatalf("sessiontest: create a user: %v", err)
	}
	return user
}

// random returns 16 random hexadecimal digits.
func random() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b) // never fails
	return hex.EncodeToString(b)
}

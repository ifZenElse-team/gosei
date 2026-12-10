package session_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/auth/session"
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/data/datatest"
	"github.com/ifzenelse-team/gosei/goseitest"
	"github.com/ifzenelse-team/gosei/logger"
)

// users runs the "users" command of a fresh application on the database,
// as the binary does: Init, no Start.
func users(t *testing.T, cfg data.Config, stdin string, args ...string) (string, error) {
	t.Helper()
	var out, log bytes.Buffer
	db := data.New(cfg)
	var in io.Reader = strings.NewReader(stdin)
	app := gosei.New(gosei.Config{Name: "test", ShutdownTimeout: 5 * time.Second},
		gosei.WithStdout(&out), gosei.WithLogger(logger.New(logger.Config{Output: &log})))
	app.Use(db, session.New(db, session.Config{}, session.WithInput(in)))
	err := app.Execute(context.Background(), append([]string{"users"}, args...))
	if strings.Contains(log.String(), "--password") {
		t.Errorf("the log mentions the password: %s", log.String())
	}
	return out.String(), err
}

func TestUsersCommandBeforeTheTablesExist(t *testing.T) {
	_, err := users(t, datatest.Config(t), "", "list")
	if err == nil || !strings.Contains(err.Error(), "migrate up") {
		t.Errorf("err = %v", err)
	}
}

func TestUsersCommand(t *testing.T) {
	cfg := datatest.Config(t)
	// The tables: the application starts once, as before the first command.
	f := setupOn(t, data.New(cfg), newClock(), dev())

	out, err := users(t, cfg, "", "create", "root@example.com", "--role", "admin,ops", "--role", "billing")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`Password: (\S+)\n`).FindStringSubmatch(out)
	if !strings.Contains(out, "Created root@example.com") || !strings.Contains(out, "admin, billing, ops") || m == nil {
		t.Fatalf("create: %s", out)
	}
	generated := m[1]
	if len(generated) < session.MinPasswordLength {
		t.Errorf("generated password of %d characters", len(generated))
	}
	signIn(f.c, "root@example.com", generated).RequireStatus(200)

	// A password from the standard input is not printed.
	chosen := "a password chosen by the operator"
	out, err = users(t, cfg, chosen+"\n", "create", "ann@example.com", "--password-stdin")
	if err != nil || strings.Contains(out, chosen) || strings.Contains(out, "Password:") {
		t.Fatalf("create --password-stdin: %v %s", err, out)
	}
	signIn(f.c.NewBrowser(), "ann@example.com", chosen).RequireStatus(200)

	if _, err := users(t, cfg, "short\n", "create", "bob@example.com", "--password-stdin"); err == nil || !strings.Contains(err.Error(), "at least 15") {
		t.Errorf("a short password: %v", err)
	}
	if _, err := users(t, cfg, "", "create", "ROOT@example.com"); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("a taken address: %v", err)
	}

	out, err = users(t, cfg, "", "list")
	if err != nil || !strings.Contains(out, "EMAIL") || !strings.Contains(out, "ann@example.com") || !strings.Contains(out, "root@example.com") {
		t.Errorf("list: %v %s", err, out)
	}

	ann := f.c.NewBrowser()
	signIn(ann, "ann@example.com", chosen).RequireStatus(200)
	if out, err = users(t, cfg, "", "disable", "ann@example.com"); err != nil || !strings.Contains(out, "Disabled") {
		t.Errorf("disable: %v %s", err, out)
	}
	ann.Get("/v1/notes").RequireUnauthenticated()
	if out, err = users(t, cfg, "", "enable", "ann@example.com"); err != nil || !strings.Contains(out, "Enabled") {
		t.Errorf("enable: %v %s", err, out)
	}
	out, err = users(t, cfg, "", "set-password", "ann@example.com")
	if err != nil || !regexp.MustCompile(`Password: \S{24}\n`).MatchString(out) {
		t.Errorf("set-password: %v %s", err, out)
	}
	signIn(f.c.NewBrowser(), "ann@example.com", chosen).RequireProblem(401, "invalid_credentials")
	if out, err = users(t, cfg, "", "set-roles", "ann@example.com", "editor", "viewer"); err != nil || !strings.Contains(out, "editor, viewer") {
		t.Errorf("set-roles: %v %s", err, out)
	}
	if out, err = users(t, cfg, "", "set-roles", "ann@example.com"); err != nil || !strings.Contains(out, "(none)") {
		t.Errorf("set-roles to none: %v %s", err, out)
	}
	if _, err := users(t, cfg, "", "disable", "nobody@example.com"); err == nil || !strings.Contains(err.Error(), "no such user") {
		t.Errorf("an unknown user: %v", err)
	}
	if _, err := users(t, cfg, ""); err == nil {
		t.Error("no action accepted")
	}
	if _, err := users(t, cfg, "", "create"); err == nil || !strings.Contains(err.Error(), "e-mail") {
		t.Errorf("create without an address: %v", err)
	}
}

// AUTH__LOCAL_HTTP is said by the server, not by every command.
func TestLocalHTTPIsSaidByTheServerOnly(t *testing.T) {
	cfg := datatest.Config(t)
	setupOn(t, data.New(cfg), newClock(), dev()) // the tables

	var log bytes.Buffer
	db := data.New(cfg)
	app := gosei.New(gosei.Config{Name: "test", ShutdownTimeout: 5 * time.Second},
		gosei.WithStdout(io.Discard), gosei.WithLogger(logger.New(logger.Config{Output: &log})))
	app.Use(db, session.New(db, dev()))
	if err := app.Execute(context.Background(), []string{"users", "list"}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(log.String(), "local_http") {
		t.Errorf("a command warned: %s", log.String())
	}

	served := goseitest.New()
	db = data.New(cfg)
	served.Use(db, session.New(db, dev()))
	goseitest.Run(t, served)
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(strings.Join(goseitest.Logs(served, ""), "\n"), "auth.session.local_http") {
		if time.Now().After(deadline) {
			t.Fatalf("the server did not warn: %q", goseitest.Logs(served, ""))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// usersWith runs the "users" command with a configuration of the accounts.
func usersWith(t *testing.T, cfg data.Config, auth session.Config, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	db := data.New(cfg)
	app := gosei.New(gosei.Config{Name: "test", ShutdownTimeout: 5 * time.Second}, gosei.WithStdout(&out), gosei.WithLogger(logger.Discard()))
	app.Use(db, session.New(db, auth, session.WithInput(strings.NewReader(""))))
	err := app.Execute(context.Background(), append([]string{"users"}, args...))
	return out.String(), err
}

func TestUsersCommandOfTheFlows(t *testing.T) {
	cfg := datatest.Config(t)
	flowsOn := session.Config{LocalHTTP: true, BaseURL: baseURL, SignUp: session.SignUpInvitation, PasswordReset: true, LogLinks: true}
	f := setupOn(t, data.New(cfg), newClock(), flowsOn)

	// Off, or without the address of the site, nothing is printed.
	if _, err := usersWith(t, cfg, session.Config{BaseURL: baseURL}, "invite", "ann@example.com"); err == nil || !strings.Contains(err.Error(), "AUTH__SIGN_UP") {
		t.Errorf("invite while closed: %v", err)
	}
	if _, err := usersWith(t, cfg, session.Config{SignUp: session.SignUpInvitation}, "invite", "ann@example.com"); err == nil || !strings.Contains(err.Error(), "AUTH__BASE_URL") {
		t.Errorf("invite without the address: %v", err)
	}

	out, err := usersWith(t, cfg, flowsOn, "invite", "ann@example.com", "--role", "editor", "--name", "Ann")
	m := regexp.MustCompile(`Link: (\S+)\n`).FindStringSubmatch(out)
	if err != nil || m == nil || !strings.HasPrefix(m[1], baseURL+session.InvitationPath+"?token=") || !strings.Contains(out, "roles: editor") {
		t.Fatalf("invite: %v %s", err, out)
	}
	if out, err := usersWith(t, cfg, flowsOn, "invitations"); err != nil || !strings.Contains(out, "ann@example.com") || !strings.Contains(out, "Ann") {
		t.Errorf("invitations: %v %s", err, out)
	}
	u, _ := url.Parse(m[1])
	f.c.Post("/v1/auth/invitations/accept", map[string]any{"token": u.Query().Get("token"), "password": password}).RequireStatus(http.StatusOK)

	if _, err := usersWith(t, cfg, flowsOn, "invite", "bob@example.com"); err != nil {
		t.Fatal(err)
	}
	if out, err := usersWith(t, cfg, flowsOn, "uninvite", "BOB@example.com"); err != nil || !strings.Contains(out, "Revoked") {
		t.Errorf("uninvite: %v %s", err, out)
	}
	if _, err := usersWith(t, cfg, flowsOn, "uninvite", "bob@example.com"); err == nil || !strings.Contains(err.Error(), "no such invitation") {
		t.Errorf("uninvite twice: %v", err)
	}

	out, err = usersWith(t, cfg, flowsOn, "reset-link", "ann@example.com")
	m = regexp.MustCompile(`\n(\S+/reset-password\?token=\S+)\n`).FindStringSubmatch(out)
	if err != nil || m == nil {
		t.Fatalf("reset-link: %v %s", err, out)
	}
	u, _ = url.Parse(m[1])
	f.c.NewBrowser().Post("/v1/auth/password-reset/confirm", map[string]any{"token": u.Query().Get("token"), "password": "set through the link"}).RequireStatus(http.StatusOK)
	if _, err := usersWith(t, cfg, session.Config{BaseURL: baseURL}, "reset-link", "ann@example.com"); err == nil || !strings.Contains(err.Error(), "AUTH__PASSWORD_RESET") {
		t.Errorf("reset-link while off: %v", err)
	}

	if out, err := usersWith(t, cfg, flowsOn, "set-name", "ann@example.com", "Ann", "Lee"); err != nil || !strings.Contains(out, "Ann Lee") {
		t.Errorf("set-name: %v %s", err, out)
	}
	if out, err := usersWith(t, cfg, flowsOn, "create", "carol@example.com", "--name", "Carol"); err != nil || !strings.Contains(out, "Created") {
		t.Errorf("create --name: %v %s", err, out)
	}
	if out, err := usersWith(t, cfg, flowsOn, "list"); err != nil || !strings.Contains(out, "NAME") || !strings.Contains(out, "Ann Lee") || !strings.Contains(out, "Carol") {
		t.Errorf("list: %v %s", err, out)
	}
}

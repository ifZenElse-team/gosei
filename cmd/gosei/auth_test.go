package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestNewWithAuthentication(t *testing.T) {
	ctx := context.Background()
	newProject := func(t *testing.T, args ...string) (string, string, error) {
		t.Helper()
		dir := t.TempDir()
		r := &recorder{}
		e, out := r.env(dir)
		err := run(ctx, append([]string{"new", "--first-module", "hello", "--resource", "shop", "--module", "example.com/acme/shop", "--git=false", "--no-tidy", "--no-install"}, args...), e)
		return filepath.Join(dir, "shop"), out.String(), err
	}

	// Own users need a database: the flags cannot ask for the
	// impossible.
	if _, _, err := newProject(t, "--auth", "session"); err == nil || !strings.Contains(err.Error(), "add --db pgx or --db gorm") {
		t.Errorf("session without a database: %v", err)
	}
	if _, _, err := newProject(t, "--auth", "oidc"); err == nil || !strings.Contains(err.Error(), "want none, gateway or session") {
		t.Errorf("an unknown way: %v", err)
	}

	t.Run("gateway", func(t *testing.T) {
		root, out, err := newProject(t, "--auth", "gateway")
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		has(t, root, "main.go", `"github.com/ifzenelse-team/gosei/auth/gateway"`, "app.Use(gateway.New(cfg.Gateway))")
		has(t, root, "config.go", "Gateway gateway.Config")
		has(t, root, ".env", "GATEWAY__TRUSTED_NETWORKS=127.0.0.1/32,::1/128")
		has(t, root, "internal/hello/module.go", "}, web.SignedIn())", "web.SignedIn(), web.Errors(errNotFound)", "Every operation and page here is for signed-in users", "web.Role(access.Admin)")
		has(t, root, "internal/hello/handler_test.go", "modules := append(first, webtest.Auth(), hello.New())", ".As(testUser)", "func TestSignedInOnly")
		has(t, root, "internal/access/access.go", "package access", `const Admin = "admin"`, "GATEWAY__ROLE_MAP")
		has(t, root, ".env.example", "# GATEWAY__ROLE_MAP=")
		has(t, root, "AGENTS.md", "internal/access", "| `auth.md` |", "gateway headers (`auth/gateway`)")
		has(t, root, "README.md", "X-User-ID", "GATEWAY__TRUSTED_NETWORKS")
		if strings.Contains(read(t, filepath.Join(root, "AGENTS.md")), "internal/users") {
			t.Error("AGENTS.md of a gateway project mentions own users")
		}
		if !strings.Contains(out, "Sign-in") {
			t.Errorf("the summary does not say how users sign in:\n%s", out)
		}
	})

	t.Run("session with pages", func(t *testing.T) {
		root, out, err := newProject(t, "--auth", "session", "--db", "gorm", "--frontend", "templates")
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		has(t, root, "main.go", `"github.com/ifzenelse-team/gosei/auth/session"`,
			"sessions := session.New(db, cfg.Session)", "app.Use(sessions, users.New(db, sessions))", `web.WithSignInPage("/sign-in")`)
		has(t, root, "config.go", "Session  session.Config")
		has(t, root, ".env", "SESSION__LOCAL_HTTP=true")
		has(t, root, "templates/users/sign-in.html", "internal/users", ".Next")
		has(t, root, "internal/users/module.go", "var _ session.Users = (*Module)(nil)", `Get("/sign-in", web.Public(), m.handler.signInPage)`)
		has(t, root, "migrations/00001_create_users.sql", "CREATE TABLE users (")
		has(t, root, "templates/layout.html", `action="/sign-out"`, "{{with user}}", `{{if can "POST /sign-out"}}`)
		has(t, root, "internal/site/site.go", `r.Fiber().Get("/", web.Public(), m.home)`)
		has(t, root, "internal/hello/module.go", `r.Fiber().Get("/hello", web.SignedIn(), m.handler.page)`)
		has(t, root, "internal/hello/pages_test.go", "start(t, []gosei.Module{engine}, web.WithViews(engine))")
		has(t, root, "internal/hello/handler_test.go", "webtest.Auth()", ".As(testUser)")
		has(t, root, "AGENTS.md", "internal/users   the users", "**Forms carry no token**")
		has(t, root, "main_test.go", "app.Use(webtest.Auth())", `c.Get("/sign-in").RequireStatus(http.StatusOK)`)
		if !strings.Contains(out, "own users, in internal/users: write how they sign in there") {
			t.Errorf("the summary does not say where signing in is written:\n%s", out)
		}
	})

	t.Run("session with a frontend", func(t *testing.T) {
		root, out, err := newProject(t, "--auth", "session", "--db", "pgx", "--frontend", "react")
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		has(t, root, "frontend/src/api/session.ts", "client.POST('/v1/auth/sign-out'")
		has(t, root, "frontend/src/api/access.ts", "export const meQuery", "export function safeNext", "export function redirectFor")
		has(t, root, "frontend/src/api/access.test.ts", "never leads to another site")
		has(t, root, "frontend/src/pages/SignInPage.tsx", "meQuery", "safeNext(params.get('next'))", "internal/users")
		has(t, root, "frontend/src/router.tsx", "signInRoute", "whenTheSessionEnds", "redirectFor(")
		has(t, root, "frontend/src/routes.ts", "access: { signedIn: true }")
		has(t, root, "frontend/src/components/Shell.tsx", "signOutMutation", "Sign in")
		has(t, root, "frontend/src/api/queryClient.ts", "whenTheSessionEnds", "'unauthenticated'")
		has(t, root, "frontend/src/api/schema.d.ts", `"/v1/auth/sign-out"`, `errorCode: "cross_site_request"`)

		root, out, err = newProject(t, "--auth", "session", "--db", "pgx", "--frontend", "svelte", "--fsd")
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		has(t, root, "frontend/src/shared/api/session.ts", "export async function me()")
		has(t, root, "frontend/src/shared/api/index.ts", "export { me, signOut } from './session'")
		has(t, root, "frontend/src/pages/sign-in/index.ts", "SignInPage")
		has(t, root, "frontend/src/shared/api/index.ts", "meQuery", "signOutMutation", "whenTheSessionEnds")
		for _, file := range []string{"frontend/src/Account.svelte", "frontend/src/features/sign-in"} {
			if _, err := os.Stat(filepath.Join(root, file)); err == nil {
				t.Errorf("%s in a frontend with the skeleton", file)
			}
		}
	})

	t.Run("none", func(t *testing.T) {
		root, out, err := newProject(t, "--db", "pgx", "--frontend", "react")
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		for _, file := range []string{"frontend/src/api/session.ts", "frontend/src/api/access.ts", "frontend/src/pages/SignInPage.tsx", "frontend/src/Account.tsx"} {
			if _, err := os.Stat(filepath.Join(root, file)); err == nil {
				t.Errorf("%s in a project without users", file)
			}
		}
		if strings.Contains(read(t, filepath.Join(root, "internal/hello/module.go")), "web.SignedIn") {
			t.Error("a project without authentication declares access")
		}
	})
}

func TestAddAuthentication(t *testing.T) {
	ctx := context.Background()

	t.Run("gateway", func(t *testing.T) {
		root, r := plainProject(t)
		e, out := r.env(root)
		if err := run(ctx, []string{"add", "auth", "gateway"}, e); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		r.ran(t) // nothing to install
		has(t, root, "main.go", `"github.com/ifzenelse-team/gosei/auth/gateway"`, "func assemble(app *gosei.App, cfg Config) {\n\t// The gateway in front", "app.Use(gateway.New(cfg.Gateway))")
		has(t, root, "config.go", `"github.com/ifzenelse-team/gosei/auth/gateway"`, "Gateway gateway.Config")
		has(t, root, ".env.example", "GATEWAY__TRUSTED_NETWORKS=")
		has(t, root, ".env", "GATEWAY__TRUSTED_NETWORKS=")
		has(t, root, "AGENTS.md", "internal/access", "gateway headers (`auth/gateway`)")
		has(t, root, "README.md", "X-User-ID")
		has(t, root, "internal/access/access.go", `const Admin = "admin"`)
		for _, want := range []string{"✔ Wired it into main.go and config.go", "Wrote the roles of the application", "Existing modules", "hello declare no access"} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("the output lacks %q:\n%s", want, out)
			}
		}
		// A module generated afterwards declares its access.
		e, _ = r.env(root)
		if err := run(ctx, []string{"gen", "module", "--resource", "orders"}, e); err != nil {
			t.Fatal(err)
		}
		has(t, root, "internal/orders/module.go", "web.SignedIn()")
		has(t, root, "internal/orders/handler_test.go", "webtest.Auth()")
	})

	t.Run("session needs a database", func(t *testing.T) {
		root, r := plainProject(t)
		e, _ := r.env(root)
		if err := run(ctx, []string{"add", "auth", "session"}, e); err == nil || !strings.Contains(err.Error(), "gosei add db pgx") {
			t.Errorf("got %v", err)
		}
		if strings.Contains(read(t, filepath.Join(root, "main.go")), "session") {
			t.Error("main.go changed")
		}
	})

	// The names internal/users and the module of the sessions take: nothing
	// is written into a project that has them already, and no module gets
	// one afterwards.
	t.Run("the names own users take", func(t *testing.T) {
		for _, name := range namesOfAuth {
			root, r := plainProject(t, "--db", "pgx")
			e, _ := r.env(root)
			if err := run(ctx, []string{"gen", "module", name}, e); err != nil {
				t.Fatal(err)
			}
			before := read(t, filepath.Join(root, ".env"))
			err := run(ctx, []string{"add", "auth", "session", "--no-tidy"}, e)
			if err == nil || !strings.Contains(err.Error(), "internal/"+name+" already exists") {
				t.Errorf("%s: got %v", name, err)
			}
			if read(t, filepath.Join(root, ".env")) != before || strings.Contains(read(t, filepath.Join(root, "main.go")), "auth/session") {
				t.Errorf("%s: the project changed", name)
			}
		}
		root := newProject(t, "--auth", "session", "--db", "pgx", "--first-module", "")
		for _, name := range namesOfAuth {
			for _, args := range [][]string{{name}, {name, "--resource"}, {name, "--pipeline"}} {
				e, _ := testEnv(root)
				if err := run(ctx, append([]string{"gen", "module"}, args...), e); err == nil || !strings.Contains(err.Error(), "is taken in a project with own users") {
					t.Errorf("gen module %v: got %v", args, err)
				}
			}
			e, _ := testEnv(t.TempDir())
			err := run(ctx, []string{"new", "shop", "--auth", "session", "--db", "pgx", "--first-module", name, "--no-tidy", "--git=false"}, e)
			if err == nil || !strings.Contains(err.Error(), "is taken in a project with own users") {
				t.Errorf("a first module named %s: got %v", name, err)
			}
		}
	})

	t.Run("session with pages", func(t *testing.T) {
		root, r := plainProject(t, "--db", "gorm", "--frontend", "templates")
		e, out := r.env(root)
		if err := run(ctx, []string{"add", "auth", "session", "--local", "/gosei"}, e); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		main := has(t, root, "main.go", `"github.com/ifzenelse-team/gosei/auth/session"`,
			"app.Use(orm)\n\n\t// A session cookie", "sessions := session.New(db, cfg.Session)", `web.WithSignInPage("/sign-in")`)
		if strings.Index(main, "app.Use(sessions, ") < strings.Index(main, "app.Use(orm)") {
			t.Errorf("the sessions are registered before the database:\n%s", main)
		}
		has(t, root, "config.go", "Session  session.Config")
		has(t, root, ".env", "SESSION__LOCAL_HTTP=true")
		has(t, root, "templates/users/sign-in.html", "internal/users")
		has(t, root, "internal/users/pages.go", "signInPage")
		has(t, root, "migrations/00002_create_users.sql", "CREATE TABLE users (")
		has(t, root, "AGENTS.md", "internal/users   the users")
		// The dependencies are resolved with the module of the sessions.
		joined := strings.Join(r.calls, "\n")
		if !strings.Contains(joined, "-replace=github.com/ifzenelse-team/gosei/auth/session=/gosei/auth/session") || !strings.Contains(joined, "go mod tidy") {
			t.Errorf("ran:\n%s", joined)
		}
	})

	t.Run("session with a frontend", func(t *testing.T) {
		root, r := plainProject(t, "--db", "pgx", "--frontend", "vue", "--fsd", "--no-install")
		e, out := r.env(root)
		if err := run(ctx, []string{"add", "auth", "session", "--no-tidy"}, e); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		has(t, root, "frontend/src/shared/api/session.ts", "export async function signOut")
		has(t, root, "frontend/src/shared/api/index.ts", "export { me, signOut } from './session'")
		// The pieces of own users, and the files of the skeleton that change
		// with them while they are what the generator wrote.
		has(t, root, "frontend/src/shared/api/access.ts", "export const meQuery")
		has(t, root, "frontend/src/pages/sign-in/index.ts", "SignInPage")
		has(t, root, "frontend/src/pages/sign-in/ui/SignInPage.vue", "meQuery")
		has(t, root, "frontend/src/shared/api/index.ts", "export { me, signOut } from './session'", "meQuery")
		has(t, root, "frontend/src/app/router.ts", "router.beforeEach", "whenTheSessionEnds")
		has(t, root, "frontend/src/widgets/shell/ui/Shell.vue", "signOutMutation")
		has(t, root, "frontend/src/shared/api/queryClient.ts", "whenTheSessionEnds")
		// routes.ts lists the page of the module: changed since, so it is
		// left to be changed by hand.
		if routes := read(t, filepath.Join(root, "frontend/src/app/routes.ts")); strings.Contains(routes, "Access") {
			t.Errorf("routes.ts was rewritten:\n%s", routes)
		}
		for _, want := range []string{"✔ Wrote the sign-in page and the guards of the frontend · ", "frontend/src/app/router.ts", "Changed since they were generated, so not rewritten: frontend/src/app/routes.ts", "access: { signedIn: true }"} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("the output lacks %q:\n%s", want, out)
			}
		}
		if _, err := os.Stat(filepath.Join(root, "frontend/src/features/sign-in")); err == nil {
			t.Error("the account block of frontends without the skeleton is written")
		}
	})

	t.Run("session with a frontend without the skeleton", func(t *testing.T) {
		root, r := plainProject(t, "--db", "pgx", "--frontend", "vue", "--fsd", "--no-install")
		// A frontend of the project's own: without the query layer of gosei.
		if err := os.Remove(filepath.Join(root, "frontend/src/shared/api/query.ts")); err != nil {
			t.Fatal(err)
		}
		e, out := r.env(root)
		if err := run(ctx, []string{"add", "auth", "session", "--no-tidy"}, e); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		for _, name := range []string{"shared/api/session.ts", "shared/api/access.ts", "features/sign-in"} {
			if _, err := os.Stat(filepath.Join(root, "frontend/src", name)); err == nil {
				t.Errorf("%s is written into a frontend of the project's own", name)
			}
		}
		if !strings.Contains(out.String(), "/v1/auth") {
			t.Errorf("the output does not say to call /v1/auth by hand:\n%s", out)
		}
	})

	t.Run("a reworked main.go is left alone", func(t *testing.T) {
		root, r := plainProject(t)
		write(t, filepath.Join(root, "main.go"), "package main\n\nfunc main() {}\n")
		e, out := r.env(root)
		if err := run(ctx, []string{"add", "auth", "gateway"}, e); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		if read(t, filepath.Join(root, "main.go")) != "package main\n\nfunc main() {}\n" || strings.Contains(read(t, filepath.Join(root, "config.go")), "Gateway") {
			t.Error("a file was changed")
		}
		if !strings.Contains(out.String(), "app.Use(gateway.New(cfg.Gateway))") {
			t.Errorf("the lines to add by hand are not shown:\n%s", out)
		}
	})
}

// TestAuthProjectsPassTheirTests builds projects with each way of signing
// in and runs their own tests against PostgreSQL: the generated modules act
// as a user (webtest.Auth), the architecture test accepts the framework's
// tables.
func TestAuthProjectsPassTheirTests(t *testing.T) {
	if testing.Short() {
		t.Skip("builds projects; skipped with -short")
	}
	if os.Getenv("GOSEI_TEST_DATABASE_URL") == "" {
		t.Skip("GOSEI_TEST_DATABASE_URL is not set; skipping a test that needs PostgreSQL")
	}
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		args []string
		// tests is how many tests must pass at least; pages adds TestPage.
		tests int
		pages bool
	}{
		{"session/pgx", []string{"--auth", "session", "--db", "pgx"}, 5, false},
		{"session/gorm", []string{"--auth", "session", "--db", "gorm"}, 5, false},
		{"session/pages", []string{"--auth", "session", "--db", "pgx", "--frontend", "templates"}, 5, true},
		{"gateway/pgx", []string{"--auth", "gateway", "--db", "pgx"}, 5, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			ctx := context.Background()
			e, out := testEnv(dir)
			args := append([]string{"new", "--first-module", "hello", "--resource", "shop", "--module", "example.com/acme/shop", "--local", repo, "--git=false"}, tc.args...)
			if err := run(ctx, args, e); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			root := filepath.Join(dir, "shop")
			project, _ := testEnv(root)
			if err := run(ctx, []string{"gen", "module", "--resource", "orders"}, project); err != nil {
				t.Fatal(err)
			}
			goCmd := func(args ...string) string {
				t.Helper()
				cmd := exec.Command("go", args...)
				cmd.Dir = root
				output, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, output)
				}
				return string(output)
			}
			goCmd("mod", "tidy")
			goCmd("vet", "./...")
			if unformatted := strings.TrimSpace(goCmd("fmt", "./...")); unformatted != "" {
				t.Errorf("generated files are not gofmt-ed: %s", unformatted)
			}
			result := goCmd("test", "-count=1", "-v", "./...")
			if strings.Contains(result, "SKIP") || strings.Count(result, "--- PASS: TestSignedInOnly") != 2 || !strings.Contains(result, "--- PASS: TestArchitecture") ||
				strings.Count(result, "--- PASS") < 2*tc.tests || tc.pages && strings.Count(result, "--- PASS: TestPage") < 4 {
				t.Errorf("the tests of the generated project did not all run:\n%s", result)
			}
			// The operations of the users are in the document, with the
			// security of every operation.
			doc := goCmd("run", ".", "openapi")
			for _, want := range []string{"securitySchemes", "/v1/orders"} {
				if !strings.Contains(doc, want) {
					t.Errorf("the OpenAPI document lacks %q", want)
				}
			}
			if strings.HasPrefix(tc.name, "session") && !strings.Contains(doc, "/v1/auth/sign-out") {
				t.Error("the OpenAPI document lacks the operations of the users")
			}
			routes := goCmd("run", ".", "routes")
			if !strings.Contains(routes, "signed-in") {
				t.Errorf("gosei routes does not show the access:\n%s", routes)
			}
		})
	}
}

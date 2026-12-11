package web_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/logger"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/internal/testmods/alpha"
	"github.com/ifzenelse-team/gosei/web/internal/testmods/beta"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

// execute runs a command of an application made of the test modules, the
// way `app <command>` does: modules are initialized but never started.
func execute(t *testing.T, args ...string) string {
	t.Helper()
	var out strings.Builder
	app := gosei.New(gosei.Config{Name: "shop"}, gosei.WithLogger(logger.Discard()), gosei.WithStdout(&out))
	app.Use(alpha.Module{}, beta.Module{}, &notes{})
	app.Use(web.New(web.Config{}, web.WithVersion("1.2.3"), web.WithServers("https://api.example.com")))
	if err := app.Execute(context.Background(), args); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestOpenAPICommand(t *testing.T) {
	spec := execute(t, "openapi")
	for _, want := range []string{
		"openapi: 3.1.0",
		"title: shop",
		"version: 1.2.3",
		"url: https://api.example.com",
		"/v1/alpha/items:",
		"/v1/notes/{id}:",
		// Same-named types of different modules get different schemas.
		"AlphaItem:",
		"BetaItem:",
		"PageAlphaItem:",
		"PageBetaItem:",
		// Errors are documented in the shape they are sent in.
		"Problem:",
		"errorCode:",
		"requestId:",
		"application/problem+json:",
	} {
		if !strings.Contains(spec, want) {
			t.Errorf("the document lacks %q", want)
		}
	}
	for _, unwanted := range []string{"ErrorModel:", "$schema", "WebProblem", "WebPage"} {
		if strings.Contains(spec, unwanted) {
			t.Errorf("the document must not contain %q", unwanted)
		}
	}
	// Operations are tagged with the module name unless they tag themselves.
	if !strings.Contains(spec, "- alpha") || !strings.Contains(spec, "- notes") || !strings.Contains(spec, "- custom") {
		t.Errorf("unexpected tags in:\n%s", spec)
	}

	file := filepath.Join(t.TempDir(), "openapi.json")
	if out := execute(t, "openapi", "-json", "-o", file); out != "" {
		t.Errorf("with -o nothing goes to the standard output, got %q", out)
	}
	data, err := os.ReadFile(file)
	if err != nil || !strings.HasPrefix(string(data), "{") || !strings.Contains(string(data), `"/v1/beta/items"`) {
		t.Errorf("JSON document: %v\n%.200s", err, data)
	}
}

// The error body is part of the contract of every server, also of one
// without operations: a client generates its error type from it.
func TestOpenAPIDocumentsProblemWithoutOperations(t *testing.T) {
	var out strings.Builder
	app := gosei.New(gosei.Config{Name: "bare"}, gosei.WithLogger(logger.Discard()), gosei.WithStdout(&out))
	app.Use(web.New(web.Config{}))
	if err := app.Execute(context.Background(), []string{"openapi"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Problem:", "errorCode:", "requestId:", "ErrorDetail:"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the document lacks %q:\n%s", want, out.String())
		}
	}
}

func TestRoutesCommand(t *testing.T) {
	lines := strings.Split(strings.TrimSpace(execute(t, "routes")), "\n")
	var got [][]string
	for _, line := range lines {
		got = append(got, strings.Fields(line))
	}
	want := [][]string{
		{"METHOD", "PATH", "OPERATION", "TAGS", "ACCESS", "LIMIT", "KIND"},
		// The plain routes, which are not in the OpenAPI document.
		{"GET", "/plain", "-", "-", "public", "-", "route"},
		{"GET", "/teapot", "-", "-", "public", "-", "route"},
		{"GET", "/v1/alpha/items", "get-v1-alpha-items", "[alpha]", "public", "-", "operation"},
		{"GET", "/v1/beta/items", "get-v1-beta-items", "[beta]", "public", "-", "operation"},
		{"POST", "/v1/notes", "post-v1-notes", "[custom]", "public", "-", "operation"},
		{"GET", "/v1/notes/{id}", "get-v1-notes-by-id", "[notes]", "public", "-", "operation"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got:\n%s", strings.Join(lines, "\n"))
	}
}

func TestDocsAreServedOnlyWhenEnabled(t *testing.T) {
	c := webtest.New(t, []gosei.Module{&notes{}})
	c.Get("/openapi.yaml").RequireStatus(http.StatusNotFound)
	c.Get("/docs").RequireStatus(http.StatusNotFound)
}

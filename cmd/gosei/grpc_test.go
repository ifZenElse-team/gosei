package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const grpcTools = "go mod edit -require=google.golang.org/grpc/cmd/protoc-gen-go-grpc@" + protocGenGoGRPCVersion +
	" -tool=google.golang.org/protobuf/cmd/protoc-gen-go -tool=google.golang.org/grpc/cmd/protoc-gen-go-grpc"

// fakeBuf answers "buf generate" by writing the code of every contract in
// proto/ as content(contract), under the -o directory when one is given.
func fakeBuf(content func(contract string) string) func(c command) error {
	return func(c command) error {
		if c.name != "buf" || len(c.args) == 0 || c.args[0] != "generate" {
			return nil
		}
		out := c.dir
		if len(c.args) == 3 && c.args[1] == "-o" {
			out = c.args[2]
		}
		return filepath.WalkDir(filepath.Join(c.dir, protoDir), func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".proto") {
				return err
			}
			rel, _ := filepath.Rel(c.dir, p)
			target := filepath.Join(out, strings.TrimSuffix(rel, ".proto")+".pb.go")
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			return os.WriteFile(target, []byte(content(rel)), 0o644)
		})
	}
}

func TestNewWithGRPC(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	r := &recorder{}
	r.onRun = fakeBuf(func(string) string { return "package hellov1\n" })
	e, out := r.env(dir)
	if err := run(ctx, []string{"new", "--first-module", "hello", "--resource", "shop", "--module", "example.com/acme/shop", "--grpc", "--grpc-port", "9400", "--git=false"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	root := filepath.Join(dir, "shop")
	// The tools of the generation are resolved before the code exists,
	// then the code is generated, then the dependencies are complete.
	r.ran(t, "[shop] "+grpcTools, "[shop] go mod tidy -e", "[shop] buf generate", "[shop] "+grpcTools, "[shop] go mod tidy")

	main := has(t, root, "main.go", `"github.com/ifzenelse-team/gosei/rpc"`, "app.Use(rpc.New(cfg.GRPC))")
	if strings.Index(main, "rpc.New") > strings.Index(main, "web.New") || strings.Index(main, "rpc.New") < strings.Index(main, modulesMarker) {
		t.Errorf("the gRPC server goes after the modules and before the web server:\n%s", main)
	}
	has(t, root, "config.go", "GRPC rpc.Config")
	for _, file := range []string{".env", ".env.example"} {
		has(t, root, file, "GRPC__PORT=9400", "GRPC__REFLECTION=true")
	}
	has(t, root, "buf.yaml", "path: proto", "STANDARD")
	has(t, root, "buf.gen.yaml", `["go", "tool", "protoc-gen-go"]`, `["go", "tool", "protoc-gen-go-grpc"]`, "paths=source_relative")
	has(t, root, "proto/hello/v1/hello.proto", "package hello.v1;", `option go_package = "example.com/acme/shop/proto/hello/v1;hellov1";`,
		"service HelloService {", "rpc Get(GetRequest) returns (GetResponse);", "rpc Update(UpdateRequest) returns (UpdateResponse);",
		"rpc Delete(DeleteRequest) returns (DeleteResponse);", "optional string name = 2;", "string id = 1;", "hello_not_found")
	has(t, root, "proto/hello/v1/hello.pb.go", "package hellov1")
	has(t, root, "internal/hello/grpc.go", "func (m *Module) Services(r *rpc.Registrar)", "hellov1.RegisterHelloServiceServer(r, core.NewGRPCHandler(m.handler))")
	has(t, root, "internal/hello/internal/core/grpc.go", "type GRPCHandler struct", "g.service.Get(ctx, id)", "changes.Name = in.Name", "return nil, err",
		`web.Invalid(web.FieldError("name", "expected length >= 1", name))`, `web.Invalid(web.FieldError("id", "expected string to be RFC 4122 uuid", s))`)
	has(t, root, "internal/hello/internal/core/grpc_test.go", "rpctest.New(t, []gosei.Module{hello.New()})", `d.Code != "hello_not_found"`)
	has(t, root, "README.md", "the gRPC server at\n127.0.0.1:9400")
	has(t, root, "AGENTS.md", "| `grpc.md` |", "proto/<name>/v1  the gRPC contracts", "gosei gen proto")
	for _, w := range []string{"✔ Generated the gRPC code · proto/hello/v1", "gRPC           127.0.0.1:9400"} {
		if !strings.Contains(out.String(), w) {
			t.Errorf("the output lacks %q:\n%s", w, out)
		}
	}

	// Without a first module there is nothing to generate, and no buf.
	r = &recorder{missing: map[string]bool{"buf": true}}
	e, out = r.env(dir)
	if err := run(ctx, []string{"new", "bare", "--grpc", "--first-module", "", "--git=false", "--no-tidy"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	r.ran(t)
	if exists(filepath.Join(dir, "bare", protoDir)) || !exists(filepath.Join(dir, "bare", "buf.yaml")) {
		t.Error("a project without modules has buf.yaml and no proto/")
	}

	// With one, buf is required before anything is written.
	e, _ = r.env(dir)
	if err := run(ctx, []string{"new", "--first-module", "hello", "--resource", "nobuf", "--grpc", "--git=false"}, e); err == nil || !strings.Contains(err.Error(), "go install github.com/bufbuild/buf/cmd/buf@") {
		t.Errorf("got %v", err)
	}
	if exists(filepath.Join(dir, "nobuf")) {
		t.Error("nothing is written when buf is missing")
	}
	if err := run(ctx, []string{"new", "--first-module", "hello", "--resource", "same", "--grpc", "--port", "9090", "--git=false"}, e); err == nil || !strings.Contains(err.Error(), "--grpc-port") {
		t.Errorf("the same port for both servers: %v", err)
	}

	// A project without gRPC has none of it: the templates render what they
	// rendered before.
	r = &recorder{}
	e, _ = r.env(dir)
	if err := run(ctx, []string{"new", "--first-module", "hello", "--resource", "plain", "--git=false", "--no-tidy"}, e); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"main.go", "config.go", ".env.example", "README.md", "AGENTS.md"} {
		content := read(t, filepath.Join(dir, "plain", file))
		// The guide table of AGENTS.md lists every page, grpc.md too.
		content = strings.Replace(content, "| `grpc.md` | serve gRPC, or call another service over gRPC: retries, its errors, sharing a proto |", "", 1)
		// The stack the project was created with says it has none.
		content = strings.Replace(content, "| gRPC | no |", "", 1)
		content = strings.Replace(content, "- **gRPC:** no", "", 1)
		content = strings.Replace(content, "part of the stack — a database, a frontend, authentication, gRPC, a broker", "", 1)
		if strings.Contains(content, "GRPC") || strings.Contains(content, "rpc.") || strings.Contains(content, "gRPC") {
			t.Errorf("%s of a project without gRPC mentions it:\n%s", file, content)
		}
	}
}

func TestAddGRPC(t *testing.T) {
	ctx := context.Background()
	root, r := plainProject(t)
	e, out := r.env(root)
	if err := run(ctx, []string{"add", "grpc", "--grpc-port", "9401"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	r.ran(t, grpcTools, "go mod tidy")

	main := has(t, root, "main.go", `"github.com/ifzenelse-team/gosei/rpc"`,
		"\t// The gRPC server serves the services of the modules (their Services\n\t// method) on its own port, next to the HTTP API.\n\tapp.Use(rpc.New(cfg.GRPC))\n\n\t// The server goes last")
	// What add wires in is what a new project with gRPC has.
	fresh := t.TempDir()
	rr := &recorder{onRun: fakeBuf(func(string) string { return "package hellov1\n" })}
	fe, _ := rr.env(fresh)
	if err := run(ctx, []string{"new", "--first-module", "hello", "--resource", "shop", "--module", "example.com/acme/shop", "--grpc", "--grpc-port", "9401", "--port", "9200", "--git=false", "--no-tidy"}, fe); err != nil {
		t.Fatal(err)
	}
	if want := read(t, filepath.Join(fresh, "shop", "main.go")); main != want {
		t.Errorf("main.go after add grpc:\n%s\nwant:\n%s", main, want)
	}
	for _, file := range []string{"config.go", ".env.example", "buf.yaml", "buf.gen.yaml"} {
		if got, want := read(t, filepath.Join(root, file)), read(t, filepath.Join(fresh, "shop", file)); got != want {
			t.Errorf("%s after add grpc:\n%s\nwant:\n%s", file, got, want)
		}
	}
	env := has(t, root, ".env", "GRPC__PORT=9401")
	if strings.Count(env, "GRPC__HOST") != 1 {
		t.Errorf(".env: the section must be added once:\n%s", env)
	}
	has(t, root, "AGENTS.md", "proto/<name>/v1  the gRPC contracts")
	has(t, root, "README.md", "the gRPC server at\n127.0.0.1:9401")
	for _, w := range []string{"✔ Wrote buf.yaml, buf.gen.yaml and the settings in .env", "✔ Wired it into main.go and config.go", "✔ Updated README.md and AGENTS.md", "✔ gRPC is added"} {
		if !strings.Contains(out.String(), w) {
			t.Errorf("the output lacks %q:\n%s", w, out)
		}
	}

	// A module with gRPC is generated, and its code with buf.
	r.calls = nil
	r.onRun = fakeBuf(func(string) string { return "package ordersv1\n" })
	e, out = r.env(root)
	if err := run(ctx, []string{"gen", "module", "--resource", "orders", "--grpc"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	r.ran(t, "buf generate")
	has(t, root, "proto/orders/v1/orders.proto", "service OrderService {")
	has(t, root, "proto/orders/v1/orders.pb.go", "package ordersv1")
	has(t, root, "internal/orders/grpc.go", "ordersv1.RegisterOrderServiceServer")
	has(t, root, "internal/orders/internal/core/grpc_test.go", "rpctest.New(t, []gosei.Module{orders.New()})", `"order_not_found"`)
	if err := run(ctx, []string{"gen", "module", "--resource", "orders", "--grpc"}, e); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("again: %v", err)
	}
	if err := os.RemoveAll(filepath.Join(root, "internal", "orders")); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, []string{"gen", "module", "--resource", "orders", "--grpc"}, e); err == nil || !strings.Contains(err.Error(), "proto/orders already exists") {
		t.Errorf("a contract of that name exists: %v", err)
	}

	// Asking again changes nothing.
	before := read(t, filepath.Join(root, "main.go"))
	e, _ = r.env(root)
	if err := run(ctx, []string{"add", "grpc"}, e); err == nil || !strings.Contains(err.Error(), "already serves gRPC") {
		t.Errorf("got %v", err)
	}
	if read(t, filepath.Join(root, "main.go")) != before {
		t.Error("main.go changed")
	}
}

func TestAddGRPCRefusals(t *testing.T) {
	ctx := context.Background()

	// A module with gRPC needs a project that serves it.
	root, r := plainProject(t)
	e, _ := r.env(root)
	if err := run(ctx, []string{"gen", "module", "--resource", "orders", "--grpc"}, e); err == nil || !strings.Contains(err.Error(), `run "gosei add grpc" first`) {
		t.Errorf("got %v", err)
	}
	if exists(filepath.Join(root, "internal", "orders")) {
		t.Error("the module was written")
	}
	for args, want := range map[string]string{
		"add grpc --grpc-port 9200": "the HTTP API listens on 9200",
		"add grpc --grpc-port 0":    "--grpc-port",
		"add grpc tls":              "takes no variant",
	} {
		e, _ = r.env(root)
		if err := run(ctx, strings.Fields(args), e); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v", args, err)
		}
	}

	// A main.go reworked so that there is no web server to put the gRPC
	// server ahead of: neither file is changed, and the lines are printed.
	write(t, filepath.Join(root, "main.go"), "package main\n\nimport (\n\t\"github.com/ifzenelse-team/gosei\"\n)\n\nfunc main() {\n\tapp := gosei.New(gosei.Config{})\n\tapp.Main()\n}\n")
	config := read(t, filepath.Join(root, "config.go"))
	e, out := r.env(root)
	if err := run(ctx, []string{"add", "grpc", "--no-tidy"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if read(t, filepath.Join(root, "config.go")) != config {
		t.Error("config.go changed although main.go could not be")
	}
	for _, w := range []string{"no statement with a call of web.New", "app.Use(rpc.New(cfg.GRPC))", "GRPC rpc.Config"} {
		if !strings.Contains(out.String(), w) {
			t.Errorf("the output lacks %q:\n%s", w, out)
		}
	}
}

func TestGenProto(t *testing.T) {
	ctx := context.Background()
	root, r := plainProject(t)
	e, _ := r.env(root)
	if err := run(ctx, []string{"gen", "proto"}, e); err == nil || !strings.Contains(err.Error(), "no buf.gen.yaml") {
		t.Errorf("without gRPC: %v", err)
	}
	if err := run(ctx, []string{"add", "grpc", "--no-tidy"}, e); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(root, "proto", "orders", "v1", "orders.proto"), "syntax = \"proto3\";\n")

	version := "v1"
	r.onRun = fakeBuf(func(string) string { return "package ordersv1 // " + version + "\n" })
	r.calls = nil
	e, out := r.env(root)
	if err := run(ctx, []string{"gen", "proto"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	r.ran(t, "buf generate")
	has(t, root, "proto/orders/v1/orders.pb.go", "// v1")

	check := func() error {
		t.Helper()
		r.calls = nil
		e, _ := r.env(root)
		err := run(ctx, []string{"gen", "proto", "--check"}, e)
		if len(r.calls) != 1 || !strings.HasPrefix(r.calls[0], "buf generate -o ") {
			t.Errorf("ran %v", r.calls)
		}
		return err
	}
	if err := check(); err != nil {
		t.Errorf("up to date: %v", err)
	}
	version = "v2" // the contract changed
	if err := check(); err == nil || !strings.Contains(err.Error(), "proto/orders/v1/orders.pb.go") || !strings.Contains(err.Error(), `run "gosei gen proto"`) {
		t.Errorf("stale: %v", err)
	}
	has(t, root, "proto/orders/v1/orders.pb.go", "// v1") // --check writes nothing
	version = "v1"
	write(t, filepath.Join(root, "proto", "gone", "v1", "gone.pb.go"), "package gonev1\n")
	if err := check(); err == nil || !strings.Contains(err.Error(), "proto/gone/v1/gone.pb.go (no contract generates it)") {
		t.Errorf("left over: %v", err)
	}

	// buf missing: what to install.
	r.missing = map[string]bool{"buf": true}
	e, _ = r.env(root)
	if err := run(ctx, []string{"gen", "proto"}, e); err == nil || !strings.Contains(err.Error(), "go install github.com/bufbuild/buf/cmd/buf@"+bufVersion) {
		t.Errorf("got %v", err)
	}
	// A failure of buf shows its output.
	r.missing = nil
	r.fail = map[string]string{"buf generate": "proto/orders/v1/orders.proto:1:1: syntax error"}
	e, _ = r.env(root)
	if err := run(ctx, []string{"gen", "proto"}, e); err == nil || !strings.Contains(err.Error(), "syntax error") {
		t.Errorf("got %v", err)
	}
}

// TestNewProjectWithGRPCPassesItsTests generates a project with a database
// and a module that serves gRPC, generates its code with buf, and runs the
// project's own tests — a gRPC call against PostgreSQL through rpctest
// among them —, the architecture test, go vet, gofmt and buf lint.
func TestNewProjectWithGRPCPassesItsTests(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a project; skipped with -short")
	}
	if os.Getenv("GOSEI_TEST_DATABASE_URL") == "" {
		t.Skip("GOSEI_TEST_DATABASE_URL is not set; skipping a test that needs PostgreSQL")
	}
	if _, err := exec.LookPath("buf"); err != nil {
		t.Skip("buf is not installed; skipping the end-to-end test of gRPC (go install github.com/bufbuild/buf/cmd/buf@" + bufVersion + ")")
	}
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	// Every storage: the generated gRPC tests run against each repository,
	// in parallel with each other and with the other parallel tests.
	t.Parallel()
	// And with each way of signing in: the gRPC services of the modules
	// declare their access, and their tests act as a user.
	for _, tc := range []struct{ db, auth string }{{dbNone, ""}, {dbPgx, ""}, {dbGorm, ""}, {dbPgx, authSession}, {dbNone, authGateway}} {
		db := tc.db
		name := db
		if tc.auth != "" {
			name += "/auth=" + tc.auth
		}
		// Every module of a project with authentication has one gRPC test
		// more: the refusal of an anonymous call.
		perModule := 4
		if tc.auth != "" {
			perModule = 5
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			e, out := testEnv(dir)
			ctx := context.Background()
			args := []string{"new", "--first-module", "hello", "--resource", "shop", "--db", db, "--grpc", "--module", "example.com/acme/shop", "--local", repo, "--git=false"}
			if tc.auth != "" {
				args = append(args, "--auth", tc.auth)
			}
			if err := run(ctx, args, e); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			root := filepath.Join(dir, "shop")
			project, _ := testEnv(root)

			tool := func(name string, args ...string) string {
				t.Helper()
				cmd := exec.Command(name, args...)
				cmd.Dir = root
				output, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, output)
				}
				return string(output)
			}
			check := func(grpcPasses int) {
				t.Helper()
				tool("go", "vet", "./...")
				if unformatted := strings.TrimSpace(tool("gofmt", "-l", ".")); unformatted != "" {
					t.Errorf("generated files are not gofmt-ed: %s", unformatted)
				}
				tool("buf", "lint")
				if err := run(ctx, []string{"gen", "proto", "--check"}, project); err != nil {
					t.Errorf("the generated code is not what buf generates: %v", err)
				}
				result := tool("go", "test", "-count=1", "-v", "./...")
				if strings.Contains(result, "SKIP") || strings.Count(result, "--- PASS: TestGRPC") != grpcPasses ||
					!strings.Contains(result, "--- PASS: TestArchitecture") || strings.Contains(result, "--- FAIL") {
					t.Errorf("the tests of the generated project did not all run:\n%s", result)
				}
			}
			check(perModule)

			if err := run(ctx, []string{"gen", "module", "--resource", "orders", "--grpc"}, project); err != nil {
				t.Fatal(err)
			}
			check(2 * perModule)
			methods := tool("go", "run", ".", "grpc-methods")
			if !strings.Contains(methods, "/orders.v1.OrderService/Delete") || !strings.Contains(methods, "/hello.v1.HelloService/Update") {
				t.Errorf("grpc-methods:\n%s", methods)
			}
			if tc.auth != "" && (!strings.Contains(methods, "signed-in") || strings.Contains(methods, "OrderService/Delete  unary  orders  public")) {
				t.Errorf("grpc-methods does not show the access:\n%s", methods)
			}
		})
	}
}

package webtest_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

// failing answers with a 500 whose cause only the log knows.
type failing struct{}

func (failing) Name() string { return "failing" }

func (failing) Routes(r *web.Router) {
	huma.Post(r.Group("/v1/failing"), "", func(context.Context, *struct{}) (*struct{}, error) {
		return nil, errors.New(`insert into orders: violates foreign key constraint "orders_user_id_fkey"`)
	})
}

// fatal is a test whose Fatal is recorded and ends the goroutine, as
// testing.T's does.
type fatal struct {
	testing.TB
	message string
}

func (f *fatal) Helper() {}
func (f *fatal) Fatal(args ...any) {
	f.message = fmt.Sprint(args...)
	runtime.Goexit()
}
func (f *fatal) Fatalf(format string, args ...any) { f.Fatal(fmt.Sprintf(format, args...)) }

// failure runs fn with a test of its own and returns the message it failed
// with.
func failure(t *testing.T, fn func(tb testing.TB)) string {
	f := &fatal{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn(f)
	}()
	<-done
	return f.message
}

func TestAnUnexpected5xxShowsItsCause(t *testing.T) {
	for name, require := range map[string]func(r *webtest.Response){
		"RequireStatus":  func(r *webtest.Response) { r.RequireStatus(http.StatusCreated) },
		"RequireProblem": func(r *webtest.Response) { r.RequireProblem(http.StatusInternalServerError, "order_not_found") },
	} {
		msg := failure(t, func(tb testing.TB) {
			c := webtest.New(tb, []gosei.Module{failing{}})
			require(c.Post("/v1/failing", map[string]any{}))
		})
		if !strings.Contains(msg, "status 500") && !strings.Contains(msg, "errorCode") {
			t.Fatalf("%s: %s", name, msg)
		}
		if !strings.Contains(msg, "orders_user_id_fkey") || !strings.Contains(msg, "http.request.failed") {
			t.Fatalf("%s: the failure must show what the application logged for the request:\n%s", name, msg)
		}
	}
}

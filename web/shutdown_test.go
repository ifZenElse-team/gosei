package web_test

import (
	"io"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/goseitest"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/internal/testmods/alpha"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

// A test that sends concurrent requests with http.DefaultClient leaves it
// connections that were opened and never used: the transport dials while
// another connection frees up. The server counts such a connection as
// idle only five seconds after it was accepted, so the shutdown at the end
// of the test waited for them. It must not.
func TestShutdownDoesNotWaitForTheConnectionsOfTheTest(t *testing.T) {
	start := time.Now()
	t.Run("requests", func(t *testing.T) {
		c := webtest.New(t, []gosei.Module{alpha.Module{}})
		for range 2 {
			var wg sync.WaitGroup
			for range 20 {
				wg.Go(func() {
					res, err := http.Get(c.URL("/v1/alpha/items"))
					if err != nil {
						t.Error(err)
						return
					}
					_, _ = io.Copy(io.Discard, res.Body)
					_ = res.Body.Close()
				})
			}
			wg.Wait()
		}
	})
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("the test took %s: the shutdown waited for the connections of the client", elapsed.Round(time.Millisecond))
	}
}

// TestAStopRightAfterTheStartEnds: a shutdown that comes before the server
// began to accept on its socket must still end it.
func TestAStopRightAfterTheStartEnds(t *testing.T) {
	for i := range 50 {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			app := goseitest.New()
			app.Use(web.New(web.Config{Host: "127.0.0.1"}))
			goseitest.Run(t, app) // stopped when the subtest ends: at once
		})
	}
}

package web_test

import (
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei"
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

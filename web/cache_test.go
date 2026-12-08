package web_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/cache"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

func TestCacheMetrics(t *testing.T) {
	ctx := t.Context()
	store := cache.NewMemory(cache.MemoryConfig{})
	segments := cache.Of[int](store, "segments", time.Minute)
	c := webtest.New(t, []gosei.Module{store})

	load := func(context.Context) (int, error) { return 3, nil }
	for range 3 {
		if _, err := segments.GetOrLoad(ctx, "s-1", load); err != nil {
			t.Fatal(err)
		}
	}
	// A namespace whose view is built after the start is served too.
	prefs := cache.Of[string](store, "prefs", time.Minute)
	if _, _, err := prefs.Get(ctx, "u-1"); err != nil {
		t.Fatal(err)
	}

	body := string(c.Get(web.PathMetrics).RequireStatus(http.StatusOK).Body)
	for _, want := range []string{
		`cache_hits_total{namespace="segments",service="test",store="cache"} 2`,
		`cache_misses_total{namespace="segments",service="test",store="cache"} 1`,
		`cache_loads_total{namespace="segments",service="test",store="cache"} 1`,
		`cache_load_errors_total{namespace="segments",service="test",store="cache"} 0`,
		`cache_errors_total{namespace="segments",service="test",store="cache"} 0`,
		`cache_misses_total{namespace="prefs",service="test",store="cache"} 1`,
		`cache_available{service="test",store="cache"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics lack %q", want)
		}
	}
}

func TestNoCacheMetricsWithoutAStore(t *testing.T) {
	c := webtest.New(t, []gosei.Module{&notes{}})
	body := string(c.Get(web.PathMetrics).RequireStatus(http.StatusOK).Body)
	if strings.Contains(body, "\ncache_") {
		t.Error("cache metrics without a cache store")
	}
}

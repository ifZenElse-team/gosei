// Package integration_test runs parts of the framework together, as an
// application does: here, a module caching a query of the database behind
// an HTTP API, with each cache store.
package integration_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/cache"
	"github.com/ifzenelse-team/gosei/cache/redis"
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/data/datatest"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

var migrations = fstest.MapFS{
	"00001_segments.sql": &fstest.MapFile{Data: []byte(`-- +goose Up
CREATE TABLE segments (id bigint PRIMARY KEY, name text NOT NULL);
INSERT INTO segments VALUES (1, 'early adopters');
-- +goose Down
DROP TABLE segments;
`)},
}

var errNotFound = errors.New("segment not found")

type segment struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// segments is a module that caches the rows it reads and deletes the entry
// of a row it changes, after the commit.
type segments struct {
	db    *data.DB
	cache *cache.Cache[segment]

	// insideTx runs in the transaction of Rename, before the commit.
	insideTx func()
}

func newSegments(db *data.DB, store cache.Store) *segments {
	return &segments{
		db:    db,
		cache: cache.Of[segment](store, "segments", time.Minute, cache.WithNotFound(errNotFound, 30*time.Second)),
	}
}

func (*segments) Name() string { return "segments" }

func key(id int64) string { return strconv.FormatInt(id, 10) }

func (s *segments) Get(ctx context.Context, id int64) (segment, error) {
	return s.cache.GetOrLoad(ctx, key(id), func(ctx context.Context) (segment, error) {
		var seg segment
		err := s.db.Conn(ctx).QueryRow(ctx, "SELECT id, name FROM segments WHERE id = $1", id).Scan(&seg.ID, &seg.Name)
		if errors.Is(err, pgx.ErrNoRows) {
			return segment{}, errNotFound
		}
		return seg, err
	})
}

func (s *segments) Rename(ctx context.Context, id int64, name string) error {
	return s.db.Tx(ctx, func(ctx context.Context) error {
		tag, err := s.db.Conn(ctx).Exec(ctx, "UPDATE segments SET name = $2 WHERE id = $1", id, name)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errNotFound
		}
		s.db.AfterCommit(ctx, func(ctx context.Context) { _ = s.cache.Delete(ctx, key(id)) })
		if s.insideTx != nil {
			s.insideTx()
		}
		return nil
	})
}

type idInput struct {
	ID int64 `path:"id"`
}

type segmentOutput struct{ Body segment }

type renameInput struct {
	ID   int64 `path:"id"`
	Body struct {
		Name string `json:"name"`
	}
}

func (s *segments) Routes(r *web.Router) {
	g := r.Group("/v1")
	huma.Get(g, "/segments/{id}", func(ctx context.Context, in *idInput) (*segmentOutput, error) {
		seg, err := s.Get(ctx, in.ID)
		if errors.Is(err, errNotFound) {
			return nil, web.NotFound("segment_not_found", "no such segment")
		}
		if err != nil {
			return nil, err
		}
		return &segmentOutput{Body: seg}, nil
	})
	huma.Put(g, "/segments/{id}", func(ctx context.Context, in *renameInput) (*struct{}, error) {
		err := s.Rename(ctx, in.ID, in.Body.Name)
		if errors.Is(err, errNotFound) {
			return nil, web.NotFound("segment_not_found", "no such segment")
		}
		return nil, err
	})
}

type store interface {
	gosei.Module
	cache.Store
}

func TestACachedQueryBehindTheAPI(t *testing.T) {
	stores := map[string]func(t *testing.T) store{
		"memory": func(*testing.T) store { return cache.NewMemory(cache.MemoryConfig{}) },
		"redis": func(t *testing.T) store {
			addr := os.Getenv("GOSEI_TEST_REDIS_ADDRESS")
			if addr == "" {
				t.Skip("GOSEI_TEST_REDIS_ADDRESS is not set; skipping the Redis store (make redis)")
			}
			b := make([]byte, 6)
			_, _ = rand.Read(b)
			s := redis.New(redis.Config{Address: addr, Prefix: "gosei-test-" + hex.EncodeToString(b)})
			if err := s.Set(t.Context(), "probe", []byte("x"), time.Second); err != nil {
				t.Skipf("no Redis server answers at %s; skipping the Redis store (make redis)", addr)
			}
			return s
		},
	}
	for name, open := range stores {
		t.Run(name, func(t *testing.T) {
			st := open(t)
			db := datatest.DB(t, migrations)
			seg := newSegments(db, st)
			c := webtest.New(t, []gosei.Module{db, st, seg})
			ctx := context.Background()

			get := func(id string) segment {
				t.Helper()
				var out segment
				c.Get("/v1/segments/" + id).RequireStatus(http.StatusOK).JSON(&out)
				return out
			}

			if got := get("1"); got.Name != "early adopters" {
				t.Fatalf("first read: %+v", got)
			}
			// A change behind the module's back is not seen: the read
			// comes from the cache.
			if _, err := db.Pool().Exec(ctx, "UPDATE segments SET name = 'changed behind' WHERE id = 1"); err != nil {
				t.Fatal(err)
			}
			if got := get("1"); got.Name != "early adopters" {
				t.Fatalf("second read: %+v; want the cached row", got)
			}
			if s := seg.cache.Stats(); s.Loads != 1 || s.Hits != 1 {
				t.Fatalf("Stats = %+v; want one load and one hit", s)
			}

			// A change through the module deletes the entry after the
			// commit: the next read loads the new row.
			c.Put("/v1/segments/1", map[string]string{"name": "renamed"}).RequireStatus(http.StatusNoContent)
			if got := get("1"); got.Name != "renamed" {
				t.Fatalf("after the rename: %+v", got)
			}

			// A read during the transaction caches the old row; the
			// deletion after the commit removes it.
			var once sync.Once
			seg.insideTx = func() {
				once.Do(func() {
					if got := get("1"); got.Name != "renamed" {
						t.Errorf("a read during the transaction: %+v; want the committed row", got)
					}
				})
			}
			c.Put("/v1/segments/1", map[string]string{"name": "renamed again"}).RequireStatus(http.StatusNoContent)
			seg.insideTx = nil
			if got := get("1"); got.Name != "renamed again" {
				t.Fatalf("after a rename with a read inside its transaction: %+v; the old row stayed in the cache", got)
			}

			// An unknown segment: 404, and the absence is remembered.
			c.Get("/v1/segments/9").RequireStatus(http.StatusNotFound)
			loads := seg.cache.Stats().Loads
			c.Get("/v1/segments/9").RequireStatus(http.StatusNotFound)
			if seg.cache.Stats().Loads != loads {
				t.Fatal("the absence of segment 9 was loaded again")
			}

			body := string(c.Get(web.PathMetrics).RequireStatus(http.StatusOK).Body)
			if !strings.Contains(body, `cache_hits_total{namespace="segments",service="test",store="cache"}`) {
				t.Errorf("the metrics lack the hits of the namespace")
			}
		})
	}
}

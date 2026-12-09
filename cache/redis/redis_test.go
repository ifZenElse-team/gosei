package redis_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/cache"
	"github.com/ifzenelse-team/gosei/cache/cachetest"
	"github.com/ifzenelse-team/gosei/cache/redis"
	"github.com/ifzenelse-team/gosei/config"
)

// EnvAddress names the Redis server of the tests (`make redis` starts one).
// Without it, or without a server answering there, the tests are skipped.
const EnvAddress = "GOSEI_TEST_REDIS_ADDRESS"

// server returns the address of the test server, or skips the test.
func server(t *testing.T) string {
	t.Helper()
	addr := os.Getenv(EnvAddress)
	if addr == "" {
		t.Skipf("%s is not set; skipping a test that needs Redis (make redis)", EnvAddress)
	}
	c := goredis.NewClient(&goredis.Options{Addr: addr, DialTimeout: time.Second})
	defer func() { _ = c.Close() }()
	if err := c.Ping(context.Background()).Err(); err != nil {
		t.Skipf("no Redis server answers at %s (%v); skipping a test that needs Redis (make redis)", addr, err)
	}
	return addr
}

// raw is a plain client of the test server, to look at the keys.
func raw(t *testing.T) *goredis.Client {
	t.Helper()
	c := goredis.NewClient(&goredis.Options{Addr: server(t)})
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// prefix returns a prefix of its own for one test, whose keys are removed
// when it ends.
func prefix(t *testing.T) string {
	t.Helper()
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	p := "gosei-test-" + hex.EncodeToString(b)
	c := raw(t)
	t.Cleanup(func() {
		ctx := context.Background()
		keys, err := c.Keys(ctx, p+":*").Result()
		if err == nil && len(keys) > 0 {
			c.Del(ctx, keys...)
		}
	})
	return p
}

func newStore(t *testing.T, cfg redis.Config) *redis.Store {
	t.Helper()
	if cfg.Address == "" {
		cfg.Address = server(t)
	}
	if cfg.Prefix == "" {
		cfg.Prefix = prefix(t)
	}
	s := redis.New(cfg)
	t.Cleanup(func() { _ = s.Stop(context.Background()) })
	return s
}

func TestStore(t *testing.T) {
	server(t)
	cachetest.RunStoreTests(t, func(t *testing.T) cachetest.Harness {
		return cachetest.Harness{Store: newStore(t, redis.Config{}), Wait: time.Sleep}
	})
}

func TestPrefixKeepsApplicationsApart(t *testing.T) {
	ctx := t.Context()
	p := prefix(t)
	shop := newStore(t, redis.Config{Prefix: p + "-shop"})
	blog := newStore(t, redis.Config{Prefix: p + "-blog"})
	rc := raw(t)
	t.Cleanup(func() { rc.Del(context.Background(), p+"-shop:segments:1", p+"-blog:segments:1") })

	inShop := cache.Of[string](shop, "segments", time.Minute)
	inBlog := cache.Of[string](blog, "segments", time.Minute)
	mustDo(t, inShop.Set(ctx, "1", "shop"))
	mustDo(t, inBlog.Set(ctx, "1", "blog"))
	if v, _, _ := inShop.Get(ctx, "1"); v != "shop" {
		t.Errorf("shop reads %q", v)
	}
	mustDo(t, inBlog.Delete(ctx, "1"))
	if v, ok, _ := inShop.Get(ctx, "1"); !ok || v != "shop" {
		t.Errorf("a Delete of another application removed the entry of shop: %q, %v", v, ok)
	}
	// The key on the server: prefix, namespace, key.
	got, err := rc.Get(ctx, p+"-shop:segments:1").Result()
	if err != nil || got != `"shop"` {
		t.Fatalf("the key on the server holds %q, %v", got, err)
	}
	ttl, err := rc.PTTL(ctx, p+"-shop:segments:1").Result()
	if err != nil || ttl <= 0 || ttl > time.Minute {
		t.Fatalf("the key on the server expires in %s, %v; want at most a minute", ttl, err)
	}
}

func TestPrefixIsTheApplicationNameByDefault(t *testing.T) {
	s := redis.New(redis.Config{Address: "127.0.0.1:1"})
	if s.Prefix() != "" {
		t.Fatalf("Prefix before Init = %q", s.Prefix())
	}
	if err := s.Init(gosei.New(gosei.Config{Name: "mailer"})); err != nil {
		t.Fatal(err)
	}
	if s.Prefix() != "mailer:" {
		t.Fatalf("Prefix = %q; want the application name", s.Prefix())
	}
	explicit := redis.New(redis.Config{Address: "127.0.0.1:1", Prefix: "mailer-staging"})
	if err := explicit.Init(gosei.New(gosei.Config{Name: "mailer"})); err != nil {
		t.Fatal(err)
	}
	if explicit.Prefix() != "mailer-staging:" {
		t.Fatalf("Prefix = %q; want CACHE__PREFIX", explicit.Prefix())
	}
	if err := redis.New(redis.Config{}).Init(gosei.New(gosei.Config{Name: "a:b"})); err == nil {
		t.Fatal("an application name with ':' was taken as the prefix")
	}
}

func TestInvalidConfigFailsInit(t *testing.T) {
	const password = "pa55-in-a-url"
	for name, cfg := range map[string]redis.Config{
		"url":       {Address: "redis://:" + password + "@redis:6379"},
		"no port":   {Address: "redis"},
		"prefix":    {Address: "redis:6379", Prefix: "a:b"},
		"negativDB": {Address: "redis:6379", DB: -1},
	} {
		t.Run(name, func(t *testing.T) {
			s := redis.New(cfg)
			err := s.Init(gosei.New(gosei.Config{Name: "app"}))
			if err == nil {
				t.Fatal("Init succeeded")
			}
			if strings.Contains(err.Error(), password) {
				t.Fatalf("the error holds the password: %v", err)
			}
			if _, _, err := s.Get(t.Context(), "k"); err == nil {
				t.Error("Get with an invalid config succeeded")
			}
			if err := cfg.Validate(); err == nil {
				t.Error("Validate accepted the config")
			}
		})
	}
}

func TestInvalidConfigNamesItsVariable(t *testing.T) {
	const password = "pa55-in-a-url"
	for name, tc := range map[string]struct{ env, want string }{
		"url":      {"CACHE__ADDRESS=redis://:" + password + "@redis:6379", "CACHE__ADDRESS must be host:port, not a URL"},
		"no port":  {"CACHE__ADDRESS=redis", "CACHE__ADDRESS must be host:port; e.g. redis:6379"},
		"prefix":   {"CACHE__PREFIX=a:b", `CACHE__PREFIX "a:b" must not contain ':'`},
		"negative": {"CACHE__DB=-1", "CACHE__DB must be 0 or more"},
	} {
		t.Run(name, func(t *testing.T) {
			key, value, _ := strings.Cut(tc.env, "=")
			var cfg struct{ Cache redis.Config }
			err := config.Load(&cfg, config.WithFiles(), config.WithLookup(func(k string) (string, bool) {
				return value, k == key
			}))
			if err == nil || !strings.HasPrefix(err.Error(), tc.want) || strings.Contains(err.Error(), password) {
				t.Errorf("got %v, want %s", err, tc.want)
			}
		})
	}
}

// records collects the log of an application.
type records struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (r *records) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.buf.Write(p)
}

func (r *records) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.buf.String()
}

func registered(t *testing.T, s *redis.Store) *records {
	t.Helper()
	rec := &records{}
	app := gosei.New(gosei.Config{Name: "test"}, gosei.WithLogger(slog.New(slog.NewJSONHandler(rec, nil))))
	if err := s.Init(app); err != nil {
		t.Fatal(err)
	}
	return rec
}

func TestErrorsDoNotLeakThePassword(t *testing.T) {
	const password = "s3cr3t-pa55w0rd"
	for name, addr := range map[string]string{
		"wrong password": server(t), // the test server has no password
		"no server":      "127.0.0.1:1",
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			s := newStore(t, redis.Config{Address: addr, Username: "app", Password: password, ReadTimeout: 200 * time.Millisecond})
			rec := registered(t, s)
			mustDo(t, s.Start(ctx))
			_, _, getErr := s.Get(ctx, "k")
			setErr := s.Set(ctx, "k", []byte("v"), time.Minute)
			delErr := s.Delete(ctx, "k")
			c := cache.Of[int](s, "leak", time.Minute)
			if v, err := c.GetOrLoad(ctx, "k", func(context.Context) (int, error) { return 1, nil }); err != nil || v != 1 {
				t.Fatalf("GetOrLoad = %v, %v; want the value of the source", v, err)
			}
			for _, err := range []error{getErr, setErr, delErr} {
				if err == nil {
					t.Fatal("an operation succeeded with a wrong password or without a server")
				}
				if strings.Contains(err.Error(), password) {
					t.Fatalf("an error holds the password: %v", err)
				}
			}
			log := rec.String()
			if !strings.Contains(log, "cache.unavailable") {
				t.Errorf("the log does not say the cache is unavailable:\n%s", log)
			}
			if strings.Contains(log, password) {
				t.Fatalf("the log holds the password:\n%s", log)
			}
		})
	}
}

func TestStartsWithoutTheServer(t *testing.T) {
	s := redis.New(redis.Config{Address: "127.0.0.1:1", DialTimeout: 200 * time.Millisecond})
	rec := registered(t, s)
	if err := s.Start(t.Context()); err != nil {
		t.Fatalf("Start without a server = %v; the application works without its cache", err)
	}
	if !strings.Contains(rec.String(), "cache.unavailable") {
		t.Fatalf("Start without a server logged:\n%s", rec)
	}
	mustDo(t, s.Stop(t.Context()))
}

func TestIsNotAReadinessCheck(t *testing.T) {
	var s any = redis.New(redis.Config{})
	if _, ok := s.(gosei.HealthChecker); ok {
		t.Fatal("the store is a gosei.HealthChecker: a cache that is down would take the application out of readiness")
	}
}

func TestConnectedIsLogged(t *testing.T) {
	s := newStore(t, redis.Config{})
	rec := registered(t, s)
	mustDo(t, s.Start(t.Context()))
	if !strings.Contains(rec.String(), `"msg":"cache.connected"`) {
		t.Fatalf("Start logged:\n%s", rec)
	}
}

// proxy stands between a store and the test server, to take the server
// away and bring it back, or to stall it.
type proxy struct {
	t      *testing.T
	target string
	addr   string

	mu    sync.Mutex
	ln    net.Listener
	conns []net.Conn
	stall bool
}

func newProxy(t *testing.T, target string) *proxy {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &proxy{t: t, target: target, addr: ln.Addr().String(), ln: ln}
	go p.serve(ln)
	t.Cleanup(p.down)
	return p
}

func (p *proxy) serve(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		p.mu.Lock()
		p.conns = append(p.conns, c)
		stall := p.stall
		p.mu.Unlock()
		if stall {
			go func() { _, _ = io.Copy(io.Discard, c) }()
			continue
		}
		up, err := net.Dial("tcp", p.target)
		if err != nil {
			_ = c.Close()
			continue
		}
		p.mu.Lock()
		p.conns = append(p.conns, up)
		p.mu.Unlock()
		go func() { _, _ = io.Copy(up, c); _ = up.Close() }()
		go func() { _, _ = io.Copy(c, up); _ = c.Close() }()
	}
}

// down closes the listener and every connection: the server is gone.
func (p *proxy) down() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ln != nil {
		_ = p.ln.Close()
		p.ln = nil
	}
	for _, c := range p.conns {
		_ = c.Close()
	}
	p.conns = nil
}

// up listens again on the same address: the server is back.
func (p *proxy) up() {
	ln, err := net.Listen("tcp", p.addr)
	if err != nil {
		p.t.Fatal(err)
	}
	p.mu.Lock()
	p.ln = ln
	p.mu.Unlock()
	go p.serve(ln)
}

func TestReconnectsAfterTheServerComesBack(t *testing.T) {
	p := newProxy(t, server(t))
	s := newStore(t, redis.Config{Address: p.addr, DialTimeout: 200 * time.Millisecond, ReadTimeout: 200 * time.Millisecond})
	rec := registered(t, s)
	c := cache.Of[string](s, "reconnect", time.Minute)
	load := func(context.Context) (string, error) { return "from the source", nil }

	mustGet(t, c, load)
	mustGet(t, c, load)
	if st := c.Stats(); st.Hits != 1 {
		t.Fatalf("before: %+v", st)
	}

	p.down()
	for range 20 {
		mustGet(t, c, load) // the source answers while the cache is gone
	}
	if s.Monitor().Available() {
		t.Fatal("the store counts as available with the server gone")
	}

	p.up()
	deadline := time.Now().Add(10 * time.Second)
	for c.Stats().Hits < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("the store did not use the server again within 10s: %+v\n%s", c.Stats(), rec)
		}
		mustGet(t, c, load)
		time.Sleep(50 * time.Millisecond)
	}
	log := rec.String()
	if strings.Count(log, `"msg":"cache.unavailable"`) != 1 || strings.Count(log, `"msg":"cache.available"`) != 1 {
		t.Fatalf("want one cache.unavailable and one cache.available record:\n%s", log)
	}
}

func TestServerClosingTheConnections(t *testing.T) {
	ctx := t.Context()
	s := newStore(t, redis.Config{})
	c := cache.Of[string](s, "killed", time.Minute)
	mustDo(t, c.Set(ctx, "k", "v"))
	// The server drops every client connection, as on a restart.
	if err := raw(t).ClientKillByFilter(ctx, "TYPE", "normal", "SKIPME", "yes").Err(); err != nil {
		t.Fatal(err)
	}
	v, ok, err := c.Get(ctx, "k")
	if err != nil || !ok || v != "v" {
		t.Fatalf("Get after the server closed the connections = %q, %v, %v; want the value, on a new connection", v, ok, err)
	}
}

func TestSlowServerTimesOut(t *testing.T) {
	ctx := t.Context()
	p := newProxy(t, server(t))
	p.mu.Lock()
	p.stall = true // accepts connections and never answers
	p.mu.Unlock()
	s := newStore(t, redis.Config{Address: p.addr, DialTimeout: 200 * time.Millisecond, ReadTimeout: 100 * time.Millisecond, WriteTimeout: 100 * time.Millisecond})
	c := cache.Of[string](s, "slow", time.Minute)

	start := time.Now()
	if _, _, err := s.Get(ctx, "k"); err == nil {
		t.Fatal("Get from a server that does not answer succeeded")
	}
	// One retry: two reads of 100ms, and some slack.
	if d := time.Since(start); d > time.Second {
		t.Fatalf("Get from a server that does not answer took %s; want about the read timeout", d)
	}

	start = time.Now()
	for range 10 {
		v, err := c.GetOrLoad(ctx, "k", func(context.Context) (string, error) { return "from the source", nil })
		if err != nil || v != "from the source" {
			t.Fatalf("GetOrLoad = %q, %v", v, err)
		}
	}
	// The first call waits for the timeout; the others skip the store.
	if d := time.Since(start); d > time.Second {
		t.Fatalf("10 calls of GetOrLoad over a stalled server took %s", d)
	}
}

func mustGet(t *testing.T, c *cache.Cache[string], load func(context.Context) (string, error)) {
	t.Helper()
	v, err := c.GetOrLoad(t.Context(), "k", load)
	if err != nil || v != "from the source" {
		t.Fatalf("GetOrLoad = %q, %v", v, err)
	}
}

func mustDo(t *testing.T, err error) {
	t.Helper()
	if err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

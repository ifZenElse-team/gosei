// Package redis is the cache store of a gosei application on a Redis
// server, shared by every instance of the application.
//
// It implements cache.Store, so modules cannot tell it from the in-memory
// store, except in what is shared: an entry set or deleted in one instance
// is set or deleted for all. main.go chooses it instead of cache.NewMemory:
//
//	type Config struct {
//		App   gosei.Config
//		Cache redis.Config // CACHE__ADDRESS, CACHE__PASSWORD, …
//	}
//
//	store := redis.New(cfg.Cache)
//	app.Use(db, store)
//	app.Use(segments.New(db, store))
//
// Every key starts with a prefix — CACHE__PREFIX, the application name by
// default — so that applications sharing a server do not collide:
// "shop:segments:42". The store talks to one server (or one endpoint of a
// managed service or a proxy), not to a Redis Cluster.
//
// A server that is down or slow does not fail the application: it starts
// without it, GetOrLoad of the views loads from the source, and the store
// is used again when it answers. The store is therefore not a readiness
// check (gosei.HealthChecker): taking every instance out of the load
// balancer because the cache is down would turn a slower application into
// none. The log (cache.unavailable, cache.available) and the metrics tell
// that it is down.
package redis

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"time"

	goredis "github.com/redis/go-redis/v9"
	"github.com/redis/go-redis/v9/maintnotifications"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/cache"
	"github.com/ifzenelse-team/gosei/config"
)

// Config is the configuration of the store. Embed it as the section Cache
// of the application config (CACHE__ADDRESS, …). The zero value is usable:
// it connects to localhost:6379 without a password, with the timeouts
// below.
type Config struct {
	Address  string `default:"localhost:6379" doc:"host:port of the Redis server" example:"redis:6379"`
	Username string `doc:"user name, when the server has ACL users"`
	Password string `secret:"true" doc:"password of the user (or of the server)"`
	DB       int    `default:"0" doc:"number of the Redis database"`
	TLS      bool   `default:"false" doc:"connect over TLS, checking the certificate of the server"`
	Prefix   string `doc:"prefix of every key, so that applications sharing a server do not collide; the application name (APP__NAME) when empty"`

	DialTimeout  time.Duration `default:"1s" doc:"time allowed to open a connection"`
	ReadTimeout  time.Duration `default:"500ms" doc:"time allowed for an answer; a slow cache is worse than none"`
	WriteTimeout time.Duration `default:"500ms" doc:"time allowed to send a command"`
	PoolSize     int           `default:"0" doc:"connections kept per instance; 0 is 10 per CPU"`
}

// Defaults of Config.
const (
	DefaultAddress      = "localhost:6379"
	DefaultDialTimeout  = time.Second
	DefaultReadTimeout  = 500 * time.Millisecond
	DefaultWriteTimeout = 500 * time.Millisecond
)

// Validate implements config.Validator: the shape of what is given, each
// problem naming its variable. It never quotes the address: a misplaced URL
// may hold a password.
func (c *Config) Validate() error {
	addr := c.Address
	if addr == "" {
		addr = DefaultAddress
	}
	var errs []error
	switch {
	case strings.Contains(addr, "://") || strings.Contains(addr, "@"):
		errs = append(errs, config.Invalid("Address", "must be host:port, not a URL; put the user and the password in USERNAME and PASSWORD of the section"))
	default:
		if _, _, err := net.SplitHostPort(addr); err != nil {
			errs = append(errs, config.Invalid("Address", "must be host:port"))
		}
	}
	if strings.Contains(c.Prefix, ":") {
		errs = append(errs, config.Invalid("Prefix", fmt.Sprintf("%q must not contain ':', which separates the prefix from the namespace", c.Prefix)))
	}
	if c.DB < 0 {
		errs = append(errs, config.Invalid("DB", "must be 0 or more"))
	}
	return errors.Join(errs...)
}

// check is Validate for a Config that config.Load did not load.
func (c Config) check() error {
	if err := c.Validate(); err != nil {
		return fmt.Errorf("cache/redis: %w", err)
	}
	return nil
}

// Store is the Redis store: a gosei module named "cache" that implements
// cache.Store and cache.Monitored. It is safe for concurrent use.
//
// Registered with app.Use, it logs through the application logger, takes
// the application name as its prefix when CACHE__PREFIX is empty, checks
// in Start that the server answers (logging cache.connected, or
// cache.unavailable without failing the start) and closes its connections
// in Stop. Not registered — in a test — it works the same with the prefix
// of its Config, and logs nothing.
type Store struct {
	cfg    Config
	cfgErr error
	prefix string
	client *goredis.Client
	mon    *cache.Monitor
	log    *slog.Logger
}

// New returns the store. It opens no connection: connections are opened
// when needed, and opened again after the server restarts. An invalid
// Config fails Init — the start of the application — and every operation.
func New(cfg Config) *Store {
	if cfg.Address == "" {
		cfg.Address = DefaultAddress
	}
	if cfg.DialTimeout <= 0 {
		cfg.DialTimeout = DefaultDialTimeout
	}
	if cfg.ReadTimeout <= 0 {
		cfg.ReadTimeout = DefaultReadTimeout
	}
	if cfg.WriteTimeout <= 0 {
		cfg.WriteTimeout = DefaultWriteTimeout
	}
	s := &Store{
		cfg:    cfg,
		cfgErr: cfg.check(),
		mon:    cache.NewMonitor(),
		log:    slog.New(slog.DiscardHandler),
	}
	s.setPrefix(cfg.Prefix)
	opts := &goredis.Options{
		Addr:                  cfg.Address,
		Username:              cfg.Username,
		Password:              cfg.Password,
		DB:                    cfg.DB,
		DialTimeout:           cfg.DialTimeout,
		ReadTimeout:           cfg.ReadTimeout,
		WriteTimeout:          cfg.WriteTimeout,
		PoolSize:              cfg.PoolSize,
		ContextTimeoutEnabled: true,
		// One retry on another connection: after a restart of the server
		// the first command meets a connection the server has closed.
		MaxRetries: 1,
		// One attempt to dial: while the server is away the views of the
		// store go to the source, and try it again a second later.
		DialerRetries:            1,
		DisableIdentity:          true,
		MaintNotificationsConfig: &maintnotifications.Config{Mode: maintnotifications.ModeDisabled},
	}
	if cfg.TLS {
		host, _, _ := net.SplitHostPort(cfg.Address)
		opts.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host}
	}
	s.client = goredis.NewClient(opts)
	return s
}

func (s *Store) setPrefix(p string) {
	if p == "" {
		s.prefix = ""
		return
	}
	s.prefix = p + ":"
}

// Name implements gosei.Module.
func (s *Store) Name() string { return "cache" }

// Init takes the logger of the application and, when CACHE__PREFIX is
// empty, its name as the prefix. It fails when the configuration is
// invalid.
func (s *Store) Init(app *gosei.App) error {
	if s.cfgErr != nil {
		return s.cfgErr
	}
	if s.cfg.Prefix == "" {
		name := app.Config().Name
		if strings.Contains(name, ":") {
			return fmt.Errorf("cache/redis: the application name %q contains ':' and cannot be the prefix of the keys; set CACHE__PREFIX", name)
		}
		s.setPrefix(name)
	}
	s.log = app.Logger()
	s.mon.SetLogger(s.log)
	return nil
}

// Start checks that the server answers. A server that does not is logged
// (cache.unavailable) and does not fail the start: the application works
// without its cache.
func (s *Store) Start(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, s.cfg.DialTimeout+s.cfg.ReadTimeout)
	defer cancel()
	if err := s.client.Ping(ctx).Err(); err != nil {
		s.log.WarnContext(ctx, "cache.unavailable", "address", s.cfg.Address, "error", err.Error())
		return nil
	}
	s.log.InfoContext(ctx, "cache.connected", "address", s.cfg.Address, "db", s.cfg.DB, "prefix", strings.TrimSuffix(s.prefix, ":"))
	return nil
}

// Stop closes the connections.
func (s *Store) Stop(context.Context) error {
	if err := s.client.Close(); err != nil && !errors.Is(err, goredis.ErrClosed) {
		return fmt.Errorf("cache/redis: close the connections: %w", err)
	}
	return nil
}

// Monitor implements cache.Monitored.
func (s *Store) Monitor() *cache.Monitor { return s.mon }

// Prefix returns what every key starts with, the separator included
// ("shop:"); empty when the store has no prefix.
func (s *Store) Prefix() string { return s.prefix }

// Get implements cache.Store.
func (s *Store) Get(ctx context.Context, key string) ([]byte, bool, error) {
	if s.cfgErr != nil {
		return nil, false, s.cfgErr
	}
	v, err := s.client.Get(ctx, s.prefix+key).Bytes()
	if errors.Is(err, goredis.Nil) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("cache/redis: GET: %w", err)
	}
	return v, true, nil
}

// GetMany implements cache.Store: one MGET.
func (s *Store) GetMany(ctx context.Context, keys []string) (map[string][]byte, error) {
	if s.cfgErr != nil {
		return nil, s.cfgErr
	}
	values := make(map[string][]byte, len(keys))
	if len(keys) == 0 {
		return values, nil
	}
	full := make([]string, len(keys))
	for i, k := range keys {
		full[i] = s.prefix + k
	}
	got, err := s.client.MGet(ctx, full...).Result()
	if err != nil {
		return nil, fmt.Errorf("cache/redis: MGET: %w", err)
	}
	for i, v := range got {
		if str, ok := v.(string); ok {
			values[keys[i]] = []byte(str)
		}
	}
	return values, nil
}

// Set implements cache.Store. A time to live that is not positive is
// refused: Redis would keep the value forever.
func (s *Store) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	if s.cfgErr != nil {
		return s.cfgErr
	}
	if ttl <= 0 {
		return fmt.Errorf("cache/redis: SET with a time to live of %s; every entry expires", ttl)
	}
	if ttl < time.Millisecond {
		ttl = time.Millisecond
	}
	if err := s.client.Set(ctx, s.prefix+key, value, ttl).Err(); err != nil {
		return fmt.Errorf("cache/redis: SET: %w", err)
	}
	return nil
}

// increment is INCR with the expiry set by the increment that creates the
// counter, in one step: a counter never exists without its expiry, even
// when the client goes away between the two commands.
var increment = goredis.NewScript(`
local n = redis.call('INCR', KEYS[1])
if n == 1 then
	redis.call('PEXPIRE', KEYS[1], ARGV[1])
end
return n
`)

// Increment implements cache.Store: INCR and, for a new counter, PEXPIRE,
// in one script.
func (s *Store) Increment(ctx context.Context, key string, ttl time.Duration) (int64, error) {
	if s.cfgErr != nil {
		return 0, s.cfgErr
	}
	if ttl <= 0 {
		return 0, fmt.Errorf("cache/redis: INCR with a time to live of %s; every counter expires", ttl)
	}
	ms := max(ttl.Milliseconds(), 1)
	n, err := increment.Run(ctx, s.client, []string{s.prefix + key}, ms).Int64()
	if err != nil {
		if strings.Contains(err.Error(), "not an integer") {
			return 0, fmt.Errorf("cache/redis: INCR: %w", cache.ErrNotACounter)
		}
		return 0, fmt.Errorf("cache/redis: INCR: %w", err)
	}
	return n, nil
}

// Delete implements cache.Store.
func (s *Store) Delete(ctx context.Context, keys ...string) error {
	if s.cfgErr != nil {
		return s.cfgErr
	}
	if len(keys) == 0 {
		return nil
	}
	full := make([]string, len(keys))
	for i, k := range keys {
		full[i] = s.prefix + k
	}
	if err := s.client.Del(ctx, full...).Err(); err != nil {
		return fmt.Errorf("cache/redis: DEL: %w", err)
	}
	return nil
}

package nats_test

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

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/config"
	"github.com/ifzenelse-team/gosei/events"
	"github.com/ifzenelse-team/gosei/events/eventstest"
	"github.com/ifzenelse-team/gosei/events/nats"
	"github.com/ifzenelse-team/gosei/goseitest"
	"github.com/ifzenelse-team/gosei/logger"
)

// EnvURL names the NATS server of the tests (`make nats` starts one). Without
// it, or without a server answering there, the tests are skipped.
const EnvURL = "GOSEI_TEST_NATS_URL"

// server returns the URL of the test server, or skips the test.
func server(t testing.TB) string {
	t.Helper()
	url := os.Getenv(EnvURL)
	if url == "" {
		t.Skipf("%s is not set; skipping a test that needs NATS (make nats)", EnvURL)
	}
	nc, err := natsgo.Connect(url, natsgo.Timeout(time.Second))
	if err != nil {
		t.Skipf("no NATS server answers at %s (%v); skipping a test that needs NATS (make nats)", url, err)
	}
	nc.Close()
	return url
}

// raw is a plain JetStream client of the test server.
func raw(t testing.TB) jetstream.JetStream {
	t.Helper()
	nc, err := natsgo.Connect(server(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	return js
}

// prefix returns a subject prefix of its own for one test; its stream is
// deleted when the test ends.
func prefix(t testing.TB) string {
	t.Helper()
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	p := "gosei-test-" + hex.EncodeToString(b)
	js := raw(t)
	t.Cleanup(func() { _ = js.DeleteStream(context.Background(), strings.ToUpper(strings.ReplaceAll(p, ".", "_"))) })
	return p
}

// open returns a started broker for cfg, stopped when the test ends.
func open(t testing.TB, cfg nats.Config) *nats.Broker {
	t.Helper()
	if len(cfg.NATS.URLs) == 0 {
		cfg.NATS.URLs = []string{server(t)}
	}
	if cfg.Prefix == "" {
		cfg.Prefix = prefix(t)
	}
	b := nats.New(cfg)
	if err := b.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Stop(context.Background()) })
	return b
}

func TestBroker(t *testing.T) {
	server(t)
	eventstest.RunBrokerTests(t, func(t *testing.T) eventstest.BrokerHarness {
		p := prefix(t)
		return eventstest.BrokerHarness{
			Open: func(t *testing.T) events.Broker {
				return open(t, nats.Config{BrokerConfig: events.BrokerConfig{Prefix: p}, NATS: nats.Settings{AckWait: 10 * time.Second}})
			},
			AckWait: 10 * time.Second,
		}
	})
}

// The stream and the consumer are configured as the documentation says.
func TestStreamAndConsumerConfiguration(t *testing.T) {
	p := prefix(t)
	b := open(t, nats.Config{BrokerConfig: events.BrokerConfig{Prefix: p}, NATS: nats.Settings{}})
	ctx := t.Context()
	c := events.BrokerConsumer{Group: "billing", Subject: b.Subject("orders.created")}
	if err := b.Declare(ctx, c); err != nil {
		t.Fatal(err)
	}
	js := raw(t)
	st, err := js.Stream(ctx, b.Stream())
	if err != nil {
		t.Fatal(err)
	}
	sc := st.CachedInfo().Config
	if b.Stream() != strings.ToUpper(p) || len(sc.Subjects) != 1 || sc.Subjects[0] != p+".>" || sc.Retention != jetstream.LimitsPolicy ||
		sc.MaxAge != 7*24*time.Hour || sc.Duplicates != time.Hour || sc.Storage != jetstream.FileStorage || sc.Replicas != 1 || sc.Discard != jetstream.DiscardOld {
		t.Errorf("stream %s: %+v", b.Stream(), sc)
	}
	cons, err := js.Consumer(ctx, b.Stream(), "billing__orders_created")
	if err != nil {
		t.Fatal(err)
	}
	cc := cons.CachedInfo().Config
	if cc.Durable != "billing__orders_created" || cc.FilterSubject != p+".orders.created" || cc.DeliverPolicy != jetstream.DeliverNewPolicy ||
		cc.AckPolicy != jetstream.AckExplicitPolicy || cc.AckWait != 30*time.Second || cc.MaxDeliver != -1 || cc.MaxAckPending != 1000 {
		t.Errorf("consumer: %+v", cc)
	}
	// Declare is idempotent, from another instance too.
	if err := open(t, nats.Config{BrokerConfig: events.BrokerConfig{Prefix: p}, NATS: nats.Settings{}}).Declare(ctx, c); err != nil {
		t.Errorf("Declare again: %v", err)
	}

	// The envelope travels with its content type and ID.
	id := events.NewID()
	if err := b.Publish(ctx, events.BrokerMessage{ID: id, Subject: c.Subject, Data: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	msg, err := st.GetLastMsgForSubject(ctx, c.Subject)
	if err != nil {
		t.Fatal(err)
	}
	if msg.Header.Get("Nats-Msg-Id") != id || msg.Header.Get("Content-Type") != "application/cloudevents+json" {
		t.Errorf("headers %v", msg.Header)
	}

	// Two events whose names differ only by a dot and an underscore map to
	// one consumer name: refused, not silently merged.
	err = b.Declare(ctx, events.BrokerConsumer{Group: "billing", Subject: b.Subject("orders_created")})
	if err == nil || !strings.Contains(err.Error(), "two events map to one consumer name") {
		t.Errorf("Declare of a colliding consumer: %v", err)
	}
	if err := b.Declare(ctx, events.BrokerConsumer{Group: "bill ing", Subject: c.Subject}); err == nil || !strings.Contains(err.Error(), "APP__NAME") {
		t.Errorf("a group with a space: %v", err)
	}
}

func TestProvisionedStreamAndConsumersMustExist(t *testing.T) {
	p := prefix(t)
	cfg := nats.Config{BrokerConfig: events.BrokerConfig{Prefix: p}, NATS: nats.Settings{URLs: []string{server(t)}, Provisioned: true}}
	b := nats.New(cfg)
	err := b.Start(t.Context())
	if err == nil || !strings.Contains(err.Error(), `the stream "`+strings.ToUpper(p)+`" does not exist and BROKER__NATS__PROVISIONED is set`) {
		t.Fatalf("Start without the stream: %v", err)
	}

	// An operator creates the stream; the consumer is still missing.
	ctx := t.Context()
	js := raw(t)
	if _, err := js.CreateStream(ctx, b.StreamConfig()); err != nil {
		t.Fatal(err)
	}
	b = open(t, cfg)
	c := events.BrokerConsumer{Group: "billing", Subject: b.Subject("orders.created")}
	if err := b.Declare(ctx, c); err == nil || !strings.Contains(err.Error(), `the consumer "billing__orders_created"`) {
		t.Fatalf("Declare without the consumer: %v", err)
	}
	cc, _ := b.ConsumerConfig(c)
	if _, err := js.CreateConsumer(ctx, b.Stream(), cc); err != nil {
		t.Fatal(err)
	}
	if err := b.Declare(ctx, c); err != nil {
		t.Errorf("Declare of the consumer the operator created: %v", err)
	}
}

// A stream that does not capture the prefix is refused with a clear
// message.
func TestAStreamOfOtherSubjectsIsRefused(t *testing.T) {
	p := prefix(t)
	ctx := t.Context()
	if _, err := raw(t).CreateStream(ctx, jetstream.StreamConfig{Name: strings.ToUpper(p), Subjects: []string{p + "-other.>"}}); err != nil {
		t.Fatal(err)
	}
	b := nats.New(nats.Config{BrokerConfig: events.BrokerConfig{Prefix: p}, NATS: nats.Settings{URLs: []string{server(t)}}})
	if err := b.Start(ctx); err == nil || !strings.Contains(err.Error(), "BROKER__NATS__STREAM") {
		t.Errorf("Start: %v", err)
	}
}

func TestAMessageTooLargeIsRejectedForGood(t *testing.T) {
	b := open(t, nats.Config{NATS: nats.Settings{}})
	err := b.Publish(t.Context(), events.BrokerMessage{ID: events.NewID(), Subject: b.Subject("orders.created"), Data: bytes.Repeat([]byte("x"), 2<<20)})
	if !errors.Is(err, events.ErrBrokerRejected) {
		t.Errorf("Publish of 2 MiB: %v", err)
	}
}

// logBuffer is a log, safe for concurrent use.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// A server that does not answer does not fail the start; what needs it
// fails at once, and works once the server is there.
func TestAServerThatIsDownDoesNotFailTheStart(t *testing.T) {
	px := newProxy(t, strings.TrimPrefix(server(t), "nats://"))
	px.cut()
	logs := &logBuffer{}
	b := nats.New(nats.Config{BrokerConfig: events.BrokerConfig{Prefix: prefix(t)}, NATS: nats.Settings{URLs: []string{"nats://" + px.addr()}}})
	app := gosei.New(gosei.Config{Name: "shop", ShutdownTimeout: 5 * time.Second}, gosei.WithLogger(logger.New(logger.Config{Output: logs})))
	app.Use(b)
	started := time.Now()
	goseitest.Run(t, app)
	if time.Since(started) > 10*time.Second {
		t.Errorf("the start took %s", time.Since(started))
	}
	if !strings.Contains(logs.String(), `"msg":"broker.unavailable"`) {
		t.Errorf("no broker.unavailable record:\n%s", logs.String())
	}
	ctx := t.Context()
	m := events.BrokerMessage{ID: events.NewID(), Subject: b.Subject("orders.created"), Data: []byte(`{}`)}
	before := time.Now()
	if err := b.Publish(ctx, m); err == nil {
		t.Error("Publish while the server is unreachable succeeded")
	}
	if time.Since(before) > time.Second {
		t.Errorf("Publish while disconnected took %s; it must fail at once", time.Since(before))
	}

	px.restore()
	deadline := time.Now().Add(20 * time.Second)
	for {
		err := b.Publish(ctx, m)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Publish after the server came back: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !strings.Contains(logs.String(), `"msg":"broker.connected"`) {
		t.Errorf("no broker.connected record:\n%s", logs.String())
	}
}

func TestTheConfigurationIsChecked(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  nats.Config
		want string
	}{
		{"password in the URL", nats.Config{NATS: nats.Settings{URLs: []string{"nats://app:s3cr3t-pass@nats:4222"}}}, "must not contain a user or password"},
		{"not a URL", nats.Config{NATS: nats.Settings{URLs: []string{"nats"}}}, "must be URLs"},
		{"prefix", nats.Config{BrokerConfig: events.BrokerConfig{Prefix: "Events.>"}}, "Prefix"},
		{"stream", nats.Config{NATS: nats.Settings{Stream: "my.stream"}}, "Stream"},
		{"two ways", nats.Config{NATS: nats.Settings{User: "app", Token: "t0ken"}}, "second way of authenticating"},
		{"key", nats.Config{NATS: nats.Settings{CertFile: "c.pem"}}, "go together"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := gosei.New(gosei.Config{Name: "shop"}, gosei.WithLogger(logger.Discard()), gosei.WithStdout(io.Discard))
			app.Use(nats.New(tc.cfg))
			err := app.Execute(context.Background(), []string{"help"})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Init: %v; want %q", err, tc.want)
			}
		})
	}
}

func TestErrorsAndLogsDoNotLeakThePassword(t *testing.T) {
	const password = "s3cr3t-pass"
	b := nats.New(nats.Config{NATS: nats.Settings{URLs: []string{"nats://app:" + password + "@127.0.0.1:1"}}})
	if err := b.Init(gosei.New(gosei.Config{Name: "shop"}, gosei.WithLogger(logger.Discard()))); err == nil || strings.Contains(err.Error(), password) {
		t.Errorf("the error of a URL with a password: %v", err)
	}

	logs := &logBuffer{}
	b = nats.New(nats.Config{NATS: nats.Settings{URLs: []string{"nats://127.0.0.1:1"}, User: "app", Password: password, Timeout: 200 * time.Millisecond}})
	app := gosei.New(gosei.Config{Name: "shop", ShutdownTimeout: 5 * time.Second},
		gosei.WithLogger(slog.New(slog.NewJSONHandler(logs, nil))))
	app.Use(b)
	goseitest.Run(t, app)
	err := b.Publish(t.Context(), events.BrokerMessage{ID: "1", Subject: b.Subject("orders.created"), Data: []byte("{}")})
	if err == nil || strings.Contains(err.Error(), password) {
		t.Errorf("Publish: %v", err)
	}
	if strings.Contains(logs.String(), password) {
		t.Errorf("the log holds the password:\n%s", logs.String())
	}
}

// proxy is a TCP proxy to the test server that a test can cut, as a
// network failure or a restart of the server would.
type proxy struct {
	t      testing.TB
	target string
	ln     net.Listener
	mu     sync.Mutex
	down   bool
	conns  []net.Conn
}

func newProxy(t testing.TB, target string) *proxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &proxy{t: t, target: target, ln: ln}
	t.Cleanup(func() { _ = ln.Close(); p.cut() })
	go p.serve()
	return p
}

func (p *proxy) addr() string { return p.ln.Addr().String() }

func (p *proxy) serve() {
	for {
		c, err := p.ln.Accept()
		if err != nil {
			return
		}
		p.mu.Lock()
		down := p.down
		p.mu.Unlock()
		if down {
			_ = c.Close()
			continue
		}
		s, err := net.Dial("tcp", p.target)
		if err != nil {
			_ = c.Close()
			continue
		}
		p.mu.Lock()
		p.conns = append(p.conns, c, s)
		p.mu.Unlock()
		go func() { _, _ = io.Copy(s, c); _ = s.Close() }()
		go func() { _, _ = io.Copy(c, s); _ = c.Close() }()
	}
}

// cut closes every connection and refuses new ones.
func (p *proxy) cut() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.down = true
	for _, c := range p.conns {
		_ = c.Close()
	}
	p.conns = nil
}

// restore accepts connections again.
func (p *proxy) restore() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.down = false
}

func TestAProblemNamesItsVariable(t *testing.T) {
	env := map[string]string{
		"BROKER__PREFIX":                 "Events.>",
		"BROKER__NATS__URLS":             "nats",
		"BROKER__NATS__STREAM":           "my.stream",
		"BROKER__NATS__TOKEN":            "t0ken",
		"BROKER__NATS__USER":             "app",
		"BROKER__NATS__CERT_FILE":        "c.pem",
		"BROKER__NATS__REPLICAS":         "7",
		"BROKER__NATS__MAX_AGE":          "1m",
		"BROKER__NATS__DUPLICATE_WINDOW": "1h",
	}
	var cfg struct{ Broker nats.Config }
	err := config.Load(&cfg, config.WithFiles(), config.WithLookup(func(k string) (string, bool) { v, ok := env[k]; return v, ok }))
	for _, want := range []string{
		`BROKER__PREFIX "Events.>" must be lower-case words separated by dots; e.g. prod.events`,
		"BROKER__NATS__URLS must be URLs, comma separated; e.g. nats://nats:4222",
		`BROKER__NATS__STREAM "my.stream" must be letters`,
		"BROKER__NATS__REPLICAS must be 1 to 5",
		"BROKER__NATS__KEY_FILE and CERT_FILE of the section go together",
		"BROKER__NATS__TOKEN is a second way of authenticating",
		"BROKER__NATS__DUPLICATE_WINDOW must not exceed MAX_AGE",
	} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v\ndoes not say %q", err, want)
		}
	}
}

func TestTheVariables(t *testing.T) {
	var cfg struct{ Broker nats.Config }
	env := map[string]string{
		"BROKER__PREFIX":                 "prod.events",
		"BROKER__NATS__URLS":             "nats://a:4222,nats://b:4222",
		"BROKER__NATS__PASSWORD":         "pw",
		"BROKER__NATS__PROVISIONED":      "true",
		"BROKER__NATS__ACK_WAIT":         "10s",
		"BROKER__NATS__MAX_AGE":          "72h",
		"BROKER__NATS__REPLICAS":         "3",
		"BROKER__NATS__DUPLICATE_WINDOW": "30m",
	}
	err := config.Load(&cfg, config.WithFiles(), config.WithLookup(func(k string) (string, bool) { v, ok := env[k]; return v, ok }))
	if err != nil {
		t.Fatal(err)
	}
	b := cfg.Broker
	if b.Prefix != "prod.events" || len(b.NATS.URLs) != 2 || b.NATS.Password != "pw" || !b.NATS.Provisioned || b.NATS.AckWait != 10*time.Second ||
		b.NATS.MaxAge != 72*time.Hour || b.NATS.Replicas != 3 || b.NATS.DuplicateWindow != 30*time.Minute {
		t.Errorf("loaded %+v", b)
	}
	if s := nats.New(b).Stream(); s != "PROD_EVENTS" {
		t.Errorf("stream %q", s)
	}
	vars, err := config.Describe(&cfg, config.WithFiles(), config.WithLookup(func(string) (string, bool) { return "", false }))
	if err != nil {
		t.Fatal(err)
	}
	secret := map[string]bool{}
	for _, v := range vars {
		secret[v.Name] = v.Secret
	}
	for _, name := range []string{"BROKER__PREFIX", "BROKER__NATS__URLS", "BROKER__NATS__USER", "BROKER__NATS__CREDS_FILE", "BROKER__NATS__STREAM", "BROKER__NATS__TIMEOUT"} {
		if _, ok := secret[name]; !ok {
			t.Errorf("no variable %s", name)
		}
	}
	if !secret["BROKER__NATS__PASSWORD"] || !secret["BROKER__NATS__TOKEN"] {
		t.Error("the password and the token are not secret")
	}
}

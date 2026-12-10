// Package nats is the broker of events on NATS JetStream: an events.Broker
// and a gosei module, through which the outbox of the data module relays
// the public events of an application and receives those of other
// services.
//
//	type Config struct {
//		App    gosei.Config
//		Events outbox.Config
//		Broker nats.Config // BROKER__PREFIX, BROKER__NATS__URLS, …
//	}
//
//	broker := nats.New(cfg.Broker)
//	app.Use(db, broker)
//	box := outbox.New(db, cfg.Events, outbox.WithBroker(broker, orders.Created{}))
//	app.Use(orders.New(db, box), billing.New(db))
//	app.Use(box)
//
// The events of every application live in one stream, EVENTS by default,
// capturing "<prefix>.>"; an event is published to "<prefix>.<event name>"
// with its ID as Nats-Msg-Id, so that the stream drops a copy published
// within the duplicate window. Every application consumes the subject of
// each event it subscribes to through a durable pull consumer
// "<application>__<event>", shared by its instances. By default the module
// creates the stream when it does not exist and creates or updates its
// consumers, unless BROKER__NATS__PROVISIONED says an operator does; see
// Settings for what it applies.
//
// A server that is down or unreachable does not fail the application: it
// starts without it, reconnects in the background, and the outbox keeps
// the events until it is back. The module is therefore not a readiness
// check; the log tells when the connection is lost and back
// (broker.disconnected, broker.connected), and "events status" what waits.
package nats

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/config"
	"github.com/ifzenelse-team/gosei/events"
)

// Config is the configuration of the broker. Embed it as the section
// Broker of the application config. The generic part, BROKER__PREFIX, is
// what another broker's adapter reads too; the settings of NATS are under
// BROKER__NATS__. The zero value is usable: it connects to
// nats://localhost:4222 with the defaults of Settings.
type Config struct {
	events.BrokerConfig
	NATS Settings
}

// Settings are the settings of the NATS connection, the stream and the
// consumers (BROKER__NATS__…).
//
// The stream it creates when it is missing (unless Provisioned):
// name Stream, subjects "<prefix>.>", limits retention with MaxAge, file
// storage, Replicas, duplicate window DuplicateWindow, discard old. An
// existing stream is used as it is — every application of an environment
// shares it, and an operator may have tuned it — as long as it captures
// "<prefix>.>".
//
// The consumers it creates or updates: durable "<application>__<event>"
// (dots of the event name as "_"), filter subject "<prefix>.<event>",
// deliver policy new (a consumer created now gets the events published from
// now on), explicit acknowledgement, AckWait, no limit of deliveries (the
// application stores what it receives and acknowledges it; it only fails
// to while its database is down), at most 1000 messages unacknowledged.
type Settings struct {
	URLs      []string `env:"URLS" default:"nats://localhost:4222" doc:"servers of the cluster, comma separated; no user or password in them" example:"nats://nats:4222"`
	User      string   `doc:"user name, with PASSWORD"`
	Password  string   `secret:"true" doc:"password of USER"`
	Token     string   `secret:"true" doc:"authentication token, instead of USER and PASSWORD"`
	CredsFile string   `doc:"path of a .creds file (JWT and NKey seed), instead of USER and PASSWORD"`
	TLS       bool     `default:"false" doc:"connect over TLS, checking the certificate of the server"`
	CAFile    string   `doc:"CA certificates (PEM) of the servers, when not in the system pool"`
	CertFile  string   `doc:"client certificate (PEM), for servers that require one; with KEY_FILE"`
	KeyFile   string   `doc:"key of CERT_FILE (PEM)"`

	Provisioned     bool          `default:"false" doc:"an operator creates the stream and the consumers: check that they exist instead of creating them"`
	Stream          string        `doc:"name of the stream; the prefix in upper case, dots as underscores (EVENTS), when empty"`
	Replicas        int           `default:"1" doc:"replicas of the stream it creates; 3 in a production cluster"`
	MaxAge          time.Duration `default:"168h" doc:"how long the stream it creates keeps an event"`
	DuplicateWindow time.Duration `default:"1h" doc:"window in which the stream it creates drops an event published again with the same ID"`
	AckWait         time.Duration `default:"30s" doc:"time a received message waits for its acknowledgement before it is delivered again"`
	Timeout         time.Duration `default:"5s" doc:"time allowed to connect and for one request to the server"`
}

// Defaults of Settings.
const (
	DefaultURL             = "nats://localhost:4222"
	DefaultReplicas        = 1
	DefaultMaxAge          = 7 * 24 * time.Hour
	DefaultDuplicateWindow = time.Hour
	DefaultAckWait         = 30 * time.Second
	DefaultTimeout         = 5 * time.Second
)

var validStream = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// Validate implements config.Validator: the shape of what is given, each
// problem naming its variable. It never quotes a URL: a misplaced one may
// hold a password.
func (s *Settings) Validate() error {
	var errs []error
	for _, raw := range s.URLs {
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			errs = append(errs, config.Invalid("URLs", "must be URLs, comma separated"))
			continue
		}
		if u.User != nil {
			errs = append(errs, config.Invalid("URLs", "must not contain a user or password; put them in USER and PASSWORD of the section"))
		}
	}
	if s.Stream != "" && !validStream.MatchString(s.Stream) {
		errs = append(errs, config.Invalid("Stream", fmt.Sprintf("%q must be letters, digits, - and _", s.Stream)))
	}
	if s.Replicas < 0 || s.Replicas > 5 {
		errs = append(errs, config.Invalid("Replicas", "must be 1 to 5"))
	}
	if (s.CertFile == "") != (s.KeyFile == "") {
		errs = append(errs, config.Invalid("KeyFile", "and CERT_FILE of the section go together"))
	}
	if s.Token != "" && (s.User != "" || s.CredsFile != "") || s.User != "" && s.CredsFile != "" {
		second := "CredsFile"
		if s.Token != "" {
			second = "Token"
		}
		errs = append(errs, config.Invalid(second, "is a second way of authenticating; give one: USER and PASSWORD, TOKEN or CREDS_FILE of the section"))
	}
	if s.DuplicateWindow > 0 && s.MaxAge > 0 && s.DuplicateWindow > s.MaxAge {
		errs = append(errs, config.Invalid("DuplicateWindow", "must not exceed MAX_AGE of the section"))
	}
	return errors.Join(errs...)
}

func (s Settings) withDefaults() Settings {
	if len(s.URLs) == 0 {
		s.URLs = []string{DefaultURL}
	}
	if s.Replicas <= 0 {
		s.Replicas = DefaultReplicas
	}
	if s.MaxAge <= 0 {
		s.MaxAge = DefaultMaxAge
	}
	if s.DuplicateWindow <= 0 {
		s.DuplicateWindow = min(DefaultDuplicateWindow, s.MaxAge)
	}
	if s.AckWait <= 0 {
		s.AckWait = DefaultAckWait
	}
	if s.Timeout <= 0 {
		s.Timeout = DefaultTimeout
	}
	return s
}

// Broker is the NATS JetStream broker: a gosei module named "broker" that
// implements events.Broker. It is safe for concurrent use.
//
// Registered with app.Use, it connects in Start — without failing when the
// server does not answer — logs through the application logger and closes
// the connection in Stop. Register it before the outbox.
type Broker struct {
	cfg      Config
	cfgErr   error
	stream   string
	log      *slog.Logger
	app      string
	manage   bool
	consumer sync.Map // consumer names declared on this connection

	mu       sync.Mutex
	nc       *natsgo.Conn
	js       jetstream.JetStream
	streamOK bool
}

var (
	_ events.Broker = (*Broker)(nil)
	_ gosei.Starter = (*Broker)(nil)
	_ gosei.Stopper = (*Broker)(nil)
)

// New returns the broker. It does not connect: Start does. An invalid
// Config fails Init — the start of the application.
func New(cfg Config) *Broker {
	var cfgErr error
	if err := errors.Join(cfg.Validate(), cfg.NATS.Validate()); err != nil {
		cfgErr = fmt.Errorf("events/nats: %w", err)
	}
	cfg.NATS = cfg.NATS.withDefaults()
	b := &Broker{cfg: cfg, cfgErr: cfgErr, log: slog.New(slog.DiscardHandler), app: "gosei", manage: !cfg.NATS.Provisioned}
	b.stream = cfg.NATS.Stream
	if b.stream == "" {
		b.stream = strings.ToUpper(strings.ReplaceAll(cfg.SubjectPrefix(), ".", "_"))
	}
	return b
}

// Name implements gosei.Module.
func (b *Broker) Name() string { return "broker" }

// Init takes the logger and the name of the application, the name of the
// connection. It fails when the configuration is invalid.
func (b *Broker) Init(app *gosei.App) error {
	if b.cfgErr != nil {
		return b.cfgErr
	}
	b.log = app.Logger()
	if name := app.Config().Name; name != "" {
		b.app = name
	}
	return nil
}

// Stream returns the name of the stream of the events.
func (b *Broker) Stream() string { return b.stream }

// Start connects. A server that does not answer is logged
// (broker.unavailable) and does not fail the start: the connection is
// retried in the background. A server that answers but lacks the stream
// while BROKER__NATS__PROVISIONED is set, or refuses to create it, fails
// the start.
func (b *Broker) Start(ctx context.Context) error {
	if b.cfgErr != nil {
		return b.cfgErr
	}
	s := b.cfg.NATS
	opts := []natsgo.Option{
		natsgo.Name(b.app),
		natsgo.Timeout(s.Timeout),
		natsgo.RetryOnFailedConnect(true),
		natsgo.MaxReconnects(-1),
		natsgo.ReconnectWait(time.Second),
		// Nothing is buffered while disconnected: a publication fails at
		// once, and the outbox keeps the event.
		natsgo.ReconnectBufSize(-1),
		natsgo.ConnectHandler(func(nc *natsgo.Conn) {
			b.log.Info("broker.connected", "server", nc.ConnectedUrlRedacted())
		}),
		natsgo.ReconnectHandler(func(nc *natsgo.Conn) {
			b.log.Info("broker.connected", "server", nc.ConnectedUrlRedacted())
		}),
		natsgo.DisconnectErrHandler(func(nc *natsgo.Conn, err error) {
			attrs := []any{"server", nc.ConnectedUrlRedacted()}
			if err != nil {
				attrs = append(attrs, "err", err.Error())
			}
			b.log.Warn("broker.disconnected", attrs...)
		}),
	}
	switch {
	case s.User != "":
		opts = append(opts, natsgo.UserInfo(s.User, s.Password))
	case s.Token != "":
		opts = append(opts, natsgo.Token(s.Token))
	case s.CredsFile != "":
		opts = append(opts, natsgo.UserCredentials(s.CredsFile))
	}
	if s.TLS {
		opts = append(opts, natsgo.Secure(&tls.Config{MinVersion: tls.VersionTLS12}))
	}
	if s.CAFile != "" {
		opts = append(opts, natsgo.RootCAs(s.CAFile))
	}
	if s.CertFile != "" {
		opts = append(opts, natsgo.ClientCert(s.CertFile, s.KeyFile))
	}
	nc, err := natsgo.Connect(strings.Join(s.URLs, ","), opts...)
	if err != nil {
		return fmt.Errorf("events/nats: connect: %w", err)
	}
	js, err := jetstream.New(nc)
	if err != nil {
		nc.Close()
		return fmt.Errorf("events/nats: JetStream: %w", err)
	}
	b.mu.Lock()
	b.nc, b.js, b.streamOK = nc, js, false
	b.mu.Unlock()

	if !nc.IsConnected() {
		b.log.WarnContext(ctx, "broker.unavailable", "servers", len(s.URLs), "err", "no server answers; retrying in the background")
		return nil
	}
	sctx, cancel := context.WithTimeout(ctx, s.Timeout)
	defer cancel()
	if err := b.ensureStream(sctx); err != nil {
		if errors.Is(err, errNotConnected) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, natsgo.ErrTimeout) {
			b.log.WarnContext(ctx, "broker.unavailable", "err", err.Error())
			return nil
		}
		nc.Close()
		return err
	}
	return nil
}

// Stop closes the connection.
func (b *Broker) Stop(context.Context) error {
	b.mu.Lock()
	nc := b.nc
	b.nc, b.js = nil, nil
	b.mu.Unlock()
	if nc != nil {
		nc.Close()
	}
	return nil
}

var errNotConnected = errors.New("events/nats: not connected to a server")

// conn returns the JetStream context while connected.
func (b *Broker) conn() (jetstream.JetStream, error) {
	if b.cfgErr != nil {
		return nil, b.cfgErr
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.nc == nil {
		return nil, errors.New("events/nats: the broker is not started; register it with app.Use before the outbox")
	}
	if !b.nc.IsConnected() {
		return nil, errNotConnected
	}
	return b.js, nil
}

// StreamConfig returns the configuration of the stream the broker creates
// when it is missing.
func (b *Broker) StreamConfig() jetstream.StreamConfig {
	s := b.cfg.NATS
	return jetstream.StreamConfig{
		Name:        b.stream,
		Description: "Events of gosei applications: <prefix>.<event name>, CloudEvents JSON",
		Subjects:    []string{b.cfg.SubjectPrefix() + ".>"},
		Retention:   jetstream.LimitsPolicy,
		MaxAge:      s.MaxAge,
		Storage:     jetstream.FileStorage,
		Replicas:    s.Replicas,
		Duplicates:  s.DuplicateWindow,
		Discard:     jetstream.DiscardOld,
	}
}

// ensureStream makes sure the stream exists and captures the subjects of
// the prefix, once per connection.
func (b *Broker) ensureStream(ctx context.Context) error {
	b.mu.Lock()
	ok := b.streamOK
	b.mu.Unlock()
	if ok {
		return nil
	}
	js, err := b.conn()
	if err != nil {
		return err
	}
	want := b.cfg.SubjectPrefix() + ".>"
	st, err := js.Stream(ctx, b.stream)
	switch {
	case errors.Is(err, jetstream.ErrStreamNotFound) && !b.manage:
		return fmt.Errorf("events/nats: the stream %q does not exist and BROKER__NATS__PROVISIONED is set; create it with the subjects %q, or unset PROVISIONED", b.stream, want)
	case errors.Is(err, jetstream.ErrStreamNotFound):
		_, err = js.CreateStream(ctx, b.StreamConfig())
		if err != nil && !errors.Is(err, jetstream.ErrStreamNameAlreadyInUse) {
			return fmt.Errorf("events/nats: create the stream %q: %w; if the account may not, have it created with the subjects %q and set BROKER__NATS__PROVISIONED=true", b.stream, err, want)
		}
		if err == nil {
			b.log.InfoContext(ctx, "broker.stream.created", "stream", b.stream, "subjects", want)
		}
	case err != nil:
		return fmt.Errorf("events/nats: look up the stream %q: %w", b.stream, err)
	default:
		if subjects := st.CachedInfo().Config.Subjects; !slices.Contains(subjects, want) && !slices.Contains(subjects, ">") {
			return fmt.Errorf("events/nats: the stream %q captures %q, not %q; give the events of this prefix a stream of their own (BROKER__NATS__STREAM)", b.stream, subjects, want)
		}
	}
	b.mu.Lock()
	b.streamOK = true
	b.mu.Unlock()
	return nil
}

// Subject implements events.Broker.
func (b *Broker) Subject(event string) string { return b.cfg.Subject(event) }

// JetStream error codes the broker recognises.
const errCodeMessageTooLarge = 10054

// Publish implements events.Broker: it publishes m.Data to m.Subject with
// m.ID as Nats-Msg-Id and waits for the acknowledgement of the stream. A
// message larger than the server or the stream accepts is rejected for
// good (events.ErrBrokerRejected).
func (b *Broker) Publish(ctx context.Context, m events.BrokerMessage) error {
	if err := b.ensureStream(ctx); err != nil {
		return err
	}
	js, err := b.conn()
	if err != nil {
		return err
	}
	msg := natsgo.NewMsg(m.Subject)
	msg.Data = m.Data
	msg.Header.Set("Content-Type", events.EnvelopeContentType)
	var opts []jetstream.PublishOpt
	if m.ID != "" {
		opts = append(opts, jetstream.WithMsgID(m.ID))
	}
	opts = append(opts, jetstream.WithExpectStream(b.stream))
	if _, err := js.PublishMsg(ctx, msg, opts...); err != nil {
		var apiErr *jetstream.APIError
		if errors.Is(err, natsgo.ErrMaxPayload) || errors.As(err, &apiErr) && apiErr.ErrorCode == errCodeMessageTooLarge {
			return fmt.Errorf("events/nats: publish to %s: %w: %w", m.Subject, err, events.ErrBrokerRejected)
		}
		if errors.Is(err, jetstream.ErrNoStreamResponse) {
			b.mu.Lock()
			b.streamOK = false // deleted under us: create it again
			b.mu.Unlock()
		}
		return fmt.Errorf("events/nats: publish to %s: %w", m.Subject, err)
	}
	return nil
}

var validGroup = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// consumerName returns the name of the durable consumer of c.
func (b *Broker) consumerName(c events.BrokerConsumer) (string, error) {
	if !validGroup.MatchString(c.Group) {
		return "", fmt.Errorf("events/nats: the consumer group %q (the application name, APP__NAME) must be letters, digits, - and _", c.Group)
	}
	event, ok := strings.CutPrefix(c.Subject, b.cfg.SubjectPrefix()+".")
	if !ok || event == "" {
		return "", fmt.Errorf("events/nats: the subject %q is not under the prefix %q", c.Subject, b.cfg.SubjectPrefix())
	}
	return c.Group + "__" + strings.ReplaceAll(event, ".", "_"), nil
}

// ConsumerConfig returns the configuration of the durable consumer the
// broker creates or updates for c.
func (b *Broker) ConsumerConfig(c events.BrokerConsumer) (jetstream.ConsumerConfig, error) {
	name, err := b.consumerName(c)
	if err != nil {
		return jetstream.ConsumerConfig{}, err
	}
	return jetstream.ConsumerConfig{
		Durable:       name,
		Description:   "gosei: " + c.Group + " receives " + c.Subject,
		FilterSubject: c.Subject,
		DeliverPolicy: jetstream.DeliverNewPolicy,
		AckPolicy:     jetstream.AckExplicitPolicy,
		AckWait:       b.cfg.NATS.AckWait,
		MaxDeliver:    -1,
		MaxAckPending: 1000,
	}, nil
}

// Declare implements events.Broker: it creates or updates the durable
// consumer of c — or, with BROKER__NATS__PROVISIONED, checks that it
// exists.
func (b *Broker) Declare(ctx context.Context, c events.BrokerConsumer) error {
	_, err := b.declare(ctx, c)
	return err
}

func (b *Broker) declare(ctx context.Context, c events.BrokerConsumer) (jetstream.Consumer, error) {
	cc, err := b.ConsumerConfig(c)
	if err != nil {
		return nil, err
	}
	if err := b.ensureStream(ctx); err != nil {
		return nil, err
	}
	js, err := b.conn()
	if err != nil {
		return nil, err
	}
	existing, err := js.Consumer(ctx, b.stream, cc.Durable)
	switch {
	case err == nil:
		if got := existing.CachedInfo().Config.FilterSubject; got != c.Subject {
			return nil, fmt.Errorf("events/nats: the consumer %q of the stream %q receives %q, not %q; two events map to one consumer name — rename one of them",
				cc.Durable, b.stream, got, c.Subject)
		}
		if !b.manage {
			return existing, nil
		}
		if _, done := b.consumer.Load(cc.Durable); done {
			return existing, nil
		}
	case !errors.Is(err, jetstream.ErrConsumerNotFound):
		return nil, fmt.Errorf("events/nats: look up the consumer %q: %w", cc.Durable, err)
	case !b.manage:
		return nil, fmt.Errorf("events/nats: the consumer %q of the stream %q does not exist and BROKER__NATS__PROVISIONED is set; create it (see the guide, docs/broker.md) or unset PROVISIONED",
			cc.Durable, b.stream)
	}
	cons, err := js.CreateOrUpdateConsumer(ctx, b.stream, cc)
	if err != nil {
		return nil, fmt.Errorf("events/nats: create or update the consumer %q: %w; if the account may not, have it created and set BROKER__NATS__PROVISIONED=true", cc.Durable, err)
	}
	b.consumer.Store(cc.Durable, true)
	return cons, nil
}

// fetchWait is how long one pull request waits for messages.
const fetchWait = 5 * time.Second

// Consume implements events.Broker. It pulls up to ten messages at a time
// and handles them one after the other: a handler that returns nil
// acknowledges its message (and waits for the server to confirm it), one
// that fails has it delivered again after c.RetryDelay. When ctx ends, the
// message in hand is finished and the others of the batch are handed back
// at once (a negative acknowledgement without delay), so that another
// instance gets them; a message whose handler is still running when the
// process dies is delivered again after AckWait.
func (b *Broker) Consume(ctx context.Context, c events.BrokerConsumer, handle func(context.Context, events.BrokerMessage) error) error {
	cons, err := b.declare(ctx, c)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	for ctx.Err() == nil {
		if _, err := b.conn(); err != nil {
			return err
		}
		fctx, cancel := context.WithTimeout(ctx, fetchWait)
		batch, err := cons.Fetch(10, jetstream.FetchContext(fctx))
		if err != nil {
			cancel()
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("events/nats: fetch from %q: %w", c.Subject, err)
		}
		// The message in hand is finished when ctx ends (see
		// events.Broker); the ones after it are handed back.
		hctx := context.WithoutCancel(ctx)
		for msg := range batch.Messages() {
			if ctx.Err() != nil {
				_ = msg.Nak()
				continue
			}
			m := events.BrokerMessage{ID: msg.Headers().Get(jetstream.MsgIDHeader), Subject: msg.Subject(), Data: msg.Data()}
			if err := handle(hctx, m); err != nil {
				_ = msg.NakWithDelay(c.RetryDelay)
				continue
			}
			actx, acancel := context.WithTimeout(hctx, b.cfg.NATS.Timeout)
			// A lost acknowledgement only means a redelivery, which the
			// receiver recognises by the event ID.
			_ = msg.DoubleAck(actx)
			acancel()
		}
		cancel()
		if err := batch.Error(); err != nil && ctx.Err() == nil &&
			!errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, natsgo.ErrTimeout) {
			return fmt.Errorf("events/nats: fetch from %q: %w", c.Subject, err)
		}
	}
	return nil
}

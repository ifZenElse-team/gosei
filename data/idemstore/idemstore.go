// Package idemstore keeps the answers of the operations declared
// web.Idempotent in PostgreSQL, so that the effect a repeated request asks
// for is applied once, across crashes and instances.
//
//	db := data.New(cfg.Database, data.WithMigrations(migrations.Files()))
//	app.Use(db, idemstore.New(db))
//
// It is an idempotency.Store, which the HTTP server finds among the
// modules. It holds no connection while a handler runs, so that a handler
// may wait for another service:
//
//   - before the handler, one statement claims the key: a row without an
//     answer, leased to this run. The run renews its lease; the claim of an
//     instance that died is free a minute later.
//   - What the handler writes marks the claim as applied in its own
//     transaction: every db.Tx (and orm.Tx of gormdb), and every statement
//     run through db.Conn outside one, which gets a transaction for it. A
//     run whose claim was taken over cannot commit: the mark fails, and the
//     transaction with it.
//   - After the handler, one statement records the answer, or gives the
//     key back when nothing was committed and there is nothing to keep.
//
// So a crash leaves one of three states: nothing committed, and a repeat
// runs; the effect committed with its answer, which a repeat gets; or — in
// the moment between the two — the effect committed without its answer: a
// repeat is refused with idempotency.ErrAnswerLost and never runs. A
// handler that commits its effect in several transactions may be cut
// between them: write it in one. What it writes with db.Pool(), or a query
// of GORM's Raw outside orm.Tx, is not seen.
//
// It owns its table, gosei_idempotency, through its own migrations; an
// answer is deleted some time after its TTL, when later ones are recorded.
package idemstore

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/idempotency"
)

// Store is the module.
type Store struct {
	db  *data.DB
	log *slog.Logger
	// renewals ticks when a run renews its lease; stop ends the ticks.
	renewals func() (tick <-chan time.Time, stop func())
}

var (
	_ idempotency.Store = (*Store)(nil)
	_ data.Migrator     = (*Store)(nil)
	_ gosei.Initializer = (*Store)(nil)
)

const (
	// lease is how long a claim holds its key without being renewed: how
	// long the key of an instance that died stays in use.
	lease = time.Minute
	// writeTimeout bounds each statement about a claim once it is taken,
	// the wait for a connection included.
	writeTimeout = 10 * time.Second
)

// New creates the store on db.
func New(db *data.DB) *Store {
	return &Store{db: db, log: slog.New(slog.DiscardHandler), renewals: func() (<-chan time.Time, func()) {
		t := time.NewTicker(lease / 3)
		return t.C, t.Stop
	}}
}

// Name implements gosei.Module.
func (s *Store) Name() string { return "idempotency" }

// Init takes the application logger.
func (s *Store) Init(app *gosei.App) error {
	s.log = app.Logger()
	return nil
}

//go:embed migrations/*.sql
var migrations embed.FS

// Migrations implements data.Migrator: the table of the answers.
func (s *Store) Migrations() fs.FS {
	sub, err := fs.Sub(migrations, "migrations")
	if err != nil {
		panic(err) // the directory is embedded above
	}
	return sub
}

const (
	// claimKey takes a key nobody has: no row, a claim whose lease passed
	// with nothing committed, or an answer past its TTL. The lock is the one
	// an instance of v0.9 holds while its handler runs.
	claimKey = `INSERT INTO gosei_idempotency AS i (key, fingerprint, owner, leased_until, expires_at)
		SELECT $1::text, $2::text, $3::text, now() + $4 * interval '1 millisecond', now() + $5 * interval '1 millisecond'
		WHERE pg_try_advisory_xact_lock(('x' || left(encode(sha256(convert_to($1::text, 'UTF8')), 'hex'), 16))::bit(64)::bigint)
		ON CONFLICT (key) DO UPDATE SET fingerprint = excluded.fingerprint, status = NULL, header = NULL, body = NULL,
			owner = excluded.owner, leased_until = excluded.leased_until, applied_at = NULL,
			created_at = now(), expires_at = excluded.expires_at
		WHERE (i.leased_until IS NULL OR i.leased_until <= now())
			AND (i.expires_at <= now() OR i.status IS NULL AND i.applied_at IS NULL)`

	readKey = `SELECT fingerprint, status, header, body, status IS NULL AND applied_at IS NOT NULL AND leased_until <= now()
		FROM gosei_idempotency WHERE key = $1`

	renewClaim = `UPDATE gosei_idempotency SET leased_until = now() + $3 * interval '1 millisecond' WHERE key = $1 AND owner = $2`

	// markApplied, in a transaction of the handler that wrote something,
	// records that it did. It divides by zero when the claim is no longer
	// this run's, so that it fails through any transaction the data module
	// can execute in.
	markApplied = `WITH run AS MATERIALIZED (SELECT pg_current_xact_id_if_assigned() IS NOT NULL AS wrote),
		mark AS (UPDATE gosei_idempotency SET applied_at = now() FROM run WHERE key = $1 AND owner = $2 AND run.wrote RETURNING 1)
		SELECT 1 / CASE WHEN wrote THEN (SELECT count(*) FROM mark)::int ELSE 1 END FROM run`

	// freeKey gives back a key under which nothing was committed.
	freeKey = `DELETE FROM gosei_idempotency WHERE key = $1 AND owner = $2 AND applied_at IS NULL`

	recordAnswer = `UPDATE gosei_idempotency SET status = $3, header = $4, body = $5, owner = NULL, leased_until = NULL,
			expires_at = now() + $6 * interval '1 millisecond'
		WHERE key = $1 AND owner = $2`

	// endLease lets a repeat of a request that committed and has no answer
	// be told so at once.
	endLease = `UPDATE gosei_idempotency SET leased_until = now() WHERE key = $1 AND owner = $2`

	// deleteOld deletes a few rows past their TTL with every new answer, so
	// that the table holds about the answers within it.
	deleteOld = `DELETE FROM gosei_idempotency WHERE key IN (
		SELECT key FROM gosei_idempotency WHERE expires_at <= now() AND (leased_until IS NULL OR leased_until <= now())
		LIMIT 10 FOR UPDATE SKIP LOCKED)`

	divisionByZero = "22012"
)

// errTakenOver is why a transaction of a run does not commit once its
// claim is another's.
var errTakenOver = errors.New("idemstore: the request outlived the lease of its Idempotency-Key, which a repeat has taken over; this transaction is rolled back")

// Once implements idempotency.Store: it claims the key, runs fn without
// holding a connection, and records its answer (see the package). An
// answer fn does not keep is recorded all the same when something fn wrote
// is committed: a repeat must not write it again.
//
// An answer that cannot be recorded is still returned, since what it tells
// of is committed, and the failure is logged
// (idempotency.answer.not_recorded).
func (s *Store) Once(ctx context.Context, r idempotency.Request, fn func(ctx context.Context) (idempotency.Response, bool)) (idempotency.Response, bool, error) {
	c := &claim{s: s, key: r.Key, owner: rand.Text()}
	tag, err := s.db.Pool().Exec(ctx, claimKey, c.key, r.Fingerprint, c.owner, lease.Milliseconds(), r.TTL.Milliseconds())
	if err != nil {
		return idempotency.Response{}, false, fmt.Errorf("idemstore: claim a key: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return s.read(ctx, r)
	}

	stopRenewing := c.renewing(ctx)
	returned := false
	// What the handler left running writes on its own account from now on.
	end := func() { c.ended.Store(true); stopRenewing() }
	defer func() {
		if !returned { // fn panicked
			end()
			c.giveBack(ctx)
		}
	}()
	res, keep := fn(s.db.WithBeforeCommit(ctx, c.mark))
	returned = true
	end()

	if !keep && c.free(ctx) {
		return res, false, nil
	}
	c.record(ctx, res, r.TTL)
	return res, false, nil
}

// read answers for a key that is not free.
func (s *Store) read(ctx context.Context, r idempotency.Request) (idempotency.Response, bool, error) {
	var (
		fingerprint string
		status      *int
		header      []byte
		lost        bool
		out         idempotency.Response
	)
	err := s.db.Pool().QueryRow(ctx, readKey, r.Key).Scan(&fingerprint, &status, &header, &out.Body, &lost)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		// Being claimed, or given back, at this moment.
		return idempotency.Response{}, false, idempotency.ErrInProgress
	case err != nil:
		return idempotency.Response{}, false, fmt.Errorf("idemstore: read a key: %w", err)
	case status == nil && !lost:
		return idempotency.Response{}, false, idempotency.ErrInProgress
	case fingerprint != r.Fingerprint:
		return idempotency.Response{}, false, idempotency.ErrMismatch
	case lost:
		return idempotency.Response{}, false, idempotency.ErrAnswerLost
	}
	out.Status = *status
	if err := json.Unmarshal(header, &out.Header); err != nil {
		return idempotency.Response{}, false, fmt.Errorf("idemstore: read a key: %w", err)
	}
	return out, true, nil
}

// claim is the claim of one run on a key.
type claim struct {
	s     *Store
	key   string
	owner string
	ended atomic.Bool // the handler returned
}

// mark runs in every transaction of the handler, before its commit.
func (c *claim) mark(ctx context.Context) error {
	if c.ended.Load() {
		return nil
	}
	exec, ok := c.s.db.TxExecutor(ctx)
	if !ok {
		return errors.New("idemstore: a commit without its transaction")
	}
	err := exec(ctx, markApplied, c.key, c.owner)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == divisionByZero {
		return errTakenOver
	}
	if err != nil {
		return fmt.Errorf("idemstore: mark a key: %w", err)
	}
	return nil
}

// renewing renews the lease until the function it returns is called, which
// waits for the renewal under way.
func (c *claim) renewing(ctx context.Context) (stop func()) {
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	tick, stopTicks := c.s.renewals()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer stopTicks()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick:
				if _, err := c.exec(ctx, renewClaim, lease.Milliseconds()); err != nil && ctx.Err() == nil {
					c.s.log.WarnContext(ctx, "idempotency.lease.not_renewed", "err", err)
				}
			}
		}
	}()
	return func() { cancel(); <-done }
}

// free gives the key back when nothing was committed under it. It reports
// false when something was, or when it could not find out.
func (c *claim) free(ctx context.Context) bool {
	tag, err := c.exec(context.WithoutCancel(ctx), freeKey)
	if err != nil {
		c.s.log.WarnContext(ctx, "idempotency.key.not_freed", "err", err)
	}
	return err == nil && tag.RowsAffected() == 1
}

// record keeps the answer.
func (c *claim) record(ctx context.Context, res idempotency.Response, ttl time.Duration) {
	// Even when the client went away: the effect is committed.
	ctx = context.WithoutCancel(ctx)
	if res.Header == nil {
		res.Header = http.Header{}
	}
	if res.Body == nil {
		res.Body = []byte{}
	}
	header, err := json.Marshal(res.Header)
	if err == nil {
		_, err = c.exec(ctx, recordAnswer, res.Status, header, res.Body, ttl.Milliseconds())
	}
	if err != nil {
		c.s.log.ErrorContext(ctx, "idempotency.answer.not_recorded", "status", res.Status, "err", err)
		return
	}
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	if _, err := c.s.db.Pool().Exec(ctx, deleteOld); err != nil {
		c.s.log.WarnContext(ctx, "idempotency.cleanup.failed", "err", err)
	}
}

// giveBack ends the claim of a handler that has no answer.
func (c *claim) giveBack(ctx context.Context) {
	if c.free(ctx) {
		return
	}
	if _, err := c.exec(context.WithoutCancel(ctx), endLease); err != nil {
		c.s.log.WarnContext(ctx, "idempotency.key.not_freed", "err", err)
	}
}

// exec runs a statement about the claim on a connection of its own.
func (c *claim) exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	return c.s.db.Pool().Exec(ctx, sql, append([]any{c.key, c.owner}, args...)...)
}

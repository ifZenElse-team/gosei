// Package idemstore keeps the answers of the operations declared
// web.Idempotent in PostgreSQL, recorded in the transaction of the
// operation's own writes: a repeat of a request whose effect committed gets
// its answer, and one whose effect did not commit runs again — never both,
// never neither, across crashes and instances.
//
//	db := data.New(cfg.Database, data.WithMigrations(migrations.Files()))
//	app.Use(db, idemstore.New(db))
//
// It is an idempotency.Store, which the HTTP server finds among the
// modules. An operation declared idempotent runs in a transaction the store
// opens: what its handler writes through db.Tx and db.Conn — and the
// outbox, and the queue of jobs — joins it, and the answer is recorded in
// it before the commit. With GORM, give the store GORM's transactions:
//
//	app.Use(db, orm, idemstore.New(db, idemstore.WithTx(orm.Tx)))
//
// A key held by a request whose instance died is free again once
// PostgreSQL ends the transaction: at once when the connection ends, after
// a minute without a statement when nothing tells it.
//
// It owns its table, gosei_idempotency, through its own migrations; an
// answer is deleted some time after its TTL, by the writes of later ones.
package idemstore

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/idempotency"
)

// Store is the module.
type Store struct {
	db *data.DB
	tx func(ctx context.Context, fn func(ctx context.Context) error) error
}

var (
	_ idempotency.Store = (*Store)(nil)
	_ data.Migrator     = (*Store)(nil)
)

// Option customises a Store.
type Option func(*Store)

// WithTx gives the store the transactions of the module the handlers write
// with when it is not db — GORM's (gormdb.DB.Tx), whose transactions the
// writes of the data module join (data.DB.WithTxExecutor).
func WithTx(tx func(ctx context.Context, fn func(ctx context.Context) error) error) Option {
	return func(s *Store) { s.tx = tx }
}

// New creates the store on db.
func New(db *data.DB, opts ...Option) *Store {
	s := &Store{db: db, tx: db.Tx}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// Name implements gosei.Module.
func (s *Store) Name() string { return "idempotency" }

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

// errBusy is the SQLSTATE of the statement that takes the lock of a key
// held by another transaction: a division by zero, so that the statement
// runs through any transaction the data module can execute in.
const errBusy = "22012"

// Once implements idempotency.Store. In one transaction it takes the lock
// of the key — without waiting: a key held by another request is
// ErrInProgress —, looks for a kept answer, and otherwise runs fn and, when
// fn keeps its answer, records it before the commit.
func (s *Store) Once(ctx context.Context, r idempotency.Request, fn func(ctx context.Context) (idempotency.Response, bool)) (idempotency.Response, bool, error) {
	var (
		out      idempotency.Response
		replayed bool
	)
	errNotKept := errors.New("not kept")
	err := s.tx(ctx, func(ctx context.Context) error {
		exec, ok := s.db.TxExecutor(ctx)
		if !ok {
			return errors.New("idemstore: the transaction of WithTx is not one the data module can write in; give the Tx of the module the handlers write with")
		}
		lock := sha256.Sum256([]byte(r.Key))
		err := exec(ctx, `SELECT 1 / pg_try_advisory_xact_lock($1)::int`, int64(binary.BigEndian.Uint64(lock[:8])))
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == errBusy {
			return idempotency.ErrInProgress
		}
		if err != nil {
			return fmt.Errorf("idemstore: lock a key: %w", err)
		}
		// A transaction left open by an instance that died — its host gone,
		// so that no end of the connection reaches PostgreSQL — would hold
		// the key: PostgreSQL ends it after a minute without a statement.
		if err := exec(ctx, `SET LOCAL idle_in_transaction_session_timeout = '1min'`); err != nil {
			return fmt.Errorf("idemstore: %w", err)
		}
		// The lock is held: an answer of this key is committed, or there
		// is none. The transaction, or the pool for one of another module, sees it.
		var (
			fingerprint string
			header      []byte
		)
		err = s.db.Conn(ctx).QueryRow(ctx, `SELECT fingerprint, status, header, body FROM gosei_idempotency
			WHERE key = $1 AND expires_at > now()`, r.Key).Scan(&fingerprint, &out.Status, &header, &out.Body)
		switch {
		case err == nil:
			if fingerprint != r.Fingerprint {
				return idempotency.ErrMismatch
			}
			replayed = true
			return json.Unmarshal(header, &out.Header)
		case !errors.Is(err, pgx.ErrNoRows):
			return fmt.Errorf("idemstore: read a key: %w", err)
		}

		res, keep := fn(ctx)
		out = res
		if !keep {
			return errNotKept // rolls back what fn wrote
		}
		if res.Header == nil {
			res.Header = http.Header{}
		}
		header, err = json.Marshal(res.Header)
		if err != nil {
			return err
		}
		if res.Body == nil {
			res.Body = []byte{}
		}
		if err := exec(ctx, `INSERT INTO gosei_idempotency (key, fingerprint, status, header, body, expires_at)
			VALUES ($1, $2, $3, $4, $5, now() + $6 * interval '1 millisecond')
			ON CONFLICT (key) DO UPDATE SET fingerprint = excluded.fingerprint, status = excluded.status,
				header = excluded.header, body = excluded.body, created_at = now(), expires_at = excluded.expires_at`,
			r.Key, r.Fingerprint, res.Status, header, res.Body, r.TTL.Milliseconds()); err != nil {
			return fmt.Errorf("idemstore: record an answer: %w", err)
		}
		// A few answers past their TTL go with every new one, so that the
		// table holds about the answers within it.
		if err := exec(ctx, `DELETE FROM gosei_idempotency WHERE key IN (
			SELECT key FROM gosei_idempotency WHERE expires_at <= now() LIMIT 10 FOR UPDATE SKIP LOCKED)`); err != nil {
			return fmt.Errorf("idemstore: delete answers past their TTL: %w", err)
		}
		return nil
	})
	switch {
	case errors.Is(err, errNotKept):
		return out, false, nil
	case err != nil:
		return idempotency.Response{}, false, err
	}
	return out, replayed, nil
}

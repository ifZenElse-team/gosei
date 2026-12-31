package data

import (
	"context"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// beforeKey identifies the function to run before the commit of the
// transactions on one DB begun with a context.
type beforeKey struct{ db *DB }

// WithBeforeCommit returns a context whose changes to this database run fn
// in their own transaction right before it commits; an error of fn rolls
// the transaction back and is the error of whoever committed. It concerns
// every transaction begun with the context — the outermost Tx, TxWith
// unless it is read-only, gormdb's Tx — and every statement run through
// Conn outside one, which gets a transaction of its own for it. The context
// fn gets carries the transaction (TxExecutor).
//
// It is how the idempotency store records, with an effect, that it
// happened. An application does not call it. It does not see statements
// run on Pool, nor a query of GORM's Raw outside orm.Tx.
func (db *DB) WithBeforeCommit(ctx context.Context, fn func(ctx context.Context) error) context.Context {
	if outer, ok := db.BeforeCommit(ctx); ok {
		inner := fn
		fn = func(ctx context.Context) error {
			if err := outer(ctx); err != nil {
				return err
			}
			return inner(ctx)
		}
	}
	return context.WithValue(ctx, beforeKey{db}, fn)
}

// BeforeCommit returns what a transaction begun with ctx runs before its
// commit (see WithBeforeCommit). ok is false when there is nothing to run.
// gormdb calls it for its transactions; an application does not.
func (db *DB) BeforeCommit(ctx context.Context) (run func(ctx context.Context) error, ok bool) {
	run, ok = ctx.Value(beforeKey{db}).(func(ctx context.Context) error)
	return run, ok
}

// ownTx runs every statement in a transaction of its own that runs before
// ahead of its commit: what Conn returns outside a transaction for a
// context of WithBeforeCommit. Like the pool, it holds a connection until
// the rows of a query are read or closed.
type ownTx struct {
	db     *DB
	before func(ctx context.Context) error
}

var _ Querier = ownTx{}

// finish commits tx, or rolls it back when the statement failed.
func (q ownTx) finish(ctx context.Context, tx pgx.Tx, err error) error {
	if err == nil {
		err = q.before(context.WithValue(ctx, txKey{q.db}, tx))
	}
	if err != nil {
		_ = tx.Rollback(ctx)
		return err
	}
	return tx.Commit(ctx)
}

func (q ownTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tx, err := q.db.Pool().Begin(ctx)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	tag, err := tx.Exec(ctx, sql, args...)
	return tag, q.finish(ctx, tx, err)
}

func (q ownTx) CopyFrom(ctx context.Context, table pgx.Identifier, columns []string, src pgx.CopyFromSource) (int64, error) {
	tx, err := q.db.Pool().Begin(ctx)
	if err != nil {
		return 0, err
	}
	n, err := tx.CopyFrom(ctx, table, columns, src)
	return n, q.finish(ctx, tx, err)
}

func (q ownTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	tx, err := q.db.Pool().Begin(ctx)
	if err != nil {
		return failedRows{err: err}, err
	}
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		_ = tx.Rollback(ctx)
		return rows, err
	}
	return &ownRows{Rows: rows, finish: func(err error) error { return q.finish(ctx, tx, err) }}, nil
}

func (q ownTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	rows, err := q.Query(ctx, sql, args...)
	return ownRow{rows: rows, err: err}
}

func (q ownTx) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	tx, err := q.db.Pool().Begin(ctx)
	if err != nil {
		return failedBatch{err}
	}
	return &ownBatch{BatchResults: tx.SendBatch(ctx, b), finish: func(err error) error { return q.finish(ctx, tx, err) }}
}

// ownRows commits when its rows are read or closed; Err has the error of
// the commit.
type ownRows struct {
	pgx.Rows
	finish func(error) error
	once   sync.Once
	err    error
}

func (r *ownRows) end() {
	r.once.Do(func() {
		r.Rows.Close()
		r.err = r.finish(r.Rows.Err())
	})
}

func (r *ownRows) Next() bool {
	if r.Rows.Next() {
		return true
	}
	r.end()
	return false
}

func (r *ownRows) Close() { r.end() }

func (r *ownRows) Err() error {
	if r.err != nil {
		return r.err
	}
	return r.Rows.Err()
}

// ownRow is the first row of a query, as pgx's QueryRow reads it.
type ownRow struct {
	rows pgx.Rows
	err  error
}

func (r ownRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	defer r.rows.Close()
	if !r.rows.Next() {
		if err := r.rows.Err(); err != nil {
			return err
		}
		return pgx.ErrNoRows
	}
	if err := r.rows.Scan(dest...); err != nil {
		return err
	}
	r.rows.Close()
	return r.rows.Err()
}

// ownBatch commits when it is closed.
type ownBatch struct {
	pgx.BatchResults
	finish func(error) error
	once   sync.Once
	err    error
}

func (b *ownBatch) Close() error {
	b.once.Do(func() { b.err = b.finish(b.BatchResults.Close()) })
	return b.err
}

// failedRows and failedBatch are the results of what had no connection.
type failedRows struct {
	pgx.Rows
	err error
}

func (failedRows) Next() bool          { return false }
func (failedRows) Close()              {}
func (r failedRows) Err() error        { return r.err }
func (r failedRows) Scan(...any) error { return r.err }

type failedBatch struct{ err error }

func (b failedBatch) Exec() (pgconn.CommandTag, error) { return pgconn.CommandTag{}, b.err }
func (b failedBatch) Query() (pgx.Rows, error)         { return failedRows{err: b.err}, b.err }
func (b failedBatch) QueryRow() pgx.Row                { return ownRow{err: b.err} }
func (b failedBatch) Tx() pgx.Tx                       { return nil }
func (b failedBatch) Close() error                     { return b.err }

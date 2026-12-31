package gormdb

import (
	"context"
	"database/sql"

	"gorm.io/gorm"
)

// guarded is a session outside Tx whose changes run before in their own
// transaction ahead of its commit (data.DB.WithBeforeCommit): the
// transaction GORM opens around a Create, an Update or a Delete, one of
// Transaction, and one of its own for an Exec.
func (g *DB) guarded(ctx context.Context, before func(ctx context.Context) error) *gorm.DB {
	pool := &guardedPool{DB: g.sqlDB, db: g, before: before}
	tx := g.orm.WithContext(ctx)
	// WithContext gives the session a Config of its own.
	tx.SkipDefaultTransaction = false
	tx.Config.ConnPool, tx.Statement.ConnPool = pool, pool
	return tx
}

type guardedPool struct {
	*sql.DB
	db     *DB
	before func(ctx context.Context) error
}

var (
	_ gorm.ConnPoolBeginner = (*guardedPool)(nil)
	_ gorm.GetDBConnector   = (*guardedPool)(nil)
	_ gorm.Tx               = (*guardedTx)(nil)
)

// GetDBConn implements gorm.GetDBConnector.
func (p *guardedPool) GetDBConn() (*sql.DB, error) { return p.DB, nil }

// BeginTx implements gorm.ConnPoolBeginner.
func (p *guardedPool) BeginTx(ctx context.Context, opts *sql.TxOptions) (gorm.ConnPool, error) {
	tx, err := p.DB.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	if opts != nil && opts.ReadOnly {
		return tx, nil
	}
	return &guardedTx{Tx: tx, pool: p, ctx: ctx}, nil
}

func (p *guardedPool) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	tx, err := p.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	res, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		_ = tx.(*guardedTx).Rollback()
		return nil, err
	}
	return res, tx.(*guardedTx).Commit()
}

type guardedTx struct {
	*sql.Tx
	pool *guardedPool
	ctx  context.Context
}

// Commit runs what comes before the commit, then commits.
func (t *guardedTx) Commit() error {
	err := t.pool.before(t.pool.db.data.WithTxExecutor(t.ctx, func(ctx context.Context, query string, args ...any) error {
		_, err := t.ExecContext(ctx, query, args...)
		return err
	}))
	if err != nil {
		_ = t.Rollback()
		return err
	}
	return t.Tx.Commit()
}

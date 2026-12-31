// Package gormdb lets the modules of a gosei application use GORM.
//
// DB is a module that sits on top of the data module and shares its
// connection pool: register it right after the database and pass it to the
// modules that use GORM.
//
//	db := data.New(cfg.Database)
//	orm := gormdb.New(db)
//	app.Use(db, orm)
//	app.Use(orders.New(orm))
//
// A repository asks for a connection with the context of the call:
//
//	func (r *Repository) Get(ctx context.Context, id int64) (*Order, error) {
//		var o Order
//		err := r.orm.Conn(ctx).First(&o, id).Error
//		…
//	}
//
// Conn returns the transaction the context carries when Tx is running up
// the call stack, so a repository does not care whether it is called inside
// a transaction.
//
// The schema is managed by SQL migrations of the data module, not by
// AutoMigrate: a migration is reviewed, versioned and applied once, under a
// lock.
//
// Transactions of gormdb and of data are separate: a data.DB.Tx does not
// cover GORM calls and the other way round. A module uses one of the two.
// The one exception is the outbox of events (data/outbox): an event
// published inside Tx is written in the GORM transaction.
package gormdb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/stdlib"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/data"
)

// Option customises DB.
type Option func(*DB)

// WithConfig replaces the GORM configuration. The logger of the given
// configuration is kept only if it is set; otherwise queries are logged
// through the application logger. Its NowFunc, if set, is kept too, and
// what it returns is truncated to microseconds like the default (see DB).
func WithConfig(cfg gorm.Config) Option {
	return func(db *DB) { db.cfg = cfg }
}

// WithSlowThreshold sets the duration above which a query is logged as
// slow. The default is 200ms.
func WithSlowThreshold(d time.Duration) Option {
	return func(db *DB) { db.slow = d }
}

// DB is the GORM module.
//
// The times GORM sets itself — CreatedAt and UpdatedAt on Create, Save and
// Updates — are in UTC, like those it reads, and taken at microseconds, the
// precision PostgreSQL keeps, so
// the struct GORM fills in holds the time that is stored and the next read
// gives back the same value. (The clock of Linux has nanoseconds; without
// this, the struct and the row would differ on Linux and agree on macOS.)
// A time the application sets itself is stored at microseconds as well,
// but its struct keeps what it had: write with clause.Returning{} for the
// struct to be the stored row (docs/data.md, "Queries with GORM").
type DB struct {
	data *data.DB
	cfg  gorm.Config
	slow time.Duration

	log   *slog.Logger
	sqlDB *sql.DB
	orm   *gorm.DB
}

// New creates the GORM module on top of the database module.
func New(db *data.DB, opts ...Option) *DB {
	g := &DB{
		data: db,
		slow: 200 * time.Millisecond,
		log:  slog.New(slog.DiscardHandler),
		// Unique violations and missing rows come back as gorm.ErrDuplicatedKey
		// and friends instead of driver-specific errors.
		cfg: gorm.Config{TranslateError: true},
	}
	for _, opt := range opts {
		opt(g)
	}
	return g
}

// Name implements gosei.Module.
func (g *DB) Name() string { return "gorm" }

// Init takes the application logger.
func (g *DB) Init(app *gosei.App) error {
	g.log = app.Logger()
	return nil
}

// Start opens GORM on the connection pool of the database module, which
// must be registered — and therefore started — before this one.
func (g *DB) Start(context.Context) error {
	g.sqlDB = stdlib.OpenDBFromPool(g.data.Pool())

	cfg := g.cfg
	if cfg.Logger == nil {
		// Errors and slow queries go to the application log; the errors
		// an application is expected to handle go there at DEBUG
		// (queryLogger).
		cfg.Logger = queryLogger{
			Interface: logger.NewSlogLogger(g.log, logger.Config{
				SlowThreshold:             g.slow,
				LogLevel:                  logger.Warn,
				IgnoreRecordNotFoundError: true,
				ParameterizedQueries:      true, // keep values out of the log
			}),
			log: g.log,
		}
	}
	cfg.NowFunc = microseconds(cfg.NowFunc)
	orm, err := gorm.Open(postgres.New(postgres.Config{Conn: g.sqlDB}), &cfg)
	if err != nil {
		_ = g.sqlDB.Close()
		return err
	}
	g.orm = orm
	return nil
}

// microseconds returns the clock of GORM — now, or the time in UTC when
// now is nil, like the times the database module reads — truncated to the
// precision of PostgreSQL.
func microseconds(now func() time.Time) func() time.Time {
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return func() time.Time { return now().Truncate(time.Microsecond) }
}

// Stop releases the database/sql wrapper. The pool itself belongs to the
// database module.
func (g *DB) Stop(context.Context) error {
	if g.sqlDB != nil {
		return g.sqlDB.Close()
	}
	return nil
}

var errNotStarted = errors.New("gormdb: GORM is not started; register gormdb after the database module and use it from Start or later")

type txKey struct{ db *DB }

// Conn returns the GORM handle to run queries on, bound to ctx: the
// transaction ctx carries, if Tx is running up the call stack, and a
// regular session otherwise.
func (g *DB) Conn(ctx context.Context) *gorm.DB {
	if tx, ok := ctx.Value(txKey{g}).(*gorm.DB); ok {
		return tx.WithContext(ctx)
	}
	if g.orm == nil {
		panic(errNotStarted.Error())
	}
	if before, ok := g.data.BeforeCommit(ctx); ok {
		return g.guarded(ctx, before)
	}
	return g.orm.WithContext(ctx)
}

// Tx runs fn in a transaction. The context passed to fn carries the
// transaction: every Conn called with it joins in. The transaction is
// committed when fn returns nil and rolled back when it returns an error or
// panics. A Tx called inside another Tx joins the outer transaction.
func (g *DB) Tx(ctx context.Context, fn func(ctx context.Context) error) error {
	return g.TxWith(ctx, nil, fn)
}

// TxWith is Tx with explicit transaction options: isolation level,
// read-only. The options apply only when a new transaction is started.
func (g *DB) TxWith(ctx context.Context, opts *sql.TxOptions, fn func(ctx context.Context) error) error {
	if _, ok := ctx.Value(txKey{g}).(*gorm.DB); ok {
		return fn(ctx)
	}
	if g.orm == nil {
		panic(errNotStarted.Error())
	}
	var after []func(context.Context)
	err := g.orm.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		ctx := context.WithValue(context.WithValue(ctx, txKey{g}, tx), afterKey{g}, &after)
		// What writes on behalf of the caller through the data module — the
		// outbox of events — writes in this transaction too.
		ctx = g.data.WithTxExecutor(ctx, func(ctx context.Context, sql string, args ...any) error {
			_, err := tx.Statement.ConnPool.ExecContext(ctx, sql, args...)
			return err
		})
		// And what it does after the commit, after this one.
		ctx = g.data.WithAfterCommit(ctx, func(f func(context.Context)) { after = append(after, f) })
		if err := fn(ctx); err != nil {
			return err
		}
		if before, ok := g.data.BeforeCommit(ctx); ok && (opts == nil || !opts.ReadOnly) {
			return before(ctx)
		}
		return nil
	}, opts)
	if err != nil {
		return err
	}
	for _, f := range after {
		f(ctx)
	}
	return nil
}

// afterKey identifies the functions to run after the commit of the
// transaction of one DB in a context.
type afterKey struct{ db *DB }

// AfterCommit runs fn once the transaction ctx carries is committed — at
// the outermost Tx — and never if it is rolled back. Without a transaction
// of Tx in ctx, it runs fn at once. The functions run in the order they
// were given, in the goroutine that called Tx, with the context given to
// the outermost Tx; Tx returns after them. See data.DB.AfterCommit.
func (g *DB) AfterCommit(ctx context.Context, fn func(ctx context.Context)) {
	if after, ok := ctx.Value(afterKey{g}).(*[]func(context.Context)); ok {
		*after = append(*after, fn)
		return
	}
	fn(ctx)
}

// InTx reports whether ctx carries a transaction of this module.
func (g *DB) InTx(ctx context.Context) bool {
	_, ok := ctx.Value(txKey{g}).(*gorm.DB)
	return ok
}

// queryLogger is the GORM logger of the application log. A query that fails
// with an error the application is expected to handle — the row is
// missing, a unique key, a foreign key or a check refuses the change — is
// logged at DEBUG: it is the answer to a question the code asked ("is the
// e-mail taken?"), and the caller decides whether it is a failure. Any
// other failure is logged at ERROR, a slow query at WARN, as GORM's slog
// logger does. With TranslateError on, the errors are gorm.ErrRecordNotFound,
// gorm.ErrDuplicatedKey, gorm.ErrForeignKeyViolated and
// gorm.ErrCheckConstraintViolated.
type queryLogger struct {
	logger.Interface
	log *slog.Logger
}

// expected is an error a query may end with that the application is
// expected to handle.
func expected(err error) bool {
	return errors.Is(err, gorm.ErrRecordNotFound) || errors.Is(err, gorm.ErrDuplicatedKey) ||
		errors.Is(err, gorm.ErrForeignKeyViolated) || errors.Is(err, gorm.ErrCheckConstraintViolated)
}

// LogMode implements logger.Interface.
func (l queryLogger) LogMode(level logger.LogLevel) logger.Interface {
	return queryLogger{Interface: l.Interface.LogMode(level), log: l.log}
}

// ParamsFilter implements gorm.ParamsFilter, as GORM's slog logger does:
// with ParameterizedQueries, the values of a query stay out of the log.
func (l queryLogger) ParamsFilter(ctx context.Context, sql string, params ...any) (string, []any) {
	if filter, ok := l.Interface.(gorm.ParamsFilter); ok {
		return filter.ParamsFilter(ctx, sql, params...)
	}
	return sql, params
}

// Trace implements logger.Interface.
func (l queryLogger) Trace(ctx context.Context, begin time.Time, fc func() (sql string, rowsAffected int64), err error) {
	if err == nil || !expected(err) {
		l.Interface.Trace(ctx, begin, fc, err)
		return
	}
	if !l.log.Enabled(ctx, slog.LevelDebug) {
		return
	}
	sql, rows := fc()
	attrs := []slog.Attr{
		slog.String("duration", fmt.Sprintf("%.3fms", float64(time.Since(begin).Nanoseconds())/1e6)),
		slog.String("sql", sql),
	}
	if rows != -1 {
		attrs = append(attrs, slog.Int64("rows", rows))
	}
	attrs = append(attrs, slog.String("error", err.Error()))
	l.log.LogAttrs(ctx, slog.LevelDebug, "SQL executed", slog.Attr{Key: "trace", Value: slog.GroupValue(attrs...)})
}

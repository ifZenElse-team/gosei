package gormdb_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"gorm.io/gorm"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/data/datatest"
	"github.com/ifzenelse-team/gosei/data/gormdb"
	"github.com/ifzenelse-team/gosei/data/jobqueue"
	"github.com/ifzenelse-team/gosei/data/outbox"
	"github.com/ifzenelse-team/gosei/events"
	"github.com/ifzenelse-team/gosei/goseitest"
	"github.com/ifzenelse-team/gosei/jobs"
)

type Account struct {
	ID      int64
	Email   string
	Balance int
}

type schema struct{}

func (schema) Name() string { return "accounts" }
func (schema) Migrations() fs.FS {
	return fstest.MapFS{"00001_create.sql": &fstest.MapFile{Data: []byte(`-- +goose Up
CREATE TABLE accounts (id bigserial PRIMARY KEY, email text NOT NULL UNIQUE, balance int NOT NULL CHECK (balance >= 0));
CREATE TABLE accounts_notes (id bigserial PRIMARY KEY, account_id bigint NOT NULL REFERENCES accounts (id));
INSERT INTO accounts (email, balance) VALUES ('a@example.com', 100), ('b@example.com', 0);
`)}}
}

type Note struct {
	ID        int64
	AccountID int64
}

func (Note) TableName() string { return "accounts_notes" }

// logBuffer collects log output; the application writes to it from its own
// goroutines while the test reads it.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *logBuffer) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Reset()
}

// start runs an application with the database, GORM and the schema, and
// returns both handles and what was logged at INFO and above.
func start(t *testing.T) (*data.DB, *gormdb.DB, *logBuffer) {
	t.Helper()
	return startLogging(t, slog.LevelInfo)
}

// startLogging is start with the level of the log.
func startLogging(t *testing.T, level slog.Level) (*data.DB, *gormdb.DB, *logBuffer) {
	t.Helper()
	logs := &logBuffer{}
	db := data.New(datatest.Config(t))
	orm := gormdb.New(db)
	handler := slog.NewTextHandler(logs, &slog.HandlerOptions{Level: level})
	app := gosei.New(gosei.Config{Name: "test"}, gosei.WithLogger(slog.New(handler)))
	app.Use(db, orm, schema{})
	goseitest.Run(t, app)
	return db, orm, logs
}

func TestQueriesShareThePoolAndTheSchema(t *testing.T) {
	db, orm, _ := start(t)
	ctx := context.Background()

	var a Account
	if err := orm.Conn(ctx).Where("email = ?", "a@example.com").First(&a).Error; err != nil {
		t.Fatal(err)
	}
	if a.ID != 1 || a.Balance != 100 {
		t.Fatalf("got %+v", a)
	}

	// A row written through GORM is visible through pgx: one database.
	if err := orm.Conn(ctx).Create(&Account{Email: "c@example.com", Balance: 5}).Error; err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.Conn(ctx).QueryRow(ctx, "SELECT count(*) FROM accounts").Scan(&n); err != nil || n != 3 {
		t.Fatalf("count = %d, %v", n, err)
	}
}

func TestErrorsAreTranslated(t *testing.T) {
	_, orm, logs := start(t)
	ctx := context.Background()

	err := orm.Conn(ctx).Create(&Account{Email: "a@example.com"}).Error
	if !errors.Is(err, gorm.ErrDuplicatedKey) {
		t.Fatalf("a unique violation must be gorm.ErrDuplicatedKey, got %v", err)
	}

	logs.Reset()
	err = orm.Conn(ctx).First(&Account{}, 999).Error
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("got %v", err)
	}
	if logs.String() != "" {
		t.Errorf("a missing row is not worth a log line:\n%s", logs)
	}
}

// An error the application is expected to handle — a missing row, a
// refused duplicate, a foreign key or a check that does not hold — is the
// answer to a question, not a failure: it is logged at DEBUG, never at
// ERROR, and it is translated, so the application can test it with
// errors.Is.
func TestExpectedErrorsAreNotLoggedAsErrors(t *testing.T) {
	_, orm, logs := startLogging(t, slog.LevelDebug)
	ctx := context.Background()

	for _, tc := range []struct {
		name string
		run  func() error
		want error
	}{
		{"duplicate", func() error { return orm.Conn(ctx).Create(&Account{Email: "a@example.com"}).Error }, gorm.ErrDuplicatedKey},
		{"foreign key", func() error { return orm.Conn(ctx).Create(&Note{AccountID: 999}).Error }, gorm.ErrForeignKeyViolated},
		{"check", func() error { return orm.Conn(ctx).Create(&Account{Email: "c@example.com", Balance: -1}).Error }, gorm.ErrCheckConstraintViolated},
		{"not found", func() error { return orm.Conn(ctx).First(&Account{}, 999).Error }, gorm.ErrRecordNotFound},
	} {
		logs.Reset()
		if err := tc.run(); !errors.Is(err, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, err, tc.want)
		}
		out := logs.String()
		if strings.Contains(out, "level=ERROR") || strings.Contains(out, "level=WARN") {
			t.Errorf("%s is logged as a failure:\n%s", tc.name, out)
		}
		if !strings.Contains(out, "level=DEBUG") || !strings.Contains(out, "INSERT") && !strings.Contains(out, "SELECT") {
			t.Errorf("%s: want the statement at DEBUG:\n%s", tc.name, out)
		}
		if strings.Contains(out, "example.com") {
			t.Errorf("%s: the values of the query must stay out of the log:\n%s", tc.name, out)
		}
	}

	// A real failure stays an error.
	logs.Reset()
	if err := orm.Conn(ctx).Exec("SELECT * FROM no_such_table").Error; err == nil {
		t.Fatal("want an error")
	}
	if !strings.Contains(logs.String(), "level=ERROR") {
		t.Errorf("a failed query must be logged at ERROR:\n%s", logs)
	}
}

func TestTxCommitsRollsBackAndJoins(t *testing.T) {
	_, orm, _ := start(t)
	ctx := context.Background()
	balance := func(id int64) int {
		var a Account
		if err := orm.Conn(ctx).First(&a, id).Error; err != nil {
			t.Fatal(err)
		}
		return a.Balance
	}
	move := func(ctx context.Context, amount int) error {
		if err := orm.Conn(ctx).Model(&Account{}).Where("id = 1").Update("balance", gorm.Expr("balance - ?", amount)).Error; err != nil {
			return err
		}
		return orm.Conn(ctx).Model(&Account{}).Where("id = 2").Update("balance", gorm.Expr("balance + ?", amount)).Error
	}

	err := orm.Tx(ctx, func(ctx context.Context) error {
		if !orm.InTx(ctx) {
			t.Error("the context inside Tx must carry the transaction")
		}
		return move(ctx, 30)
	})
	if err != nil || balance(1) != 70 || balance(2) != 30 {
		t.Fatalf("commit: err=%v, balances %d/%d", err, balance(1), balance(2))
	}

	boom := errors.New("insufficient funds")
	err = orm.Tx(ctx, func(ctx context.Context) error {
		if err := move(ctx, 10); err != nil {
			return err
		}
		if out := balance(1); out != 70 {
			t.Errorf("uncommitted changes are visible outside the transaction: %d", out)
		}
		return boom
	})
	if !errors.Is(err, boom) || balance(1) != 70 {
		t.Fatalf("rollback: err=%v, balance %d", err, balance(1))
	}

	err = orm.Tx(ctx, func(ctx context.Context) error {
		if err := orm.Tx(ctx, func(ctx context.Context) error { return move(ctx, 5) }); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) || balance(1) != 70 {
		t.Fatalf("a nested Tx must join the outer one: err=%v, balance %d", err, balance(1))
	}

	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic must propagate")
			}
		}()
		_ = orm.Tx(ctx, func(ctx context.Context) error {
			_ = move(ctx, 10)
			panic("bug")
		})
	}()
	if balance(1) != 70 {
		t.Fatalf("a panic must roll back: %d", balance(1))
	}
}

// transactor is what a service asks for when all it needs from the database
// is the ability to open a transaction. Both drivers satisfy it.
type transactor interface {
	Tx(ctx context.Context, fn func(ctx context.Context) error) error
}

var (
	_ transactor = (*gormdb.DB)(nil)
	_ transactor = (*data.DB)(nil)
)

func TestTxWithOptions(t *testing.T) {
	_, orm, _ := start(t)
	err := orm.TxWith(context.Background(), &sql.TxOptions{ReadOnly: true}, func(ctx context.Context) error {
		return orm.Conn(ctx).Create(&Account{Email: "ro@example.com"}).Error
	})
	if err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("a read-only transaction must reject writes, got %v", err)
	}
}

func TestQueryErrorsAreLoggedWithoutValues(t *testing.T) {
	_, orm, logs := start(t)
	logs.Reset()

	err := orm.Conn(context.Background()).Exec("UPDATE no_such_table SET x = ? WHERE token = ?", 1, "s3cr3t-value").Error
	if err == nil {
		t.Fatal("want an error")
	}
	if !strings.Contains(logs.String(), "no_such_table") {
		t.Errorf("the failed query must be logged:\n%s", logs)
	}
	if strings.Contains(logs.String(), "s3cr3t-value") {
		t.Errorf("query arguments must stay out of the log:\n%s", logs)
	}
}

func TestUseBeforeStartPanicsWithAHint(t *testing.T) {
	orm := gormdb.New(data.New(data.Config{}))
	defer func() {
		msg, _ := recover().(string)
		if !strings.Contains(msg, "register gormdb after the database module") {
			t.Fatalf("got %q", msg)
		}
	}()
	orm.Conn(context.Background())
}

// The schema of a GORM application comes from the migrations of the
// project, applied by the data module before GORM starts.
func TestGORMOnTheProjectMigrations(t *testing.T) {
	project := fstest.MapFS{
		"migrations.go": &fstest.MapFile{Data: []byte("package migrations\n")},
		"00001_create_accounts.sql": &fstest.MapFile{Data: []byte(`-- +goose Up
CREATE TABLE accounts (id bigserial PRIMARY KEY, email text NOT NULL UNIQUE, balance int NOT NULL);
-- +goose Down
DROP TABLE accounts;
`)},
	}
	db := datatest.DB(t, project)
	orm := gormdb.New(db)
	app := goseitest.New()
	app.Use(db, orm)
	goseitest.Run(t, app)

	ctx := context.Background()
	if err := orm.Conn(ctx).Create(&Account{Email: "c@example.com", Balance: 5}).Error; err != nil {
		t.Fatal(err)
	}
	var got Account
	if err := orm.Conn(ctx).Where("email = ?", "c@example.com").First(&got).Error; err != nil || got.Balance != 5 {
		t.Fatalf("got %+v, %v", got, err)
	}
}

// Deposited is an event published with a GORM change.
type Deposited struct {
	AccountID int64
	Amount    int
}

func (Deposited) EventName() string { return "accounts.deposited" }

// ledger records the deposits it is told about.
type ledger struct {
	mu  sync.Mutex
	got []Deposited
}

func (l *ledger) Name() string { return "ledger" }
func (l *ledger) Subscribe(s *events.Subscriptions) {
	events.On(s, func(_ context.Context, e Deposited) error {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.got = append(l.got, e)
		return nil
	})
}

func TestEventsPublishedInATxAreWrittenInIt(t *testing.T) {
	db := data.New(datatest.Config(t))
	orm := gormdb.New(db)
	box := outbox.New(db, outbox.Config{})
	got := &ledger{}
	app := goseitest.New()
	app.Use(db, orm, schema{}, got, box)
	goseitest.Run(t, app)
	ctx := context.Background()

	deposit := func(amount int, fail bool) error {
		return orm.Tx(ctx, func(ctx context.Context) error {
			if err := orm.Conn(ctx).Model(&Account{}).Where("id = 2").Update("balance", gorm.Expr("balance + ?", amount)).Error; err != nil {
				return err
			}
			if err := box.Publish(ctx, Deposited{AccountID: 2, Amount: amount}); err != nil {
				return err
			}
			var stored int64
			if err := db.Pool().QueryRow(ctx, "SELECT count(*) FROM gosei_outbox_events WHERE payload->>'Amount' = $1", fmt.Sprint(amount)).Scan(&stored); err != nil {
				return err
			}
			if stored != 0 {
				t.Error("the event is visible outside the GORM transaction before it commits")
			}
			if fail {
				return errors.New("limit exceeded")
			}
			return nil
		})
	}
	if err := deposit(5, false); err != nil {
		t.Fatal(err)
	}
	if err := deposit(7, true); err == nil {
		t.Fatal("the transaction did not fail")
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := box.Wait(wctx); err != nil {
		t.Fatal(err)
	}
	got.mu.Lock()
	defer got.mu.Unlock()
	if len(got.got) != 1 || got.got[0].Amount != 5 {
		t.Errorf("delivered %+v; want the committed deposit of 5 only", got.got)
	}
}

// A commit that fails after the code in the transaction ran — what
// datatest.FailNextCommit provokes — takes the change and its event with it.
func TestAFailedCommitTakesTheEventWithIt(t *testing.T) {
	db := data.New(datatest.Config(t))
	orm := gormdb.New(db)
	box := outbox.New(db, outbox.Config{})
	got := &ledger{}
	app := goseitest.New()
	app.Use(db, orm, schema{}, got, box)
	goseitest.Run(t, app)
	ctx := context.Background()

	deposit := func(amount int) error {
		return orm.Tx(ctx, func(ctx context.Context) error {
			if err := orm.Conn(ctx).Model(&Account{}).Where("id = 2").Update("balance", gorm.Expr("balance + ?", amount)).Error; err != nil {
				return err
			}
			return box.Publish(ctx, Deposited{AccountID: 2, Amount: amount})
		})
	}
	datatest.FailNextCommit(t, db, "accounts")
	if err := deposit(7); err == nil || !strings.Contains(err.Error(), "FailNextCommit") {
		t.Fatalf("the commit must fail: %v", err)
	}
	if err := deposit(5); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := box.Wait(wctx); err != nil {
		t.Fatal(err)
	}
	var balance int
	if err := db.Pool().QueryRow(ctx, "SELECT balance FROM accounts WHERE id = 2").Scan(&balance); err != nil {
		t.Fatal(err)
	}
	got.mu.Lock()
	defer got.mu.Unlock()
	if balance != 5 || len(got.got) != 1 || got.got[0].Amount != 5 {
		t.Errorf("balance %d, delivered %+v; want the committed deposit of 5 only", balance, got.got)
	}
}

// Credit is the job of the test below.
type Credit struct {
	AccountID int64
	Amount    int
}

func (Credit) JobName() string { return "ledger.credit" }

type creditor struct {
	mu  sync.Mutex
	got []Credit
}

func (c *creditor) Name() string { return "creditor" }
func (c *creditor) Jobs(r *jobs.Registry) {
	jobs.On(r, func(_ context.Context, j Credit) error {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.got = append(c.got, j)
		return nil
	})
}

func TestJobsEnqueuedInATxAreWrittenInIt(t *testing.T) {
	db := data.New(datatest.Config(t))
	orm := gormdb.New(db)
	queue := jobqueue.New(db, jobqueue.Config{})
	got := &creditor{}
	app := goseitest.New()
	app.Use(db, orm, schema{}, got, queue)
	goseitest.Run(t, app)
	ctx := context.Background()

	credit := func(amount int, fail bool) error {
		return orm.Tx(ctx, func(ctx context.Context) error {
			if err := orm.Conn(ctx).Model(&Account{}).Where("id = 2").Update("balance", gorm.Expr("balance + ?", amount)).Error; err != nil {
				return err
			}
			// Its statements run through GORM's transaction too.
			if err := queue.Cancel(ctx, Credit{}.JobName(), fmt.Sprint("credit-", amount)); err != nil {
				return err
			}
			if err := queue.Enqueue(ctx, Credit{AccountID: 2, Amount: amount}, jobs.Unique(fmt.Sprint("credit-", amount))); err != nil {
				return err
			}
			var stored int64
			if err := db.Pool().QueryRow(ctx, "SELECT count(*) FROM gosei_jobs WHERE payload->>'Amount' = $1", fmt.Sprint(amount)).Scan(&stored); err != nil {
				return err
			}
			if stored != 0 {
				t.Error("the job is visible outside the GORM transaction before it commits")
			}
			if fail {
				return errors.New("limit exceeded")
			}
			return nil
		})
	}
	if err := credit(5, false); err != nil {
		t.Fatal(err)
	}
	if err := credit(7, true); err == nil {
		t.Fatal("the transaction did not fail")
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := queue.Wait(wctx); err != nil {
		t.Fatal(err)
	}
	got.mu.Lock()
	defer got.mu.Unlock()
	if len(got.got) != 1 || got.got[0].Amount != 5 {
		t.Errorf("ran %+v; want the committed credit of 5 only", got.got)
	}
}

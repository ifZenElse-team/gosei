package outbox_test

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/data/datatest"
	"github.com/ifzenelse-team/gosei/data/outbox"
	"github.com/ifzenelse-team/gosei/goseitest"
	"github.com/ifzenelse-team/gosei/logger"
)

// TestTheMigrationsKeepWhatTheRelayOfV080Reads applies all migrations,
// rolls the last two back and applies them again. After every migration —
// and with 00004 rolled back — the column and the table an instance of
// v0.8.0 reads are there, and the events waiting stay and are delivered.
func TestTheMigrationsKeepWhatTheRelayOfV080Reads(t *testing.T) {
	cfg := datatest.Config(t)
	ctx := context.Background()
	migrate := func(args ...string) {
		t.Helper()
		db := data.New(cfg)
		app := gosei.New(gosei.Config{Name: "test"}, gosei.WithLogger(logger.Discard()), gosei.WithStdout(io.Discard))
		app.Use(db, outbox.New(db, outbox.Config{}))
		if err := app.Execute(ctx, append([]string{"migrate"}, args...)); err != nil {
			t.Fatalf("migrate %s: %v", strings.Join(args, " "), err)
		}
	}
	migrate("up")

	// A connection of its own, which applies no migration.
	plain := cfg
	plain.Migrate = false
	db := data.New(plain)
	app := goseitest.New()
	app.Use(db)
	goseitest.Run(t, app)
	// has says whether the column and the table are there.
	has := func(when string, want bool) {
		t.Helper()
		column := count(t, db, `SELECT count(*) FROM information_schema.columns
			WHERE table_name = 'gosei_outbox_events' AND column_name = 'source'
			AND data_type = 'text' AND is_nullable = 'NO' AND column_default IS NOT NULL`) == 1
		table := count(t, db, "SELECT count(*) FROM information_schema.tables WHERE table_name = 'gosei_outbox_rejected'") == 1
		if column != want || table != want {
			t.Fatalf("%s: the column source %v, the table gosei_outbox_rejected %v; want both %v", when, column, table, want)
		}
	}
	has("all migrations applied", true)
	if _, err := db.Pool().Exec(ctx, `WITH e AS (INSERT INTO gosei_outbox_events (id, name, payload)
		VALUES (gen_random_uuid(), 'orders.created', '{"ID": 7}') RETURNING id)
		INSERT INTO gosei_outbox_deliveries (event_id, subscriber) SELECT id, 'mail:orders.created' FROM e`); err != nil {
		t.Fatal(err)
	}

	migrate("down", "outbox")
	has("00005 rolled back", false)
	migrate("down", "outbox")
	has("00004 rolled back", true)
	migrate("up")
	has("both applied again", true)
	if n := count(t, db, "SELECT count(*) FROM gosei_outbox_events WHERE source = ''"); n != 1 {
		t.Errorf("%d events with an empty source; want the one that waits", n)
	}

	got := newLog()
	_, box := start(t, cfg, fast, &subscriber{"mail", got.handle})
	wait(t, box)
	if ids := got.orderIDs(); len(ids) != 1 || ids[0] != 7 {
		t.Errorf("delivered orders %v; want the 7 that waited", ids)
	}
}

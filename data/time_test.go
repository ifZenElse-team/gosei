package data_test

import (
	"context"
	stdsql "database/sql"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/stdlib"

	"github.com/ifzenelse-team/gosei/data/datatest"
)

// TestTimesAreReadInUTC reads a timestamptz written in another zone,
// through pgx and through database/sql (GORM's way): the time is in UTC,
// whatever the zone of the server process, so that an API answers it so.
// The check is on the location itself: on a machine whose zone is UTC a
// local time would print the same.
func TestTimesAreReadInUTC(t *testing.T) {
	db := datatest.New(t)
	ctx := context.Background()
	want := time.Date(2026, 12, 10, 17, 22, 30, 0, time.UTC)
	const query = `SELECT '2026-12-11 01:22:30+08'::timestamptz, ARRAY['2026-12-11 01:22:30+08'::timestamptz]`

	var one time.Time
	var many []time.Time
	if err := db.Pool().QueryRow(ctx, query).Scan(&one, &many); err != nil {
		t.Fatal(err)
	}
	if one.Location() != time.UTC || !one.Equal(want) {
		t.Errorf("pgx read %v in %v; want %v in UTC", one, one.Location(), want)
	}
	if len(many) != 1 || many[0].Location() != time.UTC {
		t.Errorf("pgx read the array %v; want its times in UTC", many)
	}

	sqlDB := stdlib.OpenDBFromPool(db.Pool())
	defer func() { _ = sqlDB.Close() }()
	var viaSQL stdsql.NullTime
	if err := sqlDB.QueryRowContext(ctx, `SELECT '2026-12-11 01:22:30+08'::timestamptz`).Scan(&viaSQL); err != nil {
		t.Fatal(err)
	}
	if viaSQL.Time.Location() != time.UTC || !viaSQL.Time.Equal(want) {
		t.Errorf("database/sql read %v in %v; want %v in UTC", viaSQL.Time, viaSQL.Time.Location(), want)
	}
}

package gormdb_test

import (
	"context"
	"errors"
	"io/fs"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/data/datatest"
	"github.com/ifzenelse-team/gosei/data/gormdb"
	"github.com/ifzenelse-team/gosei/goseitest"
)

type tagsSchema struct{}

func (tagsSchema) Name() string { return "tags" }
func (tagsSchema) Migrations() fs.FS {
	return fstest.MapFS{"00001_create.sql": &fstest.MapFile{Data: []byte(`-- +goose Up
CREATE TABLE tags (
    id         uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    name       text        NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    deleted_at timestamptz
);
CREATE UNIQUE INDEX tags_name_live ON tags (name) WHERE deleted_at IS NULL;
`)}}
}

type tagRow struct {
	gormdb.Model
	Name string
}

func (tagRow) TableName() string { return "tags" }

// A row that embeds Model gets its ID from the database, its times from
// GORM, and is deleted softly: a deleted row is not found, not counted,
// not updated, and its unique value is free again.
func TestModel(t *testing.T) {
	db := data.New(datatest.Config(t))
	orm := gormdb.New(db)
	app := goseitest.New()
	app.Use(db, orm, tagsSchema{})
	goseitest.Run(t, app)
	ctx := context.Background()

	first := tagRow{Name: "go"}
	if err := orm.Conn(ctx).Create(&first).Error; err != nil {
		t.Fatal(err)
	}
	if first.ID == uuid.Nil || first.ID.Version() != 4 || first.CreatedAt.IsZero() || first.UpdatedAt.IsZero() {
		t.Fatalf("created: %+v", first)
	}
	// The times GORM sets, and those it reads, are in UTC: an API answers
	// them so, whatever the zone of the server.
	if first.CreatedAt.Location() != time.UTC || first.UpdatedAt.Location() != time.UTC {
		t.Errorf("created at %v, updated at %v; want times in UTC", first.CreatedAt, first.UpdatedAt)
	}

	time.Sleep(2 * time.Millisecond)
	if err := orm.Conn(ctx).Model(&tagRow{}).Where("id = ?", first.ID).Updates(map[string]any{"name": "golang"}).Error; err != nil {
		t.Fatal(err)
	}
	var got tagRow
	if err := orm.Conn(ctx).Where("id = ?", first.ID).First(&got).Error; err != nil {
		t.Fatal(err)
	}
	if got.Name != "golang" || !got.UpdatedAt.After(got.CreatedAt) {
		t.Fatalf("updated: %+v", got)
	}
	if got.CreatedAt.Location() != time.UTC {
		t.Errorf("read created at %v; want a time in UTC", got.CreatedAt)
	}

	if err := orm.Conn(ctx).Create(&tagRow{Name: "golang"}).Error; !errors.Is(err, gorm.ErrDuplicatedKey) {
		t.Fatalf("a duplicate among the live rows: %v", err)
	}

	res := orm.Conn(ctx).Where("id = ?", first.ID).Delete(&tagRow{})
	if res.Error != nil || res.RowsAffected != 1 {
		t.Fatalf("delete: %v, %d rows", res.Error, res.RowsAffected)
	}
	if err := orm.Conn(ctx).Where("id = ?", first.ID).First(&tagRow{}).Error; !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("a deleted row must not be found: %v", err)
	}
	var count int64
	if err := orm.Conn(ctx).Model(&tagRow{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("count = %d, %v", count, err)
	}
	if res := orm.Conn(ctx).Where("id = ?", first.ID).Delete(&tagRow{}); res.Error != nil || res.RowsAffected != 0 {
		t.Fatalf("deleting a deleted row: %v, %d rows", res.Error, res.RowsAffected)
	}
	if res := orm.Conn(ctx).Model(&tagRow{}).Where("id = ?", first.ID).Updates(map[string]any{"name": "x"}); res.Error != nil || res.RowsAffected != 0 {
		t.Fatalf("updating a deleted row: %v, %d rows", res.Error, res.RowsAffected)
	}

	again := tagRow{Name: "golang"}
	if err := orm.Conn(ctx).Create(&again).Error; err != nil || again.ID == first.ID {
		t.Fatalf("the name of a deleted row is free again: %v, %+v", err, again)
	}
	var deleted tagRow
	if err := orm.Conn(ctx).Unscoped().Where("id = ?", first.ID).First(&deleted).Error; err != nil || !deleted.DeletedAt.Valid {
		t.Fatalf("the deleted row is kept: %v, %+v", err, deleted)
	}
}

// GORM sets UpdatedAt on the struct it updates — the one given to Model —
// and writes that time into updated_at. A whole row passed to Updates
// while Model is another, empty struct keeps its old UpdatedAt: what it
// answers with is stale. Updating through the row itself gives exactly the
// time the database holds (docs/data.md, "Queries with GORM").
func TestTheTimeOfAWholeRowUpdate(t *testing.T) {
	db := data.New(datatest.Config(t))
	orm := gormdb.New(db)
	app := goseitest.New()
	app.Use(db, orm, tagsSchema{})
	goseitest.Run(t, app)
	ctx := context.Background()

	created := tagRow{Name: "go"}
	if err := orm.Conn(ctx).Create(&created).Error; err != nil {
		t.Fatal(err)
	}
	stored := func() tagRow {
		t.Helper()
		var got tagRow
		if err := orm.Conn(ctx).Where("id = ?", created.ID).First(&got).Error; err != nil {
			t.Fatal(err)
		}
		return got
	}

	// The pitfall: Model(&tagRow{}) is what GORM sets the time on.
	time.Sleep(2 * time.Millisecond)
	rw := created
	rw.Name = "golang"
	if err := orm.Conn(ctx).Model(&tagRow{}).Where("id = ?", rw.ID).Select("name", "updated_at").Updates(&rw).Error; err != nil {
		t.Fatal(err)
	}
	if got := stored(); got.Name != "golang" || !got.UpdatedAt.After(created.UpdatedAt) || !rw.UpdatedAt.Equal(created.UpdatedAt) {
		t.Fatalf("stored %v, the row says %v, created %v", got.UpdatedAt, rw.UpdatedAt, created.UpdatedAt)
	}

	// Through the row itself: the row says what is stored.
	time.Sleep(2 * time.Millisecond)
	rw.Name = "gopher"
	if err := orm.Conn(ctx).Model(&rw).Select("name", "updated_at").Updates(&rw).Error; err != nil {
		t.Fatal(err)
	}
	if got := stored(); got.Name != "gopher" || !rw.UpdatedAt.Equal(got.UpdatedAt) {
		t.Fatalf("stored %v, the row says %v", got.UpdatedAt, rw.UpdatedAt)
	}
}

// nanoClock is a clock of GORM with nanoseconds, as the clock of Linux has
// and the clock of macOS does not: each call is a millisecond and some
// nanoseconds later than the previous one.
func nanoClock() func() time.Time {
	var calls atomic.Int64
	base := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	return func() time.Time {
		n := calls.Add(1)
		return base.Add(time.Duration(n)*time.Millisecond + 123*time.Nanosecond + time.Duration(n))
	}
}

// sameRow fails the test unless the row a write left in the struct is the
// stored one, to the nanosecond.
func sameRow(t *testing.T, what string, got, stored tagRow) {
	t.Helper()
	if got.ID != stored.ID || got.Name != stored.Name || !got.CreatedAt.Equal(stored.CreatedAt) || !got.UpdatedAt.Equal(stored.UpdatedAt) {
		t.Errorf("%s: the struct says\n\t%+v\nthe database holds\n\t%+v", what, got.Model, stored.Model)
	}
}

// Whatever the precision of the clock of the host, every write path leaves
// in the struct the row PostgreSQL stores: the times GORM sets are taken
// at microseconds, and a write with clause.Returning{} scans the stored
// row back, times the application set at nanoseconds included. The clock
// here has nanoseconds, so this fails on macOS as it would on Linux.
func TestWritesLeaveTheStoredRow(t *testing.T) {
	db := data.New(datatest.Config(t))
	orm := gormdb.New(db, gormdb.WithConfig(gorm.Config{TranslateError: true, NowFunc: nanoClock()}))
	app := goseitest.New()
	app.Use(db, orm, tagsSchema{})
	goseitest.Run(t, app)
	ctx := context.Background()
	stored := func(id uuid.UUID) tagRow {
		t.Helper()
		var got tagRow
		if err := orm.Conn(ctx).Where("id = ?", id).First(&got).Error; err != nil {
			t.Fatal(err)
		}
		return got
	}

	// The times GORM sets.
	created := tagRow{Name: "go"}
	if err := orm.Conn(ctx).Create(&created).Error; err != nil {
		t.Fatal(err)
	}
	sameRow(t, "Create", created, stored(created.ID))

	updated := tagRow{Model: gormdb.Model{ID: created.ID}}
	if err := orm.Conn(ctx).Model(&updated).Updates(map[string]any{"name": "golang"}).Error; err != nil {
		t.Fatal(err)
	}
	if got := stored(created.ID); !updated.UpdatedAt.Equal(got.UpdatedAt) || !got.UpdatedAt.After(created.UpdatedAt) {
		t.Errorf("Updates through the struct: the struct says %v, the database holds %v", updated.UpdatedAt, got.UpdatedAt)
	}

	whole := stored(created.ID)
	whole.Name = "gopher"
	if err := orm.Conn(ctx).Save(&whole).Error; err != nil {
		t.Fatal(err)
	}
	sameRow(t, "Save", whole, stored(created.ID))

	// Times the application sets: RETURNING gives back what is stored.
	at := time.Date(2026, 12, 9, 9, 0, 0, 123456789, time.UTC)
	given := tagRow{Name: "given", Model: gormdb.Model{CreatedAt: at, UpdatedAt: at}}
	if err := orm.Conn(ctx).Clauses(clause.Returning{}).Create(&given).Error; err != nil {
		t.Fatal(err)
	}
	if !given.CreatedAt.Equal(at.Truncate(time.Microsecond)) {
		t.Errorf("CreatedAt %v, want the given time as stored", given.CreatedAt)
	}
	sameRow(t, "Create with RETURNING", given, stored(given.ID))

	// A partial update with RETURNING: the whole stored row, in one
	// statement; nothing for a deleted row.
	var partial tagRow
	res := orm.Conn(ctx).Model(&partial).Clauses(clause.Returning{}).Where("id = ?", given.ID).Updates(map[string]any{"name": "taken"})
	if res.Error != nil || res.RowsAffected != 1 {
		t.Fatalf("update with RETURNING: %v, %d rows", res.Error, res.RowsAffected)
	}
	sameRow(t, "Updates with RETURNING", partial, stored(given.ID))
	if partial.Name != "taken" || !partial.CreatedAt.Equal(given.CreatedAt) {
		t.Errorf("Updates with RETURNING: %+v", partial)
	}

	if err := orm.Conn(ctx).Where("id = ?", given.ID).Delete(&tagRow{}).Error; err != nil {
		t.Fatal(err)
	}
	res = orm.Conn(ctx).Model(&tagRow{}).Clauses(clause.Returning{}).Where("id = ?", given.ID).Updates(map[string]any{"name": "gone"})
	if res.Error != nil || res.RowsAffected != 0 {
		t.Fatalf("update of a deleted row with RETURNING: %v, %d rows", res.Error, res.RowsAffected)
	}
}

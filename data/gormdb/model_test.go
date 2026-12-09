package gormdb_test

import (
	"context"
	"errors"
	"io/fs"
	"testing"
	"testing/fstest"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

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
// answers with is stale. Updating through the row itself, or reading it
// back, gives the time the database holds (docs/data.md, "Queries with
// GORM").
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
	// PostgreSQL keeps microseconds; the clock of Linux gives nanoseconds.
	if got := stored(); got.Name != "gopher" || !rw.UpdatedAt.Truncate(time.Microsecond).Equal(got.UpdatedAt) {
		t.Fatalf("stored %v, the row says %v", got.UpdatedAt, rw.UpdatedAt)
	}
}

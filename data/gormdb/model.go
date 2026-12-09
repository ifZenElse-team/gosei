package gormdb

import (
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Model is the common part of a stored row of the shape gosei generates:
// a UUID primary key the database generates, the times of creation and of
// the last update, and the time of a soft delete. Embed it in the storage
// struct of a repository:
//
//	type row struct {
//		gormdb.Model
//		Name string
//	}
//
// for a table created by a migration such as
//
//	CREATE TABLE orders (
//	    id         uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
//	    name       text        NOT NULL,
//	    created_at timestamptz NOT NULL DEFAULT now(),
//	    updated_at timestamptz NOT NULL DEFAULT now(),
//	    deleted_at timestamptz
//	);
//
// What GORM then does with it:
//
//   - Create leaves the zero ID out of the INSERT, and the database fills
//     it in (gen_random_uuid()); GORM reads it back into ID. CreatedAt and
//     UpdatedAt are set by GORM.
//   - Updates sets UpdatedAt, to the time of the application, on the struct
//     given to Model (Model(&row{}).Updates(&rw) leaves rw.UpdatedAt as it
//     was: read the row back to answer with what is stored).
//   - Delete is a soft delete: an UPDATE of deleted_at. Every query —
//     First, Find, Count, Updates, Delete — leaves out the rows with a
//     deleted_at, so a deleted row is not found again; Unscoped sees them.
type Model struct {
	ID        uuid.UUID `gorm:"type:uuid;primaryKey;default:gen_random_uuid()"`
	CreatedAt time.Time
	UpdatedAt time.Time
	DeletedAt gorm.DeletedAt
}

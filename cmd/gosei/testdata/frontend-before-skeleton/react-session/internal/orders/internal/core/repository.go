package core

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/ifzenelse-team/gosei/data"
)

// repository stores the module's data in PostgreSQL.
//
// Every query goes through db.Conn(ctx): it returns the transaction the
// context carries, if the caller started one with db.Tx, and the pool
// otherwise. The repository does I/O only; decisions belong to the service.
//
// A deleted row is kept with its deleted_at set, and every query leaves it
// out: "deleted_at IS NULL" is in each of them.
//
// The queries are written by hand here. To generate them with sqlc instead,
// pass db.Conn(ctx) to the generated constructor: it satisfies sqlc's DBTX.
type repository struct {
	db *data.DB
}

// NewRepository returns the storage of the module in PostgreSQL.
func NewRepository(db *data.DB) Repository {
	return &repository{db: db}
}

// columns are the columns of Order, in the order of its fields.
const columns = "id, name, created_at, updated_at"

func (r *repository) List(ctx context.Context, limit, offset int) ([]*Order, int64, error) {
	rows, err := r.db.Conn(ctx).Query(ctx,
		"SELECT "+columns+" FROM orders WHERE deleted_at IS NULL ORDER BY created_at DESC, id DESC LIMIT $1 OFFSET $2",
		limit, offset)
	if err != nil {
		return nil, 0, err
	}
	// Columns are mapped to the fields of Order by position.
	items, err := pgx.CollectRows(rows, pgx.RowToAddrOfStructByPos[Order])
	if err != nil {
		return nil, 0, err
	}

	var total int64
	if err := r.db.Conn(ctx).QueryRow(ctx, "SELECT count(*) FROM orders WHERE deleted_at IS NULL").Scan(&total); err != nil {
		return nil, 0, err
	}
	return items, total, nil
}

func (r *repository) Get(ctx context.Context, id uuid.UUID) (*Order, error) {
	rows, err := r.db.Conn(ctx).Query(ctx,
		"SELECT "+columns+" FROM orders WHERE id = $1 AND deleted_at IS NULL", id)
	if err != nil {
		return nil, err
	}
	return one(rows)
}

func (r *repository) Create(ctx context.Context, item *Order) error {
	return r.db.Conn(ctx).
		QueryRow(ctx, "INSERT INTO orders (name) VALUES ($1) RETURNING id, created_at, updated_at", item.Name).
		Scan(&item.ID, &item.CreatedAt, &item.UpdatedAt)
}

func (r *repository) Update(ctx context.Context, id uuid.UUID, changes Changes) (*Order, error) {
	// coalesce keeps the column of a member the changes leave out (nil).
	rows, err := r.db.Conn(ctx).Query(ctx,
		"UPDATE orders SET name = coalesce($2, name), updated_at = now() "+
			"WHERE id = $1 AND deleted_at IS NULL RETURNING "+columns,
		id, changes.Name)
	if err != nil {
		return nil, err
	}
	return one(rows)
}

func (r *repository) Delete(ctx context.Context, id uuid.UUID) error {
	tag, err := r.db.Conn(ctx).Exec(ctx,
		"UPDATE orders SET deleted_at = now() WHERE id = $1 AND deleted_at IS NULL", id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// one reads the one Order a query returns, or ErrNotFound when it returns
// none.
func one(rows pgx.Rows) (*Order, error) {
	item, err := pgx.CollectExactlyOneRow(rows, pgx.RowToAddrOfStructByPos[Order])
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return item, err
}

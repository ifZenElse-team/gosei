package orders

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/ifzenelse-team/gosei/data"
)

// repository stores the module's data in PostgreSQL.
//
// Every query goes through db.Conn(ctx): it returns the transaction the
// context carries, if the caller started one with db.Tx, and the pool
// otherwise. The repository does I/O only; decisions belong to the service.
//
// The queries are written by hand here. To generate them with sqlc instead,
// pass db.Conn(ctx) to the generated constructor: it satisfies sqlc's DBTX.
type repository struct {
	db *data.DB
}

const columns = "id, name, created_at"

func (r *repository) List(ctx context.Context, limit, offset int) ([]*Order, int64, error) {
	rows, err := r.db.Conn(ctx).Query(ctx,
		"SELECT "+columns+" FROM orders ORDER BY id LIMIT $1 OFFSET $2", limit, offset)
	if err != nil {
		return nil, 0, err
	}
	// Columns are mapped to the fields of Order by position.
	items, err := pgx.CollectRows(rows, pgx.RowToAddrOfStructByPos[Order])
	if err != nil {
		return nil, 0, err
	}

	var total int64
	if err := r.db.Conn(ctx).QueryRow(ctx, "SELECT count(*) FROM orders").Scan(&total); err != nil {
		return nil, 0, err
	}
	return items, total, nil
}

func (r *repository) Get(ctx context.Context, id int64) (*Order, error) {
	var item Order
	err := r.db.Conn(ctx).
		QueryRow(ctx, "SELECT "+columns+" FROM orders WHERE id = $1", id).
		Scan(&item.ID, &item.Name, &item.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &item, nil
}

func (r *repository) Create(ctx context.Context, item *Order) error {
	return r.db.Conn(ctx).
		QueryRow(ctx, "INSERT INTO orders (name) VALUES ($1) RETURNING id, created_at", item.Name).
		Scan(&item.ID, &item.CreatedAt)
}

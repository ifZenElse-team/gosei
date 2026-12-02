package orders

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"

	"github.com/ifzenelse-team/gosei/data/gormdb"
)

// repository stores the module's data in PostgreSQL through GORM.
//
// Every query goes through orm.Conn(ctx): it returns the transaction the
// context carries, if the caller started one with orm.Tx, and a regular
// session otherwise. The repository does I/O only; decisions belong to the
// service.
type repository struct {
	orm *gormdb.DB
}

// row is how a order is stored. It is separate from the domain model, so
// that the table and the logic can change independently. The table itself is
// created by the migrations of the module, not by AutoMigrate.
type row struct {
	ID        int64 `gorm:"primaryKey"`
	Name      string
	CreatedAt time.Time
}

func (row) TableName() string { return "orders" }

func (r row) toDomain() *Order {
	return &Order{ID: r.ID, Name: r.Name, CreatedAt: r.CreatedAt}
}

func (r *repository) List(ctx context.Context, limit, offset int) ([]*Order, int64, error) {
	var rows []row
	if err := r.orm.Conn(ctx).Order("id").Limit(limit).Offset(offset).Find(&rows).Error; err != nil {
		return nil, 0, err
	}
	var total int64
	if err := r.orm.Conn(ctx).Model(&row{}).Count(&total).Error; err != nil {
		return nil, 0, err
	}
	items := make([]*Order, len(rows))
	for i, rw := range rows {
		items[i] = rw.toDomain()
	}
	return items, total, nil
}

func (r *repository) Get(ctx context.Context, id int64) (*Order, error) {
	var rw row
	err := r.orm.Conn(ctx).First(&rw, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return rw.toDomain(), nil
}

func (r *repository) Create(ctx context.Context, item *Order) error {
	rw := row{Name: item.Name}
	if err := r.orm.Conn(ctx).Create(&rw).Error; err != nil {
		return err
	}
	item.ID, item.CreatedAt = rw.ID, rw.CreatedAt
	return nil
}

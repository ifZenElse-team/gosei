package orders

import (
	"context"
	"errors"
	"time"
)

// ErrNotFound is returned when there is no order with the requested id.
var ErrNotFound = errors.New("orders: order not found")

// Order is the domain model of the module.
type Order struct {
	ID        int64
	Name      string
	CreatedAt time.Time
}

// Repository is the storage the service needs. It is declared here, by its
// consumer; repository.go implements it.
type Repository interface {
	// List returns one page, oldest first, and the total number of items.
	List(ctx context.Context, limit, offset int) ([]*Order, int64, error)
	// Get returns ErrNotFound when there is no such order.
	Get(ctx context.Context, id int64) (*Order, error)
	// Create stores item and fills in its ID and CreatedAt.
	Create(ctx context.Context, item *Order) error
}

// Service holds the logic of the module. It knows nothing about HTTP and
// nothing about how the data is stored.
type Service struct {
	repo Repository
}

// NewService creates the service.
func NewService(repo Repository) *Service {
	return &Service{repo: repo}
}

// List returns one page, oldest first, and the total number of items.
func (s *Service) List(ctx context.Context, limit, offset int) ([]*Order, int64, error) {
	return s.repo.List(ctx, limit, offset)
}

// Get returns the order with the given id, or ErrNotFound.
func (s *Service) Get(ctx context.Context, id int64) (*Order, error) {
	return s.repo.Get(ctx, id)
}

// Create stores a new order.
func (s *Service) Create(ctx context.Context, name string) (*Order, error) {
	item := &Order{Name: name}
	if err := s.repo.Create(ctx, item); err != nil {
		return nil, err
	}
	return item, nil
}

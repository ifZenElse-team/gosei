package core

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

var (
	// ErrNotFound is returned when there is no live order with the requested id:
	// none was created with it, or it was deleted.
	ErrNotFound = errors.New("orders: order not found")
	// ErrNoChanges is returned for an update that gives nothing to change.
	ErrNoChanges = errors.New("orders: the update changes nothing")
	// ErrBlankName is returned for a name of spaces only: a rule of the
	// service, which the tags of the API cannot express.
	ErrBlankName = errors.New("orders: the name is blank")
)

// Order is the domain model of the module.
type Order struct {
	ID        uuid.UUID
	Name      string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Changes are the changes of an update: a nil member is left as it is.
type Changes struct {
	Name *string
}

// empty reports whether the changes change nothing.
func (c Changes) empty() bool { return c.Name == nil }

// Repository is the storage the service needs. It is declared here, by its
// consumer; repository.go implements it.
//
// A order is deleted softly: it is kept, marked deleted, and from then on
// every method acts as if it did not exist.
type Repository interface {
	// List returns one page of the live items, newest first (the ID breaks
	// ties), and the number of live items.
	List(ctx context.Context, limit, offset int) ([]*Order, int64, error)
	// Get returns ErrNotFound when there is no live order with the id.
	Get(ctx context.Context, id uuid.UUID) (*Order, error)
	// Create stores item and fills in its ID, CreatedAt and UpdatedAt.
	Create(ctx context.Context, item *Order) error
	// Update applies the changes to the live order with the id, sets its
	// UpdatedAt and returns it; ErrNotFound when there is none.
	Update(ctx context.Context, id uuid.UUID, changes Changes) (*Order, error)
	// Delete marks the live order with the id deleted; ErrNotFound when
	// there is none.
	Delete(ctx context.Context, id uuid.UUID) error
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

// List returns one page, newest first, and the total number of items.
func (s *Service) List(ctx context.Context, limit, offset int) ([]*Order, int64, error) {
	return s.repo.List(ctx, limit, offset)
}

// Get returns the order with the given id, or ErrNotFound.
func (s *Service) Get(ctx context.Context, id uuid.UUID) (*Order, error) {
	return s.repo.Get(ctx, id)
}

// Create stores a new order. The name is stored without the spaces
// around it; ErrBlankName when nothing else is left.
func (s *Service) Create(ctx context.Context, name string) (*Order, error) {
	name, err := cleanName(name)
	if err != nil {
		return nil, err
	}
	item := &Order{Name: name}
	if err := s.repo.Create(ctx, item); err != nil {
		return nil, err
	}
	return item, nil
}

// Update changes the order with the given id: ErrNoChanges when the
// changes give nothing to change, ErrNotFound when there is no such order.
func (s *Service) Update(ctx context.Context, id uuid.UUID, changes Changes) (*Order, error) {
	if changes.empty() {
		return nil, ErrNoChanges
	}
	if changes.Name != nil {
		name, err := cleanName(*changes.Name)
		if err != nil {
			return nil, err
		}
		changes.Name = &name
	}
	return s.repo.Update(ctx, id, changes)
}

// cleanName returns the name without the spaces around it, or ErrBlankName
// when nothing else is left.
func cleanName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", ErrBlankName
	}
	return name, nil
}

// Delete deletes the order with the given id, or returns ErrNotFound.
func (s *Service) Delete(ctx context.Context, id uuid.UUID) error {
	return s.repo.Delete(ctx, id)
}

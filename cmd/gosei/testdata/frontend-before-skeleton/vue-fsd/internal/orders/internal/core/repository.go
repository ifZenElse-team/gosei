package core

import (
	"bytes"
	"context"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
)

// repository keeps the module's data in memory: enough to run and test the
// module, lost on restart. Replace it with a database-backed one when the
// application gets a database; the service will not notice.
//
// It behaves as the database-backed ones do: the IDs are random UUIDs, a
// deleted item is kept but left out of everything, and the list is newest
// first with the ID breaking ties, compared byte by byte like PostgreSQL
// compares UUIDs. It hands out copies, so that what a caller does with an
// item does not change the stored one.
type repository struct {
	mu    sync.RWMutex
	items map[uuid.UUID]*stored
}

// stored is an item and the time it was deleted, zero while it is live.
type stored struct {
	item      Order
	deletedAt time.Time
}

// NewRepository returns the storage of the module in memory.
func NewRepository() Repository {
	return &repository{items: map[uuid.UUID]*stored{}}
}

func (r *repository) List(_ context.Context, limit, offset int) ([]*Order, int64, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	var live []*Order
	for _, s := range r.items {
		if s.deletedAt.IsZero() {
			item := s.item
			live = append(live, &item)
		}
	}
	slices.SortFunc(live, func(a, b *Order) int {
		if c := b.CreatedAt.Compare(a.CreatedAt); c != 0 {
			return c
		}
		return bytes.Compare(b.ID[:], a.ID[:])
	})
	total := int64(len(live))
	if offset >= len(live) {
		return []*Order{}, total, nil
	}
	return live[offset:min(offset+limit, len(live))], total, nil
}

func (r *repository) Get(_ context.Context, id uuid.UUID) (*Order, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	s, ok := r.items[id]
	if !ok || !s.deletedAt.IsZero() {
		return nil, ErrNotFound
	}
	item := s.item
	return &item, nil
}

func (r *repository) Create(_ context.Context, item *Order) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	now := time.Now().UTC()
	item.ID, item.CreatedAt, item.UpdatedAt = uuid.New(), now, now
	r.items[item.ID] = &stored{item: *item}
	return nil
}

func (r *repository) Update(_ context.Context, id uuid.UUID, changes Changes) (*Order, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	s, ok := r.items[id]
	if !ok || !s.deletedAt.IsZero() {
		return nil, ErrNotFound
	}
	if changes.Name != nil {
		s.item.Name = *changes.Name
	}
	s.item.UpdatedAt = time.Now().UTC()
	item := s.item
	return &item, nil
}

func (r *repository) Delete(_ context.Context, id uuid.UUID) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	s, ok := r.items[id]
	if !ok || !s.deletedAt.IsZero() {
		return ErrNotFound
	}
	s.deletedAt = time.Now().UTC()
	return nil
}

package idempotency_test

import (
	"sync"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei/idempotency"
	"github.com/ifzenelse-team/gosei/idempotency/idempotencytest"
)

func TestMemory(t *testing.T) {
	idempotencytest.RunStoreTests(t, func(t *testing.T) idempotencytest.Harness {
		var mu sync.Mutex
		now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
		clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
		return idempotencytest.Harness{
			Store:  idempotency.NewMemory(clock),
			Expire: func(*testing.T) { mu.Lock(); now = now.Add(2 * time.Hour); mu.Unlock() },
		}
	})
}

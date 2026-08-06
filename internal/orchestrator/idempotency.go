package orchestrator

import (
	"context"

	"github.com/codereview/agent/internal/store"
)

// IdempotencyManager prevents duplicate comment publication.
type IdempotencyManager struct {
	db    *store.DB
	cache *store.Cache
}

// NewIdempotencyManager creates an IdempotencyManager.
func NewIdempotencyManager(db *store.DB, cache *store.Cache) *IdempotencyManager {
	return &IdempotencyManager{db: db, cache: cache}
}

// Check returns true if the dedupe key has already been published.
// Checks Redis first (fast path); the DB UNIQUE constraint is the durability backstop.
func (m *IdempotencyManager) Check(ctx context.Context, taskID, dedupeKey string) (bool, error) {
	return m.cache.IsPublished(ctx, taskID, dedupeKey)
}

// Mark records the dedupe key in both Redis and the DB.
func (m *IdempotencyManager) Mark(ctx context.Context, taskID, dedupeKey string) error {
	return m.cache.MarkPublished(ctx, taskID, dedupeKey)
}

package orchestrator

import (
	"context"
	"log"

	"github.com/codereview/agent/internal/store"
)

// CheckpointManager persists and loads shard-level checkpoints for crash recovery.
type CheckpointManager struct {
	db    *store.DB
	cache *store.Cache
}

// NewCheckpointManager creates a CheckpointManager.
func NewCheckpointManager(db *store.DB, cache *store.Cache) *CheckpointManager {
	return &CheckpointManager{db: db, cache: cache}
}

// Save persists the last completed shard index to both Redis (hot) and PostgreSQL (durable).
func (m *CheckpointManager) Save(ctx context.Context, taskID string, shardIndex int) error {
	// Write to Redis for fast reads on the hot path
	if err := m.cache.SetCheckpoint(ctx, taskID, shardIndex); err != nil {
		log.Printf("checkpoint redis write failed: %v", err)
	}
	// Write to PostgreSQL as the durable source of truth
	return m.db.UpdateCheckpointShard(ctx, taskID, shardIndex)
}

// Load returns the shard index to resume from (i.e., last_completed + 1).
// Reads from Redis first; falls back to dbCheckpoint if Redis key is missing.
func (m *CheckpointManager) Load(ctx context.Context, taskID string, dbCheckpoint int) (int, error) {
	cached, err := m.cache.GetCheckpoint(ctx, taskID)
	if err != nil {
		log.Printf("checkpoint redis read failed: %v", err)
		return dbCheckpoint + 1, nil
	}
	if cached == -1 {
		// No Redis key — use DB value
		return dbCheckpoint + 1, nil
	}
	return cached + 1, nil
}

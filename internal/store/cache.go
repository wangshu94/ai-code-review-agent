package store

import (
	"context"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	// QueuePending is the Redis list key for pending tasks.
	QueuePending = "queue:pending"
	// QueueProcessing is the Redis list key for in-flight tasks.
	QueueProcessing = "queue:processing"

	checkpointTTL    = 24 * time.Hour
	idempotencyTTL   = 7 * 24 * time.Hour
)

// Cache wraps a Redis client with helpers for queue, checkpoint, and idempotency.
type Cache struct {
	client *redis.Client
}

// NewCache creates a new Cache connected to the given Redis URL.
func NewCache(ctx context.Context, redisURL string) (*Cache, error) {
	opts, err := redis.ParseURL(redisURL)
	if err != nil {
		return nil, fmt.Errorf("parse redis URL: %w", err)
	}
	client := redis.NewClient(opts)
	if _, err := client.Ping(ctx).Result(); err != nil {
		return nil, fmt.Errorf("redis ping: %w", err)
	}
	return &Cache{client: client}, nil
}

// Close closes the Redis connection.
func (c *Cache) Close() error {
	return c.client.Close()
}

// EnqueueTask pushes a task ID to the pending queue (LPUSH).
func (c *Cache) EnqueueTask(ctx context.Context, taskID string) error {
	return c.client.LPush(ctx, QueuePending, taskID).Err()
}

// DequeueTask atomically moves one task ID from pending to processing (LMOVE).
// Returns ("", nil) if the queue is empty.
func (c *Cache) DequeueTask(ctx context.Context, timeout time.Duration) (string, error) {
	result, err := c.client.BLMove(ctx, QueuePending, QueueProcessing, "RIGHT", "LEFT", timeout).Result()
	if err == redis.Nil {
		return "", nil
	}
	return result, err
}

// AckTask removes a task ID from the processing list once fully handled.
func (c *Cache) AckTask(ctx context.Context, taskID string) error {
	return c.client.LRem(ctx, QueueProcessing, 0, taskID).Err()
}

// ListProcessingTasks returns all task IDs currently in the processing list.
func (c *Cache) ListProcessingTasks(ctx context.Context) ([]string, error) {
	return c.client.LRange(ctx, QueueProcessing, 0, -1).Result()
}

// SetCheckpoint stores the last completed shard index for a task.
func (c *Cache) SetCheckpoint(ctx context.Context, taskID string, shardIndex int) error {
	key := fmt.Sprintf("checkpoint:%s", taskID)
	return c.client.Set(ctx, key, shardIndex, checkpointTTL).Err()
}

// GetCheckpoint retrieves the last completed shard index for a task.
// Returns (-1, nil) if no checkpoint exists.
func (c *Cache) GetCheckpoint(ctx context.Context, taskID string) (int, error) {
	key := fmt.Sprintf("checkpoint:%s", taskID)
	val, err := c.client.Get(ctx, key).Int()
	if err == redis.Nil {
		return -1, nil
	}
	return val, err
}

// MarkPublished records a comment's dedupe key in the idempotency set.
func (c *Cache) MarkPublished(ctx context.Context, taskID, dedupeKey string) error {
	key := fmt.Sprintf("published:%s", taskID)
	pipe := c.client.TxPipeline()
	pipe.SAdd(ctx, key, dedupeKey)
	pipe.Expire(ctx, key, idempotencyTTL)
	_, err := pipe.Exec(ctx)
	return err
}

// IsPublished returns true if the dedupe key is already in the idempotency set.
func (c *Cache) IsPublished(ctx context.Context, taskID, dedupeKey string) (bool, error) {
	key := fmt.Sprintf("published:%s", taskID)
	return c.client.SIsMember(ctx, key, dedupeKey).Result()
}

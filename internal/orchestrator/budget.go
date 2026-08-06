package orchestrator

import (
	"context"
	"log"

	"github.com/codereview/agent/internal/config"
	"github.com/codereview/agent/internal/llmgateway"
	"github.com/codereview/agent/internal/store"
)

// BudgetGuard manages per-task LLM cost_units budgets.
type BudgetGuard struct {
	db  *store.DB
	gw  *llmgateway.Gateway
	cfg *config.Config
}

// NewBudgetGuard creates a BudgetGuard.
func NewBudgetGuard(db *store.DB, gw *llmgateway.Gateway, cfg *config.Config) *BudgetGuard {
	return &BudgetGuard{db: db, gw: gw, cfg: cfg}
}

// Tier computes the current budget tier for a task.
func (b *BudgetGuard) Tier(ctx context.Context, task *store.ReviewTask) llmgateway.BudgetTier {
	if task.BudgetLimit == 0 {
		return llmgateway.TierNormal
	}
	ratio := float64(task.BudgetUsed) / float64(task.BudgetLimit)

	var tier llmgateway.BudgetTier
	switch {
	case ratio >= b.cfg.BudgetStopThreshold:
		tier = llmgateway.TierStop
	case ratio >= b.cfg.BudgetDegradeThreshold:
		tier = llmgateway.TierDegrade
	case ratio >= b.cfg.BudgetCompressThreshold:
		tier = llmgateway.TierCompress
	default:
		tier = llmgateway.TierNormal
	}

	if tier > llmgateway.TierNormal {
		log.Printf("Task %s budget tier: %v (used %d/%d)", task.ID, tier, task.BudgetUsed, task.BudgetLimit)
	}
	return tier
}

// Consume atomically increments budget_used in DB and updates the in-memory task.
func (b *BudgetGuard) Consume(ctx context.Context, task *store.ReviewTask, costUnits int64) error {
	newUsed, err := b.db.IncrementBudgetUsed(ctx, task.ID, costUnits)
	if err != nil {
		return err
	}
	task.BudgetUsed = newUsed
	return nil
}

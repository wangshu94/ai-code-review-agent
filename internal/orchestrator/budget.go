package orchestrator

import (
	"context"
	"log/slog"

	"github.com/codereview/agent/internal/config"
	"github.com/codereview/agent/internal/llmgateway"
	"github.com/codereview/agent/internal/logger"
	"github.com/codereview/agent/internal/store"
)

// overshootTolerance is the maximum allowed budget overshoot factor.
// A value of 1.10 means we allow up to 10% over budget_limit.
const overshootTolerance = 1.10

// BudgetGuard manages per-task LLM cost_units budgets.
type BudgetGuard struct {
	db *store.DB
	gw       *llmgateway.Gateway
	cfg      *config.Config
	registry *config.ModelRegistry // nil = legacy mode
}

// NewBudgetGuard creates a BudgetGuard.
func NewBudgetGuard(db *store.DB, gw *llmgateway.Gateway, cfg *config.Config) *BudgetGuard {
	return &BudgetGuard{db: db, gw: gw, cfg: cfg}
}

// NewBudgetGuardWithRegistry creates a BudgetGuard that uses the model registry
// for EnsureAffordable's chain-walking logic.
func NewBudgetGuardWithRegistry(db *store.DB, gw *llmgateway.Gateway, cfg *config.Config, registry *config.ModelRegistry) *BudgetGuard {
	return &BudgetGuard{db: db, gw: gw, cfg: cfg, registry: registry}
}

// Tier computes the current budget tier for a task (legacy method, kept for backward compat).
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
		logger.Default.Info("budget tier changed",
			slog.String(logger.KeyTaskID, task.ID),
			slog.Int64("budget_used", task.BudgetUsed),
			slog.Int64("budget_limit", task.BudgetLimit),
			slog.Int("tier", int(tier)))
	}
	return tier
}

// EnsureAffordable performs a pre-call cost estimate and, if the selected endpoint
// would exceed the remaining budget (with tolerance), walks down the model chain
// to find a cheaper endpoint that fits.
//
// Estimation formula:
//   estimatedInput= len(userPrompt) /4(1token≈ 4 chars)
//   estimatedOutput = endpoint.MaxContextTokens / 4  (pessimistic: assume max output)
//   estimate = (estimatedInput * InputRate + estimatedOutput * OutputRate) / 1000
//
// If budget.Used + estimate > budget.Limit * overshootTolerance, we walk
// model_chain to find the next cheaper entry (higher quality_rank).
// Returns (_, false) if no affordable endpoint exists — caller should skip LLM.
func (b *BudgetGuard) EnsureAffordable(task *store.ReviewTask, endpoint config.ModelEndpoint, userPrompt string) (config.ModelEndpoint, bool) {
	if b.registry == nil || task.BudgetLimit == 0 {
		return endpoint, true // no registry or unlimited budget
	}

	currentEndpoint := endpoint
	for {
		estimate := estimateCost(userPrompt, currentEndpoint)
		ceiling := int64(float64(task.BudgetLimit) * overshootTolerance)

		if task.BudgetUsed+estimate <= ceiling {
			return currentEndpoint, true // fits within tolerance
		}

		// Walk down the chain to find a cheaper endpoint.
		nextEndpoint, found := nextCheaperEndpoint(b.registry, currentEndpoint)
		if !found {
			return config.ModelEndpoint{}, false // chain exhausted
		}
		currentEndpoint = nextEndpoint
	}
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

// estimateCost returns a pessimistic cost estimate for calling the given endpoint
// with the provided prompt.
func estimateCost(userPrompt string, endpoint config.ModelEndpoint) int64 {
	estimatedInput := int64(len(userPrompt) / 4)
	estimatedOutput := int64(endpoint.MaxContextTokens / 4) // pessimistic: assume max output
	return (estimatedInput*endpoint.InputRate + estimatedOutput*endpoint.OutputRate) / 1000
}

// nextCheaperEndpoint returns the model chain entry with the next higher quality_rank
// (= cheaper model) after the current endpoint.
func nextCheaperEndpoint(registry *config.ModelRegistry, current config.ModelEndpoint) (config.ModelEndpoint, bool) {
	// Find current entry's quality_rank.
	currentRank := -1
	for _, e := range registry.ModelChain {
		if e.ID == current.ModelID {
			currentRank = e.QualityRank
			break
		}
	}
	if currentRank == -1 {
		return config.ModelEndpoint{}, false
	}

	// Find the entry with the smallest quality_rank that is still > currentRank.
	var best *config.ModelEntry
	for i := range registry.ModelChain {
		e := &registry.ModelChain[i]
		if !e.Enabled || e.QualityRank <= currentRank {
			continue
		}
		if best == nil || e.QualityRank < best.QualityRank {
			best = e
		}
	}
	if best == nil {
		return config.ModelEndpoint{}, false
	}

	provider, ok := registry.ProviderByID(best.ProviderID)
	if !ok {
		return config.ModelEndpoint{}, false
	}
	return config.ModelEndpoint{
		ModelID:          best.ID,
		Model:            best.Model,
		Provider:         provider,
		InputRate:        best.InputRate,
		OutputRate:       best.OutputRate,
		MaxContextTokens: best.MaxContextTokens,
	}, true
}

// ModelEntryRef is an alias used by nextCheaperEndpoint.
type ModelEntryRef = config.ModelEntry

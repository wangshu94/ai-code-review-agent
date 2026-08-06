package engine

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/codereview/agent/internal/config"
	"github.com/codereview/agent/internal/llmgateway"
	"github.com/codereview/agent/internal/logger"
)

// PromptRunner executes LLM calls with retry and budget awareness.
type PromptRunner struct {
	gateway  *llmgateway.Gateway
	maxRetry int
}

// NewPromptRunner creates a PromptRunner.
func NewPromptRunner(gw *llmgateway.Gateway) *PromptRunner {
	return &PromptRunner{gateway: gw, maxRetry: 3}
}

// RunResult is the output from a single LLM invocation.
type RunResult struct {
	Content      string
	ToolCalls    []llmgateway.ToolCall
	FinishReason string
	Model        string
	InputTokens  int
	OutputTokens int
	CostUnits    int64
}

// Run calls the LLM using the legacy single-provider path (BudgetTier-based).
// Returns llmgateway.ErrBudgetExceeded without retrying if budget tier is Stop.
func (p *PromptRunner) Run(ctx context.Context, req llmgateway.CompletionRequest) (*RunResult, error) {
	if req.BudgetCtx.Tier == llmgateway.TierStop {
		return nil, llmgateway.ErrBudgetExceeded
	}
	return p.runWithRetry(ctx, func() (*llmgateway.CompletionResponse, error) {
		return p.gateway.Complete(ctx, req)
	})
}

// RunWithEndpoint calls the LLM using the registry-based multi-provider path.
// The endpoint determines which provider/model is used and the cost rates applied.
func (p *PromptRunner) RunWithEndpoint(ctx context.Context, endpoint config.ModelEndpoint, req llmgateway.CompletionRequest) (*RunResult, error) {
	return p.runWithRetry(ctx, func() (*llmgateway.CompletionResponse, error) {
		return p.gateway.CompleteWithEndpoint(ctx, endpoint, req)
	})
}

// runWithRetry executes the given call function with exponential backoff.
func (p *PromptRunner) runWithRetry(ctx context.Context, callFn func() (*llmgateway.CompletionResponse, error)) (*RunResult, error) {
	var lastErr error
	for attempt := 1; attempt <= p.maxRetry; attempt++ {
		resp, err := callFn()
		if err == nil {
			return &RunResult{
				Content:      resp.Content,
				ToolCalls:    resp.ToolCalls,
				FinishReason: resp.FinishReason,
				Model:        resp.Model,
				InputTokens:  resp.InputTokens,
				OutputTokens: resp.OutputTokens,
				CostUnits:    resp.CostUnits,
			}, nil
		}
		lastErr = err
		if err == llmgateway.ErrBudgetExceeded {
			return nil, err
		}
		wait := time.Duration(1<<uint(attempt-1)) * time.Second
		logger.Default.Warn("LLM call failed, retrying",
			slog.Int("attempt", attempt),
			slog.Int("max_retry", p.maxRetry),
			slog.Duration("wait", wait),
			logger.Err(err))
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
	}
	return nil, fmt.Errorf("llm call failed after %d attempts: %w", p.maxRetry, lastErr)
}

package engine

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/codereview/agent/internal/llmgateway"
)

// PromptRunner executes LLM calls with retry and budget awareness.
type PromptRunner struct {
	gateway*llmgateway.Gateway
	maxRetry int
}

// NewPromptRunner creates aPromptRunner.
func NewPromptRunner(gw *llmgateway.Gateway) *PromptRunner {
	return &PromptRunner{gateway: gw, maxRetry: 3}
}

// RunResult is the output from a single LLM invocation.
type RunResult struct {
	Content string
	Model        string
	InputTokens  int
	OutputTokens int
	CostUnits    int64
}

// Run calls the LLM with retries, returning the response or an error.
// Returns llmgateway.ErrBudgetExceeded without retrying if budget is exhausted.
func (p *PromptRunner) Run(ctx context.Context, req llmgateway.CompletionRequest) (*RunResult, error) {
	if req.BudgetCtx.Tier == llmgateway.TierStop {
		return nil, llmgateway.ErrBudgetExceeded
	}

	var lastErr error
	for attempt := 1; attempt <= p.maxRetry; attempt++ {
		resp, err := p.gateway.Complete(ctx, req)
		if err == nil {
			return &RunResult{
				Content:      resp.Content,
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
		// Exponential backoff: 1s, 2s, 4s
		wait := time.Duration(1<<uint(attempt-1)) * time.Second
		log.Printf("LLM attempt %d/%d failed: %v — retrying in %s", attempt, p.maxRetry, err, wait)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
	}
	return nil, fmt.Errorf("llm call failed after %d attempts: %w", p.maxRetry, lastErr)
}

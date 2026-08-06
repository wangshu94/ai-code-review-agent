package llmgateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// BudgetTier represents the current budget consumption tier for a task.
type BudgetTier int

const (
	TierNormal BudgetTier = iota // 0–60%
	TierCompress// 60–80%: compress context
	TierDegrade                    // 80–100%: use lightweight model
	TierStop                       // >100%: no LLM calls
)

// BudgetContext carries budget state into a completion request.
type BudgetContext struct {
	TaskID       string
	BudgetLimit  int64
	BudgetUsed   int64
	Tier         BudgetTier
}

// CompletionRequest is the input to a single LLM call.
type CompletionRequest struct {
	TaskID       string
	ShardID      string
	SystemPrompt string
	UserPrompt   string
	MaxTokens    int
	BudgetCtx    BudgetContext
}

// CompletionResponse is the output from a single LLM call.
type CompletionResponse struct {
	Content string
	Model        string
	InputTokens  int
	OutputTokens int
	CostUnits    int64
}

// ModelRates holds cost_units per 1k tokens for a model.
type ModelRates struct {
	InputRate  int64 // cost_units per 1k input tokens
	OutputRate int64 // cost_units per 1k output tokens
}

// Config holds LLM gateway configuration.
type Config struct {
	APIKey            string
	BaseURL           string
	PrimaryModel      string
	LightweightModel  string
	PrimaryRates      ModelRates
	LightweightRates  ModelRates
	HTTPTimeout       time.Duration
}

// DefaultConfig returns sensible defaults matching the design document.
func DefaultConfig(apiKey, baseURL, primaryModel, lightweightModel string) Config {
	return Config{
		APIKey:           apiKey,
		BaseURL:          baseURL,
		PrimaryModel:     primaryModel,
		LightweightModel: lightweightModel,
		PrimaryRates:     ModelRates{InputRate: 120, OutputRate: 480},
		LightweightRates: ModelRates{InputRate: 40, OutputRate: 160},
		HTTPTimeout:      120 * time.Second,
	}
}

// Gateway is the LLM abstraction layer.
type Gateway struct {
	cfg Config
	client *http.Client
}

// NewGateway creates a Gateway with the given configuration.
func NewGateway(cfg Config) *Gateway {
	return &Gateway{
		cfg:    cfg,
		client: &http.Client{Timeout: cfg.HTTPTimeout},
	}
}

// openAIRequest matches the OpenAI-compatible chat completions request shape.
type openAIRequest struct {
	Model     string          `json:"model"`
	Messages  []openAIMessage `json:"messages"`
	MaxTokens int             `json:"max_tokens,omitempty"`
}

type openAIMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type openAIResponse struct {
	Choices []struct {
		Message openAIMessage `json:"message"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
	Model string `json:"model"`
}

// ErrBudgetExceeded is returned when the budget tier is Stop.
var ErrBudgetExceeded = fmt.Errorf("llm call skipped: budget exceeded")

// Complete executes a single LLM completion, respecting budget tier.
func (g *Gateway) Complete(ctx context.Context, req CompletionRequest) (*CompletionResponse, error) {
	if req.BudgetCtx.Tier == TierStop {
		return nil, ErrBudgetExceeded
	}

	model := g.cfg.PrimaryModel
	rates := g.cfg.PrimaryRates
	if req.BudgetCtx.Tier == TierDegrade {
		model = g.cfg.LightweightModel
		rates = g.cfg.LightweightRates
	}

	userPrompt := req.UserPrompt
	if req.BudgetCtx.Tier == TierCompress {
		// Compress by keeping60% of the user prompt
		maxLen := int(float64(len(userPrompt)) * 0.6)
		if maxLen< len(userPrompt) {
			userPrompt = userPrompt[:maxLen] + "\n[context compressed due to budget]"
		}
	}

	maxTokens := req.MaxTokens
	if maxTokens == 0 {
		maxTokens = 2000
	}

	payload := openAIRequest{
		Model: model,
		Messages: []openAIMessage{
			{Role: "system", Content: req.SystemPrompt},
			{Role: "user", Content: userPrompt},
		},
		MaxTokens: maxTokens,
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost,
		g.cfg.BaseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("create http request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+g.cfg.APIKey)

	resp, err := g.client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("http do: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("llm api error %d: %s", resp.StatusCode, string(respBody))
	}

	var oaiResp openAIResponse
	if err := json.Unmarshal(respBody, &oaiResp); err != nil {
		return nil, fmt.Errorf("unmarshal response: %w", err)
	}

	content := ""
	if len(oaiResp.Choices) > 0 {
		content = oaiResp.Choices[0].Message.Content
	}

	inputTokens := oaiResp.Usage.PromptTokens
	outputTokens := oaiResp.Usage.CompletionTokens
	costUnits := computeCost(int64(inputTokens), int64(outputTokens), rates)

	return &CompletionResponse{
		Content:      content,
		Model:        model,
		InputTokens:  inputTokens,
		OutputTokens: outputTokens,
		CostUnits:    costUnits,
	}, nil
}

// EstimateCost returns an estimated cost_units for a call with given token counts and tier.
func (g *Gateway) EstimateCost(inputTokens, outputTokens int64, tier BudgetTier) int64 {
	rates := g.cfg.PrimaryRates
	if tier == TierDegrade {
		rates = g.cfg.LightweightRates
	}
	return computeCost(inputTokens, outputTokens, rates)
}

func computeCost(inputTokens, outputTokens int64, rates ModelRates) int64 {
	return (inputTokens*rates.InputRate)/1000 + (outputTokens*rates.OutputRate)/1000
}

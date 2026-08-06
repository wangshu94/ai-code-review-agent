package llmgateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/codereview/agent/internal/config"
)

//-------- Legacy types kept for backward compatibility --------
// These are still used by the old code path (env-var single-provider mode).
// They will be removed once all callers are migrated to the registry-based path.

type BudgetTier int

const (
	TierNormal BudgetTier = iota
	TierCompress
	TierDegrade
	TierStop
)

type BudgetContext struct {
	TaskID      string
	BudgetLimit int64
	BudgetUsed  int64
	Tier        BudgetTier
}

var ErrBudgetExceeded = fmt.Errorf("llm call skipped: budget exceeded")

// -------- Shared types --------

// CompletionRequest is the input to a single LLM call.
// In the new registry-based path, BudgetCtx is not used (caller passes ModelEndpoint).
type CompletionRequest struct {
	TaskID       string
	ShardID      string
	SystemPrompt string
	UserPrompt   string
	MaxTokens    int
	BudgetCtx    BudgetContext // legacy field; ignored in registry-based Complete
}

// CompletionResponse is the output from a single LLM call.
type CompletionResponse struct {
	Content string
	Model        string
	InputTokens  int
	OutputTokens int
	CostUnits    int64
}

// ModelRates holds cost_units per 1k tokens (legacy).
type ModelRates struct {
	InputRate  int64
	OutputRate int64
}

// -------- Legacy single-provider Gateway config --------

type Config struct {
	APIKey           string
	BaseURL          string
	PrimaryModel     string
	LightweightModel string
	PrimaryRates     ModelRates
	LightweightRates ModelRates
	HTTPTimeout      time.Duration
}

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

// -------- Gateway (multi-provider) --------

// Gateway is the LLM communication layer.
// It supports both the new registry-based path (Complete with ModelEndpoint)
// and the legacy single-provider path (Complete with BudgetTier in BudgetCtx).
type Gateway struct {
	// Legacy single-provider fields
	cfg Config
	client *http.Client

	// Registry-based multi-provider fields
	registry *config.ModelRegistry
	clients  map[string]*http.Client // key = provider ID
}

// NewGateway creates a Gateway using the legacy single-provider config.
func NewGateway(cfg Config) *Gateway {
	return &Gateway{
		cfg:    cfg,
		client: &http.Client{Timeout: cfg.HTTPTimeout},
	}
}

// NewRegistryGateway creates a Gateway backed by a ModelRegistry.
// Each provider in the registry gets its own http.Client.
func NewRegistryGateway(registry *config.ModelRegistry) *Gateway {
	clients := make(map[string]*http.Client, len(registry.Providers))
	for _, p := range registry.Providers {
		clients[p.ID] = &http.Client{Timeout: 120 * time.Second}
	}
	return &Gateway{
		registry: registry,
		clients:  clients,
	}
}

// -------- OpenAI-compatible wire types --------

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
		PromptTokens int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
	Model string `json:"model"`
}

// -------- Registry-based Complete--------

// CompleteWithEndpoint executes a single LLM call using the supplied ModelEndpoint.
// This is the preferred path when using the multi-provider registry.
func (g *Gateway) CompleteWithEndpoint(ctx context.Context, endpoint config.ModelEndpoint, req CompletionRequest) (*CompletionResponse, error) {
	client, ok := g.clients[endpoint.Provider.ID]
	if !ok {
		// Fall back to a plain client if the endpoint was constructed outside the registry.
		client = &http.Client{Timeout: 120 * time.Second}
	}

	maxTokens := req.MaxTokens
	if maxTokens == 0 {
		maxTokens = 2000
	}

	payload := openAIRequest{
		Model: endpoint.Model,
		Messages: []openAIMessage{
			{Role: "system", Content: req.SystemPrompt},
			{Role: "user", Content: req.UserPrompt},
		},
		MaxTokens: maxTokens,
	}

	respBody, err := doRequest(ctx, client, endpoint.Provider.BaseURL, endpoint.Provider.APIKey, payload)
	if err != nil {
		return nil, err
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
	costUnits := computeCost(int64(inputTokens), int64(outputTokens), endpoint.InputRate, endpoint.OutputRate)

	return &CompletionResponse{
		Content:      content,
		Model:        endpoint.Model,
		InputTokens:  inputTokens,
		OutputTokens: outputTokens,
		CostUnits:    costUnits,
	}, nil
}

// -------- Legacy single-provider Complete --------

// Complete executes a single LLM call using the legacy Config-based approach.
// Kept for backward compatibility; new code should use CompleteWithEndpoint.
func (g *Gateway) Complete(ctx context.Context, req CompletionRequest) (*CompletionResponse, error) {
	if req.BudgetCtx.Tier == TierStop {
		return nil, ErrBudgetExceeded
	}

	model := g.cfg.PrimaryModel
	inputRate := g.cfg.PrimaryRates.InputRate
	outputRate := g.cfg.PrimaryRates.OutputRate
	if req.BudgetCtx.Tier == TierDegrade {
		model = g.cfg.LightweightModel
		inputRate = g.cfg.LightweightRates.InputRate
		outputRate = g.cfg.LightweightRates.OutputRate
	}

	userPrompt := req.UserPrompt
	if req.BudgetCtx.Tier == TierCompress {
		maxLen := int(float64(len(userPrompt)) * 0.6)
		if maxLen < len(userPrompt) {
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

	respBody, err := doRequest(ctx, g.client, g.cfg.BaseURL, g.cfg.APIKey, payload)
	if err != nil {
		return nil, err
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
	costUnits := computeCost(int64(inputTokens), int64(outputTokens), inputRate, outputRate)

	return &CompletionResponse{
		Content:      content,
		Model:        model,
		InputTokens:  inputTokens,
		OutputTokens: outputTokens,
		CostUnits:    costUnits,
	}, nil
}

// EstimateCost returns an estimated cost_units for a call with given token counts.
func (g *Gateway) EstimateCost(inputTokens, outputTokens int64, tier BudgetTier) int64 {
	inputRate := g.cfg.PrimaryRates.InputRate
	outputRate := g.cfg.PrimaryRates.OutputRate
	if tier == TierDegrade {
		inputRate = g.cfg.LightweightRates.InputRate
		outputRate = g.cfg.LightweightRates.OutputRate
	}
	return computeCost(inputTokens, outputTokens, inputRate, outputRate)
}

// -------- Helpers --------

// doRequest performs an OpenAI-compatible POST to baseURL/chat/completions.
func doRequest(ctx context.Context, client *http.Client, baseURL, apiKey string, payload openAIRequest) ([]byte, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("create http request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)

	resp, err := client.Do(req)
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
	return respBody, nil
}

func computeCost(inputTokens, outputTokens, inputRate, outputRate int64) int64 {
	return (inputTokens*inputRate)/1000 + (outputTokens*outputRate)/1000
}

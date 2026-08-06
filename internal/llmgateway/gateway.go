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
// When Messages is non-empty it takes precedence over SystemPrompt/UserPrompt
// (used by the agentic tool-selection loop). Tools/ToolChoice enable function calling.
type CompletionRequest struct {
	TaskID       string
	ShardID      string
	SystemPrompt string
	UserPrompt   string
	MaxTokens    int
	BudgetCtx    BudgetContext // legacy field; ignored in registry-based Complete

	Messages   []Message      // when set, overrides System/User
	Tools      []FunctionSpec // function-calling tool catalog
	ToolChoice string         // "auto" | "none" | "required"
}

// FunctionSpec describes a tool the LLM may call via function calling.
type FunctionSpec struct {
	Name        string
	Description string
	Parameters  map[string]any // JSON Schema object
}

// ToolCall is a function call requested by the model.
type ToolCall struct {
	ID        string
	Name      string
	Arguments map[string]any // parsed from the JSON string; nil if unparseable
	ParseErr  string         // non-empty when Arguments could not be parsed
}

// Message is a single chat message (supports tool calls / results).
type Message struct {
	Role       string
	Content    string
	ToolCallID string   // for role=tool
	Name       string   // for role=tool (function name)
	ToolCalls  []ToolCall
}

// CompletionResponse is the output from a single LLM call.
type CompletionResponse struct {
	Content      string
	ToolCalls    []ToolCall
	FinishReason string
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

type openAITool struct {
	Type     string `json:"type"` // "function"
	Function struct {
		Name        string         `json:"name"`
		Description string         `json:"description"`
		Parameters  map[string]any `json:"parameters"`
	} `json:"function"`
}

type openAIToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"` // "function"
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"` // JSON string
	} `json:"function"`
}

type openAIRequest struct {
	Model     string          `json:"model"`
	Messages  []openAIMessage `json:"messages"`
	MaxTokens int             `json:"max_tokens,omitempty"`
	Tools     []openAITool    `json:"tools,omitempty"`
	ToolChoice string         `json:"tool_choice,omitempty"`
}

type openAIMessage struct {
	Role       string         `json:"role"`
	Content    string         `json:"content,omitempty"`
	ToolCallID string         `json:"tool_call_id,omitempty"`
	Name       string         `json:"name,omitempty"`
	ToolCalls  []openAIToolCall `json:"tool_calls,omitempty"`
}

type openAIResponse struct {
	Choices []struct {
		Message      openAIMessage `json:"message"`
		FinishReason string        `json:"finish_reason"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
	Model string `json:"model"`
}

// buildMessages converts a CompletionRequest into wire messages.
// When req.Messages is non-empty it is used directly; otherwise the
// SystemPrompt/UserPrompt pair is used.
func buildMessages(req CompletionRequest) []openAIMessage {
	if len(req.Messages) > 0 {
		msgs := make([]openAIMessage, 0, len(req.Messages))
		for _, m := range req.Messages {
			om := openAIMessage{Role: m.Role, Content: m.Content, ToolCallID: m.ToolCallID, Name: m.Name}
			if len(m.ToolCalls) > 0 {
				om.ToolCalls = make([]openAIToolCall, 0, len(m.ToolCalls))
				for _, tc := range m.ToolCalls {
					args, _ := json.Marshal(tc.Arguments)
					om.ToolCalls = append(om.ToolCalls, openAIToolCall{
						ID:   tc.ID,
						Type: "function",
						Function: struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						}{Name: tc.Name, Arguments: string(args)},
					})
				}
			}
			msgs = append(msgs, om)
		}
		return msgs
	}
	return []openAIMessage{
		{Role: "system", Content: req.SystemPrompt},
		{Role: "user", Content: req.UserPrompt},
	}
}

// buildTools converts FunctionSpec catalog into wire tools.
func buildTools(tools []FunctionSpec) []openAITool {
	if len(tools) == 0 {
		return nil
	}
	out := make([]openAITool, 0, len(tools))
	for _, t := range tools {
		ot := openAITool{Type: "function"}
		ot.Function.Name = t.Name
		ot.Function.Description = t.Description
		if t.Parameters == nil {
			ot.Function.Parameters = map[string]any{"type": "object", "properties": map[string]any{}}
		} else {
			ot.Function.Parameters = t.Parameters
		}
		out = append(out, ot)
	}
	return out
}

// parseToolCalls decodes wire tool_calls into ToolCall values.
func parseToolCalls(calls []openAIToolCall) []ToolCall {
	if len(calls) == 0 {
		return nil
	}
	out := make([]ToolCall, 0, len(calls))
	for _, c := range calls {
		tc := ToolCall{ID: c.ID, Name: c.Function.Name}
		if c.Function.Arguments != "" {
			var m map[string]any
			if err := json.Unmarshal([]byte(c.Function.Arguments), &m); err != nil {
				tc.Arguments = nil
				tc.ParseErr = err.Error()
			} else {
				tc.Arguments = m
			}
		}
		out = append(out, tc)
	}
	return out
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
		Model:     endpoint.Model,
		Messages:  buildMessages(req),
		MaxTokens: maxTokens,
		Tools:     buildTools(req.Tools),
		ToolChoice: req.ToolChoice,
	}

	respBody, err := doRequest(ctx, client, endpoint.Provider.BaseURL, endpoint.Provider.APIKey, payload)
	if err != nil {
		return nil, err
	}

	oaiResp, err := decodeResponse(respBody)
	if err != nil {
		return nil, err
	}

	content := ""
	var toolCalls []ToolCall
	if len(oaiResp.Choices) > 0 {
		content = oaiResp.Choices[0].Message.Content
		toolCalls = parseToolCalls(oaiResp.Choices[0].Message.ToolCalls)
	}

	inputTokens := oaiResp.Usage.PromptTokens
	outputTokens := oaiResp.Usage.CompletionTokens
	costUnits := computeCost(int64(inputTokens), int64(outputTokens), endpoint.InputRate, endpoint.OutputRate)

	return &CompletionResponse{
		Content:      content,
		ToolCalls:    toolCalls,
		FinishReason: firstFinishReason(oaiResp),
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

	// Compress tier shortens the user prompt. Applied to the request copy so that
	// buildMessages below sees the truncated text.
	if req.BudgetCtx.Tier == TierCompress {
		maxLen := int(float64(len(req.UserPrompt)) * 0.6)
		if maxLen < len(req.UserPrompt) {
			req.UserPrompt = req.UserPrompt[:maxLen] + "\n[context compressed due to budget]"
		}
	}

	maxTokens := req.MaxTokens
	if maxTokens == 0 {
		maxTokens = 2000
	}

	payload := openAIRequest{
		Model:      model,
		Messages:   buildMessages(req),
		MaxTokens:  maxTokens,
		Tools:      buildTools(req.Tools),
		ToolChoice: req.ToolChoice,
	}

	respBody, err := doRequest(ctx, g.client, g.cfg.BaseURL, g.cfg.APIKey, payload)
	if err != nil {
		return nil, err
	}

	oaiResp, err := decodeResponse(respBody)
	if err != nil {
		return nil, err
	}

	content := ""
	var toolCalls []ToolCall
	if len(oaiResp.Choices) > 0 {
		content = oaiResp.Choices[0].Message.Content
		toolCalls = parseToolCalls(oaiResp.Choices[0].Message.ToolCalls)
	}

	inputTokens := oaiResp.Usage.PromptTokens
	outputTokens := oaiResp.Usage.CompletionTokens
	costUnits := computeCost(int64(inputTokens), int64(outputTokens), inputRate, outputRate)

	return &CompletionResponse{
		Content:      content,
		ToolCalls:    toolCalls,
		FinishReason: firstFinishReason(oaiResp),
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

// decodeResponse unmarshals an OpenAI-compatible response, tolerating missing fields.
func decodeResponse(body []byte) (openAIResponse, error) {
	var oaiResp openAIResponse
	if err := json.Unmarshal(body, &oaiResp); err != nil {
		return openAIResponse{}, fmt.Errorf("unmarshal response: %w", err)
	}
	return oaiResp, nil
}

func firstFinishReason(oaiResp openAIResponse) string {
	if len(oaiResp.Choices) > 0 {
		return oaiResp.Choices[0].FinishReason
	}
	return ""
}

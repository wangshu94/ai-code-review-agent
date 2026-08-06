package unit

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/codereview/agent/internal/llmgateway"
)

func makeGateway(t *testing.T, server *httptest.Server) *llmgateway.Gateway {
	t.Helper()
	cfg := llmgateway.DefaultConfig("test-key", server.URL, "gpt-4.1", "gpt-4.1-mini")
	return llmgateway.NewGateway(cfg)
}

func fakeOpenAIResponse(content, model string, inputTokens, outputTokens int) map[string]interface{} {
	return map[string]interface{}{
		"model": model,
		"choices": []map[string]interface{}{
			{"message": map[string]string{"role": "assistant", "content": content}},
		},
		"usage": map[string]int{
			"prompt_tokens":inputTokens,
			"completion_tokens": outputTokens,
		},
	}
}

// --- Complete() tests ---

func TestGateway_Complete_Success(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/chat/completions", r.URL.Path)
		assert.Equal(t, "Bearer test-key", r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(fakeOpenAIResponse("[高置信度] Null dereference.", "gpt-4.1", 500, 100))
	}))
	defer server.Close()

	gw := makeGateway(t, server)
	resp, err := gw.Complete(t.Context(), llmgateway.CompletionRequest{
		TaskID:       "task-1",
		ShardID:      "shard-1",
		SystemPrompt: "You are a reviewer.",
		UserPrompt:   "Review this code.",
		MaxTokens:    2000,
		BudgetCtx:    llmgateway.BudgetContext{Tier: llmgateway.TierNormal, BudgetLimit: 10000, BudgetUsed: 0},
	})

	require.NoError(t, err)
	assert.Contains(t, resp.Content, "Null dereference")
	assert.Equal(t, 500, resp.InputTokens)
	assert.Equal(t, 100, resp.OutputTokens)
	assert.Greater(t, resp.CostUnits, int64(0))
}

func TestGateway_Complete_BudgetStop_NoCall(t *testing.T) {
	callCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount++
		json.NewEncoder(w).Encode(fakeOpenAIResponse("should not reach", "gpt-4.1", 100, 50))
	}))
	defer server.Close()

	gw := makeGateway(t, server)
	_, err := gw.Complete(t.Context(), llmgateway.CompletionRequest{
		BudgetCtx: llmgateway.BudgetContext{Tier: llmgateway.TierStop},
	})

	assert.Equal(t, llmgateway.ErrBudgetExceeded, err)
	assert.Equal(t, 0, callCount, "should not make any HTTP call when budget is stopped")
}

func TestGateway_Complete_DegradeTier_UsesLightweightModel(t *testing.T) {
	var receivedModel string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]interface{}
		json.NewDecoder(r.Body).Decode(&body)
		receivedModel = body["model"].(string)
		json.NewEncoder(w).Encode(fakeOpenAIResponse("ok", receivedModel, 200, 80))
	}))
	defer server.Close()

	gw := makeGateway(t, server)
	_, err := gw.Complete(t.Context(), llmgateway.CompletionRequest{
		UserPrompt: "code",
		BudgetCtx:  llmgateway.BudgetContext{Tier: llmgateway.TierDegrade, BudgetLimit: 10000, BudgetUsed: 8500},
	})

	require.NoError(t, err)
	assert.Equal(t, "gpt-4.1-mini", receivedModel, "degrade tier should use lightweight model")
}

func TestGateway_Complete_CompressTier_TruncatesPrompt(t *testing.T) {
	var receivedPromptLen int
	original := make([]byte, 1000)
	for i := range original {
		original[i] = 'x'
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]interface{}
		json.NewDecoder(r.Body).Decode(&body)
		msgs := body["messages"].([]interface{})
		for _, m := range msgs {
			msg := m.(map[string]interface{})
			if msg["role"] == "user" {
				receivedPromptLen = len(msg["content"].(string))
			}
		}
		json.NewEncoder(w).Encode(fakeOpenAIResponse("ok", "gpt-4.1", 100, 50))
	}))
	defer server.Close()

	gw := makeGateway(t, server)
	_, err := gw.Complete(t.Context(), llmgateway.CompletionRequest{
		UserPrompt: string(original), // 1000 chars
		BudgetCtx:  llmgateway.BudgetContext{Tier: llmgateway.TierCompress, BudgetLimit: 10000, BudgetUsed: 6500},
	})

	require.NoError(t, err)
	assert.Less(t, receivedPromptLen, 1000, "compress tier should shorten the user prompt")
	assert.GreaterOrEqual(t, receivedPromptLen, 600, "should keep at least 60% of prompt")
}

func TestGateway_Complete_APIError_ReturnsError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		w.Write([]byte(`{"error":{"message":"rate limit exceeded"}}`))
	}))
	defer server.Close()

	gw := makeGateway(t, server)
	_, err := gw.Complete(t.Context(), llmgateway.CompletionRequest{
		UserPrompt: "test",
		BudgetCtx:  llmgateway.BudgetContext{Tier: llmgateway.TierNormal, BudgetLimit: 10000},
	})

	assert.Error(t, err)
	assert.Contains(t, err.Error(), "429")
}

// --- EstimateCost tests ---

func TestGateway_EstimateCost_NormalTier(t *testing.T) {
	cfg := llmgateway.DefaultConfig("key", "http://localhost", "gpt-4.1", "gpt-4.1-mini")
	gw := llmgateway.NewGateway(cfg)

	//1000 input tokens at 120/1k + 500 output tokens at 480/1k = 120+ 240 = 360
	cost := gw.EstimateCost(1000, 500, llmgateway.TierNormal)
	assert.Equal(t, int64(360), cost)
}

func TestGateway_EstimateCost_DegradeTier_Cheaper(t *testing.T) {
	cfg := llmgateway.DefaultConfig("key", "http://localhost", "gpt-4.1", "gpt-4.1-mini")
	gw := llmgateway.NewGateway(cfg)

	normalCost := gw.EstimateCost(1000, 500, llmgateway.TierNormal)
	degradeCost := gw.EstimateCost(1000, 500, llmgateway.TierDegrade)
	assert.Less(t, degradeCost, normalCost, "degrade model should cost less")
}

func TestGateway_EstimateCost_ZeroTokens(t *testing.T) {
	cfg := llmgateway.DefaultConfig("key", "http://localhost", "gpt-4.1", "gpt-4.1-mini")
	gw := llmgateway.NewGateway(cfg)
	assert.Equal(t, int64(0), gw.EstimateCost(0, 0, llmgateway.TierNormal))
}

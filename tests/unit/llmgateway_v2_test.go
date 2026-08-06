package unit

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/codereview/agent/internal/config"
	"github.com/codereview/agent/internal/llmgateway"
)

// makeRegistryWithServer builds a ModelRegistry pointing at the given test server URL.
func makeRegistryWithServer(t *testing.T, serverURL string) (*config.ModelRegistry, *config.ModelEndpoint, *config.ModelEndpoint) {
	t.Helper()
	t.Setenv("PROV_A_KEY", "key-a")
	t.Setenv("PROV_B_KEY", "key-b")

	dir := t.TempDir()
	path := filepath.Join(dir, "models.yaml")
	content := `
version: "1.0"
providers:
  - id: prov-a
    base_url: "` + serverURL + `"
    api_key: "${PROV_A_KEY}"
  - id: prov-b
    base_url: "` + serverURL + `/b"
    api_key: "${PROV_B_KEY}"
model_chain:
  - id: high-model
    provider: prov-a
    model: "model-a"
    quality_rank: 1
    budget_threshold: 0.0
    input_rate: 120
    output_rate: 480
    max_context_tokens: 8192
    enabled: true
  - id: low-model
    provider: prov-b
    model: "model-b"
    quality_rank: 2
    budget_threshold: 0.80
    input_rate: 5
    output_rate: 15
    max_context_tokens: 4096
    enabled: true
budget:
  default_limit: 10000
  stop_threshold: 1.0
`
	require.NoError(t, os.WriteFile(path, []byte(content), 0644))
	reg, err := config.LoadModelRegistry(path)
	require.NoError(t, err)

	ep1, _ := reg.SelectModel(0.0)  // high-model
	ep2, _ := reg.SelectModel(0.85) // low-model
	return reg, &ep1, &ep2
}

func fakeOpenAIResp(content, model string, inputTokens, outputTokens int) []byte {
	resp := map[string]interface{}{
		"model": model,
		"choices": []map[string]interface{}{
			{"message": map[string]string{"role": "assistant", "content": content}},
		},
		"usage": map[string]int{
			"prompt_tokens":inputTokens,
			"completion_tokens": outputTokens,
		},
	}
	b, _ := json.Marshal(resp)
	return b
}

// TestGatewayV2_UsesEndpointProvider verifies the request is sent to the endpoint's provider.
func TestGatewayV2_UsesEndpointProvider(t *testing.T) {
	var receivedModel string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]interface{}
		json.NewDecoder(r.Body).Decode(&body)
		receivedModel = body["model"].(string)
		w.Header().Set("Content-Type", "application/json")
		w.Write(fakeOpenAIResp("review comment", receivedModel, 500, 200))
	}))
	defer server.Close()

	reg, ep, _ := makeRegistryWithServer(t, server.URL)
	gw := llmgateway.NewRegistryGateway(reg)

	resp, err := gw.CompleteWithEndpoint(context.Background(), *ep, llmgateway.CompletionRequest{
		SystemPrompt: "sys",
		UserPrompt:   "user",
		MaxTokens:    1000,
	})
	require.NoError(t, err)
	assert.Equal(t, "model-a", receivedModel) // correct model sent
	assert.Equal(t, "model-a", resp.Model)
}

// TestGatewayV2_CostCalc_HighRate verifies high-rate model cost calculation.
func TestGatewayV2_CostCalc_HighRate(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// Return1000 input + 500 output tokens
		w.Write(fakeOpenAIResp("review", "model-a", 1000, 500))
	}))
	defer server.Close()

	reg, ep, _ := makeRegistryWithServer(t, server.URL)
	gw := llmgateway.NewRegistryGateway(reg)

	resp, err := gw.CompleteWithEndpoint(context.Background(), *ep, llmgateway.CompletionRequest{
		SystemPrompt: "sys",
		UserPrompt:   "user",
		MaxTokens:    1000,
	})
	require.NoError(t, err)
	// InputRate=120, OutputRate=480: cost = (1000*120 + 500*480) / 1000 = 120+240 = 360
	assert.Equal(t, int64(360), resp.CostUnits)
	assert.Equal(t, 1000, resp.InputTokens)
	assert.Equal(t, 500, resp.OutputTokens)
}

// TestGatewayV2_CostCalc_LowRate verifies low-rate model cost calculation.
func TestGatewayV2_CostCalc_LowRate(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write(fakeOpenAIResp("review", "model-b", 1000, 500))
	}))
	defer server.Close()

	reg, _, ep := makeRegistryWithServer(t, server.URL)
	gw := llmgateway.NewRegistryGateway(reg)

	resp, err := gw.CompleteWithEndpoint(context.Background(), *ep, llmgateway.CompletionRequest{
		SystemPrompt: "sys",
		UserPrompt:   "user",
		MaxTokens:    500,
	})
	require.NoError(t, err)
	// InputRate=5, OutputRate=15: cost = (1000*5 + 500*15) / 1000 = 5+7 = 12
	assert.Equal(t, int64(12), resp.CostUnits)
}

// TestGatewayV2_MultipleProviders verifies different endpoints use different models.
func TestGatewayV2_MultipleProviders(t *testing.T) {
	var calledModels []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]interface{}
		json.NewDecoder(r.Body).Decode(&body)
		model := body["model"].(string)
		calledModels = append(calledModels, model)
		w.Header().Set("Content-Type", "application/json")
		w.Write(fakeOpenAIResp("ok", model, 100, 50))
	}))
	defer server.Close()

	reg, ep1, ep2 := makeRegistryWithServer(t, server.URL)
	gw := llmgateway.NewRegistryGateway(reg)

	_, err := gw.CompleteWithEndpoint(context.Background(), *ep1, llmgateway.CompletionRequest{
		SystemPrompt: "s", UserPrompt: "u",
	})
	require.NoError(t, err)

	_, err = gw.CompleteWithEndpoint(context.Background(), *ep2, llmgateway.CompletionRequest{
		SystemPrompt: "s", UserPrompt: "u",
	})
	require.NoError(t, err)

	assert.Equal(t, []string{"model-a", "model-b"}, calledModels)
}

// TestGatewayV2_APIError returns error on non-200.
func TestGatewayV2_APIError_Returns500(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"error":"server error"}`))
	}))
	defer server.Close()

	reg, ep, _ := makeRegistryWithServer(t, server.URL)
	gw := llmgateway.NewRegistryGateway(reg)

	_, err := gw.CompleteWithEndpoint(context.Background(), *ep, llmgateway.CompletionRequest{
		SystemPrompt: "s", UserPrompt: "u",
	})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "500")
}

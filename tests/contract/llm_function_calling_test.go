package contract

// Contract tests for the OpenAI-compatible function-calling wire format used by
// the agentic tool-selection loop. They pin the exact JSON we send and the shapes
// we must tolerate coming back.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/codereview/agent/internal/config"
	"github.com/codereview/agent/internal/llmgateway"
)

// newLLMServer starts a stub LLM endpoint that captures the request body and
// replies with the supplied JSON.
func newLLMServer(t *testing.T, responseJSON string, captured *map[string]any) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/chat/completions", r.URL.Path)
		assert.Equal(t, "Bearer test-key", r.Header.Get("Authorization"))

		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		if captured != nil {
			require.NoError(t, json.Unmarshal(body, captured))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(responseJSON))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func endpointFor(url string) config.ModelEndpoint {
	return config.ModelEndpoint{
		ModelID:          "m1",
		Model:            "test-model",
		Provider:         config.ProviderConfig{ID: "p1", BaseURL: url, APIKey: "test-key"},
		InputRate:        100,
		OutputRate:       400,
		MaxContextTokens: 8192,
	}
}

const plainResponse = `{
  "choices": [{"message": {"role": "assistant", "content": "looks fine"}, "finish_reason": "stop"}],
  "usage": {"prompt_tokens": 10, "completion_tokens": 5},
  "model": "test-model"
}`

// -------- Request shape --------

func TestFunctionCalling_RequestIncludesToolCatalog(t *testing.T) {
	var got map[string]any
	srv := newLLMServer(t, plainResponse, &got)
	gw := llmgateway.NewGateway(llmgateway.DefaultConfig("test-key", srv.URL, "test-model", "test-model"))

	_, err := gw.CompleteWithEndpoint(context.Background(), endpointFor(srv.URL), llmgateway.CompletionRequest{
		SystemPrompt: "sys",
		UserPrompt:   "user",
		ToolChoice:   "auto",
		Tools: []llmgateway.FunctionSpec{{
			Name:        "semgrep",
			Description: "Static analysis",
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{"target": map[string]any{"type": "string"}},
			},
		}},
	})
	require.NoError(t, err)

	assert.Equal(t, "auto", got["tool_choice"])

	tools, ok := got["tools"].([]any)
	require.True(t, ok, "request must carry a tools array")
	require.Len(t, tools, 1)

	tool := tools[0].(map[string]any)
	assert.Equal(t, "function", tool["type"])
	fn := tool["function"].(map[string]any)
	assert.Equal(t, "semgrep", fn["name"])
	assert.Equal(t, "Static analysis", fn["description"])
	params := fn["parameters"].(map[string]any)
	assert.Equal(t, "object", params["type"])
	assert.Contains(t, params["properties"], "target")
}

func TestFunctionCalling_NoToolsOmitsFields(t *testing.T) {
	var got map[string]any
	srv := newLLMServer(t, plainResponse, &got)
	gw := llmgateway.NewGateway(llmgateway.DefaultConfig("test-key", srv.URL, "test-model", "test-model"))

	_, err := gw.CompleteWithEndpoint(context.Background(), endpointFor(srv.URL), llmgateway.CompletionRequest{
		SystemPrompt: "sys",
		UserPrompt:   "user",
	})
	require.NoError(t, err)

	assert.NotContains(t, got, "tools", "providers reject an empty tools array")
	assert.NotContains(t, got, "tool_choice")
}

func TestFunctionCalling_MessagesOverrideSystemUser(t *testing.T) {
	var got map[string]any
	srv := newLLMServer(t, plainResponse, &got)
	gw := llmgateway.NewGateway(llmgateway.DefaultConfig("test-key", srv.URL, "test-model", "test-model"))

	_, err := gw.CompleteWithEndpoint(context.Background(), endpointFor(srv.URL), llmgateway.CompletionRequest{
		SystemPrompt: "ignored",
		UserPrompt:   "ignored",
		Messages: []llmgateway.Message{
			{Role: "system", Content: "sys"},
			{Role: "user", Content: "review this"},
			{Role: "assistant", ToolCalls: []llmgateway.ToolCall{
				{ID: "call_1", Name: "semgrep", Arguments: map[string]any{"target": "src/app.ts"}},
			}},
			{Role: "tool", ToolCallID: "call_1", Name: "semgrep", Content: "semgrep: status=passed"},
		},
	})
	require.NoError(t, err)

	msgs, ok := got["messages"].([]any)
	require.True(t, ok)
	require.Len(t, msgs, 4)

	assistant := msgs[2].(map[string]any)
	calls := assistant["tool_calls"].([]any)
	require.Len(t, calls, 1)
	call := calls[0].(map[string]any)
	assert.Equal(t, "call_1", call["id"])
	assert.Equal(t, "function", call["type"])
	fn := call["function"].(map[string]any)
	assert.Equal(t, "semgrep", fn["name"])
	// Arguments must be serialized as a JSON *string*, not an object.
	argStr, ok := fn["arguments"].(string)
	require.True(t, ok, "tool call arguments must be a JSON string")
	var args map[string]any
	require.NoError(t, json.Unmarshal([]byte(argStr), &args))
	assert.Equal(t, "src/app.ts", args["target"])

	toolMsg := msgs[3].(map[string]any)
	assert.Equal(t, "tool", toolMsg["role"])
	assert.Equal(t, "call_1", toolMsg["tool_call_id"])
	assert.Equal(t, "semgrep", toolMsg["name"])
}

// -------- Response parsing --------

func TestFunctionCalling_ParsesToolCalls(t *testing.T) {
	srv := newLLMServer(t, `{
  "choices": [{
    "message": {
      "role": "assistant",
      "content": "",
      "tool_calls": [
        {"id": "call_a", "type": "function", "function": {"name": "semgrep", "arguments": "{\"target\":\"src/app.ts\"}"}},
        {"id": "call_b", "type": "function", "function": {"name": "eslint", "arguments": "{}"}}
      ]
    },
    "finish_reason": "tool_calls"
  }],
  "usage": {"prompt_tokens": 100, "completion_tokens": 20},
  "model": "test-model"
}`, nil)
	gw := llmgateway.NewGateway(llmgateway.DefaultConfig("test-key", srv.URL, "test-model", "test-model"))

	resp, err := gw.CompleteWithEndpoint(context.Background(), endpointFor(srv.URL), llmgateway.CompletionRequest{
		SystemPrompt: "sys", UserPrompt: "user",
	})
	require.NoError(t, err)

	assert.Equal(t, "tool_calls", resp.FinishReason)
	require.Len(t, resp.ToolCalls, 2)

	assert.Equal(t, "call_a", resp.ToolCalls[0].ID)
	assert.Equal(t, "semgrep", resp.ToolCalls[0].Name)
	assert.Equal(t, "src/app.ts", resp.ToolCalls[0].Arguments["target"])
	assert.Empty(t, resp.ToolCalls[0].ParseErr)

	assert.Equal(t, "eslint", resp.ToolCalls[1].Name)
	assert.Empty(t, resp.ToolCalls[1].Arguments)

	// Cost accounting must still work on a tool-call turn.
	assert.Equal(t, 100, resp.InputTokens)
	assert.Equal(t, 20, resp.OutputTokens)
	assert.Equal(t, int64(18), resp.CostUnits) // 100*100/1000 + 20*400/1000
}

func TestFunctionCalling_MalformedArgumentsDoNotFail(t *testing.T) {
	srv := newLLMServer(t, `{
  "choices": [{
    "message": {
      "role": "assistant",
      "tool_calls": [
        {"id": "call_a", "type": "function", "function": {"name": "semgrep", "arguments": "{not json"}}
      ]
    },
    "finish_reason": "tool_calls"
  }],
  "usage": {"prompt_tokens": 1, "completion_tokens": 1}
}`, nil)
	gw := llmgateway.NewGateway(llmgateway.DefaultConfig("test-key", srv.URL, "test-model", "test-model"))

	resp, err := gw.CompleteWithEndpoint(context.Background(), endpointFor(srv.URL), llmgateway.CompletionRequest{
		SystemPrompt: "sys", UserPrompt: "user",
	})
	require.NoError(t, err, "a malformed arguments blob must not fail the whole call")
	require.Len(t, resp.ToolCalls, 1)
	assert.Nil(t, resp.ToolCalls[0].Arguments)
	assert.NotEmpty(t, resp.ToolCalls[0].ParseErr, "the parse failure must be surfaced, not swallowed")
}

func TestFunctionCalling_NoToolCallsInResponse(t *testing.T) {
	srv := newLLMServer(t, plainResponse, nil)
	gw := llmgateway.NewGateway(llmgateway.DefaultConfig("test-key", srv.URL, "test-model", "test-model"))

	resp, err := gw.CompleteWithEndpoint(context.Background(), endpointFor(srv.URL), llmgateway.CompletionRequest{
		SystemPrompt: "sys", UserPrompt: "user",
	})
	require.NoError(t, err)
	assert.Empty(t, resp.ToolCalls, "no tool_calls means the agentic loop terminates")
	assert.Equal(t, "looks fine", resp.Content)
	assert.Equal(t, "stop", resp.FinishReason)
}

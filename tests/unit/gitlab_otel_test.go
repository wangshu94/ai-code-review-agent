package unit

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/codereview/agent/internal/adapter/gitlab"
	"github.com/codereview/agent/internal/logger"
)

// --- GitLab PostMRDiffComment tests ---

func TestGitLabClient_PostMRDiffComment_Success(t *testing.T) {
	var receivedPayload map[string]interface{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Contains(t, r.URL.Path, "mygroup")
		assert.Contains(t, r.URL.Path, "42/discussions")
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "my-token", r.Header.Get("PRIVATE-TOKEN"))

		json.NewDecoder(r.Body).Decode(&receivedPayload)
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]string{"id": "disc-001"})
	}))
	defer server.Close()

	client := gitlab.NewClient("my-token", server.URL+"/api/v4")
	err := client.PostMRDiffComment(context.Background(), "mygroup/myproject", 42,
		"headsha123", "src/service.ts", 55, "[高置信度] Null dereference.")
	require.NoError(t, err)

	pos := receivedPayload["position"].(map[string]interface{})
	assert.Equal(t, "text", pos["position_type"])
	assert.Equal(t, float64(55), pos["new_line"])
	assert.Equal(t, "src/service.ts", pos["new_path"])
	assert.Equal(t, "[高置信度] Null dereference.", receivedPayload["body"])
}

func TestGitLabClient_PostMRDiffComment_APIError_Returns500(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"error":"internal error"}`))
	}))
	defer server.Close()

	client := gitlab.NewClient("tok", server.URL+"/api/v4")
	err := client.PostMRDiffComment(context.Background(), "g/r", 1, "sha", "file.ts", 10, "body")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "500")
}

func TestGitLabClient_GetMRVersions_Success(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Contains(t, r.URL.Path, "versions")
		json.NewEncoder(w).Encode([]map[string]interface{}{
			{"id": 1, "head_commit_sha": "headsha", "base_commit_sha": "basesha", "start_commit_sha": "startsha"},
		})
	}))
	defer server.Close()

	client := gitlab.NewClient("tok", server.URL+"/api/v4")
	versions, err := client.GetMRVersions(context.Background(), "g/r",5)
	require.NoError(t, err)
	require.Len(t, versions, 1)
	assert.Equal(t, "headsha", versions[0].HeadCommitSHA)
	assert.Equal(t, "basesha", versions[0].BaseCommitSHA)
}

// --- logger package tests ---

func TestLogger_JSONOutput(t *testing.T) {
	l := logger.New()
	assert.NotNil(t, l)
}

func TestLogger_WithTask(t *testing.T) {
	l := logger.Default
	taskLog := logger.WithTask(l, "task-001", "github", "org/repo")
	assert.NotNil(t, taskLog)
}

func TestLogger_WithShard(t *testing.T) {
	l := logger.Default
	shardLog := logger.WithShard(l, "shard-001", "src/file.ts")
	assert.NotNil(t, shardLog)
}

func TestLogger_WithContext_RoundTrip(t *testing.T) {
	l := logger.New()
	ctx := context.Background()
	ctx = logger.WithContext(ctx, l)
	retrieved := logger.FromContext(ctx)
	assert.NotNil(t, retrieved)
}

func TestLogger_FromContext_Default_WhenEmpty(t *testing.T) {
	ctx := context.Background()
	l := logger.FromContext(ctx)
	// Should return Default, not nil
	assert.NotNil(t, l)
	assert.Equal(t, logger.Default, l)
}

func TestLogger_Err_NilError(t *testing.T) {
	attr := logger.Err(nil)
	assert.Equal(t, "error", attr.Key)
}

func TestLogger_Err_NonNilError(t *testing.T) {
	attr := logger.Err(assert.AnError)
	assert.Equal(t, "error", attr.Key)
	assert.Contains(t, attr.Value.String(), "assert.AnError")
}

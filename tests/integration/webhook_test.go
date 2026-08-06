package integration

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	githubadapter "github.com/codereview/agent/internal/adapter/github"
	"github.com/codereview/agent/internal/store"
)

// uniquePRNumber generates a unique PR number per test run to avoid 409 conflicts.
func uniquePRNumber() int {
	return rand.New(rand.NewSource(time.Now().UnixNano())).Intn(900000) + 100000
}

// uniqueSHA generates a unique SHA per test run.
func uniqueSHA(prefix string) string {
	return fmt.Sprintf("%s%d", prefix, time.Now().UnixNano())[:16]
}

// TestGitHubWebhookValidSignature verifies a valid signature creates a task.
func TestGitHubWebhookValidSignature(t *testing.T) {
	ctx := context.Background()
	dbURL := testDBURL(t)
	redisURL := testRedisURL(t)

	db, err := store.NewDB(ctx, dbURL)
	require.NoError(t, err)
	defer db.Close()

	cache, err := store.NewCache(ctx, redisURL)
	require.NoError(t, err)
	defer cache.Close()

	secret := "test-secret"
	handler := githubadapter.NewWebhookHandler(secret, db, cache,10000, "high_inline")

	prNum := uniquePRNumber()
	headSHA := uniqueSHA("aaa")
	payload := sampleGitHubPRPayload("opened", "org/repo", prNum, "base"+headSHA, headSHA)
	body, _ := json.Marshal(payload)
	sig := computeGitHubSig(secret, body)

	req := httptest.NewRequest(http.MethodPost, "/webhooks/github", bytes.NewReader(body))
	req.Header.Set("X-GitHub-Event", "pull_request")
	req.Header.Set("X-Hub-Signature-256", sig)
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	assert.Equal(t, http.StatusOK, rr.Code)

	var resp map[string]string
	require.NoError(t, json.NewDecoder(rr.Body).Decode(&resp))
	assert.NotEmpty(t, resp["taskId"])
	assert.Equal(t, "pending", resp["status"])
}

// TestGitHubWebhookInvalidSignature verifies 401 is returned for bad signatures.
func TestGitHubWebhookInvalidSignature(t *testing.T) {
	ctx := context.Background()
	dbURL := testDBURL(t)
	redisURL := testRedisURL(t)

	db, err := store.NewDB(ctx, dbURL)
	require.NoError(t, err)
	defer db.Close()

	cache, err := store.NewCache(ctx, redisURL)
	require.NoError(t, err)
	defer cache.Close()

	handler := githubadapter.NewWebhookHandler("correct-secret", db, cache, 10000, "high_inline")

	body := []byte(`{"action":"opened","number":1,"pull_request":{"head":{"sha":"aaa"},"base":{"sha":"bbb"}},"repository":{"full_name":"org/repo"}}`)
	req := httptest.NewRequest(http.MethodPost, "/webhooks/github", bytes.NewReader(body))
	req.Header.Set("X-Hub-Signature-256", "sha256=invalidsignature0000000000000000000000000000000000000000000000000")

	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	assert.Equal(t, http.StatusUnauthorized, rr.Code)
}

// TestGitHubWebhookUnsupportedAction verifies ignored actions return 200with ignored:true.
func TestGitHubWebhookUnsupportedAction(t *testing.T) {
	ctx := context.Background()
	dbURL := testDBURL(t)
	redisURL := testRedisURL(t)

	db, err := store.NewDB(ctx, dbURL)
	require.NoError(t, err)
	defer db.Close()

	cache, err := store.NewCache(ctx, redisURL)
	require.NoError(t, err)
	defer cache.Close()

	secret := "test-secret"
	handler := githubadapter.NewWebhookHandler(secret, db, cache, 10000, "high_inline")

	prNum := uniquePRNumber()
	payload := sampleGitHubPRPayload("labeled", "org/repo", prNum, "ccc333", "ddd444")
	body, _ := json.Marshal(payload)
	sig := computeGitHubSig(secret, body)

	req := httptest.NewRequest(http.MethodPost, "/webhooks/github", bytes.NewReader(body))
	req.Header.Set("X-Hub-Signature-256", sig)

	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	assert.Equal(t, http.StatusOK, rr.Code)
	var resp map[string]interface{}
	require.NoError(t, json.NewDecoder(rr.Body).Decode(&resp))
	assert.Equal(t, true, resp["ignored"])
}

// TestGitHubWebhookIdempotent verifies the same (repo, prNumber, headSHA) returns409.
func TestGitHubWebhookIdempotent(t *testing.T) {
	ctx := context.Background()
	dbURL := testDBURL(t)
	redisURL := testRedisURL(t)

	db, err := store.NewDB(ctx, dbURL)
	require.NoError(t, err)
	defer db.Close()

	cache, err := store.NewCache(ctx, redisURL)
	require.NoError(t, err)
	defer cache.Close()

	secret := "test-secret"
	handler := githubadapter.NewWebhookHandler(secret, db, cache, 10000, "high_inline")

	// Use unique numbers but send same payload twice
	prNum := uniquePRNumber()
	headSHA := uniqueSHA("bbb")
	payload := sampleGitHubPRPayload("opened", "org/repo", prNum, "base"+headSHA, headSHA)
	body, _ := json.Marshal(payload)
	sig := computeGitHubSig(secret, body)

	// First request — should succeed
	req1 := httptest.NewRequest(http.MethodPost, "/webhooks/github", bytes.NewReader(body))
	req1.Header.Set("X-Hub-Signature-256", sig)
	rr1 := httptest.NewRecorder()
	handler.ServeHTTP(rr1, req1)
	assert.Equal(t, http.StatusOK, rr1.Code)

	// Second identical request — should return 409 Conflict
	req2 := httptest.NewRequest(http.MethodPost, "/webhooks/github", bytes.NewReader(body))
	req2.Header.Set("X-Hub-Signature-256", sig)
	rr2 := httptest.NewRecorder()
	handler.ServeHTTP(rr2, req2)
	assert.Equal(t, http.StatusConflict, rr2.Code)
}

// Helpers

func testDBURL(t *testing.T) string {
	t.Helper()
	return getEnvOrSkip(t, "DATABASE_URL")
}

func testRedisURL(t *testing.T) string {
	t.Helper()
	return getEnvOrSkip(t, "REDIS_URL")
}

func getEnvOrSkip(t *testing.T, key string) string {
	t.Helper()
	val := os.Getenv(key)
	if val == "" {
		t.Skipf("skipping integration test: %s not set", key)
	}
	return val
}

func sampleGitHubPRPayload(action, repo string, number int, baseSHA, headSHA string) map[string]interface{} {
	return map[string]interface{}{
		"action": action,
		"number": number,
		"pull_request": map[string]interface{}{
			"title": "Test PR",
			"body":  "Testing AI review",
			"head":  map[string]interface{}{"sha": headSHA},
			"base":  map[string]interface{}{"sha": baseSHA},
		},
		"repository": map[string]interface{}{"full_name": repo},
	}
}

func computeGitHubSig(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

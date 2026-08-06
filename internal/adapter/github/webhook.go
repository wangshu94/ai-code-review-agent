package github

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"

	"github.com/codereview/agent/internal/adapter"
	"github.com/codereview/agent/internal/store"
)

// WebhookHandler handles POST /webhooks/github.
type WebhookHandler struct {
	secret string
	db          *store.DB
	cache       *store.Cache
	budgetLimit int64
	triggerMode string
}

// NewWebhookHandler creates a new GitHub webhook handler.
func NewWebhookHandler(secret string, db *store.DB, cache *store.Cache, budgetLimit int64, triggerMode string) *WebhookHandler {
	return &WebhookHandler{
		secret:      secret,
		db:          db,
		cache:       cache,
		budgetLimit: budgetLimit,
		triggerMode: triggerMode,
	}
}

// ServeHTTP handles the GitHub PR webhook.
func (h *WebhookHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 5<<20))
	if err != nil {
		http.Error(w, "read body", http.StatusBadRequest)
		return
	}

	// Validate signature
	if h.secret != "" {
		sig := r.Header.Get("X-Hub-Signature-256")
		if !validateGitHubSignature(h.secret, body, sig) {
			http.Error(w, "invalid signature", http.StatusUnauthorized)
			return
		}
	}

	task, err := adapter.NormalizeGitHub(body, h.triggerMode)
	if err != nil {
		http.Error(w, "invalid payload: "+err.Error(), http.StatusBadRequest)
		return
	}
	if task == nil {
		// Unsupported action — return 200 with ignored flag
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{"ignored": true, "reason": "unsupported action"})
		return
	}

	ctx := r.Context()

	// Conflict check: same (platform, repo, prNumber, headSHA)
	exists, err := h.db.TaskExists(ctx, task.Platform, task.Repo, task.PRNumber, task.HeadSHA)
	if err != nil {
		http.Error(w, "db error", http.StatusInternalServerError)
		return
	}
	if exists {
		w.WriteHeader(http.StatusConflict)
		json.NewEncoder(w).Encode(map[string]string{"error": "task already exists for this commit"})
		return
	}

	dbTask := &store.ReviewTask{
		Platform:    task.Platform,
		Repo:        task.Repo,
		PRNumber:    task.PRNumber,
		BaseSHA:     task.BaseSHA,
		HeadSHA:     task.HeadSHA,
		TriggerMode: task.TriggerMode,
		BudgetLimit: h.budgetLimit,
	}
	if err := h.db.CreateTask(ctx, dbTask); err != nil {
		http.Error(w, "create task", http.StatusInternalServerError)
		return
	}

	if err := h.cache.EnqueueTask(ctx, dbTask.ID); err != nil {
		// Task is in DB but not queued — worker recovery will pick it up
		_ = h.db.UpdateTaskStatus(ctx, dbTask.ID, "failed", "failed to enqueue: "+err.Error())
		http.Error(w, "enqueue failed", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(map[string]string{
		"taskId": dbTask.ID,
		"status": "pending",
	})
}

// validateGitHubSignature performs constant-time HMAC-SHA256 comparison.
func validateGitHubSignature(secret string, body []byte, signature string) bool {
	if len(signature) != 71 { // "sha256=" + 64 hex chars
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	expected := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(expected), []byte(signature))
}

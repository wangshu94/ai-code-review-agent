package gitlab

import (
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"

	"github.com/codereview/agent/internal/adapter"
	"github.com/codereview/agent/internal/store"
)

// WebhookHandler handles POST /webhooks/gitlab.
type WebhookHandler struct {
	token string
	db          *store.DB
	cache       *store.Cache
	budgetLimit int64
	triggerMode string
}

// NewWebhookHandler creates a new GitLab webhook handler.
func NewWebhookHandler(token string, db *store.DB, cache *store.Cache, budgetLimit int64, triggerMode string) *WebhookHandler {
	return &WebhookHandler{
		token:       token,
		db:          db,
		cache:       cache,
		budgetLimit: budgetLimit,
		triggerMode: triggerMode,
	}
}

// ServeHTTP handles the GitLab MR webhook.
func (h *WebhookHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 5<<20))
	if err != nil {
		http.Error(w, "read body", http.StatusBadRequest)
		return
	}

	// Validate token (constant-time comparison)
	if h.token != "" {
		incoming := r.Header.Get("X-Gitlab-Token")
		if subtle.ConstantTimeCompare([]byte(incoming), []byte(h.token)) != 1 {
			http.Error(w, "invalid token", http.StatusUnauthorized)
			return
		}
	}

	task, err := adapter.NormalizeGitLab(body, h.triggerMode)
	if err != nil {
		http.Error(w, "invalid payload: "+err.Error(), http.StatusBadRequest)
		return
	}
	if task == nil {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{"ignored": true, "reason": "unsupported action"})
		return
	}

	ctx := r.Context()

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

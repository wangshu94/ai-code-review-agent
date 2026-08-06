package main

import (
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"

	githubadapter "github.com/codereview/agent/internal/adapter/github"
	gitlabadapter "github.com/codereview/agent/internal/adapter/gitlab"
	"github.com/codereview/agent/internal/config"
	"github.com/codereview/agent/internal/store"
	"github.com/codereview/agent/internal/trace"
)

func registerRoutes(r *chi.Mux, cfg *config.Config, db *store.DB, cache *store.Cache, obj *store.ObjectStore) {
	ghHandler := githubadapter.NewWebhookHandler(
		cfg.GitHubWebhookSecret, db, cache, cfg.DefaultBudgetLimit, "high_inline",
	)
	glHandler := gitlabadapter.NewWebhookHandler(
		cfg.GitLabWebhookToken, db, cache, cfg.DefaultBudgetLimit, "report_only",
	)

	r.Post("/webhooks/github", ghHandler.ServeHTTP)
	r.Post("/webhooks/gitlab", glHandler.ServeHTTP)
	r.Get("/api/tasks/{id}", makeGetTaskHandler(db))
	r.Get("/api/tasks/{id}/report", makeGetReportHandler(db, trace.NewWriter(obj)))
	r.Get("/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("ok"))
	})
}

func makeGetTaskHandler(db *store.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := chi.URLParam(r, "id")
		ctx := r.Context()

		task, err := db.GetTask(ctx, id)
		if err != nil {
			http.Error(w, "db error", http.StatusInternalServerError)
			return
		}
		if task == nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}

		shards, _ := db.GetShards(ctx, id)
		totalShards := len(shards)
		completedShards := 0
		for _, s := range shards {
			if s.Status == "completed" {
				completedShards++
			}
		}

		high, reference, _ := db.TaskCommentCounts(ctx, id)

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"id":               task.ID,
			"platform":         task.Platform,
			"repo":             task.Repo,
			"prNumber":         task.PRNumber,
			"baseSha":          task.BaseSHA,
			"headSha":          task.HeadSHA,
			"status":           task.Status,
			"triggerMode":      task.TriggerMode,
			"budgetLimit":      task.BudgetLimit,
			"budgetUsed":       task.BudgetUsed,
			"shardsTotal":      totalShards,
			"shardsCompleted":  completedShards,
			"commentsHigh":     high,
			"commentsReference": reference,
			"createdAt":        task.CreatedAt,
			"updatedAt":        task.UpdatedAt,
		})
	}
}

func makeGetReportHandler(db *store.DB, tw *trace.Writer) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := chi.URLParam(r, "id")
		ctx := r.Context()

		task, err := db.GetTask(ctx, id)
		if err != nil {
			http.Error(w, "db error", http.StatusInternalServerError)
			return
		}
		if task == nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if task.Status == "pending" || task.Status == "processing" {
			w.WriteHeader(http.StatusAccepted)
			json.NewEncoder(w).Encode(map[string]string{"status": task.Status, "message": "report not yet available"})
			return
		}

		format := r.URL.Query().Get("format")
		if format == "json" {
			comments, err := db.GetCommentsByTask(ctx, id)
			if err != nil {
				http.Error(w, "db error", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]interface{}{
				"taskId":      task.ID,
				"repo":        task.Repo,
				"prNumber":    task.PRNumber,
				"generatedAt": task.UpdatedAt,
				"comments":    comments,
			})
			return
		}

		report, err := tw.GetReport(ctx, id)
		if err != nil {
			http.Error(w, "report not found", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.Write([]byte(report))
	}
}

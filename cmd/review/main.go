// cmd/review/main.go — one-shot CLI to review a specific PR using the full Worker pipeline.
// Usage: go run ./cmd/review -repo wangshu94/openclaw -pr 1
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/codereview/agent/internal/config"
	"github.com/codereview/agent/internal/llmgateway"
	"github.com/codereview/agent/internal/logger"
	"github.com/codereview/agent/internal/orchestrator"
	"github.com/codereview/agent/internal/store"
)

func main() {
	repo := flag.String("repo", "", "owner/repo (required)")
	pr := flag.Int("pr", 0, "PR number (required)")
	platform := flag.String("platform", "github", "github or gitlab")
	mode := flag.String("mode", "report_only", "high_inline or report_only")
	flag.Parse()

	if *repo == "" || *pr == 0 {
		fmt.Fprintln(os.Stderr, "usage: review -repo owner/repo -pr N [-mode report_only|high_inline]")
		os.Exit(1)
	}

	log := logger.New().With(slog.String("component", "review-cli"))
	ctx := context.Background()

	cfg, err := config.Load()
	if err != nil {
		log.Error("config", logger.Err(err))
		os.Exit(1)
	}

	// Fetch real head/base SHAs from GitHub API.
	headSHA, baseSHA, err := fetchPRSHAs(ctx, cfg.GitHubToken, *repo, *pr)
	if err != nil {
		log.Warn("could not fetch PR SHAs, using placeholder", logger.Err(err))
		headSHA = fmt.Sprintf("head-%d-%d", *pr, time.Now().Unix())
		baseSHA = "unknown"
	}
	log.Info("PR resolved",
		slog.String("repo", *repo),
		slog.Int("pr", *pr),
		slog.String("head_sha", headSHA[:min(12, len(headSHA))]),
	)

	db, err := store.NewDB(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Error("db", logger.Err(err))
		os.Exit(1)
	}
	defer db.Close()

	cache, err := store.NewCache(ctx, cfg.RedisURL)
	if err != nil {
		log.Error("redis", logger.Err(err))
		os.Exit(1)
	}
	defer cache.Close()

	obj, err := store.NewObjectStore(ctx, cfg.S3Endpoint, cfg.S3Region,
		cfg.S3AccessKey, cfg.S3SecretKey, cfg.S3Bucket)
	if err != nil {
		log.Error("object store", logger.Err(err))
		os.Exit(1)
	}

	// Load model registry (enables global PR analysis + multi-provider degradation).
	var modelRegistry *config.ModelRegistry
	var gw *llmgateway.Gateway
	if cfg.ModelsConfigPath != "" {
		if reg, regErr := config.LoadModelRegistry(cfg.ModelsConfigPath); regErr == nil {
			modelRegistry = reg
			gw = llmgateway.NewRegistryGateway(reg)
			log.Info("loaded model registry",
				slog.Int("providers", len(reg.Providers)),
				slog.Int("models", len(reg.ModelChain)))
		} else {
			log.Warn("models.yaml load failed, falling back to legacy config", logger.Err(regErr))
		}
	}
	if gw == nil {
		gw = llmgateway.NewGateway(llmgateway.DefaultConfig(
			cfg.LLMAPIKey, cfg.LLMAPIBaseURL, cfg.LLMPrimaryModel, cfg.LLMLightweightModel,
		))
	}

	toolReg, err := config.LoadToolRegistry(cfg.ToolsConfigPath)
	if err != nil {
		log.Error("tools config", logger.Err(err))
		os.Exit(1)
	}
	ruleReg, err := config.LoadRuleRegistry(cfg.RulesConfigPath)
	if err != nil {
		log.Error("rules config", logger.Err(err))
		os.Exit(1)
	}

	// Create ReviewTask directly (bypass webhook).
	task := &store.ReviewTask{
		Platform:    *platform,
		Repo:        *repo,
		PRNumber:    *pr,
		BaseSHA:     baseSHA,
		HeadSHA:     headSHA,
		TriggerMode: *mode,
		BudgetLimit: cfg.DefaultBudgetLimit,
	}
	if err := db.CreateTask(ctx, task); err != nil {
		log.Error("create task", logger.Err(err))
		os.Exit(1)
	}
	log.Info("task created", slog.String("task_id", task.ID))

	worker := orchestrator.NewWorker(orchestrator.WorkerConfig{
		DB:            db,
		Cache:         cache,
		ObjectStore:   obj,
		Gateway:       gw,
		ModelRegistry: modelRegistry,
		ToolReg:       toolReg,
		RuleReg:       ruleReg,
		AppConfig:     cfg,
	})

	log.Info("running review pipeline...")
	start := time.Now()
	if err := worker.RunTask(ctx, task.ID); err != nil {
		log.Error("pipeline error", logger.Err(err))
		// Still try to print whatever was collected
	}
	log.Info("pipeline finished", slog.Duration("elapsed", time.Since(start)))

	// Fetch final task state.
	finalTask, _ := db.GetTask(ctx, task.ID)
	if finalTask != nil {
		log.Info("summary",
			slog.String("status", finalTask.Status),
			slog.Int64("budget_used", finalTask.BudgetUsed),
			slog.Int64("budget_limit", finalTask.BudgetLimit))
	}

	// Print report from object storage.
	reportData, err := obj.Get(ctx, store.KeyForReport(task.ID))
	if err == nil {
		fmt.Println(string(reportData))
		return
	}

	// Fallback: print from DB.
	log.Warn("report not in object storage, printing from DB", logger.Err(err))
	printReportFromDB(ctx, db, task.ID)
}

// fetchPRSHAs returns (headSHA, baseSHA) for a GitHub PR.
func fetchPRSHAs(ctx context.Context, token, repo string, prNum int) (string, string, error) {
	url := fmt.Sprintf("https://api.github.com/repos/%s/pulls/%d", repo, prNum)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", "", err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Accept", "application/vnd.github+json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)

	var pr struct {
		Head struct{ SHA string `json:"sha"` } `json:"head"`
		Base struct{ SHA string `json:"sha"` } `json:"base"`
	}
	if err := json.Unmarshal(body, &pr); err != nil {
		return "", "", fmt.Errorf("parse PR response: %w", err)
	}
	if pr.Head.SHA == "" {
		return "", "", fmt.Errorf("empty head SHA in response")
	}
	return pr.Head.SHA, pr.Base.SHA, nil
}

func printReportFromDB(ctx context.Context, db *store.DB, taskID string) {
	comments, err := db.GetCommentsByTask(ctx, taskID)
	if err != nil || len(comments) == 0 {
		fmt.Println("No comments generated.")
		return
	}
	fmt.Printf("\n=== %d comment(s) ===\n\n", len(comments))
	for _, c := range comments {
		loc := c.FilePath
		if c.LineNo != nil {
			loc = fmt.Sprintf("%s:%d", c.FilePath, *c.LineNo)
		}
		fmt.Printf("### [%s] %s\n%s\n\ntrace_id: %s\n\n---\n\n",
			c.Confidence, loc, c.Body, c.TraceID)
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

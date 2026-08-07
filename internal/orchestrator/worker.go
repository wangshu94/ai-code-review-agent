package orchestrator

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/codereview/agent/internal/orchestrator/workspace"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"

	githubclient "github.com/codereview/agent/internal/adapter/github"
	gitlabclient "github.com/codereview/agent/internal/adapter/gitlab"
	"github.com/codereview/agent/internal/config"
	"github.com/codereview/agent/internal/engine"
	"github.com/codereview/agent/internal/llmgateway"
	"github.com/codereview/agent/internal/logger"
	"github.com/codereview/agent/internal/sandbox"
	"github.com/codereview/agent/internal/store"
	"github.com/codereview/agent/internal/telemetry"
	"github.com/codereview/agent/internal/trace"
)

// WorkerConfig holds all dependencies for the Worker.
type WorkerConfig struct {
	DB            *store.DB
	Cache         *store.Cache
	ObjectStore   *store.ObjectStore
	Gateway       *llmgateway.Gateway
	ModelRegistry *config.ModelRegistry // nil = legacy single-provider mode
	ToolReg       *config.ToolRegistry
	RuleReg       *config.RuleRegistry
	AppConfig     *config.Config
}

// Worker processes review tasks from the Redis queue.
type Worker struct {
	cfg WorkerConfig
	sandboxRunner *sandbox.Runner
	scorer       *engine.Scorer
	ctxBuilder   *engine.ContextBuilder
	promptRunner *engine.PromptRunner
	traceWriter  *trace.Writer
	reportGen    *ReportGenerator
	budget       *BudgetGuard
	checkpoint   *CheckpointManager
	idempotency  *IdempotencyManager
	log          *slog.Logger
}

// NewWorker creates a fully-wired Worker.
func NewWorker(cfg WorkerConfig) *Worker {
	budget := NewBudgetGuardWithRegistry(cfg.DB, cfg.Gateway, cfg.AppConfig, cfg.ModelRegistry)
	return &Worker{
		cfg:           cfg,
		sandboxRunner: sandbox.NewRunner("/tmp/workspace"),
		scorer:        engine.NewScorer(cfg.RuleReg.Rules),
		ctxBuilder:    engine.NewContextBuilder(),
		promptRunner:  engine.NewPromptRunner(cfg.Gateway),
		traceWriter:   trace.NewWriter(cfg.ObjectStore),
		reportGen:     NewReportGenerator(cfg.ObjectStore),
		budget:        budget,
		checkpoint:    NewCheckpointManager(cfg.DB, cfg.Cache),
		idempotency:   NewIdempotencyManager(cfg.DB, cfg.Cache),
		log:           logger.Default.With(slog.String("component", "worker")),
	}
}

// RunTask directly processes a specific task by ID, bypassing the queue.
// Used by CLI tools and tests that create a task and want immediate processing.
func (w *Worker) RunTask(ctx context.Context, taskID string) error {
	if err := w.processTask(ctx, taskID); err != nil {
		w.log.ErrorContext(ctx, "task failed",
			slog.String(logger.KeyTaskID, taskID),
			logger.Err(err))
		_ = w.cfg.DB.UpdateTaskStatus(ctx, taskID, "failed", err.Error())
		return err
	}
	Metrics.TasksProcessed.Inc()
	return nil
}

// ProcessNext dequeues one task from Redis and processes it.
// Returns nil if the queue is empty.
func (w *Worker) ProcessNext(ctx context.Context, waitTimeout time.Duration) error {
	taskID, err := w.cfg.Cache.DequeueTask(ctx, waitTimeout)
	if err != nil {
		return fmt.Errorf("dequeue: %w", err)
	}
	if taskID == "" {
		return nil // queue empty
	}

	w.log.InfoContext(ctx, "dequeued task", slog.String(logger.KeyTaskID, taskID))
	if err := w.processTask(ctx, taskID); err != nil {
		w.log.ErrorContext(ctx, "task failed",
			slog.String(logger.KeyTaskID, taskID),
			logger.Err(err))
		_ = w.cfg.DB.UpdateTaskStatus(ctx, taskID, "failed", err.Error())
		Metrics.LLMErrors.Inc() // count task-level failures
	}
	_ = w.cfg.Cache.AckTask(ctx, taskID)
	Metrics.TasksProcessed.Inc()
	return nil
}

// RecoverProcessingTasks re-queues any tasks left in 'processing' state from a previous run.
func (w *Worker) RecoverProcessingTasks(ctx context.Context) error {
	tasks, err := w.cfg.DB.ListProcessingTasks(ctx)
	if err != nil {
		return err
	}
	for _, t := range tasks {
		w.log.InfoContext(ctx, "recovering task",
			slog.String(logger.KeyTaskID, t.ID),
			slog.Int("checkpoint_shard", t.CheckpointShard))
		if err := w.cfg.Cache.EnqueueTask(ctx, t.ID); err != nil {
			w.log.WarnContext(ctx, "re-enqueue failed",
				slog.String(logger.KeyTaskID, t.ID),
				logger.Err(err))
		}
	}
	return nil
}

// processTask orchestrates the full review pipeline for one task.
func (w *Worker) processTask(ctx context.Context, taskID string) error {
	// Root OTel span for the entire task.
	tr := telemetry.Tracer("worker")
	ctx, span := tr.Start(ctx, "review.task")
	defer span.End()
	span.SetAttributes(attribute.String("task.id", taskID))

	task, err := w.cfg.DB.GetTask(ctx, taskID)
	if err != nil || task == nil {
		span.SetStatus(codes.Error, "get task failed")
		return fmt.Errorf("get task: %v", err)
	}
	span.SetAttributes(
		attribute.String("task.platform", task.Platform),
		attribute.String("task.repo", task.Repo),
		attribute.Int("task.pr_number", task.PRNumber),
	)

	// Structured logger enriched with task context.
	taskLog := logger.WithTask(w.log, task.ID, task.Platform, task.Repo)
	ctx = logger.WithContext(ctx, taskLog)
	taskLog.InfoContext(ctx, "processing task", slog.String("head_sha", task.HeadSHA))

	_ = w.cfg.DB.UpdateTaskStatus(ctx, taskID, "processing", "")

	// Fetch diff from platform.
	shards, prTitle, prDesc, err := w.fetchAndSplitDiff(ctx, task)
	if err != nil {
		span.SetStatus(codes.Error, "fetch diff failed")
		return fmt.Errorf("fetch diff: %w", err)
	}
	if len(shards) == 0 {
		taskLog.InfoContext(ctx, "no code changes, generating empty report")
		return w.finalizeTask(ctx, task, nil, prTitle, nil)
	}

	span.SetAttributes(attribute.Int("task.shard_count", len(shards)))
	taskLog.InfoContext(ctx, "diff fetched", slog.Int("shard_count", len(shards)))

	// Create shard records in DB (idempotent).
	dbShards := make([]*store.ReviewShard, len(shards))
	for i, s := range shards {
		dbShards[i] = &store.ReviewShard{
			TaskID:     taskID,
			ShardIndex: i,
			FilePath:   s.FilePath,
			PatchHash:  s.PatchHash,
		}
	}
	if err := w.cfg.DB.CreateShards(ctx, dbShards); err != nil {
		return fmt.Errorf("create shards: %w", err)
	}

	//---- Workspace checkout (per-task, best-effort) ----
	// Try to clone the PR branch into a temp dir so that requires_checkout tools
	// (tsc, eslint) can run against the full source tree.
	// If checkout fails, those tools are skipped; semgrep still runs on diff patches.
	var workspaceDir string
	if task.Platform == "github" && w.cfg.AppConfig.GitHubToken != "" {
		prInfo, prInfoErr := githubclient.NewClient(w.cfg.AppConfig.GitHubToken).GetPRInfo(ctx, task.Repo, task.PRNumber)
		if prInfoErr != nil {
			taskLog.WarnContext(ctx, "failed to get PR info for checkout", logger.Err(prInfoErr))
		} else {
			authedURL := workspace.InjectToken(prInfo.CloneURL, w.cfg.AppConfig.GitHubToken)
			checkoutCtx, checkoutCancel := context.WithTimeout(ctx, 120*time.Second)
			result := workspace.Checkout(checkoutCtx, authedURL, prInfo.HeadBranch, task.ID)
			checkoutCancel()
			if result.Success {
				workspaceDir = result.Dir
				taskLog.InfoContext(ctx, "workspace checked out",
					slog.String("dir", workspaceDir),
					slog.String("branch", prInfo.HeadBranch))
				defer func() {
					if delErr := workspace.Delete(workspaceDir); delErr != nil {
						taskLog.WarnContext(ctx, "workspace cleanup failed", logger.Err(delErr))
					} else {
						taskLog.InfoContext(ctx, "workspace deleted")
					}
				}()
			} else {
				taskLog.WarnContext(ctx, "workspace checkout failed, using diff-only tools",
					slog.String("output", result.Output))
			}
		}
	}

	//---- Tool availability planning (openclaw-style, once per task) ----
	// The review context (languages in the PR, config files present in the
	// checkout, whether the checkout succeeded) decides which tools are active.
	reviewCtx := BuildReviewContext(shards, workspaceDir)
	activeTools := config.PlanTools(w.cfg.ToolReg, reviewCtx)
	plannedNames := make([]string, 0, len(activeTools))
	for _, t := range activeTools {
		plannedNames = append(plannedNames, t.Name)
	}
	taskLog.InfoContext(ctx, "tool availability planned",
		slog.Bool("checkout_ok", reviewCtx.CheckoutOK),
		slog.Bool("agentic", w.cfg.AppConfig.AgenticTools),
		slog.String("tools", strings.Join(plannedNames, ",")))
	span.SetAttributes(attribute.String("task.planned_tools", strings.Join(plannedNames, ",")))

	// Load checkpoint.
	resumeFrom, err := w.checkpoint.Load(ctx, taskID, task.CheckpointShard)
	if err != nil {
		taskLog.WarnContext(ctx, "checkpoint load failed, starting from beginning", logger.Err(err))
		resumeFrom = task.CheckpointShard + 1
	}

	//---- Global PR analysis (whole-PR pass) ----
	// Build a map of all patches and tool summaries for the global analysis prompt.
	var globalAnalysis *engine.GlobalAnalysis
	if w.cfg.ModelRegistry != nil {
		allPatches := make(map[string]string, len(shards))
		for _, s := range shards {
			allPatches[s.FilePath] = s.Patch
		}
		globalRatio := float64(task.BudgetUsed) / float64(task.BudgetLimit)
		if task.BudgetLimit == 0 {
			globalRatio = 0
		}
		if globalEndpoint, ok := w.cfg.ModelRegistry.SelectModel(globalRatio); ok {
			globalSys, globalUser := w.ctxBuilder.BuildGlobalRequest(
				prTitle, prDesc, allPatches, nil, globalEndpoint.MaxContextTokens)
			globalReq := llmgateway.CompletionRequest{
				TaskID:       task.ID,
				ShardID:      "global",
				SystemPrompt: globalSys,
				UserPrompt:   globalUser,
				MaxTokens:    3000,
			}
			taskLog.InfoContext(ctx, "running global PR analysis",
				slog.String("model", globalEndpoint.Model))
			if globalResult, err := w.promptRunner.RunWithEndpoint(ctx, globalEndpoint, globalReq); err == nil {
				globalAnalysis = &engine.GlobalAnalysis{Raw: globalResult.Content}
				// Consume budget for global analysis call
				_ = w.budget.Consume(ctx, task, globalResult.CostUnits)
				taskLog.InfoContext(ctx, "global analysis complete",
					slog.Int64("cost_units", globalResult.CostUnits))
			} else {
				taskLog.WarnContext(ctx, "global analysis failed (continuing without)", logger.Err(err))
			}
		}
	}

	var allComments []*store.ReviewComment

	for i, shard := range shards {
		if i< resumeFrom {
			taskLog.InfoContext(ctx, "skipping completed shard",
				slog.Int("shard_index", i),
				slog.String("file_path", shard.FilePath))
			continue
		}

		// Artificial delay for dev checkpoint-recovery testing.
		if w.cfg.AppConfig.ShardDelaySeconds > 0 {
			time.Sleep(time.Duration(w.cfg.AppConfig.ShardDelaySeconds) * time.Second)
		}

		dbShard := dbShards[i]
		_ = w.cfg.DB.UpdateShardStatus(ctx, dbShard.ID, "processing", "running", "pending")

		shardStart := time.Now()
		comments, err := w.processShard(ctx, task, dbShard, shard, prTitle, prDesc, workspaceDir, activeTools)
		Metrics.ShardDuration.Observe(time.Since(shardStart).Seconds())
		Metrics.ShardsProcessed.Inc()

		if err != nil {
			taskLog.ErrorContext(ctx, "shard processing error",
				slog.Int("shard_index", i),
				slog.String("file_path", shard.FilePath),
				logger.Err(err))
			_ = w.cfg.DB.UpdateShardStatus(ctx, dbShard.ID, "completed", "error", "error")
		} else {
			_ = w.cfg.DB.UpdateShardStatus(ctx, dbShard.ID, "completed", "completed", "completed")
		}

		allComments = append(allComments, comments...)

		// Persist checkpoint after each shard.
		if err := w.checkpoint.Save(ctx, taskID, i); err != nil {
			taskLog.WarnContext(ctx, "checkpoint save failed", logger.Err(err))
		}
	}

	return w.finalizeTask(ctx, task, allComments, prTitle, globalAnalysis)
}

// processShard runs tools and LLM for one file shard.
func (w *Worker) processShard(
	ctx context.Context,
	task *store.ReviewTask,
	dbShard *store.ReviewShard,
	shard *engine.Shard,
	prTitle, prDesc string,
	workspaceDir string, // empty = no checkout available; tools requiring a checkout were already filtered out
	activeTools []config.ToolConfig, // result of availability planning for the whole task
) ([]*store.ReviewComment, error) {
	// Child OTel span for shard processing.
	tr := telemetry.Tracer("worker")
	ctx, span := tr.Start(ctx, "review.shard")
	defer span.End()
	span.SetAttributes(
		attribute.String("shard.id", dbShard.ID),
		attribute.String("shard.file_path", shard.FilePath),
		attribute.String("shard.language", shard.Language),
	)

	shardLog := logger.WithShard(logger.FromContext(ctx), dbShard.ID, shard.FilePath)

	// Write diff snapshot to object storage.
	_ = w.traceWriter.WriteDiffSnapshot(ctx, task.ID, dbShard.ID, shard.FilePath, shard.Patch)

	// Narrow the task-level availability plan to this file's language. Non-language
	// constraints (checkout, config files) were already resolved during planning.
	var shardTools []config.ToolConfig
	for _, t := range activeTools {
		if config.ToolMatchesLanguage(t, shard.Language) {
			shardTools = append(shardTools, t)
		}
	}

	var toolResults []*sandbox.ToolResult
	var toolRunIDs []string
	var scored []*engine.ScoredComment

	// LLM state, shared by the agentic and deterministic paths.
	var llmCallID string
	var llmSkip bool
	var activeEndpoint config.ModelEndpoint
	// Variables for inline trace block (populated if INLINE_TRACE=true)
	var llmRawResponse string
	var llmInputTokens, llmOutputTokens int
	var llmCostUnits int64
	var userP string // last prompt sent to LLM, kept for trace block

	// Model selection / budget gate. This runs *before* tools because in agentic
	// mode the model itself decides which tools to call, so it needs an endpoint.
	// Registry-based path: SelectModel + EnsureAffordable
	// Legacy path (no registry): fall back to Tier-based approach
	if w.cfg.ModelRegistry != nil {
		ratio := float64(task.BudgetUsed) / float64(task.BudgetLimit)
		if task.BudgetLimit == 0 {
			ratio = 0
		}
		endpoint, ok := w.cfg.ModelRegistry.SelectModel(ratio)
		if !ok {
			llmSkip = true
			_ = w.cfg.DB.UpdateShardStatus(ctx, dbShard.ID, "completed", "completed", "budget_exceeded")
			shardLog.InfoContext(ctx, "LLM skipped: budget exceeded (registry)")
		} else {
			affordable, ok2 := w.budget.EnsureAffordable(task, endpoint, "")
			if !ok2 {
				llmSkip = true
				_ = w.cfg.DB.UpdateShardStatus(ctx, dbShard.ID, "completed", "completed", "budget_exceeded")
				shardLog.InfoContext(ctx, "LLM skipped: EnsureAffordable found no affordable model")
			} else {
				activeEndpoint = affordable
			}
		}
	} else {
		tier := w.budget.Tier(ctx, task)
		if tier == llmgateway.TierStop {
			llmSkip = true
			_ = w.cfg.DB.UpdateShardStatus(ctx, dbShard.ID, "completed", "completed", "budget_exceeded")
			shardLog.InfoContext(ctx, "LLM skipped: budget exceeded (legacy tier)")
		}
	}

	// Agentic mode: hand the planned catalog to the model as callable functions and
	// let it decide which (if any) to run. Otherwise run every planned tool up front.
	agentic := w.cfg.AppConfig.AgenticTools && !llmSkip && shard.Patch != ""
	if agentic {
		res, agErr := w.runAgenticReview(ctx, task, dbShard, shard, prTitle, prDesc,
			shardTools, workspaceDir, activeEndpoint)
		if agErr != nil {
			shardLog.WarnContext(ctx, "agentic review failed", logger.Err(agErr))
		}
		if res != nil {
			toolResults = res.ToolResults
			toolRunIDs = res.ToolRunIDs
			llmCallID = res.LLMCallID
			userP = res.UserPrompt
			llmRawResponse = res.RawResponse
			llmInputTokens = res.InputTokens
			llmOutputTokens = res.OutputTokens
			llmCostUnits = res.CostUnits
			if res.Content != "" {
				scored = append(scored, w.scorer.ScoreLLMResponse(task.ID, res.Content,
					shard.FilePath, fmt.Sprintf("trace-%s", dbShard.ID))...)
			}
			shardLog.InfoContext(ctx, "agentic review complete",
				slog.Int("tools_executed", len(res.ToolResults)),
				slog.Int64("cost_units", res.CostUnits))
		}
	} else {
		// Deterministic baseline: run every tool the plan selected for this shard.
		shardRunner := sandbox.NewRunner(workspaceDir)
		for _, tool := range shardTools {
			resolved, cleanup := resolveToolForShard(tool, "", nil, shard, workspaceDir)
			result, runID, runErr := w.runToolAndRecord(ctx, task, dbShard, shard, resolved, shardRunner)
			if cleanup != nil {
				cleanup()
			}
			toolRunIDs = append(toolRunIDs, runID)
			if runErr == nil {
				toolResults = append(toolResults, result)
			}
		}
	}

	// Score tool results into comments (both paths).
	for _, result := range toolResults {
		scored = append(scored, w.scorer.ScoreToolResult(task.ID, result, shard.FilePath)...)
	}

	if !agentic && !llmSkip && shard.Patch != "" {
		llmStart := time.Now()
		traceID := fmt.Sprintf("trace-%s", dbShard.ID)
		maxCtxTokens := 300
		if activeEndpoint.MaxContextTokens > 0 {
			maxCtxTokens = activeEndpoint.MaxContextTokens
		}
		var systemP string
		systemP, userP = w.ctxBuilder.BuildRequest(prTitle, prDesc, shard.FilePath, shard.Patch, toolResults, traceID, maxCtxTokens)
		req := llmgateway.CompletionRequest{
			TaskID:       task.ID,
			ShardID:      dbShard.ID,
			SystemPrompt: systemP,
			UserPrompt:   userP,
			MaxTokens:    2000,
		}
		if activeEndpoint.Model != "" {
			// Re-run EnsureAffordable with actual prompt for better estimate
			affordable, ok := w.budget.EnsureAffordable(task, activeEndpoint, userP)
			if !ok {
				llmSkip = true
				_ = w.cfg.DB.UpdateShardStatus(ctx, dbShard.ID, "completed", "completed", "budget_exceeded")
				shardLog.InfoContext(ctx, "LLM skipped: EnsureAffordable (post-prompt) found no affordable model")
			} else {
				activeEndpoint = affordable
			}
		}
		// Child span for LLM call.
		_, llmSpan := tr.Start(ctx, "review.llm_call")
		llmSpan.SetAttributes(
			attribute.String("shard.id", dbShard.ID),
			attribute.String("endpoint.model", activeEndpoint.Model),
		)

		now := time.Now()
		lc := &store.LLMCall{TaskID: task.ID, ShardID: dbShard.ID, Status: "running", StartedAt: &now}
		_ = w.cfg.DB.CreateLLMCall(ctx, lc)
		llmCallID = lc.ID

		_ = w.traceWriter.WritePrompt(ctx, task.ID, lc.ID, userP)

		var runResult *engine.RunResult
		var runErr error
		if activeEndpoint.Model != "" && !llmSkip {
			// Registry-based path: use the selected endpoint
			runResult, runErr = w.promptRunner.RunWithEndpoint(ctx, activeEndpoint, req)
		} else if !llmSkip {
			// Legacy single-provider path
			runResult, runErr = w.promptRunner.Run(ctx, req)
		} else {
			runErr = llmgateway.ErrBudgetExceeded
		}
		fin := time.Now()
		lc.FinishedAt = &fin
		Metrics.LLMCallDuration.Observe(time.Since(llmStart).Seconds())

		if runErr != nil {
			lc.Status = "error"
			if runErr == llmgateway.ErrBudgetExceeded {
				lc.Status = "budget_exceeded"
				_ = w.cfg.DB.UpdateShardStatus(ctx, dbShard.ID, "completed", "completed", "budget_exceeded")
				shardLog.InfoContext(ctx, "LLM skipped: budget exceeded")
			} else {
				Metrics.LLMErrors.Inc()
				shardLog.WarnContext(ctx, "LLM call failed", logger.Err(runErr))
			}
			llmSpan.SetStatus(codes.Error, runErr.Error())
		} else {
			lc.Status = "completed"
			lc.Model = runResult.Model
			lc.InputTokens = runResult.InputTokens
			lc.OutputTokens = runResult.OutputTokens
			lc.CostUnits = runResult.CostUnits
			lc.PromptRef = store.KeyForPrompt(task.ID, lc.ID)
			lc.ResponseRef = store.KeyForResponse(task.ID, lc.ID)

			_ = w.traceWriter.WriteResponse(ctx, task.ID, lc.ID, map[string]string{"content": runResult.Content})

			_ = w.budget.Consume(ctx, task, runResult.CostUnits)

			// Capture for inline trace block
			llmRawResponse = runResult.Content
			llmInputTokens = runResult.InputTokens
			llmOutputTokens = runResult.OutputTokens
			llmCostUnits = runResult.CostUnits
			llmComments := w.scorer.ScoreLLMResponse(task.ID, runResult.Content, shard.FilePath, fmt.Sprintf("trace-%s", dbShard.ID))
			scored = append(scored, llmComments...)

			llmSpan.SetAttributes(
				attribute.String("llm.model", runResult.Model),
				attribute.Int("llm.input_tokens", runResult.InputTokens),
				attribute.Int("llm.output_tokens", runResult.OutputTokens),
				attribute.Int64("llm.cost_units", runResult.CostUnits),
			)
			shardLog.InfoContext(ctx, "LLM call completed",
				slog.String(logger.KeyModel, runResult.Model),
				slog.Int("input_tokens", runResult.InputTokens),
				slog.Int("output_tokens", runResult.OutputTokens),
				slog.Int64("cost_units", runResult.CostUnits))
		}
		llmSpan.End()
		_ = w.cfg.DB.CreateLLMCall(ctx, lc)
	}

	// Build inline trace block (default-on; disable via INLINE_TRACE=false).
	// Only appended to high-confidence comments when publishing inline.
	var inlineTraceBlock string
	if w.cfg.AppConfig.InlineTrace && llmCallID != "" && userP != "" {
		inlineTraceBlock = buildInlineTraceBlock(
			activeEndpoint.Model,
			shard.Patch,
			toolResults,
			userP,
			llmRawResponse,
			llmInputTokens,
			llmOutputTokens,
			llmCostUnits,
		)
	}

	// Persist and publish comments.
	var persisted []*store.ReviewComment
	for _, sc := range scored {
		traceID := trace.TraceIDForComment(dbShard.ID)
		body := sc.Body
		// Append collapsed trace details to high-confidence inline comments.
		if inlineTraceBlock != "" && sc.Confidence == "high" {
			body = sc.Body + "\n\n" + inlineTraceBlock
		}
		comment := &store.ReviewComment{
			TaskID:        task.ID,
			ShardID:       dbShard.ID,
			FilePath:      sc.FilePath,
			LineNo:        sc.LineNo,
			Body:          body,
			Confidence:    sc.Confidence,
			EvidenceJSON:  sc.EvidenceJSON,
			Source:        sc.Source,
			TraceID:       traceID,
			PublishStatus: "pending",
			DedupeKey:     sc.DedupeKey,
		}

		inserted, err := w.cfg.DB.CreateComment(ctx, comment)
		if err != nil || !inserted {
			continue // duplicate or DB error
		}

		_ = w.traceWriter.WriteComment(ctx, task.ID, comment.ID, &trace.TraceRecord{
			TraceID:         traceID,
			TaskID:          task.ID,
			ShardID:         dbShard.ID,
			FilePath:        shard.FilePath,
			ToolRunIDs:      toolRunIDs,
			LLMCallID:       llmCallID,
			DiffSnapshotRef: store.KeyForDiffSnapshot(task.ID, dbShard.ID),
			PromptRef:       store.KeyForPrompt(task.ID, llmCallID),
			ResponseRef:     store.KeyForResponse(task.ID, llmCallID),
			CommentRef:      store.KeyForComment(task.ID, comment.ID),
			Confidence:      sc.Confidence,
			PublishStatus:   "pending",
			CreatedAt:       time.Now(),
		})

		// Publish high-confidence comments inline.
		if sc.Confidence == "high" && task.TriggerMode != "report_only" {
			if err := w.publishInlineComment(ctx, task, comment); err != nil {
				shardLog.WarnContext(ctx, "publish comment failed",
					slog.String("comment_id", comment.ID),
					logger.Err(err))
			} else {
				_ = w.cfg.DB.MarkCommentPublished(ctx, comment.ID)
				Metrics.CommentsPublished.Inc()
			}
		}

		persisted = append(persisted, comment)
	}
	return persisted, nil
}

// publishInlineComment routes a comment to the appropriate platform client.
func (w *Worker) publishInlineComment(ctx context.Context, task *store.ReviewTask, comment *store.ReviewComment) error {
	published, err := w.idempotency.Check(ctx, task.ID, comment.DedupeKey)
	if err != nil || published {
		return err
	}

	switch task.Platform {
	case "github":
		client := githubclient.NewClient(w.cfg.AppConfig.GitHubToken)
		lineNo := 0
		if comment.LineNo != nil {
			lineNo = *comment.LineNo
		}
		if lineNo > 0 {
			if err := client.PostInlineComment(ctx, task.Repo, task.PRNumber, task.HeadSHA,
				comment.FilePath, lineNo, comment.Body); err != nil {
				return err
			}
		} else {
			if err := client.PostPRComment(ctx, task.Repo, task.PRNumber, comment.Body); err != nil {
				return err
			}
		}
	case "gitlab":
		client := gitlabclient.NewClient(w.cfg.AppConfig.GitLabToken, "")
		lineNo := 0
		if comment.LineNo != nil {
			lineNo = *comment.LineNo
		}
		// Phase 2: try inline discussion; fall back to MR note on error.
		if lineNo > 0 {
			err := client.PostMRDiffComment(ctx, task.Repo, task.PRNumber,
				task.HeadSHA, comment.FilePath, lineNo, comment.Body)
			if err != nil {
				// Fall back to general note rather than failing the publish step.
				_ = client.PostMRNote(ctx, task.Repo, task.PRNumber, comment.Body)
			}
		} else {
			if err := client.PostMRNote(ctx, task.Repo, task.PRNumber, comment.Body); err != nil {
				return err
			}
		}
	}

	return w.idempotency.Mark(ctx, task.ID, comment.DedupeKey)
}

// finalizeTask generates and stores the report, then marks the task completed.
func (w *Worker) finalizeTask(ctx context.Context, task *store.ReviewTask, comments []*store.ReviewComment, prTitle string, global *engine.GlobalAnalysis) error {
	if comments == nil {
		comments, _ = w.cfg.DB.GetCommentsByTask(ctx, task.ID)
	}
	report := w.reportGen.Generate(task, comments, prTitle, global)
	if err := w.traceWriter.WriteReport(ctx, task.ID, report); err != nil {
		logger.FromContext(ctx).WarnContext(ctx, "write report failed", logger.Err(err))
	}
	logger.FromContext(ctx).InfoContext(ctx, "task completed",
		slog.String(logger.KeyTaskID, task.ID),
		slog.Int("comment_count", len(comments)))
	return w.cfg.DB.UpdateTaskStatus(ctx, task.ID, "completed", "")
}

// fetchAndSplitDiff fetches the diff from GitHub/GitLab and splits it into shards.
func (w *Worker) fetchAndSplitDiff(ctx context.Context, task *store.ReviewTask) ([]*engine.Shard, string, string, error) {
	switch task.Platform {
	case "github":
		return w.fetchGitHubDiff(ctx, task)
	case "gitlab":
		return w.fetchGitLabDiff(ctx, task)
	default:
		return nil, "", "", fmt.Errorf("unknown platform: %s", task.Platform)
	}
}

func (w *Worker) fetchGitHubDiff(ctx context.Context, task *store.ReviewTask) ([]*engine.Shard, string, string, error) {
	client := githubclient.NewClient(w.cfg.AppConfig.GitHubToken)
	files, err := client.GetPRFiles(ctx, task.Repo, task.PRNumber)
	if err != nil {
		return nil, "", "", err
	}
	var sb string
	for _, f := range files {
		if f.Patch != "" {
			sb += fmt.Sprintf("diff --git a/%s b/%s\n--- a/%s\n+++ b/%s\n%s\n",
				f.Filename, f.Filename, f.Filename, f.Filename, f.Patch)
		}
	}
	shards, err := engine.SplitDiff(sb)
	if err != nil {
		return nil, "", "", err
	}
	return shards, fmt.Sprintf("PR #%d", task.PRNumber), "", nil
}

// buildInlineTraceBlock creates a collapsed Markdown<details> block containing
// the diff, prompt, and model response for a review comment.
// This is appended to high-confidence comment bodies when InlineTrace is enabled (default on; INLINE_TRACE=false to disable).
func buildInlineTraceBlock(model, patch string, toolResults []*sandbox.ToolResult, prompt, response string, inputTokens, outputTokens int, costUnits int64) string {
	var sb strings.Builder

	// Truncate large content so the comment stays readable
	diffPreview := patch
	if len(diffPreview) > 1200 {
		diffPreview = diffPreview[:1200] + "\n... (diff truncated)"
	}
	promptPreview := prompt
	if len(promptPreview) > 800 {
		promptPreview = promptPreview[:800] + "\n... (prompt truncated)"
	}
	responsePreview := response
	if len(responsePreview) > 1200 {
		responsePreview = responsePreview[:1200] + "\n... (response truncated)"
	}

	sb.WriteString(fmt.Sprintf(
		"\n<details>\n<summary>🔍 Review trace — %s · %d in / %d out tokens · %d cost_units</summary>\n\n",
		model, inputTokens, outputTokens, costUnits,
	))

	// Tool results section
	if len(toolResults) > 0 {
		sb.WriteString("**Static analysis tools:**\n\n")
		for _, tr := range toolResults {
			icon := "✅"
			if tr.Status == "failed" {
				icon = "❌"
			} else if tr.Status == "error" || tr.Status == "timeout" {
				icon = "⚠️"
			}
			sb.WriteString(fmt.Sprintf("- %s `%s`: %s\n", icon, tr.Tool, tr.Summary))
		}
		sb.WriteString("\n")
	} else {
		sb.WriteString("**Static analysis tools:** none selected\n\n")
	}

	sb.WriteString("**Diff reviewed:**\n\n```diff\n")
	sb.WriteString(diffPreview)
	sb.WriteString("\n```\n\n")

	sb.WriteString("**Prompt sent to model:**\n\n```\n")
	sb.WriteString(promptPreview)
	sb.WriteString("\n```\n\n")

	sb.WriteString("**Model raw response:**\n\n```\n")
	sb.WriteString(responsePreview)
	sb.WriteString("\n```\n\n</details>")

	return sb.String()
}

func (w *Worker) fetchGitLabDiff(ctx context.Context, task *store.ReviewTask) ([]*engine.Shard, string, string, error) {
	client := gitlabclient.NewClient(w.cfg.AppConfig.GitLabToken, "")
	diffs, err := client.GetMRDiffs(ctx, task.Repo, task.PRNumber)
	if err != nil {
		return nil, "", "", err
	}
	var sb string
	for _, d := range diffs {
		if d.Diff != "" {
			sb += fmt.Sprintf("diff --git a/%s b/%s\n--- a/%s\n+++ b/%s\n%s\n",
				d.OldPath, d.NewPath, d.OldPath, d.NewPath, d.Diff)
		}
	}
	shards, err := engine.SplitDiff(sb)
	if err != nil {
		return nil, "", "", err
	}
	return shards, fmt.Sprintf("MR !%d", task.PRNumber), "", nil
}

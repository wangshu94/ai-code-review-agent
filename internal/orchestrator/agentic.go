package orchestrator

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"log/slog"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"

	"github.com/codereview/agent/internal/config"
	"github.com/codereview/agent/internal/engine"
	"github.com/codereview/agent/internal/llmgateway"
	"github.com/codereview/agent/internal/logger"
	"github.com/codereview/agent/internal/sandbox"
	"github.com/codereview/agent/internal/store"
	"github.com/codereview/agent/internal/telemetry"
)

// agenticReviewResult bundles the outputs of an agentic tool-selection loop.
type agenticReviewResult struct {
	Content      string
	ToolResults  []*sandbox.ToolResult
	ToolRunIDs   []string
	LLMCallID    string
	UserPrompt   string
	RawResponse  string
	InputTokens  int
	OutputTokens int
	CostUnits    int64
}

// BuildReviewContext derives the environment a tool-availability plan is evaluated
// against: the union of languages across the whole PR, the config files present in
// the checkout, whether a checkout succeeded, and a small set of feature-toggle env
// vars. Mirrors openclaw's "availability planning" context.
func BuildReviewContext(shards []*engine.Shard, workspaceDir string) config.ReviewContext {
	langs := map[string]bool{}
	for _, s := range shards {
		if s.Language != "" {
			langs[s.Language] = true
		}
	}

	cfgFiles := map[string]bool{}
	if workspaceDir != "" {
		root, err := os.ReadDir(workspaceDir)
		if err == nil {
			for _, e := range root {
				if e.IsDir() {
					continue
				}
				n := e.Name()
				switch {
				case n == "package.json" || n == "tsconfig.json" || n == "go.mod" ||
					n == "pyproject.toml" || n == "requirements.txt" || n == "Cargo.toml" ||
					n == "pom.xml" || n == ".rubocop.yml" || n == "Gemfile":
					cfgFiles[n] = true
				case strings.HasPrefix(n, ".eslintrc"):
					cfgFiles[n] = true
				}
			}
		}
	}

	env := map[string]string{}
	for _, name := range []string{"ENABLE_SECRET_SCAN", "ENABLE_GOLANGCI_LINT"} {
		if v := os.Getenv(name); v != "" {
			env[name] = v
		}
	}

	return config.ReviewContext{
		Languages:   langs,
		ConfigFiles: cfgFiles,
		CheckoutOK:  workspaceDir != "",
		Env:         env,
	}
}

// resolveToolForShard returns a copy of the tool with its target argument resolved
// according to DefaultTarget, plus a cleanup func for any temp file created.
//   - workspace:  append the checkout dir (and an optional LLM-supplied target)
//   - patch_file: write the shard diff to a temp file and append it
//   - none:       append an optional LLM-supplied target only
func resolveToolForShard(tool config.ToolConfig, target string, extraArgs []string, shard *engine.Shard, workspaceDir string) (config.ToolConfig, func()) {
	resolved := tool
	resolved.Args = append(append([]string{}, tool.Args...), extraArgs...)
	var cleanup func()

	switch tool.DefaultTarget {
	case "workspace":
		if workspaceDir != "" {
			resolved.Args = append(resolved.Args, workspaceDir)
		}
		if target != "" {
			resolved.Args = append(resolved.Args, target)
		}
	case "patch_file":
		if shard.Patch != "" {
			tmpF, err := os.CreateTemp("", "review-patch-*.diff")
			if err == nil {
				_, _ = tmpF.WriteString(shard.Patch)
				_ = tmpF.Close()
				resolved.Args = append(resolved.Args, tmpF.Name())
				cleanup = func() { _ = os.Remove(tmpF.Name()) }
			}
		}
		// LLM-supplied target is ignored for patch_file tools (diff is the target).
	case "none":
		if target != "" {
			resolved.Args = append(resolved.Args, target)
		}
	}
	return resolved, cleanup
}

// validateArgs checks LLM-supplied tool arguments against the tool's parameter
// schema and an allowlist, enforcing path containment so a model cannot escape the
// workspace. It returns the resolved target and extra CLI flags.
func validateArgs(tool config.ToolConfig, args map[string]any, workspaceDir string) (target string, extraArgs []string, err error) {
	if len(args) == 0 {
		return "", nil, nil
	}
	props, _ := tool.Parameters["properties"].(map[string]any)

	for k, v := range args {
		switch k {
		case "target":
			s, ok := v.(string)
			if !ok {
				return "", nil, fmt.Errorf("argument 'target' must be a string")
			}
			cleaned := filepath.Clean(s)
			if filepath.IsAbs(cleaned) || strings.HasPrefix(cleaned, "..") {
				return "", nil, fmt.Errorf("argument 'target' must be a relative path")
			}
			if workspaceDir != "" {
				joined := filepath.Join(workspaceDir, cleaned)
				base := filepath.Clean(workspaceDir)
				if joined != base && !strings.HasPrefix(joined, base+string(os.PathSeparator)) {
					return "", nil, fmt.Errorf("argument 'target' escapes the workspace")
				}
			}
			target = cleaned
		case "extra_args":
			arr, ok := v.([]any)
			if !ok {
				return "", nil, fmt.Errorf("argument 'extra_args' must be an array")
			}
			for _, e := range arr {
				s, ok := e.(string)
				if !ok {
					return "", nil, fmt.Errorf("argument 'extra_args' entries must be strings")
				}
				if !containsStr(tool.AllowedExtraArgs, s) {
					return "", nil, fmt.Errorf("argument 'extra_args' value not allowed: %q", s)
				}
				extraArgs = append(extraArgs, s)
			}
		default:
			if props == nil || props[k] == nil {
				return "", nil, fmt.Errorf("unknown argument: %q", k)
			}
		}
	}
	return target, extraArgs, nil
}

func containsStr(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// runAgenticReview runs the openclaw-style agentic loop: the LLM is given the
// planned tool catalog as function specs and may call any of them; each call is
// executed (only if it is in the catalog and its args validate) and the result is
// fed back. The loop terminates when the model returns no tool calls, an error
// occurs, or AgenticMaxIterations is reached.
func (w *Worker) runAgenticReview(
	ctx context.Context,
	task *store.ReviewTask,
	dbShard *store.ReviewShard,
	shard *engine.Shard,
	prTitle, prDesc string,
	catalog []config.ToolConfig,
	workspaceDir string,
	activeEndpoint config.ModelEndpoint,
) (*agenticReviewResult, error) {
	res := &agenticReviewResult{}
	if shard.Patch == "" {
		return res, nil
	}

	idx := make(map[string]config.ToolConfig, len(catalog))
	specs := make([]llmgateway.FunctionSpec, 0, len(catalog))
	for _, t := range catalog {
		idx[t.Name] = t
		specs = append(specs, llmgateway.FunctionSpec{
			Name:        t.Name,
			Description: t.Description,
			Parameters:  t.Parameters,
		})
	}

	traceID := fmt.Sprintf("trace-%s", dbShard.ID)
	maxCtxTokens := 300
	if activeEndpoint.MaxContextTokens > 0 {
		maxCtxTokens = activeEndpoint.MaxContextTokens
	}

	sysP, userP := w.ctxBuilder.BuildAgenticRequest(prTitle, prDesc, shard.FilePath, shard.Patch, catalog, nil, traceID, maxCtxTokens)
	res.UserPrompt = userP

	msgs := []llmgateway.Message{
		{Role: "system", Content: sysP},
		{Role: "user", Content: userP},
	}

	shardRunner := sandbox.NewRunner(workspaceDir)
	shardLog := logger.WithShard(logger.FromContext(ctx), dbShard.ID, shard.FilePath)

	for iter := 0; iter < w.cfg.AppConfig.AgenticMaxIterations; iter++ {
		// From iteration 1 on, the prompt also carries the tool results appended below.
		iterPrompt := joinMessageContents(msgs)
		ep, ok := w.budget.EnsureAffordable(task, activeEndpoint, iterPrompt)
		if !ok {
			shardLog.WarnContext(ctx, "agentic loop stopped: budget exceeded",
				slog.Int("iteration", iter))
			break
		}

		req := llmgateway.CompletionRequest{
			TaskID:     task.ID,
			ShardID:    dbShard.ID,
			Messages:   msgs,
			Tools:      specs,
			ToolChoice: "auto",
			MaxTokens:  2000,
		}
		runResult, err := w.promptRunner.RunWithEndpoint(ctx, ep, req)
		if err != nil {
			shardLog.WarnContext(ctx, "agentic LLM call failed",
				slog.Int("iteration", iter), logger.Err(err))
			break
		}

		_ = w.budget.Consume(ctx, task, runResult.CostUnits)
		res.InputTokens += runResult.InputTokens
		res.OutputTokens += runResult.OutputTokens
		res.CostUnits += runResult.CostUnits
		res.RawResponse = runResult.Content

		res.LLMCallID = w.recordLLMCall(ctx, task, dbShard, runResult, iterPrompt)
		res.UserPrompt = iterPrompt

		if len(runResult.ToolCalls) == 0 {
			res.Content = runResult.Content
			return res, nil
		}

		msgs = append(msgs, llmgateway.Message{Role: "assistant", ToolCalls: runResult.ToolCalls})

		for _, tc := range runResult.ToolCalls {
			tool, known := idx[tc.Name]
			if !known {
				Metrics.ToolRejected.Inc()
				shardLog.WarnContext(ctx, "rejected tool call outside catalog",
					slog.String(logger.KeyTool, tc.Name))
				msgs = append(msgs, llmgateway.Message{
					Role:       "tool",
					ToolCallID: tc.ID,
					Content:    fmt.Sprintf("error: tool %q is not in the registered catalog and was rejected", tc.Name),
				})
				continue
			}
			target, extraArgs, verr := validateArgs(tool, tc.Arguments, workspaceDir)
			if verr != nil {
				Metrics.ToolRejected.Inc()
				shardLog.WarnContext(ctx, "rejected tool call arguments",
					slog.String(logger.KeyTool, tc.Name), logger.Err(verr))
				msgs = append(msgs, llmgateway.Message{
					Role:       "tool",
					ToolCallID: tc.ID,
					Content:    "error: " + verr.Error(),
				})
				continue
			}
			resolved, cleanup := resolveToolForShard(tool, target, extraArgs, shard, workspaceDir)
			tr, runID, rerr := w.runToolAndRecord(ctx, task, dbShard, shard, resolved, shardRunner)
			if cleanup != nil {
				cleanup()
			}
			if rerr != nil {
				msgs = append(msgs, llmgateway.Message{
					Role:       "tool",
					ToolCallID: tc.ID,
					Content:    "error: tool execution failed: " + rerr.Error(),
				})
				continue
			}
			res.ToolResults = append(res.ToolResults, tr)
			res.ToolRunIDs = append(res.ToolRunIDs, runID)
			msgs = append(msgs, llmgateway.Message{
				Role:       "tool",
				ToolCallID: tc.ID,
				Content:    summarizeToolResult(tool.Name, tr),
			})
		}
	}

	// Loop ended without a final text answer (iteration cap or a broken call);
	// fall back to the last content the model produced so the shard is not lost.
	if res.Content == "" {
		res.Content = res.RawResponse
	}
	return res, nil
}

// recordLLMCall writes an LLMCall row plus prompt/response traces for auditability.
func (w *Worker) recordLLMCall(ctx context.Context, task *store.ReviewTask, dbShard *store.ReviewShard, runResult *engine.RunResult, userP string) string {
	now := time.Now()
	lc := &store.LLMCall{
		TaskID:    task.ID,
		ShardID:   dbShard.ID,
		Status:    "completed",
		StartedAt: &now,
		FinishedAt: &now,
	}
	_ = w.cfg.DB.CreateLLMCall(ctx, lc)
	_ = w.traceWriter.WritePrompt(ctx, task.ID, lc.ID, userP)
	_ = w.traceWriter.WriteResponse(ctx, task.ID, lc.ID, map[string]string{"content": runResult.Content})
	return lc.ID
}

// runToolAndRecord executes a tool via the sandbox runner and records a ToolRun row,
// an OTel span, metrics and the raw-output trace. Shared by the agentic loop and the
// deterministic baseline in processShard so both paths are observable identically.
func (w *Worker) runToolAndRecord(ctx context.Context, task *store.ReviewTask, dbShard *store.ReviewShard, shard *engine.Shard, tool config.ToolConfig, runner *sandbox.Runner) (*sandbox.ToolResult, string, error) {
	_, toolSpan := telemetry.Tracer("worker").Start(ctx, "review.tool")
	toolSpan.SetAttributes(
		attribute.String("tool.name", tool.Name),
		attribute.String("shard.id", dbShard.ID),
	)
	defer toolSpan.End()

	shardLog := logger.WithShard(logger.FromContext(ctx), dbShard.ID, shard.FilePath)

	now := time.Now()
	tr2 := &store.ToolRun{
		TaskID:    task.ID,
		ShardID:   dbShard.ID,
		ToolName:  tool.Name,
		Status:    "running",
		StartedAt: &now,
	}
	_ = w.cfg.DB.CreateToolRun(ctx, tr2)

	result, runErr := runner.Run(ctx, tool)

	fin := time.Now()
	tr2.FinishedAt = &fin
	Metrics.ToolExecDuration.Observe(fin.Sub(now).Seconds())

	if runErr != nil {
		tr2.Status = "error"
		tr2.Summary = runErr.Error()
		Metrics.ToolFailures.Inc()
		toolSpan.SetStatus(codes.Error, runErr.Error())
		shardLog.WarnContext(ctx, "tool execution failed",
			slog.String(logger.KeyTool, tool.Name),
			logger.Err(runErr))
	} else {
		tr2.Status = result.Status
		tr2.Summary = result.Summary
		_ = w.traceWriter.WriteToolOutput(ctx, task.ID, tr2.ID, result.RawOutput)
		tr2.RawOutputRef = store.KeyForToolOutput(task.ID, tr2.ID)
		toolSpan.SetAttributes(
			attribute.String("tool.status", result.Status),
			attribute.String("tool.summary", result.Summary),
		)
		shardLog.InfoContext(ctx, "tool completed",
			slog.String(logger.KeyTool, tool.Name),
			slog.String("status", result.Status),
			slog.String("summary", result.Summary))
	}
	_ = w.cfg.DB.CreateToolRun(ctx, tr2)
	return result, tr2.ID, runErr
}

// summarizeToolResult produces a short, size-bounded summary of a tool run to feed
// back into the agentic loop.
func summarizeToolResult(name string, r *sandbox.ToolResult) string {
	if r == nil {
		return name + ": no output"
	}
	s := fmt.Sprintf("%s: status=%s", name, r.Status)
	if r.Summary != "" {
		s += " | " + r.Summary
	}
	if len(r.Findings) > 0 {
		s += fmt.Sprintf(" | %d finding(s):", len(r.Findings))
		for i, f := range r.Findings {
			if i >= 3 {
				s += " ..."
				break
			}
			s += fmt.Sprintf(" [%s] %s", f.Severity, f.Message)
		}
	}
	if len(s) > 2000 {
		s = s[:2000]
	}
	return s
}

// joinMessageContents concatenates message text for a budget estimate.
func joinMessageContents(msgs []llmgateway.Message) string {
	var b strings.Builder
	for _, m := range msgs {
		b.WriteString(m.Content)
		b.WriteString("\n")
	}
	return b.String()
}

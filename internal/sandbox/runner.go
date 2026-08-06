package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/codereview/agent/internal/config"
)

// ToolFinding is one structured finding from a tool.
type ToolFinding struct {
	FilePath string `json:"filePath"`
	Line     int    `json:"line,omitempty"`
	Rule     string `json:"rule,omitempty"`
	Message  string `json:"message"`
	Severity string `json:"severity"` // "error", "warning", "info"
}

// ToolResult is the standard output from executing a tool.
type ToolResult struct {
	Tool string        `json:"tool"`
	Status    string        `json:"status"` // "passed", "failed", "error", "timeout"
	Summary   string        `json:"summary"`
	Findings  []ToolFinding `json:"findings,omitempty"`
	RawOutput string        `json:"rawOutput"`
}

// Runner executes tools in Docker containers.
type Runner struct {
	workspaceDir string // host path for the read-only workspace mount
}

// NewRunner creates a Runner with the given workspace directory.
func NewRunner(workspaceDir string) *Runner {
	return &Runner{workspaceDir: workspaceDir}
}

// Run executes a single registered tool against the workspace.
// When tool.Sandbox is true, the tool runs inside a Docker container with network
// isolation, read-only mount, and resource limits (requires a pre-built sandbox image).
// When tool.Sandbox is false, the tool runs directly on the host using exec.Command —
// faster and requires no Docker images, but without isolation (suitable for local dev).
func (r *Runner) Run(ctx context.Context, tool config.ToolConfig) (*ToolResult, error) {
	timeout := time.Duration(tool.TimeoutSeconds) * time.Second
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	if tool.Sandbox {
		return r.runInSandbox(ctx, tool)
	}
	return r.runDirect(ctx, tool)
}

// runInSandbox executes the tool inside a Docker container.
// Requires a pre-built image named "<tool-name>-sandbox:latest".
func (r *Runner) runInSandbox(ctx context.Context, tool config.ToolConfig) (*ToolResult, error) {
	image := fmt.Sprintf("%s-sandbox:latest", tool.Name)

	args := []string{
		"run", "--rm",
		"--network=none",
		"--memory=512m",
		"--cpus=0.5",
		"--read-only",
		"-v", fmt.Sprintf("%s:/workspace:ro", r.workspaceDir),
		"-w", "/workspace",
		image,
	}
	args = append(args, tool.Command)
	args = append(args, tool.Args...)

	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if dockerHost := os.Getenv("DOCKER_HOST"); dockerHost != "" {
		cmd.Env = append(os.Environ(), "DOCKER_HOST="+dockerHost)
	}

	return r.execute(ctx, cmd, &stdout, &stderr, tool)
}

// runDirect executes the tool directly on the host without Docker isolation.
// The tool runs with the workspace directory as its working directory.
// WARNING: only use for trusted tools on local dev; external code may abuse tool configs.
func (r *Runner) runDirect(ctx context.Context, tool config.ToolConfig) (*ToolResult, error) {
	cmdArgs := append([]string{}, tool.Args...)
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, tool.Command, cmdArgs...)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	// Only set working directory if it exists; non-sandbox tools may not need a workspace.
	if r.workspaceDir != "" {
		if _, err := os.Stat(r.workspaceDir); err == nil {
			cmd.Dir = r.workspaceDir
		}
	}

	return r.execute(ctx, cmd, &stdout, &stderr, tool)
}

// execute runs a prepared command and converts its output into a ToolResult.
func (r *Runner) execute(ctx context.Context, cmd *exec.Cmd, stdout, stderr *bytes.Buffer, tool config.ToolConfig) (*ToolResult, error) {
	startTime := time.Now()
	runErr := cmd.Run()
	_ = time.Since(startTime)

	rawOutput := stdout.String()
	if stderr.Len() > 0 {
		rawOutput += "\n[stderr]\n" + stderr.String()
	}
	if len(rawOutput) > 65536 {
		rawOutput = rawOutput[:65536] + "\n[output truncated]"
	}

	if ctx.Err() == context.DeadlineExceeded {
		return &ToolResult{
			Tool:      tool.Name,
			Status:    "timeout",
			Summary:   fmt.Sprintf("Tool %s timed out after %ds", tool.Name, tool.TimeoutSeconds),
			RawOutput: rawOutput,
		}, nil
	}

	if runErr != nil {
		exitErr, ok := runErr.(*exec.ExitError)
		if !ok {
			return &ToolResult{
				Tool:      tool.Name,
				Status:    "error",
				Summary:   fmt.Sprintf("Tool %s failed to run: %v", tool.Name, runErr),
				RawOutput: rawOutput,
			}, nil
		}
		_ = exitErr
	}

	result := &ToolResult{
		Tool:      tool.Name,
		RawOutput: rawOutput,
	}

	switch tool.OutputFormat {
	case "json":
		parseJSONOutput(result, rawOutput, tool.Name)
	default:
		parseTextOutput(result, rawOutput, tool.Name)
	}

	if runErr != nil && result.Status == "passed" {
		result.Status = "failed"
		if result.Summary == "" {
			result.Summary = fmt.Sprintf("%s reported issues (exit code non-zero)", tool.Name)
		}
	}
	return result, nil
}

// parseJSONOutput tries to extract findings from JSON tool output (e.g., ESLint, golangci-lint).
func parseJSONOutput(result *ToolResult, raw, toolName string) {
	// Try generic JSON array of ESLint-style results
	type eslintMessage struct {
		RuleID   string `json:"ruleId"`
		Severity int    `json:"severity"` // 1=warn, 2=error
		Message  string `json:"message"`
		Line     int    `json:"line"`
	}
	type eslintFile struct {
		FilePath string          `json:"filePath"`
		Messages []eslintMessage `json:"messages"`
	}
	var eslintResults []eslintFile
	if err := json.Unmarshal([]byte(raw), &eslintResults); err == nil {
		for _, file := range eslintResults {
			for _, msg := range file.Messages {
				sev := "warning"
				if msg.Severity == 2 {
					sev = "error"
				}
				result.Findings = append(result.Findings, ToolFinding{
					FilePath: file.FilePath,
					Line:     msg.Line,
					Rule:     msg.RuleID,
					Message:  msg.Message,
					Severity: sev,
				})
			}
		}
		errorCount := 0
		for _, f := range result.Findings {
			if f.Severity == "error" {
				errorCount++
			}
		}
		if errorCount > 0 {
			result.Status = "failed"
			result.Summary = fmt.Sprintf("%d error(s) found by %s", errorCount, toolName)
		} else if len(result.Findings) > 0 {
			result.Status = "failed"
			result.Summary = fmt.Sprintf("%d warning(s) found by %s", len(result.Findings), toolName)
		} else {
			result.Status = "passed"
			result.Summary = fmt.Sprintf("%s passed with no issues", toolName)
		}
		return
	}

	// Fallback: treat as text
	parseTextOutput(result, raw, toolName)
}

// parseTextOutput processes plain-text tool output (e.g., tsc) into findings.
func parseTextOutput(result *ToolResult, raw, toolName string) {
	lines := strings.Split(raw, "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		lower := strings.ToLower(line)
		sev := "info"
		if strings.Contains(lower, " error ") || strings.HasSuffix(lower, "error") {
			sev = "error"
		} else if strings.Contains(lower, " warning ") || strings.HasSuffix(lower, "warning") {
			sev = "warning"
		}
		result.Findings = append(result.Findings, ToolFinding{
			Message:  line,
			Severity: sev,
		})
	}

	errorCount := 0
	for _, f := range result.Findings {
		if f.Severity == "error" {
			errorCount++
		}
	}
	if errorCount > 0 {
		result.Status = "failed"
		result.Summary = fmt.Sprintf("%d error(s) found by %s", errorCount, toolName)
	} else if len(result.Findings) > 0 {
		result.Status = "failed"
		result.Summary = fmt.Sprintf("%s reported issues", toolName)
	} else {
		result.Status = "passed"
		result.Summary = fmt.Sprintf("%s passed with no issues", toolName)
	}
}

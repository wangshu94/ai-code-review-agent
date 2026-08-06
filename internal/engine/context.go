package engine

import (
	"fmt"
	"strings"

	"github.com/codereview/agent/internal/sandbox"
)

const systemPrompt = `You are an expert code reviewer. Your task is to review the provided code diff and identify potential issues.

For each issue you find:
- Start with [高置信度] if you are highly confident (e.g., definite bug, security issue, broken logic)
- Start with [仅供参考] if you are less certain (e.g., style suggestion, possible edge case, design note)
- Be specific and actionable
- Keep each comment concise (2–5 sentences)
- Separate multiple comments with a blank line
- End each comment with: trace_id: {TRACE_ID}

Focus on:
- Logic errors and potential bugs
- Security vulnerabilities
- Null/nil pointer dereferences
- Unhandled errors or exceptions
- Performance concerns in hot paths
- Maintainability issues

Do NOT comment on:
- Code formatting (that is handled by linters)
- Style preferences without functional impact
- Issues already flagged in the tool results below`

// ContextBuilder assembles the prompt context for an LLM review call.
type ContextBuilder struct{}

// NewContextBuilder creates a ContextBuilder.
func NewContextBuilder() *ContextBuilder {
	return &ContextBuilder{}
}

// BuildRequest assembles the system and user prompts for a shard review.
func (b *ContextBuilder) BuildRequest(
	prTitle, prDescription, filePath, patch string,
	toolResults []*sandbox.ToolResult,
	traceID string,
	maxPatchLines int,
) (systemP, userP string) {
	// Truncate patch if needed
	if maxPatchLines > 0 {
		patch = TruncatePatch(patch, maxPatchLines)
	}

	sys := strings.ReplaceAll(systemPrompt, "{TRACE_ID}", traceID)

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("## PR: %s\n\n", prTitle))
	if prDescription != "" {
		sb.WriteString(fmt.Sprintf("**Description**: %s\n\n", truncate(prDescription, 500)))
	}
	sb.WriteString(fmt.Sprintf("## File: `%s`\n\n", filePath))
	sb.WriteString("```diff\n")
	sb.WriteString(patch)
	sb.WriteString("\n```\n\n")

	if len(toolResults) > 0 {
		sb.WriteString("## Tool Results\n\n")
		for _, tr := range toolResults {
			sb.WriteString(fmt.Sprintf("**%s**: %s (status: %s)\n", tr.Tool, tr.Summary, tr.Status))
			if len(tr.Findings) > 0 && len(tr.Findings) <= 10 {
				for _, f := range tr.Findings {
					sb.WriteString(fmt.Sprintf("  - [%s] %s:%d %s\n",
						f.Severity, f.FilePath, f.Line, truncate(f.Message, 120)))
				}
			}
		}
		sb.WriteString("\n")
	}

	sb.WriteString(fmt.Sprintf("Please review the diff above. End each comment with: trace_id: %s\n", traceID))

	return sys, sb.String()
}

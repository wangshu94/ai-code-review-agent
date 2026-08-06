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

// safeTokenLimit is how much of maxContextTokens to use for input (70%), leaving 30% for output.
const safeTokenRatio = 0.70

// charsPerToken is the rough estimate of characters per LLM token (used for prompt size estimates).
const charsPerToken = 4

// ContextBuilder assembles the prompt context for an LLM review call.
type ContextBuilder struct{}

// NewContextBuilder creates a ContextBuilder.
func NewContextBuilder() *ContextBuilder {
	return &ContextBuilder{}
}

// BuildRequest assembles the system and user prompts for a shard review.
// maxContextTokens controls the input token limit for the selected model; when >0,
// the prompt is compressed to fit within maxContextTokens * safeTokenRatio tokens.
//
// Compression order (cheapest content removed first):
//1. ToolResult.RawOutput details → only keep Summary
//  2. Truncate diff to fewer lines
//  3. Truncate PR description to 200 chars
//  4. Never removed: system prompt, file path, core context
func (b *ContextBuilder) BuildRequest(
	prTitle, prDescription, filePath, patch string,
	toolResults []*sandbox.ToolResult,
	traceID string,
	maxContextTokens int,
) (systemP, userP string) {
	sys := strings.ReplaceAll(systemPrompt, "{TRACE_ID}", traceID)

	// Determine the safe input character budget.
	// If maxContextTokens <= 0, use the legacy maxPatchLines=300 behavior.
	safeChars := 0
	if maxContextTokens > 0 {
		safeChars = int(float64(maxContextTokens) * safeTokenRatio * charsPerToken)
	}

	// Build the prompt with all content, then compress if needed.
	user := b.buildUserPrompt(prTitle, prDescription, filePath, patch, toolResults, traceID, false)

	if safeChars > 0 && len(user) > safeChars {
		// Step 1: strip RawOutput from tool results, keep only Summary.
		user = b.buildUserPrompt(prTitle, prDescription, filePath, patch, toolResults, traceID, true)
	}

	if safeChars > 0 && len(user) > safeChars {
		// Step 2: truncate diff.
		maxDiffChars := safeChars - len(sys) - 500// reserve ~500 chars for header/footer
		if maxDiffChars < 200 {
			maxDiffChars = 200
		}
		if len(patch) > maxDiffChars {
			patch = patch[:maxDiffChars] + "\n[... diff truncated due to context limit ...]"
		}
		user = b.buildUserPrompt(prTitle, prDescription, filePath, patch, toolResults, traceID, true)
	}

	if safeChars > 0 && len(user) > safeChars {
		// Step 3: truncate PR description.
		if len(prDescription) > 200 {
			prDescription = prDescription[:200] + "..."
		}
		user = b.buildUserPrompt(prTitle, prDescription, filePath, patch, toolResults, traceID, true)
	}

	// Legacy fallback: if no maxContextTokens specified, apply the old300-line limit.
	if maxContextTokens <= 0 {
		patch = TruncatePatch(patch, 300)
		user = b.buildUserPrompt(prTitle, prDescription, filePath, patch, toolResults, traceID, false)
	}

	return sys, user
}

// buildUserPrompt builds the user portion of the prompt.
// stripRawOutput controls whether tool RawOutput is included or stripped.
func (b *ContextBuilder) buildUserPrompt(
	prTitle, prDescription, filePath, patch string,
	toolResults []*sandbox.ToolResult,
	traceID string,
	stripRawOutput bool,
) string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("## PR: %s\n\n", prTitle))
	if prDescription != "" {
		sb.WriteString(fmt.Sprintf("**Description**: %s\n\n", prDescription))
	}
	sb.WriteString(fmt.Sprintf("## File: `%s`\n\n", filePath))
	sb.WriteString("```diff\n")
	sb.WriteString(patch)
	sb.WriteString("\n```\n\n")

	if len(toolResults) > 0 {
		sb.WriteString("## Tool Results\n\n")
		for _, tr := range toolResults {
			sb.WriteString(fmt.Sprintf("**%s**: %s (status: %s)\n", tr.Tool, tr.Summary, tr.Status))
			if !stripRawOutput && len(tr.Findings) > 0 && len(tr.Findings) <= 10 {
				for _, f := range tr.Findings {
					sb.WriteString(fmt.Sprintf("  - [%s] %s:%d %s\n",
						f.Severity, f.FilePath, f.Line, truncate(f.Message, 120)))
				}
			}
		}
		sb.WriteString("\n")
	}

	sb.WriteString(fmt.Sprintf("Please review the diff above. End each comment with: trace_id: %s\n", traceID))
	return sb.String()
}

// EstimatedInputTokens returns the approximate token count of the given prompts.
func EstimatedInputTokens(system, user string) int {
	return (len(system) + len(user)) / charsPerToken
}


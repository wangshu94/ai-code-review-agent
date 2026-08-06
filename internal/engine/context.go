package engine

import (
	"fmt"
	"strings"

	"github.com/codereview/agent/internal/config"
	"github.com/codereview/agent/internal/sandbox"
)

const systemPrompt = `You are an expert code reviewer. Your task is to review the provided code diff and identify potential issues.

For each issue you find:
- Start with [高置信度] if you are highly confident (e.g., definite bug, security issue, broken logic)
- Start with [仅供参考] if you are less certain (e.g., style suggestion, possible edge case, design note)
- Be specific and actionable
- Keep each comment concise (2-5 sentences)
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

// globalSystemPrompt is used for the whole-PR analysis pass.
const globalSystemPrompt = `You are a senior software engineer performing a thorough code review of a pull request.

Analyze ALL the changed files as a whole and produce a structured review report in the following exact Markdown format.
Be specific, cite file paths and line numbers where possible, and prioritize findings by severity (P1/P2/P3).

OUTPUT FORMAT (use these exact section headings):

## What this changes
[2-4 sentences describing the intent and approach of this PR]

## Merge readiness
[One of: Ready to merge / Needs changes / Blocked]
[One sentence summary of the blocking reason if not ready]

## Key findings
[List each finding as: - [P1/P2/P3] file/path:approximate_line - description]
[P1 = must fix before merge, P2 = should fix, P3 = nice to have]
[If none: - None]

## Cross-file concerns
[Describe any issues that span multiple files or affect the overall design]
[If none: None]

## Decision needed
[Any open questions the author or maintainer must answer before merge]
[If none: None]

## Before merge checklist
[- [ ] item for each required action before merging]
[If nothing required: - [ ] None]

Keep the report concise. Do not pad with praise or filler text.`

// agenticSystemPrompt extends the review instructions with tool-use guidance.
// It is used when the model is given the planned tool catalog as callable
// functions and may decide for itself which (if any) to invoke.
const agenticSystemPrompt = systemPrompt + `

## Tool use

You have been given a catalog of static-analysis tools as callable functions.
They are the ONLY tools available — you cannot run arbitrary shell commands.

Guidelines:
- Call a tool only when its output would change your review of THIS diff.
- Prefer at most 1-2 tool calls; each call costs time and budget.
- Pass a "target" argument only when narrowing the scan to the changed file helps.
  It must be a path relative to the repository root.
- If the diff is small, self-explanatory, or the tools cannot say anything useful
  about it, skip tools entirely and answer directly.
- When a tool call fails or is rejected, do not retry it with the same arguments.
- Once you have the information you need, stop calling tools and write the review.`

// safeTokenRatio is how much of maxContextTokens to use for input (70%), leaving 30% for output.
const safeTokenRatio = 0.70

// charsPerToken is the rough estimate of characters per LLM token.
const charsPerToken = 4

// GlobalAnalysis holds the raw Markdown output of the whole-PR analysis pass.
type GlobalAnalysis struct {
	Raw string
}

// ContextBuilder assembles the prompt context for an LLM review call.
type ContextBuilder struct{}

// NewContextBuilder creates a ContextBuilder.
func NewContextBuilder() *ContextBuilder {
	return &ContextBuilder{}
}

// BuildGlobalRequest assembles prompts for a whole-PR global analysis.
// allPatches maps filePath to sanitized diff. toolSummaries lists per-file tool findings.
func (b *ContextBuilder) BuildGlobalRequest(
	prTitle, prDescription string,
	allPatches map[string]string,
	toolSummaries []string,
	maxContextTokens int,
) (systemP, userP string) {
	userP = b.buildGlobalUserPrompt(prTitle, prDescription, allPatches, toolSummaries, 150)

	if maxContextTokens > 0 {
		safeChars := int(float64(maxContextTokens) * safeTokenRatio * charsPerToken)
		if len(globalSystemPrompt)+len(userP) > safeChars {
			userP = b.buildGlobalUserPrompt(prTitle, prDescription, allPatches, toolSummaries, 50)
		}
	}
	return globalSystemPrompt, userP
}

func (b *ContextBuilder) buildGlobalUserPrompt(
	prTitle, prDescription string,
	allPatches map[string]string,
	toolSummaries []string,
	perFilePatchLines int,
) string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("## PR Title: %s\n\n", prTitle))
	if prDescription != "" {
		desc := prDescription
		if len(desc) > 600 {
			desc = desc[:600] + "..."
		}
		sb.WriteString(fmt.Sprintf("**Description**: %s\n\n", desc))
	}
	sb.WriteString("## Changed files and diffs\n\n")
	for filePath, patch := range allPatches {
		sb.WriteString(fmt.Sprintf("### `%s`\n```diff\n", filePath))
		sb.WriteString(TruncatePatch(patch, perFilePatchLines))
		sb.WriteString("\n```\n\n")
	}
	if len(toolSummaries) > 0 {
		sb.WriteString("## Static analysis findings\n\n")
		for _, s := range toolSummaries {
			sb.WriteString("- " + s + "\n")
		}
		sb.WriteString("\n")
	}
	sb.WriteString("Please produce the structured review report as specified.\n")
	return sb.String()
}

// BuildRequest assembles the system and user prompts for a per-shard review.
func (b *ContextBuilder) BuildRequest(
	prTitle, prDescription, filePath, patch string,
	toolResults []*sandbox.ToolResult,
	traceID string,
	maxContextTokens int,
) (systemP, userP string) {
	sys := strings.ReplaceAll(systemPrompt, "{TRACE_ID}", traceID)

	safeChars := 0
	if maxContextTokens > 0 {
		safeChars = int(float64(maxContextTokens) * safeTokenRatio * charsPerToken)
	}

	user := b.buildUserPrompt(prTitle, prDescription, filePath, patch, toolResults, traceID, false)

	if safeChars > 0 && len(user) > safeChars {
		user = b.buildUserPrompt(prTitle, prDescription, filePath, patch, toolResults, traceID, true)
	}

	if safeChars > 0 && len(user) > safeChars {
		maxDiffChars := safeChars - len(sys) - 500
		if maxDiffChars < 200 {
			maxDiffChars = 200
		}
		if len(patch) > maxDiffChars {
			patch = patch[:maxDiffChars] + "\n[... diff truncated due to context limit ...]"
		}
		user = b.buildUserPrompt(prTitle, prDescription, filePath, patch, toolResults, traceID, true)
	}

	if safeChars > 0 && len(user) > safeChars {
		if len(prDescription) > 200 {
			prDescription = prDescription[:200] + "..."
		}
		user = b.buildUserPrompt(prTitle, prDescription, filePath, patch, toolResults, traceID, true)
	}

	if maxContextTokens <= 0 {
		patch = TruncatePatch(patch, 300)
		user = b.buildUserPrompt(prTitle, prDescription, filePath, patch, toolResults, traceID, false)
	}

	return sys, user
}

// BuildAgenticRequest assembles the prompts for an agentic (function-calling)
// per-shard review. It reuses BuildRequest's truncation logic for the diff and
// tool-result sections, then appends a human-readable listing of the tool catalog
// so the model knows what is on offer even if the provider drops tool metadata.
func (b *ContextBuilder) BuildAgenticRequest(
	prTitle, prDescription, filePath, patch string,
	tools []config.ToolConfig,
	toolResults []*sandbox.ToolResult,
	traceID string,
	maxContextTokens int,
) (systemP, userP string) {
	_, user := b.BuildRequest(prTitle, prDescription, filePath, patch, toolResults, traceID, maxContextTokens)
	sys := strings.ReplaceAll(agenticSystemPrompt, "{TRACE_ID}", traceID)
	return sys, user + buildToolCatalogSection(tools)
}

// buildToolCatalogSection renders the planned tool catalog as Markdown.
func buildToolCatalogSection(tools []config.ToolConfig) string {
	if len(tools) == 0 {
		return "\n## Available Tools\n\nNone are available for this change; review the diff directly.\n"
	}
	var sb strings.Builder
	sb.WriteString("\n## Available Tools\n\n")
	for _, t := range tools {
		desc := t.Description
		if desc == "" {
			desc = t.Command
		}
		sb.WriteString(fmt.Sprintf("- `%s`: %s\n", t.Name, desc))
	}
	sb.WriteString("\nCall a tool only if its result would change your review.\n")
	return sb.String()
}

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

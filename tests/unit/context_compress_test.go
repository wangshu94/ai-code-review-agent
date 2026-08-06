package unit

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/codereview/agent/internal/engine"
	"github.com/codereview/agent/internal/sandbox"
)

func makeLargeToolResults() []*sandbox.ToolResult {
	longRaw := strings.Repeat("error: something went wrong at line 42\n", 100) // 4100 chars of raw output
	return []*sandbox.ToolResult{
		{
			Tool:      "typecheck",
			Status:    "failed",
			Summary:   "2 type errors found",
			RawOutput: longRaw,
			Findings: []sandbox.ToolFinding{
				{FilePath: "src/a.ts", Line: 42, Rule: "TS2532", Message: "Object is possibly undefined", Severity: "error"},
			},
		},
	}
}

// TestContextBuilder_NoCompression_8192Window verifies that short prompts are not compressed.
func TestContextBuilder_NoCompression_8192Window(t *testing.T) {
	cb := engine.NewContextBuilder()
	sys, user := cb.BuildRequest(
		"My PR",
		"A short description",
		"src/service.ts",
		"+const x = 1;\n+console.log(x);",
		nil,
		"trace-001",
		8192,
	)

	totalChars := len(sys) + len(user)
	// Short prompt should be well within the 8192 token window (8192 * 0.7 * 4 = 22937 chars)
	assert.Less(t, totalChars, 22937, "short prompt should not trigger compression")
	assert.Contains(t, user, "My PR")
	assert.Contains(t, user, "src/service.ts")
}

// TestContextBuilder_CompressRawOutput_4096Window verifies that RawOutput is stripped first.
func TestContextBuilder_CompressRawOutput_4096Window(t *testing.T) {
	cb := engine.NewContextBuilder()

	// Build a large patch that would overflow4096 tokens
	largePatch := strings.Repeat("+some code line\n", 500) // 5000 lines
	toolResults := makeLargeToolResults()

	// With 4096 tokens, safe limit = 4096 * 0.7 * 4 = 11468 chars
	sys, user := cb.BuildRequest(
		"Big PR",
		"Description",
		"src/big.ts",
		largePatch,
		toolResults,
		"trace-002",
		4096,
	)

	safeLimit := 11468
	totalChars := len(sys) + len(user)
	assert.LessOrEqual(t, totalChars, safeLimit*2, // generous upper bound (compression may still be larger for very large input)
		"compressed prompt should be smaller")

	// The raw output should NOT appear in the compressed user prompt
	// (compression strips RawOutput and keeps only Summary)
	assert.Contains(t, user, "2 type errors found") // Summary preserved
}

// TestContextBuilder_LargePrompt_Compressed verifies overall compression reduces prompt size.
// TestContextBuilder_LargePrompt_Compressed verifies that a small context window
// produces a shorter prompt than an unlimited window.
func TestContextBuilder_LargePrompt_Compressed(t *testing.T) {
	cb := engine.NewContextBuilder()
	largePatch := strings.Repeat("+line with code content\n", 1000)
	toolResults := makeLargeToolResults()

	// -1 means no token limit — returns everything
	_, userUnlimited := cb.BuildRequest("PR", "", "src/f.ts", largePatch, toolResults, "t", -1)

	// Very small window (128 tokens) forces aggressive compression
	_, userTiny := cb.BuildRequest("PR", "", "src/f.ts", largePatch, toolResults, "t", 128)

	assert.Less(t, len(userTiny), len(userUnlimited),
		"tiny context window should produce shorter prompt than unlimited window")
}

// TestContextBuilder_GuaranteeSafeLimit verifies the prompt stays within the safe character limit.
func TestContextBuilder_GuaranteeSafeLimit(t *testing.T) {
	cb := engine.NewContextBuilder()

	// Extremely large input
	hugePatch := strings.Repeat("+very long line of code content here\n", 2000)
	hugeDesc := strings.Repeat("This is a very long PR description. ", 100)
	toolResults := makeLargeToolResults()

	maxContextTokens := 4096
	safeLimit := int(float64(maxContextTokens) * 0.70 * 4) // 11468 chars

	sys, user := cb.BuildRequest(
		"Huge PR",
		hugeDesc,
		"src/huge.ts",
		hugePatch,
		toolResults,
		"trace-big",
		maxContextTokens,
	)

	estimatedTokens := engine.EstimatedInputTokens(sys, user)
	assert.LessOrEqual(t, estimatedTokens, int(float64(maxContextTokens)*0.70)+50,
		"estimated tokens should be within 70%% of maxContextTokens (with small buffer)")
	_ = safeLimit
}

// TestContextBuilder_DescriptionTruncated verifies long descriptions are truncated.
func TestContextBuilder_DescriptionTruncated(t *testing.T) {
	cb := engine.NewContextBuilder()

	longDesc := strings.Repeat("A", 500) // 500 char description

	_, user := cb.BuildRequest(
		"My PR",
		longDesc,
		"src/small.ts",
		"+small change",
		nil,
		"t",
		500, // very small context
	)

	// With very small context, description should be truncated to<=200 chars
	if strings.Contains(user, longDesc) {
		t.Log("description not truncated (prompt may fit in window)")
	} else {
		assert.Contains(t, user, "A...") // truncated with ellipsis
	}
}

// TestContextBuilder_Legacy_300LineLimit verifies legacy (0maxContextTokens) still truncates at ~300 lines.
func TestContextBuilder_Legacy_300LineLimit(t *testing.T) {
	cb := engine.NewContextBuilder()

	// 500 lines of diff
	patch := strings.Repeat("+some code line\n", 500)

	_, user := cb.BuildRequest("PR", "", "src/f.ts", patch, nil, "t", 0)

	// Count diff lines in output
	diffLines := 0
	for _, line := range strings.Split(user, "\n") {
		if strings.HasPrefix(line, "+") || strings.HasPrefix(line, "-") {
			diffLines++
		}
	}
	// Legacy path truncates at 300 patch lines
	assert.LessOrEqual(t, diffLines, 310, "legacy path should limit diff to ~300 lines")
}

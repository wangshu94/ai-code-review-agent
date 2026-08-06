package unit

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/codereview/agent/internal/config"
	"github.com/codereview/agent/internal/engine"
	"github.com/codereview/agent/internal/sandbox"
)

// --- helpers ---

func testRules() []config.RuleConfig {
	return []config.RuleConfig{
		{
			ID: "ts-type-error",
			When: config.RuleWhen{
				Tool:"typecheck",
				Status:   "failed",
				Severity: "error",
			},
			Output: config.RuleOutput{Confidence: "high", Template: "TypeScript type error: {message}"},
		},
		{
			ID: "eslint-error",
			When: config.RuleWhen{
				Tool:     "eslint",
				Severity: "error",
			},
			Output: config.RuleOutput{Confidence: "high", Template: "ESLint error ({rule}): {message}"},
		},
		{
			ID: "eslint-warning",
			When: config.RuleWhen{
				Tool:     "eslint",
				Severity: "warning",
			},
			Output: config.RuleOutput{Confidence: "reference", Template: "ESLint warning ({rule}): {message}"},
		},
		{
			ID: "secret-detected",
			When: config.RuleWhen{
				Tool:"secret_scan",
				Status: "failed",
			},
			Output: config.RuleOutput{Confidence: "high", Template: "Possible secret detected."},
		},
	}
}

// --- ScoreToolResult tests ---

func TestScoreToolResult_TypecheckError_HighConfidence(t *testing.T) {
	scorer := engine.NewScorer(testRules())
	result := &sandbox.ToolResult{
		Tool:   "typecheck",
		Status: "failed",
		Findings: []sandbox.ToolFinding{
			{FilePath: "src/user.ts", Line: 42, Rule: "TS2532", Message: "Object is possibly undefined", Severity: "error"},
		},
		RawOutput: "src/user.ts:42:5errorTS2532: Object is possibly 'undefined'",
	}

	comments := scorer.ScoreToolResult("task-1", result, "src/user.ts")
	require.Len(t, comments, 1)
	assert.Equal(t, "high", comments[0].Confidence)
	assert.Equal(t, "tool", comments[0].Source)
	assert.Contains(t, comments[0].Body, "[高置信度]")
	assert.Contains(t, comments[0].Body, "TypeScript type error")
	assert.NotNil(t, comments[0].EvidenceJSON)
	assert.Equal(t, 42, *comments[0].LineNo)
	assert.Equal(t, "src/user.ts", comments[0].FilePath)
	assert.NotEmpty(t, comments[0].DedupeKey)
}

func TestScoreToolResult_ESLintError_HighConfidence(t *testing.T) {
	scorer := engine.NewScorer(testRules())
	result := &sandbox.ToolResult{
		Tool:   "eslint",
		Status: "failed",
		Findings: []sandbox.ToolFinding{
			{FilePath: "src/a.ts", Line: 10, Rule: "no-console", Message: "Unexpected console statement", Severity: "error"},
		},
		RawOutput: "src/a.ts:10error no-console: Unexpected console statement",
	}

	comments := scorer.ScoreToolResult("task-1", result, "src/a.ts")
	require.Len(t, comments, 1)
	assert.Equal(t, "high", comments[0].Confidence)
	assert.Contains(t, comments[0].Body, "ESLint error")
}

func TestScoreToolResult_ESLintWarning_ReferenceConfidence(t *testing.T) {
	scorer := engine.NewScorer(testRules())
	result := &sandbox.ToolResult{
		Tool:   "eslint",
		Status: "failed",
		Findings: []sandbox.ToolFinding{
			{FilePath: "src/b.ts", Line: 5, Rule: "prefer-const", Message: "Use const instead of let", Severity: "warning"},
		},
		RawOutput: "src/b.ts:5 warning",
	}

	comments := scorer.ScoreToolResult("task-1", result, "src/b.ts")
	require.Len(t, comments, 1)
	assert.Equal(t, "reference", comments[0].Confidence)
	assert.Contains(t, comments[0].Body, "[仅供参考]")
}

func TestScoreToolResult_SecretScan_HighConfidence(t *testing.T) {
	scorer := engine.NewScorer(testRules())
	result := &sandbox.ToolResult{
		Tool:      "secret_scan",
		Status:    "failed",
		Findings:  []sandbox.ToolFinding{},
		RawOutput: "detected API key pattern",
	}

	comments := scorer.ScoreToolResult("task-1", result, "config.py")
	require.Len(t, comments, 1)
	assert.Equal(t, "high", comments[0].Confidence)
	assert.Contains(t, comments[0].Body, "secret")
}

func TestScoreToolResult_NoFindings_NoComments(t *testing.T) {
	scorer := engine.NewScorer(testRules())
	result := &sandbox.ToolResult{
		Tool:      "typecheck",
		Status:    "passed",
		Findings:  []sandbox.ToolFinding{},
		RawOutput: "",
	}

	comments := scorer.ScoreToolResult("task-1", result, "src/clean.ts")
	assert.Empty(t, comments)
}

func TestScoreToolResult_EvidenceJSON_Structure(t *testing.T) {
	scorer := engine.NewScorer(testRules())
	result := &sandbox.ToolResult{
		Tool:   "typecheck",
		Status: "failed",
		Findings: []sandbox.ToolFinding{
			{Rule: "TS2532", Message: "Object is possibly undefined", Severity: "error"},
		},
		RawOutput: "some output",
	}

	comments := scorer.ScoreToolResult("task-1", result, "src/x.ts")
	require.Len(t, comments, 1)
	require.NotNil(t, comments[0].EvidenceJSON)

	var ev map[string]string
	require.NoError(t, json.Unmarshal(comments[0].EvidenceJSON, &ev))
	assert.Equal(t, "typecheck", ev["tool"])
	assert.NotEmpty(t, ev["rule"])
}

// --- expandTemplate / ruleMatches regression tests ---

// A failed tool run with no findings must not produce a per-finding lint comment.
// Reproduces the published "[高置信度] ESLint rule violation ({rule}): {message}" bug
// where a tool failure (e.g. binary missing) matched the severity-based eslint-error
// rule via the finding-less Case 2 path.
func TestScoreToolResult_FailedToolNoFindings_NoLintComment(t *testing.T) {
	scorer := engine.NewScorer(testRules())
	result := &sandbox.ToolResult{
		Tool:      "eslint",
		Status:    "failed",
		Findings:  []sandbox.ToolFinding{},
		RawOutput: "executable file not found in $PATH",
	}

	comments := scorer.ScoreToolResult("task-1", result, "src/a.ts")
	assert.Empty(t, comments)
}

// A finding-less result whose rule template still contains {placeholders} must not
// emit them literally. This is the exact expandTemplate failure mode published to PR #3.
func TestScoreToolResult_NilFindingTemplatedRule_NoLiteralPlaceholders(t *testing.T) {
	rules := []config.RuleConfig{
		{
			ID: "custom-status",
			When: config.RuleWhen{
				Tool:   "my_tool",
				Status: "failed",
			},
			Output: config.RuleOutput{Confidence: "high", Template: "Tool failed ({rule}): {message}"},
		},
	}
	scorer := engine.NewScorer(rules)
	result := &sandbox.ToolResult{
		Tool:      "my_tool",
		Status:    "failed",
		Findings:  []sandbox.ToolFinding{},
		RawOutput: "boom",
	}

	comments := scorer.ScoreToolResult("task-1", result, "src/x.ts")
	require.Len(t, comments, 1)
	assert.NotContains(t, comments[0].Body, "{rule}")
	assert.NotContains(t, comments[0].Body, "{message}")
}

// A non-nil finding with empty Rule/Message must still resolve the template without
// leaving literal placeholders behind.
func TestScoreToolResult_EmptyRuleMessage_NoLiteralPlaceholders(t *testing.T) {
	scorer := engine.NewScorer(testRules())
	result := &sandbox.ToolResult{
		Tool:   "eslint",
		Status: "failed",
		Findings: []sandbox.ToolFinding{
			{FilePath: "src/a.ts", Line: 10, Severity: "error", Rule: "", Message: ""},
		},
		RawOutput: "err",
	}

	comments := scorer.ScoreToolResult("task-1", result, "src/a.ts")
	require.Len(t, comments, 1)
	assert.NotContains(t, comments[0].Body, "{rule}")
	assert.NotContains(t, comments[0].Body, "{message}")
}

// --- DedupeKey stability tests ---

func TestDedupeKey_DeterministicAcrossCallsForSameInput(t *testing.T) {
	scorer := engine.NewScorer(testRules())
	result := &sandbox.ToolResult{
		Tool:   "typecheck",
		Status: "failed",
		Findings: []sandbox.ToolFinding{
			{FilePath: "src/user.ts", Line: 42, Rule: "TS2532", Message: "Object is possibly undefined", Severity: "error"},
		},
		RawOutput: "err",
	}

	c1 := scorer.ScoreToolResult("task-abc", result, "src/user.ts")
	c2 := scorer.ScoreToolResult("task-abc", result, "src/user.ts")

	require.Len(t, c1, 1)
	require.Len(t, c2, 1)
	assert.Equal(t, c1[0].DedupeKey, c2[0].DedupeKey)
}

func TestDedupeKey_DifferentTaskID_DifferentKey(t *testing.T) {
	scorer := engine.NewScorer(testRules())
	result := &sandbox.ToolResult{
		Tool:   "typecheck",
		Status: "failed",
		Findings: []sandbox.ToolFinding{
			{FilePath: "src/x.ts", Line: 1, Message: "err", Severity: "error"},
		},
		RawOutput: "err",
	}

	c1 := scorer.ScoreToolResult("task-111", result, "src/x.ts")
	c2 := scorer.ScoreToolResult("task-222", result, "src/x.ts")

	require.Len(t, c1, 1)
	require.Len(t, c2, 1)
	assert.NotEqual(t, c1[0].DedupeKey, c2[0].DedupeKey)
}

// --- ScoreLLMResponse tests ---

func TestScoreLLMResponse_HighConfidencePrefix(t *testing.T) {
	scorer := engine.NewScorer(testRules())
	content := "[高置信度] This is a definite bug.\n\n[仅供参考] This might be an issue."

	comments := scorer.ScoreLLMResponse("task-1", content, "src/file.ts", "trace-xyz")
	require.Len(t, comments, 2)
	assert.Equal(t, "high", comments[0].Confidence)
	assert.Equal(t, "llm", comments[0].Source)
	assert.Equal(t, "reference", comments[1].Confidence)
}

func TestScoreLLMResponse_TraceIDAppended(t *testing.T) {
	scorer := engine.NewScorer(testRules())
	content := "[仅供参考] Consider edge case."

	comments := scorer.ScoreLLMResponse("task-1", content, "src/f.ts", "trace-abc")
	require.Len(t, comments, 1)
	assert.Contains(t, comments[0].Body, "trace_id: trace-abc")
}

func TestScoreLLMResponse_EmptyResponse_NoComments(t *testing.T) {
	scorer := engine.NewScorer(testRules())
	comments := scorer.ScoreLLMResponse("task-1", "", "src/f.ts", "trace-x")
	assert.Empty(t, comments)
}

// --- ContextBuilder tests ---

func TestContextBuilder_ContainsPatchAndTitle(t *testing.T) {
	cb := engine.NewContextBuilder()
	sys, user := cb.BuildRequest(
		"Fix null reference",
		"This PR fixes a null dereference",
		"src/service.ts",
		"+const x = null;\n+console.log(x.name);",
		nil,
		"trace-001",
		0,
	)

	assert.NotEmpty(t, sys)
	assert.Contains(t, user, "Fix null reference")
	assert.Contains(t, user, "src/service.ts")
	assert.Contains(t, user, "x.name")
	assert.Contains(t, user, "trace-001")
}

func TestContextBuilder_ToolResultsIncluded(t *testing.T) {
	cb := engine.NewContextBuilder()
	toolResults := []*sandbox.ToolResult{
		{Tool: "typecheck", Status: "failed", Summary: "2 type errors found"},
	}
	_, user := cb.BuildRequest("PR title", "", "src/a.ts", "+line", toolResults, "trace-002", 0)
	assert.Contains(t, user, "typecheck")
	assert.Contains(t, user, "2 type errors found")
}

func TestContextBuilder_PatchTruncation(t *testing.T) {
	cb := engine.NewContextBuilder()
	// Build a patch with 50 lines
	var patch string
	for i := 0; i < 50; i++ {
		patch += "+some code line\n"
	}
	_, user := cb.BuildRequest("title", "", "src/big.ts", patch, nil, "trace-003", 10)
	assert.Contains(t, user, "truncated")
}

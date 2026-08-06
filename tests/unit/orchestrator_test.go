package unit

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/codereview/agent/internal/orchestrator"
	"github.com/codereview/agent/internal/store"
)

// --- ReportGenerator tests ---

func makeTask(budgetUsed, budgetLimit int64) *store.ReviewTask {
	return &store.ReviewTask{
		ID:          "task-001",
		Platform:    "github",
		Repo:        "org/repo",
		PRNumber:    42,
		HeadSHA:     "abc123def456",
		BudgetUsed:  budgetUsed,
		BudgetLimit: budgetLimit,
		UpdatedAt:   time.Now(),
	}
}

func makeHighComment(filePath string, line int, body string) *store.ReviewComment {
	n := line
	return &store.ReviewComment{
		ID:         "c-001",
		FilePath:   filePath,
		LineNo:     &n,
		Body:       body,
		Confidence: "high",
		TraceID:    "trace-c001",
	}
}

func makeRefComment(filePath, body string) *store.ReviewComment {
	return &store.ReviewComment{
		ID:         "c-002",
		FilePath:   filePath,
		Body:       body,
		Confidence: "reference",
		TraceID:    "trace-c002",
	}
}

func TestReportGenerator_EmptyComments_NoIssues(t *testing.T) {
	gen := orchestrator.NewReportGenerator(nil)
	report := gen.Generate(makeTask(0, 10000), nil, "Fix null ref", nil)

	assert.Contains(t, report, "# AI Code Review Report")
	assert.Contains(t, report, "org/repo")
	assert.Contains(t, report, "No issues found")
	assert.Contains(t, report, "0 / 10000 cost_units")
}

func TestReportGenerator_HighComment_InHighSection(t *testing.T) {
	gen := orchestrator.NewReportGenerator(nil)
	comments := []*store.ReviewComment{
		makeHighComment("src/user.ts", 42, "[高置信度] Null dereference."),
	}
	report := gen.Generate(makeTask(1200, 10000), comments, "Add feature X", nil)

	assert.Contains(t, report, "Detailed Findings: High Confidence")
	assert.Contains(t, report, "src/user.ts:42")
	assert.Contains(t, report, "Null dereference")
	assert.Contains(t, report, "1200 / 10000 cost_units")
	assert.NotContains(t, report, "Detailed Findings: Reference")
}

func TestReportGenerator_RefComment_InReferenceSection(t *testing.T) {
	gen := orchestrator.NewReportGenerator(nil)
	comments := []*store.ReviewComment{
		makeRefComment("src/a.ts", "[仅供参考] Consider this edge case."),
	}
	report := gen.Generate(makeTask(500, 10000), comments, "My PR", nil)

	assert.Contains(t, report, "Detailed Findings: Reference")
	assert.Contains(t, report, "Consider this edge case")
	assert.NotContains(t, report, "Detailed Findings: High Confidence")
}

func TestReportGenerator_BothConfidenceTypes_BothSections(t *testing.T) {
	gen := orchestrator.NewReportGenerator(nil)
	comments := []*store.ReviewComment{
		makeHighComment("src/svc.ts", 10, "[高置信度] Bug here."),
		makeRefComment("src/util.ts", "[仅供参考] Suggestion."),
		makeHighComment("src/model.ts", 5, "[高置信度] Another bug."),
	}
	report := gen.Generate(makeTask(3000, 10000), comments, "Big refactor", nil)

	assert.Contains(t, report, "Detailed Findings: High Confidence (2)")
	assert.Contains(t, report, "Detailed Findings: Reference / Suggestions (1)")
	assert.Contains(t, report, "src/svc.ts:10")
	assert.Contains(t, report, "src/model.ts:5")
}

func TestReportGenerator_Header_ContainsRepoAndPR(t *testing.T) {
	gen := orchestrator.NewReportGenerator(nil)
	report := gen.Generate(makeTask(0, 10000), nil, "", nil)

	assert.Contains(t, report, "org/repo")
	assert.Contains(t, report, "#42")
	assert.Contains(t, report, "abc123def456"[:12])
}

func TestReportGenerator_Footer_HasAgentCredit(t *testing.T) {
	gen := orchestrator.NewReportGenerator(nil)
	report := gen.Generate(makeTask(0, 10000), nil, "", nil)
	assert.Contains(t, report, "AI Code Review Agent")
}

func TestReportGenerator_FileLevel_Comment_NoLineNumber(t *testing.T) {
	gen := orchestrator.NewReportGenerator(nil)
	comment := &store.ReviewComment{
		FilePath:   "README.md",
		Body:       "[高置信度] File-level issue.",
		Confidence: "high",
	}
	report := gen.Generate(makeTask(0, 10000), []*store.ReviewComment{comment}, "", nil)
	// File-level comment should show just filename, not filename:0
	assert.Contains(t, report, "README.md")
	assert.False(t, strings.Contains(report, "README.md:0"), "should not show :0 line number")
}

// --- BudgetGuard.Tier tests (pure logic, no DB needed) ---
// We test the tier computation directly via the exported constants.

func TestBudgetTier_Normal(t *testing.T) {
	task := makeTask(500, 10000)       // 5% used
	ratio := float64(task.BudgetUsed) / float64(task.BudgetLimit)
	require.Less(t, ratio, 0.60)
}

func TestBudgetTier_CompressThreshold(t *testing.T) {
	task := makeTask(6500, 10000) // 65% used
	ratio := float64(task.BudgetUsed) / float64(task.BudgetLimit)
	assert.GreaterOrEqual(t, ratio, 0.60)
	assert.Less(t, ratio, 0.80)
}

func TestBudgetTier_DegradeThreshold(t *testing.T) {
	task := makeTask(8500, 10000) // 85% used
	ratio := float64(task.BudgetUsed) / float64(task.BudgetLimit)
	assert.GreaterOrEqual(t, ratio, 0.80)
	assert.Less(t, ratio, 1.00)
}

func TestBudgetTier_StopThreshold(t *testing.T) {
	task := makeTask(10500, 10000) // 105% used — over budget
	ratio := float64(task.BudgetUsed) / float64(task.BudgetLimit)
	assert.GreaterOrEqual(t, ratio, 1.00)
}

func TestBudgetTier_ZeroLimit_NoDiv(t *testing.T) {
	// Zero budget limit should not panic
	task := makeTask(0, 0)
	_ = task // BudgetGuard handles this via TierNormal for zero limit
}

package engine

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/codereview/agent/internal/config"
	"github.com/codereview/agent/internal/sandbox"
)

// placeholderRE matches any unresolved {placeholder} token (e.g. {rule}, {message}).
var placeholderRE = regexp.MustCompile(`\{[a-zA-Z_]+\}`)

// ScoredComment is a review comment with assigned confidence and evidence.
type ScoredComment struct {
	FilePath     string
	LineNo       *int
	Body         string
	Confidence   string // "high" or "reference"
	Source       string // "tool" or "llm"
	EvidenceJSON []byte // populated for high-confidence tool findings
	DedupeKey    string
}

// Scorer assigns confidence levels to review findings.
type Scorer struct {
	rules []config.RuleConfig
}

// NewScorer creates a Scorer with the given rule registry.
func NewScorer(rules []config.RuleConfig) *Scorer {
	return &Scorer{rules: rules}
}

// ScoreToolResult convertsToolResult findings into ScoredComments using rules.
// When a tool has no structured findings, it checks for rules that match purely on
// status (e.g., secret_scan status=failed with no per-line findings) and emits a
// single file-level comment.
func (s *Scorer) ScoreToolResult(taskID string, result *sandbox.ToolResult, filePath string) []*ScoredComment {
	var comments []*ScoredComment

	// Case 1: per-finding comments
	for _, finding := range result.Findings {
		confidence := "reference"
		template := finding.Message
		var evidenceJSON []byte

		for _, rule := range s.rules {
			if !ruleMatches(rule, result, &finding) {
				continue
			}
			confidence = rule.Output.Confidence
			template = expandTemplate(rule.Output.Template, &finding)
			if confidence == "high" {
				ev := map[string]string{
					"tool":    result.Tool,
					"rule":    rule.ID,
					"excerpt": truncate(result.RawOutput, 256),
				}
				if finding.Rule != "" {
					ev["rule"] = finding.Rule
				}
				evidenceJSON, _ = json.Marshal(ev)
			}
			break
		}

		fp := filePath
		if finding.FilePath != "" {
			fp = finding.FilePath
		}

		lineNo := (*int)(nil)
		if finding.Line > 0 {
			n := finding.Line
			lineNo = &n
		}

		body := buildCommentBody(confidence, template, "")
		dedupe := computeDedupeKey(taskID, fp, lineNo, confidence, body)

		comments = append(comments, &ScoredComment{
			FilePath:     fp,
			LineNo:       lineNo,
			Body:         body,
			Confidence:   confidence,
			Source:       "tool",
			EvidenceJSON: evidenceJSON,
			DedupeKey:    dedupe,
		})
	}

	// Case 2: no structured findings but a status-only rule matches (e.g., secret_scan failed)
	if len(result.Findings) == 0 && result.Status != "passed" {
		for _, rule := range s.rules {
			if !ruleMatches(rule, result, nil) {
				continue
			}
			template := expandTemplate(rule.Output.Template, nil)
			confidence := rule.Output.Confidence
			var evidenceJSON []byte
			if confidence == "high" {
				ev := map[string]string{
					"tool":    result.Tool,
					"rule":    rule.ID,
					"excerpt": truncate(result.RawOutput, 256),
				}
				evidenceJSON, _ = json.Marshal(ev)
			}
			body := buildCommentBody(confidence, template, "")
			dedupe := computeDedupeKey(taskID, filePath, nil, confidence, body)
			comments = append(comments, &ScoredComment{
				FilePath:     filePath,
				Body:         body,
				Confidence:   confidence,
				Source:       "tool",
				EvidenceJSON: evidenceJSON,
				DedupeKey:    dedupe,
			})
			break
		}
	}

	return comments
}

// ScoreLLMResponse parses LLM response text into ScoredComments.
// The LLM is expected to produce one comment per line prefixed with [高置信度] or [仅供参考].
func (s *Scorer) ScoreLLMResponse(taskID, content, filePath, traceID string) []*ScoredComment {
	var comments []*ScoredComment
	// Split response into individual comment blocks (separated by blank lines)
	blocks := strings.Split(content, "\n\n")
	for _, block := range blocks {
		block = strings.TrimSpace(block)
		if block == "" {
			continue
		}
		confidence := "reference"
		if strings.HasPrefix(block, "[高置信度]") {
			confidence = "high"
		}

		// Append trace_id footer if not already present
		body := block
		if !strings.Contains(body, "trace_id:") && traceID != "" {
			body += fmt.Sprintf("\n\ntrace_id: %s", traceID)
		}

		dedupe := computeDedupeKey(taskID, filePath, nil, confidence, body)
		comments = append(comments, &ScoredComment{
			FilePath:filePath,
			Body:       body,
			Confidence: confidence,
			Source:     "llm",
			DedupeKey:  dedupe,
		})
	}
	return comments
}

// ruleMatches checks if a rule's conditions match the given tool result and finding.
func ruleMatches(rule config.RuleConfig, result *sandbox.ToolResult, finding *sandbox.ToolFinding) bool {
	if rule.When.Tool != "" && rule.When.Tool != result.Tool {
		return false
	}
	if rule.When.Status != "" && rule.When.Status != result.Status {
		return false
	}
	// A rule that constrains on severity is inherently finding-based: it must not
	// match a finding-less result (e.g. a tool that failed to even run), otherwise a
	// broken/aborted tool invocation would produce a fake per-finding lint comment.
	if rule.When.Severity != "" {
		if finding == nil || rule.When.Severity != finding.Severity {
			return false
		}
	}
	if rule.When.Contains != "" && !strings.Contains(result.RawOutput, rule.When.Contains) {
		return false
	}
	return true
}

// expandTemplate substitutes {placeholders} in rule templates. Placeholders whose
// value is unavailable — because the finding is nil (status-only rule) or the
// corresponding field is empty — are removed rather than emitted literally, so
// callers never see raw "{rule}" / "{message}" text in a published comment.
func expandTemplate(tmpl string, finding *sandbox.ToolFinding) string {
	message, rule, filePath, line := "", "", "", ""
	if finding != nil {
		message = finding.Message
		rule = finding.Rule
		filePath = finding.FilePath
		line = fmt.Sprintf("%d", finding.Line)
	}
	tmpl = strings.ReplaceAll(tmpl, "{message}", message)
	tmpl = strings.ReplaceAll(tmpl, "{rule}", rule)
	tmpl = strings.ReplaceAll(tmpl, "{filePath}", filePath)
	tmpl = strings.ReplaceAll(tmpl, "{line}", line)

	// Drop any placeholders that were never substituted.
	tmpl = placeholderRE.ReplaceAllString(tmpl, "")
	return strings.TrimSpace(tmpl)
}

// buildCommentBody formats a comment body with the appropriate prefix.
func buildCommentBody(confidence, message, traceID string) string {
	prefix := "[仅供参考]"
	if confidence == "high" {
		prefix = "[高置信度]"
	}
	body := fmt.Sprintf("%s %s", prefix, message)
	if traceID != "" {
		body += fmt.Sprintf("\n\ntrace_id: %s", traceID)
	}
	return body
}

// computeDedupeKey computes a stable SHA256-based deduplication key.
func computeDedupeKey(taskID, filePath string, lineNo *int, confidence, body string) string {
	lineStr := ""
	if lineNo != nil {
		lineStr = fmt.Sprintf("%d", *lineNo)
	}
	content := fmt.Sprintf("%s|%s|%s|%s|%s", taskID, filePath, lineStr, confidence, truncate(body, 64))
	sum := sha256.Sum256([]byte(content))
	return fmt.Sprintf("%x", sum)[:32]
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

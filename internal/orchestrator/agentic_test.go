package orchestrator

// Internal tests: the agentic loop's safety boundary (validateArgs,
// resolveToolForShard) is unexported on purpose, so it is tested from inside the
// package rather than from tests/unit.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/codereview/agent/internal/config"
	"github.com/codereview/agent/internal/engine"
	"github.com/codereview/agent/internal/sandbox"
)

func semgrepLikeTool() config.ToolConfig {
	return config.ToolConfig{
		Name:             "semgrep",
		Command:          "semgrep",
		Args:             []string{"scan", "--json"},
		DefaultTarget:    "patch_file",
		AllowedExtraArgs: []string{"--severity=ERROR"},
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"target": map[string]any{"type": "string"},
			},
		},
	}
}

// -------- validateArgs: the security boundary --------

func TestValidateArgs_AcceptsEmpty(t *testing.T) {
	target, extra, err := validateArgs(semgrepLikeTool(), nil, "/tmp/ws")
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if target != "" || extra != nil {
		t.Fatalf("expected empty result, got target=%q extra=%v", target, extra)
	}
}

func TestValidateArgs_AcceptsRelativeTarget(t *testing.T) {
	target, _, err := validateArgs(semgrepLikeTool(), map[string]any{"target": "src/app.ts"}, "/tmp/ws")
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if target != "src/app.ts" {
		t.Fatalf("target = %q, want src/app.ts", target)
	}
}

func TestValidateArgs_RejectsUnknownArgument(t *testing.T) {
	_, _, err := validateArgs(semgrepLikeTool(), map[string]any{"rm_rf": "/"}, "/tmp/ws")
	if err == nil {
		t.Fatal("expected unknown argument to be rejected")
	}
	if !strings.Contains(err.Error(), "unknown argument") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestValidateArgs_RejectsPathEscape(t *testing.T) {
	cases := map[string]string{
		"absolute path":        "/etc/passwd",
		"parent traversal":     "../../etc/passwd",
		"normalized traversal": "src/../../../etc/passwd",
	}
	for name, target := range cases {
		t.Run(name, func(t *testing.T) {
			_, _, err := validateArgs(semgrepLikeTool(), map[string]any{"target": target}, "/tmp/ws")
			if err == nil {
				t.Fatalf("expected %q to be rejected", target)
			}
		})
	}
}

func TestValidateArgs_RejectsNonStringTarget(t *testing.T) {
	_, _, err := validateArgs(semgrepLikeTool(), map[string]any{"target": 42}, "/tmp/ws")
	if err == nil {
		t.Fatal("expected non-string target to be rejected")
	}
}

func TestValidateArgs_ExtraArgsAllowlist(t *testing.T) {
	tool := semgrepLikeTool()

	_, extra, err := validateArgs(tool, map[string]any{"extra_args": []any{"--severity=ERROR"}}, "/tmp/ws")
	if err != nil {
		t.Fatalf("allowlisted flag should be accepted, got %v", err)
	}
	if len(extra) != 1 || extra[0] != "--severity=ERROR" {
		t.Fatalf("extra = %v, want [--severity=ERROR]", extra)
	}

	if _, _, err := validateArgs(tool, map[string]any{"extra_args": []any{"--config=/etc/evil.yml"}}, "/tmp/ws"); err == nil {
		t.Fatal("expected a flag outside the allowlist to be rejected")
	}

	if _, _, err := validateArgs(tool, map[string]any{"extra_args": "--severity=ERROR"}, "/tmp/ws"); err == nil {
		t.Fatal("expected non-array extra_args to be rejected")
	}
}

func TestValidateArgs_ExtraArgsRejectedWhenNoAllowlist(t *testing.T) {
	tool := semgrepLikeTool()
	tool.AllowedExtraArgs = nil
	if _, _, err := validateArgs(tool, map[string]any{"extra_args": []any{"--severity=ERROR"}}, "/tmp/ws"); err == nil {
		t.Fatal("a tool without allowed_extra_args must reject every extra flag")
	}
}

// -------- resolveToolForShard --------

func TestResolveToolForShard_Workspace(t *testing.T) {
	tool := config.ToolConfig{Name: "eslint", Command: "eslint", Args: []string{"--format=json"}, DefaultTarget: "workspace"}
	shard := &engine.Shard{FilePath: "a.ts", Patch: "diff"}

	resolved, cleanup := resolveToolForShard(tool, "", nil, shard, "/tmp/ws")
	if cleanup != nil {
		cleanup()
	}
	want := []string{"--format=json", "/tmp/ws"}
	if !equalArgs(resolved.Args, want) {
		t.Fatalf("args = %v, want %v", resolved.Args, want)
	}
	if equalArgs(tool.Args, resolved.Args) {
		t.Fatal("the registry tool config must not be mutated")
	}
}

func TestResolveToolForShard_WorkspaceWithTargetAndExtraArgs(t *testing.T) {
	tool := config.ToolConfig{Name: "eslint", Command: "eslint", Args: []string{"--format=json"}, DefaultTarget: "workspace"}
	shard := &engine.Shard{FilePath: "a.ts", Patch: "diff"}

	resolved, _ := resolveToolForShard(tool, "src/app.ts", []string{"--quiet"}, shard, "/tmp/ws")
	want := []string{"--format=json", "--quiet", "/tmp/ws", "src/app.ts"}
	if !equalArgs(resolved.Args, want) {
		t.Fatalf("args = %v, want %v", resolved.Args, want)
	}
}

func TestResolveToolForShard_PatchFileWritesAndCleansUp(t *testing.T) {
	tool := config.ToolConfig{Name: "semgrep", Command: "semgrep", Args: []string{"scan"}, DefaultTarget: "patch_file"}
	shard := &engine.Shard{FilePath: "a.ts", Patch: "+ const x = 1;\n"}

	resolved, cleanup := resolveToolForShard(tool, "", nil, shard, "")
	if len(resolved.Args) != 2 {
		t.Fatalf("expected a temp patch file to be appended, got %v", resolved.Args)
	}
	tmpPath := resolved.Args[1]
	content, err := os.ReadFile(tmpPath)
	if err != nil {
		t.Fatalf("temp patch file unreadable: %v", err)
	}
	if string(content) != shard.Patch {
		t.Fatalf("temp file content = %q, want %q", content, shard.Patch)
	}

	if cleanup == nil {
		t.Fatal("expected a cleanup func for the temp file")
	}
	cleanup()
	if _, err := os.Stat(tmpPath); !os.IsNotExist(err) {
		t.Fatal("cleanup must remove the temp patch file")
	}
}

func TestResolveToolForShard_PatchFileIgnoresModelTarget(t *testing.T) {
	tool := config.ToolConfig{Name: "semgrep", Command: "semgrep", Args: []string{"scan"}, DefaultTarget: "patch_file"}
	shard := &engine.Shard{FilePath: "a.ts", Patch: "+x\n"}

	resolved, cleanup := resolveToolForShard(tool, "src/app.ts", nil, shard, "/tmp/ws")
	if cleanup != nil {
		cleanup()
	}
	for _, a := range resolved.Args {
		if a == "src/app.ts" {
			t.Fatal("patch_file tools scan the diff; the model's target must be ignored")
		}
	}
}

func TestResolveToolForShard_None(t *testing.T) {
	tool := config.ToolConfig{Name: "tsc", Command: "tsc", Args: []string{"--noEmit"}, DefaultTarget: "none"}
	shard := &engine.Shard{FilePath: "a.ts", Patch: "diff"}

	resolved, _ := resolveToolForShard(tool, "", nil, shard, "/tmp/ws")
	if !equalArgs(resolved.Args, []string{"--noEmit"}) {
		t.Fatalf("args = %v, want [--noEmit]", resolved.Args)
	}

	resolved, _ = resolveToolForShard(tool, "src/app.ts", nil, shard, "/tmp/ws")
	if !equalArgs(resolved.Args, []string{"--noEmit", "src/app.ts"}) {
		t.Fatalf("args = %v, want [--noEmit src/app.ts]", resolved.Args)
	}
}

// -------- BuildReviewContext --------

func TestBuildReviewContext(t *testing.T) {
	ws := t.TempDir()
	for _, name := range []string{"package.json", "tsconfig.json", ".eslintrc.json", "README.md"} {
		if err := os.WriteFile(filepath.Join(ws, name), []byte("{}"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(ws, "go.mod"), 0755); err != nil {
		t.Fatal(err)
	}

	shards := []*engine.Shard{
		{FilePath: "a.ts", Language: "typescript"},
		{FilePath: "b.ts", Language: "typescript"},
		{FilePath: "c.js", Language: "javascript"},
		{FilePath: "d.txt", Language: ""},
	}
	rc := BuildReviewContext(shards, ws)

	if !rc.CheckoutOK {
		t.Fatal("CheckoutOK should be true when a workspace dir is given")
	}
	if len(rc.Languages) != 2 || !rc.Languages["typescript"] || !rc.Languages["javascript"] {
		t.Fatalf("languages = %v, want {typescript, javascript}", rc.Languages)
	}
	for _, want := range []string{"package.json", "tsconfig.json", ".eslintrc.json"} {
		if !rc.ConfigFiles[want] {
			t.Fatalf("expected %s to be detected", want)
		}
	}
	if rc.ConfigFiles["README.md"] {
		t.Fatal("README.md is not a tracked config file")
	}
	if rc.ConfigFiles["go.mod"] {
		t.Fatal("a directory named go.mod must not count as a config file")
	}
}

func TestBuildReviewContext_NoCheckout(t *testing.T) {
	rc := BuildReviewContext([]*engine.Shard{{FilePath: "a.go", Language: "go"}}, "")
	if rc.CheckoutOK {
		t.Fatal("CheckoutOK should be false without a workspace")
	}
	if len(rc.ConfigFiles) != 0 {
		t.Fatalf("no config files can be detected without a checkout, got %v", rc.ConfigFiles)
	}
}

// -------- summarizeToolResult --------

func TestSummarizeToolResult(t *testing.T) {
	r := &sandbox.ToolResult{
		Tool:    "semgrep",
		Status:  "failed",
		Summary: "2 issues",
		Findings: []sandbox.ToolFinding{
			{Severity: "error", Message: "hardcoded secret"},
			{Severity: "warning", Message: "unused var"},
		},
	}
	s := summarizeToolResult("semgrep", r)
	for _, want := range []string{"semgrep", "status=failed", "2 issues", "hardcoded secret"} {
		if !strings.Contains(s, want) {
			t.Fatalf("summary %q missing %q", s, want)
		}
	}

	if got := summarizeToolResult("semgrep", nil); !strings.Contains(got, "no output") {
		t.Fatalf("nil result summary = %q", got)
	}
}

func TestSummarizeToolResult_IsBounded(t *testing.T) {
	findings := make([]sandbox.ToolFinding, 100)
	for i := range findings {
		findings[i] = sandbox.ToolFinding{Severity: "error", Message: strings.Repeat("x", 500)}
	}
	s := summarizeToolResult("semgrep", &sandbox.ToolResult{
		Status:   "failed",
		Summary:  strings.Repeat("y", 5000),
		Findings: findings,
	})
	if len(s) > 2000 {
		t.Fatalf("summary length %d exceeds the 2000-char cap", len(s))
	}
}

func equalArgs(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

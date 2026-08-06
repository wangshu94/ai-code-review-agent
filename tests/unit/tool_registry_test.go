package unit

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/codereview/agent/internal/config"
)

// writeToolsYAML writes a temporary tools.yaml and returns its path.
func writeToolsYAML(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "tools.yaml")
	require.NoError(t, os.WriteFile(path, []byte(content), 0644))
	return path
}

func boolPtr(b bool) *bool { return &b }

// -------- Availability expression evaluation --------

func TestToolAvailability_Eval(t *testing.T) {
	rc := config.ReviewContext{
		Languages:   map[string]bool{"typescript": true, "go": true},
		ConfigFiles: map[string]bool{"package.json": true},
		CheckoutOK:  true,
		Env:         map[string]string{"ENABLE_X": "1"},
	}

	tests := []struct {
		name string
		expr config.ToolAvailability
		want bool
	}{
		{
			name: "empty node fails closed",
			expr: config.ToolAvailability{},
			want: false,
		},
		{
			name: "always",
			expr: config.ToolAvailability{ToolAvailabilitySignal: config.ToolAvailabilitySignal{Always: true}},
			want: true,
		},
		{
			name: "language present",
			expr: config.ToolAvailability{ToolAvailabilitySignal: config.ToolAvailabilitySignal{Languages: []string{"typescript"}}},
			want: true,
		},
		{
			name: "language absent",
			expr: config.ToolAvailability{ToolAvailabilitySignal: config.ToolAvailabilitySignal{Languages: []string{"ruby"}}},
			want: false,
		},
		{
			name: "config file present",
			expr: config.ToolAvailability{ToolAvailabilitySignal: config.ToolAvailabilitySignal{ConfigFile: "package.json"}},
			want: true,
		},
		{
			name: "config file absent",
			expr: config.ToolAvailability{ToolAvailabilitySignal: config.ToolAvailabilitySignal{ConfigFile: "tsconfig.json"}},
			want: false,
		},
		{
			name: "env set",
			expr: config.ToolAvailability{ToolAvailabilitySignal: config.ToolAvailabilitySignal{Env: "ENABLE_X"}},
			want: true,
		},
		{
			name: "env unset",
			expr: config.ToolAvailability{ToolAvailabilitySignal: config.ToolAvailabilitySignal{Env: "ENABLE_Y"}},
			want: false,
		},
		{
			name: "signals on one node are ANDed",
			expr: config.ToolAvailability{ToolAvailabilitySignal: config.ToolAvailabilitySignal{
				Languages: []string{"typescript"}, ConfigFile: "tsconfig.json",
			}},
			want: false,
		},
		{
			name: "any_of matches one",
			expr: config.ToolAvailability{AnyOf: []config.ToolAvailability{
				{ToolAvailabilitySignal: config.ToolAvailabilitySignal{Languages: []string{"ruby"}}},
				{ToolAvailabilitySignal: config.ToolAvailabilitySignal{Languages: []string{"go"}}},
			}},
			want: true,
		},
		{
			name: "any_of matches none",
			expr: config.ToolAvailability{AnyOf: []config.ToolAvailability{
				{ToolAvailabilitySignal: config.ToolAvailabilitySignal{Languages: []string{"ruby"}}},
				{ToolAvailabilitySignal: config.ToolAvailabilitySignal{Languages: []string{"rust"}}},
			}},
			want: false,
		},
		{
			name: "all_of satisfied",
			expr: config.ToolAvailability{AllOf: []config.ToolAvailability{
				{ToolAvailabilitySignal: config.ToolAvailabilitySignal{Languages: []string{"typescript"}}},
				{ToolAvailabilitySignal: config.ToolAvailabilitySignal{RequiresCheckout: boolPtr(true)}},
				{ToolAvailabilitySignal: config.ToolAvailabilitySignal{ConfigFile: "package.json"}},
			}},
			want: true,
		},
		{
			name: "all_of with one unsatisfied child",
			expr: config.ToolAvailability{AllOf: []config.ToolAvailability{
				{ToolAvailabilitySignal: config.ToolAvailabilitySignal{Languages: []string{"typescript"}}},
				{ToolAvailabilitySignal: config.ToolAvailabilitySignal{ConfigFile: "go.sum"}},
			}},
			want: false,
		},
		{
			name: "nested any_of inside all_of",
			expr: config.ToolAvailability{AllOf: []config.ToolAvailability{
				{AnyOf: []config.ToolAvailability{
					{ToolAvailabilitySignal: config.ToolAvailabilitySignal{Languages: []string{"javascript"}}},
					{ToolAvailabilitySignal: config.ToolAvailabilitySignal{Languages: []string{"typescript"}}},
				}},
				{ToolAvailabilitySignal: config.ToolAvailabilitySignal{ConfigFile: "package.json"}},
			}},
			want: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, tc.expr.Eval(rc))
		})
	}
}

func TestToolAvailability_Eval_RequiresCheckoutWithoutCheckout(t *testing.T) {
	rc := config.ReviewContext{
		Languages:  map[string]bool{"go": true},
		CheckoutOK: false,
	}
	expr := config.ToolAvailability{AllOf: []config.ToolAvailability{
		{ToolAvailabilitySignal: config.ToolAvailabilitySignal{Languages: []string{"go"}}},
		{ToolAvailabilitySignal: config.ToolAvailabilitySignal{RequiresCheckout: boolPtr(true)}},
	}}
	assert.False(t, expr.Eval(rc))
}

// -------- Strict loading --------

func TestLoadToolRegistry_RejectsLegacySchema(t *testing.T) {
	path := writeToolsYAML(t, `
version: "1.0"
tools:
  - name: eslint
    command: eslint
    enabled: true
    languages: ["typescript"]
`)
	_, err := config.LoadToolRegistry(path)
	require.Error(t, err, "old enabled/languages schema must be rejected, not silently ignored")
	assert.Contains(t, err.Error(), "parse tools config")
}

func TestLoadToolRegistry_RejectsEmptyAvailability(t *testing.T) {
	path := writeToolsYAML(t, `
version: "2.0"
tools:
  - name: eslint
    command: eslint
`)
	_, err := config.LoadToolRegistry(path)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "empty availability")
}

func TestLoadToolRegistry_RejectsBadDefaultTarget(t *testing.T) {
	path := writeToolsYAML(t, `
version: "2.0"
tools:
  - name: eslint
    command: eslint
    default_target: everywhere
    availability:
      always: true
`)
	_, err := config.LoadToolRegistry(path)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "default_target")
}

func TestLoadToolRegistry_NormalizesParameters(t *testing.T) {
	path := writeToolsYAML(t, `
version: "2.0"
tools:
  - name: bare
    command: bare
    availability:
      always: true
  - name: flagged
    command: flagged
    allowed_extra_args: ["--severity=ERROR"]
    availability:
      always: true
`)
	reg, err := config.LoadToolRegistry(path)
	require.NoError(t, err)

	bare := reg.Tools[0]
	assert.Equal(t, "object", bare.Parameters["type"])
	assert.NotNil(t, bare.Parameters["properties"], "function-calling APIs reject a missing properties object")
	assert.Equal(t, "none", bare.DefaultTarget, "default_target defaults to none")
	assert.Equal(t, 60, bare.TimeoutSeconds)

	flagged := reg.Tools[1]
	props, ok := flagged.Parameters["properties"].(map[string]any)
	require.True(t, ok)
	extra, ok := props["extra_args"].(map[string]any)
	require.True(t, ok, "allowed_extra_args must be surfaced in the schema")
	items, ok := extra["items"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, []any{"--severity=ERROR"}, items["enum"])
}

// -------- Availability planning against the shipped tools.yaml --------

func realToolRegistry(t *testing.T) *config.ToolRegistry {
	t.Helper()
	reg, err := config.LoadToolRegistry(filepath.Join("..", "..", "internal", "config", "tools.yaml"))
	require.NoError(t, err, "the shipped tools.yaml must load under the strict v2 schema")
	return reg
}

func planNames(tools []config.ToolConfig) []string {
	out := make([]string, 0, len(tools))
	for _, t := range tools {
		out = append(out, t.Name)
	}
	return out
}

func TestPlanTools_NoCheckout_OnlyDiffTools(t *testing.T) {
	reg := realToolRegistry(t)
	plan := config.PlanTools(reg, config.ReviewContext{
		Languages:  map[string]bool{"typescript": true},
		CheckoutOK: false,
	})
	assert.ElementsMatch(t, []string{"semgrep", "secret_scan"}, planNames(plan),
		"without a checkout only diff-based tools may run")
}

func TestPlanTools_TypeScriptCheckout(t *testing.T) {
	reg := realToolRegistry(t)
	plan := config.PlanTools(reg, config.ReviewContext{
		Languages:   map[string]bool{"typescript": true},
		ConfigFiles: map[string]bool{"package.json": true, "tsconfig.json": true},
		CheckoutOK:  true,
	})
	assert.ElementsMatch(t,
		[]string{"typecheck", "eslint", "semgrep", "secret_scan"}, planNames(plan))
}

func TestPlanTools_GoCheckout(t *testing.T) {
	reg := realToolRegistry(t)
	plan := config.PlanTools(reg, config.ReviewContext{
		Languages:   map[string]bool{"go": true},
		ConfigFiles: map[string]bool{"go.mod": true},
		CheckoutOK:  true,
	})
	assert.ElementsMatch(t,
		[]string{"golangci-lint", "semgrep", "secret_scan"}, planNames(plan),
		"golangci-lint is enabled by default when the PR contains Go and go.mod exists")
}

func TestPlanTools_MissingConfigFileDropsTool(t *testing.T) {
	reg := realToolRegistry(t)
	plan := config.PlanTools(reg, config.ReviewContext{
		Languages:   map[string]bool{"typescript": true},
		ConfigFiles: map[string]bool{"package.json": true}, // no tsconfig.json
		CheckoutOK:  true,
	})
	assert.NotContains(t, planNames(plan), "typecheck")
	assert.Contains(t, planNames(plan), "eslint")
}

// -------- Per-shard language narrowing --------

func TestToolMatchesLanguage(t *testing.T) {
	reg := realToolRegistry(t)
	byName := map[string]config.ToolConfig{}
	for _, tool := range reg.Tools {
		byName[tool.Name] = tool
	}

	assert.True(t, config.ToolMatchesLanguage(byName["eslint"], "typescript"))
	assert.True(t, config.ToolMatchesLanguage(byName["eslint"], "javascript"))
	assert.False(t, config.ToolMatchesLanguage(byName["eslint"], "go"))
	assert.True(t, config.ToolMatchesLanguage(byName["golangci-lint"], "go"))
	assert.False(t, config.ToolMatchesLanguage(byName["golangci-lint"], "typescript"))

	// Language-agnostic tools apply to every shard.
	assert.True(t, config.ToolMatchesLanguage(byName["semgrep"], "go"))
	assert.True(t, config.ToolMatchesLanguage(byName["secret_scan"], "python"))

	// An unknown/empty shard language must not silently drop tools.
	assert.True(t, config.ToolMatchesLanguage(byName["eslint"], ""))
}

package config

import (
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// -------- Tool / Rule registry (existing) --------

// ToolAvailabilitySignal is a single leaf condition in an availability expression.
// At least one leaf signal set on a node is ANDed together.
type ToolAvailabilitySignal struct {
	Always           bool     `yaml:"always"`
	Languages        []string `yaml:"languages"`
	ConfigFile       string   `yaml:"config_file"`
	RequiresCheckout *bool    `yaml:"requires_checkout"`
	Env              string   `yaml:"env"`
}

// ToolAvailability is a boolean expression over availability signals, mirroring
// openclaw's ToolAvailabilityExpression. A node is satisfied when:
//   - any_of is non-empty and at least one child is satisfied, OR
//   - all_of is non-empty and every child is satisfied, OR
//   - the leaf ToolAvailabilitySignal on this node is satisfied.
// An empty node (no signals, no any_of, no all_of) is NEVER satisfied (fail-closed).
type ToolAvailability struct {
	ToolAvailabilitySignal `yaml:",inline"`
	AnyOf                  []ToolAvailability `yaml:"any_of"`
	AllOf                  []ToolAvailability `yaml:"all_of"`
}

// ReviewContext captures the environment a tool selection is evaluated against.
// Built once per review task from the whole-PR diff/checkout (openclaw calls this
// "availability planning").
type ReviewContext struct {
	Languages   map[string]bool
	ConfigFiles map[string]bool
	CheckoutOK  bool
	Env         map[string]string
}

type ToolConfig struct {
	Name             string         `yaml:"name"`
	Description      string         `yaml:"description"`
	Command          string         `yaml:"command"`
	Args             []string       `yaml:"args"`
	TimeoutSeconds   int            `yaml:"timeout_seconds"`
	Sandbox          bool           `yaml:"sandbox"`
	OutputFormat     string         `yaml:"output_format"`
	Parameters       map[string]any `yaml:"parameters"`         // JSON Schema object describing LLM-supplied args
	AllowedExtraArgs []string       `yaml:"allowed_extra_args"` // allowlist for LLM-supplied CLI flags
	DefaultTarget    string         `yaml:"default_target"`     // workspace | patch_file | none
	Availability     ToolAvailability `yaml:"availability"`
}

type ToolRegistry struct {
	Version string `yaml:"version"`
	Tools   []ToolConfig `yaml:"tools"`
}

type RuleWhen struct {
	Tool string `yaml:"tool"`
	Status   string `yaml:"status"`
	Severity string `yaml:"severity"`
	Contains string `yaml:"contains"`
}

type RuleOutput struct {
	Confidence string `yaml:"confidence"`
	Template   string `yaml:"template"`
}

type RuleConfig struct {
	ID          string     `yaml:"id"`
	Description string     `yaml:"description"`
	When        RuleWhen   `yaml:"when"`
	Output      RuleOutput `yaml:"output"`
}

type RuleRegistry struct {
	Version string       `yaml:"version"`
	Rules   []RuleConfig `yaml:"rules"`
}

// -------- Multi-provider LLM registry --------

// ProviderConfig represents a single LLM provider connection.
type ProviderConfig struct {
	ID      string `yaml:"id"`
	Name    string `yaml:"name"`
	BaseURL string `yaml:"base_url"`
	APIKey  string `yaml:"api_key"` // ${ENV_VAR} expanded at load time; missing -> fail-fast
}

// ModelEntry is one node in the model degradation chain.
type ModelEntry struct {
	ID               string  `yaml:"id"`
	ProviderID       string  `yaml:"provider"`
	Model            string  `yaml:"model"`
	QualityRank      int     `yaml:"quality_rank"`
	BudgetThreshold  float64 `yaml:"budget_threshold"`
	InputRate        int64   `yaml:"input_rate"`
	OutputRate       int64   `yaml:"output_rate"`
	MaxContextTokens int     `yaml:"max_context_tokens"`
	Enabled          bool    `yaml:"enabled"`
}

// BudgetConfig holds global budget defaults.
type BudgetConfig struct {
	DefaultLimit  int64   `yaml:"default_limit"`
	StopThreshold float64 `yaml:"stop_threshold"`
}

// ModelRegistry is the complete runtime registry loaded from models.yaml.
type ModelRegistry struct {
	Version    string           `yaml:"version"`
	Providers  []ProviderConfig `yaml:"providers"`
	ModelChain []ModelEntry     `yaml:"model_chain"`
	Budget     BudgetConfig     `yaml:"budget"`

	providerIndex map[string]ProviderConfig
}

// ProviderByID returns a provider config by its id (O(1)).
func (r *ModelRegistry) ProviderByID(id string) (ProviderConfig, bool) {
	p, ok := r.providerIndex[id]
	return p, ok
}

// ModelEndpoint is the runtime output of SelectModel.
type ModelEndpoint struct {
	ModelID          string
	Model            string
	Provider         ProviderConfig
	InputRate        int64
	OutputRate       int64
	MaxContextTokens int
}

// SelectModel selects the cheapest unlocked model for the current budget ratio.
// Conservative strategy: once ratio crosses a threshold the cheaper model is used for all subsequent shards.
// Algorithm:
//1. ratio >= stop_threshold -> (_, false)
//  2. candidate set = {e | e.Enabled && ratio >= e.BudgetThreshold}
//  3. return entry with highest QualityRank in candidate set (= cheapest available)
//  4. empty candidate set -> (_, false) — config error, no silent fallback
func (r *ModelRegistry) SelectModel(ratio float64) (ModelEndpoint, bool) {
	if ratio >= r.Budget.StopThreshold {
		return ModelEndpoint{}, false
	}

	var best *ModelEntry
	for i := range r.ModelChain {
		e := &r.ModelChain[i]
		if !e.Enabled {
			continue
		}
		if ratio >= e.BudgetThreshold {
			if best == nil || e.QualityRank > best.QualityRank {
				best = e
			}
		}
	}
	if best == nil {
		return ModelEndpoint{}, false
	}

	provider := r.providerIndex[best.ProviderID]
	return ModelEndpoint{
		ModelID:          best.ID,
		Model:            best.Model,
		Provider:         provider,
		InputRate:        best.InputRate,
		OutputRate:       best.OutputRate,
		MaxContextTokens: best.MaxContextTokens,
	}, true
}

// -------- Loaders --------

func LoadToolRegistry(path string) (*ToolRegistry, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read tools config %s: %w", path, err)
	}
	var reg ToolRegistry
	// Strict decode: unknown fields (e.g. the old `enabled`/`languages`) fail fast.
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	dec.KnownFields(true)
	if err := dec.Decode(&reg); err != nil {
		return nil, fmt.Errorf("parse tools config: %w", err)
	}
	for i := range reg.Tools {
		t := &reg.Tools[i]
		if t.TimeoutSeconds == 0 {
			t.TimeoutSeconds = 60
		}
		if t.Name == "" {
			return nil, fmt.Errorf("tools config: tool at index %d has empty name", i)
		}
		if t.Command == "" {
			return nil, fmt.Errorf("tools config: tool %q has empty command", t.Name)
		}
		if t.DefaultTarget == "" {
			t.DefaultTarget = "none"
		}
		switch t.DefaultTarget {
		case "workspace", "patch_file", "none":
		default:
			return nil, fmt.Errorf("tools config: tool %q default_target %q must be workspace|patch_file|none", t.Name, t.DefaultTarget)
		}
		if t.Availability.isEmptyExpr() {
			return nil, fmt.Errorf("tools config: tool %q has empty availability (use {always:true} to always run)", t.Name)
		}
		normalizeParameters(t)
	}
	return &reg, nil
}

// normalizeParameters makes sure every tool exposes a well-formed JSON Schema
// object, since LLM function-calling APIs reject a missing/!object schema.
// Tools declaring allowed_extra_args also get a matching `extra_args` property so
// the model can discover the allowlist.
func normalizeParameters(t *ToolConfig) {
	if t.Parameters == nil {
		t.Parameters = map[string]any{"type": "object"}
	}
	if _, ok := t.Parameters["type"]; !ok {
		t.Parameters["type"] = "object"
	}
	props, ok := t.Parameters["properties"].(map[string]any)
	if !ok {
		props = map[string]any{}
		t.Parameters["properties"] = props
	}
	if len(t.AllowedExtraArgs) > 0 {
		if _, exists := props["extra_args"]; !exists {
			allowed := make([]any, 0, len(t.AllowedExtraArgs))
			for _, a := range t.AllowedExtraArgs {
				allowed = append(allowed, a)
			}
			props["extra_args"] = map[string]any{
				"type":        "array",
				"description": "Extra CLI flags; only the listed values are accepted.",
				"items":       map[string]any{"type": "string", "enum": allowed},
			}
		}
	}
	if _, ok := t.Parameters["additionalProperties"]; !ok {
		t.Parameters["additionalProperties"] = false
	}
}

func LoadRuleRegistry(path string) (*RuleRegistry, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read rules config %s: %w", path, err)
	}
	var reg RuleRegistry
	if err := yaml.Unmarshal(data, &reg); err != nil {
		return nil, fmt.Errorf("parse rules config: %w", err)
	}
	return &reg, nil
}

// LoadModelRegistry parses models.yaml, expands ${ENV_VAR}, applies env overrides,
// validates, sorts by quality_rank, and builds the provider index.
func LoadModelRegistry(path string) (*ModelRegistry, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read models config %s: %w", path, err)
	}
	var reg ModelRegistry
	if err := yaml.Unmarshal(data, &reg); err != nil {
		return nil, fmt.Errorf("parse models config: %w", err)
	}

	// Validate providers and expand api_key env vars.
	providerIDs := make(map[string]bool)
	for i, p := range reg.Providers {
		if p.ID == "" {
			return nil, fmt.Errorf("provider[%d]: id is required", i)
		}
		if providerIDs[p.ID] {
			return nil, fmt.Errorf("provider %q: duplicate id", p.ID)
		}
		providerIDs[p.ID] = true
		expanded, err := expandEnvVar(p.APIKey, p.ID)
		if err != nil {
			return nil, err
		}
		reg.Providers[i].APIKey = expanded
		// Also expand ${ENV_VAR} in base_url (e.g. ${LLM_API_BASE_URL})
		if expandedURL, urlErr := expandEnvVarOptional(p.BaseURL); urlErr == nil {
			reg.Providers[i].BaseURL = expandedURL
		}
	}

	// Validate model chain.
	// Expand ${ENV_VAR} in model names (e.g. ${LLM_PRIMARY_MODEL})
	for i := range reg.ModelChain {
		if expanded, err := expandEnvVarOptional(reg.ModelChain[i].Model); err == nil {
			reg.ModelChain[i].Model = expanded
		}
	}

	qualityRanks := make(map[int]string)
	hasThresholdZero := false
	for i, e := range reg.ModelChain {
		if e.ID == "" {
			return nil, fmt.Errorf("model_chain[%d]: id is required", i)
		}
		if !providerIDs[e.ProviderID] {
			return nil, fmt.Errorf("model %q: provider %q not found", e.ID, e.ProviderID)
		}
		if e.BudgetThreshold < 0 || e.BudgetThreshold >= 1.0 {
			return nil, fmt.Errorf("model %q: budget_threshold %v must be in [0.0, 1.0)", e.ID, e.BudgetThreshold)
		}
		if prev, dup := qualityRanks[e.QualityRank]; dup {
			return nil, fmt.Errorf("model %q: duplicate quality_rank %d (already used by %q)", e.ID, e.QualityRank, prev)
		}
		qualityRanks[e.QualityRank] = e.ID
		if e.Enabled && e.BudgetThreshold == 0.0 {
			hasThresholdZero = true
		}
	}
	if !hasThresholdZero {
		return nil, fmt.Errorf("models config: at least one model_chain entry must have budget_threshold=0.0 and enabled=true")
	}

	// Apply environment variable overrides for budget.
	if v := os.Getenv("DEFAULT_BUDGET_LIMIT"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("DEFAULT_BUDGET_LIMIT %q: %w", v, err)
		}
		reg.Budget.DefaultLimit = n
	}
	if v := os.Getenv("BUDGET_STOP_THRESHOLD"); v != "" {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return nil, fmt.Errorf("BUDGET_STOP_THRESHOLD %q: %w", v, err)
		}
		reg.Budget.StopThreshold = f
	}
	if reg.Budget.StopThreshold == 0 {
		reg.Budget.StopThreshold = 1.00
	}
	if reg.Budget.DefaultLimit == 0 {
		reg.Budget.DefaultLimit = 10000
	}

	// Sort model chain by quality_rank ascending.
	sort.Slice(reg.ModelChain, func(i, j int) bool {
		return reg.ModelChain[i].QualityRank < reg.ModelChain[j].QualityRank
	})

	// Build provider index for O(1) lookup.
	reg.providerIndex = make(map[string]ProviderConfig, len(reg.Providers))
	for _, p := range reg.Providers {
		reg.providerIndex[p.ID] = p
	}

	return &reg, nil
}

// expandEnvVar expands ${ENV_VAR} syntax. Returns error if the env var is not set.
// Use this for required fields (e.g. api_key).
func expandEnvVar(value, providerID string) (string, error) {
	if !strings.HasPrefix(value, "${") || !strings.HasSuffix(value, "}") {
		return value, nil
	}
	varName := value[2 : len(value)-1]
	resolved := os.Getenv(varName)
	if resolved == "" {
		return "", fmt.Errorf("config: provider %q api_key env var %q is not set", providerID, varName)
	}
	return resolved, nil
}

// expandEnvVarOptional expands ${ENV_VAR} syntax. If the env var is not set,
// returns the original value unchanged (no error). Use for optional fields like base_url, model.
func expandEnvVarOptional(value string) (string, error) {
	if !strings.HasPrefix(value, "${") || !strings.HasSuffix(value, "}") {
		return value, nil
	}
	varName := value[2 : len(value)-1]
	resolved := os.Getenv(varName)
	if resolved == "" {
		return value, nil // leave as-is, no error
	}
	return resolved, nil
}

// isEmpty reports whether a signal node carries no condition at all (fail-closed).
func (s ToolAvailabilitySignal) isEmpty() bool {
	return !s.Always && len(s.Languages) == 0 && s.ConfigFile == "" && s.RequiresCheckout == nil && s.Env == ""
}

// isEmptyExpr reports whether the whole expression is empty — no leaf signal and
// no any_of/all_of children. Distinct from the promoted isEmpty, which only
// inspects the leaf signal on this node.
func (a ToolAvailability) isEmptyExpr() bool {
	return len(a.AnyOf) == 0 && len(a.AllOf) == 0 && a.ToolAvailabilitySignal.isEmpty()
}

// Eval evaluates an availability expression against the review context.
// Fail-closed: an empty node is never satisfied.
func (a ToolAvailability) Eval(rc ReviewContext) bool {
	if len(a.AnyOf) > 0 {
		for _, c := range a.AnyOf {
			if c.Eval(rc) {
				return true
			}
		}
		return false
	}
	if len(a.AllOf) > 0 {
		for _, c := range a.AllOf {
			if !c.Eval(rc) {
				return false
			}
		}
		return true
	}
	// Leaf signal node: all set signals are ANDed.
	if a.isEmpty() {
		return false
	}
	if a.Always {
		return true
	}
	if len(a.Languages) > 0 {
		hit := false
		for _, l := range a.Languages {
			if rc.Languages[l] {
				hit = true
				break
			}
		}
		if !hit {
			return false
		}
	}
	if a.ConfigFile != "" {
		if !rc.ConfigFiles[a.ConfigFile] {
			return false
		}
	}
	if a.RequiresCheckout != nil && *a.RequiresCheckout {
		if !rc.CheckoutOK {
			return false
		}
	}
	if a.Env != "" {
		if v, ok := rc.Env[a.Env]; !ok || v == "" {
			return false
		}
	}
	return true
}

// PlanTools returns the tools whose availability expression is satisfied by the
// given review context. This is the "availability planning" step.
func PlanTools(reg *ToolRegistry, rc ReviewContext) []ToolConfig {
	var out []ToolConfig
	for _, t := range reg.Tools {
		if t.Availability.Eval(rc) {
			out = append(out, t)
		}
	}
	return out
}

// ToolMatchesLanguage reports whether a tool's availability is relevant to a
// specific shard language, ignoring non-language constraints (config_file,
// requires_checkout, env). Used by the deterministic baseline to narrow the
// planned tool set to the current file without re-evaluating checkout state.
func ToolMatchesLanguage(t ToolConfig, lang string) bool {
	if lang == "" {
		return true
	}
	var covers func(a ToolAvailability) bool
	covers = func(a ToolAvailability) bool {
		// A node with no language constraint is vacuously satisfied for the language axis.
		leafOK := len(a.Languages) == 0 || a.LanguagesContains(lang)
		if len(a.AnyOf) > 0 {
			for _, c := range a.AnyOf {
				if covers(c) {
					return true
				}
			}
			return false
		}
		if len(a.AllOf) > 0 {
			for _, c := range a.AllOf {
				if !covers(c) {
					return false
				}
			}
			return leafOK
		}
		return leafOK
	}
	return covers(t.Availability)
}

// LanguagesContains reports whether the leaf signal lists the given language.
func (s ToolAvailabilitySignal) LanguagesContains(lang string) bool {
	for _, l := range s.Languages {
		if l == lang {
			return true
		}
	}
	return false
}

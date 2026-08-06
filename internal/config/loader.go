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

type ToolConfig struct {
	Name             string   `yaml:"name"`
	Description      string   `yaml:"description"`
	Command          string   `yaml:"command"`
	Args             []string `yaml:"args"`
	TimeoutSeconds   int      `yaml:"timeout_seconds"`
	Sandbox          bool     `yaml:"sandbox"`
	OutputFormat     string   `yaml:"output_format"`
	Enabled          bool     `yaml:"enabled"`
	Languages        []string `yaml:"languages"`
	RequiresCheckout bool     `yaml:"requires_checkout"` // skip when no workspace checkout is available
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
	if err := yaml.Unmarshal(data, &reg); err != nil {
		return nil, fmt.Errorf("parse tools config: %w", err)
	}
	for i := range reg.Tools {
		if reg.Tools[i].TimeoutSeconds == 0 {
			reg.Tools[i].TimeoutSeconds = 60
		}
	}
	return &reg, nil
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

// EnabledToolsForLanguage returns tools enabled for the given file language extension.
func (r *ToolRegistry) EnabledToolsForLanguage(lang string) []ToolConfig {
	var out []ToolConfig
	for _, t := range r.Tools {
		if !t.Enabled {
			continue
		}
		if len(t.Languages) == 0 {
			out = append(out, t)
			continue
		}
		for _, l := range t.Languages {
			if l == lang {
				out = append(out, t)
				break
			}
		}
	}
	return out
}

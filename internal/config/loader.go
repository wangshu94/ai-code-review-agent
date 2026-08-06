package config

import (
	"fmt"
	"os"

	"gopkg.in/yaml.v3"
)

// ToolConfig represents one registered tool from tools.yaml.
type ToolConfig struct {
	Name           string   `yaml:"name"`
	Description    string   `yaml:"description"`
	Command        string   `yaml:"command"`
	Args           []string `yaml:"args"`
	TimeoutSeconds int      `yaml:"timeout_seconds"`
	Sandbox        bool     `yaml:"sandbox"`
	OutputFormat   string   `yaml:"output_format"` // "json" or "text"
	Enabled        bool     `yaml:"enabled"`
	Languages      []string `yaml:"languages"` // empty = all languages
}

// ToolRegistry holds all loaded tool configurations.
type ToolRegistry struct {
	Version string       `yaml:"version"`
	Tools   []ToolConfig `yaml:"tools"`
}

// RuleWhen is the trigger condition for a confidence rule.
type RuleWhen struct {
	Tool string `yaml:"tool"`
	Status   string `yaml:"status"`
	Severity string `yaml:"severity"`
	Contains string `yaml:"contains"`
}

// RuleOutput defines what to emit when a rule matches.
type RuleOutput struct {
	Confidence string `yaml:"confidence"` // "high" or "reference"
	Template   string `yaml:"template"`
}

// RuleConfig represents one confidence rule from rules.yaml.
type RuleConfig struct {
	ID          string     `yaml:"id"`
	Description string     `yaml:"description"`
	When        RuleWhen   `yaml:"when"`
	Output      RuleOutput `yaml:"output"`
}

// RuleRegistry holds all loaded rule configurations.
type RuleRegistry struct {
	Version string       `yaml:"version"`
	Rules   []RuleConfig `yaml:"rules"`
}

// LoadToolRegistry parses tools.yaml from the given path.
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

// LoadRuleRegistry parses rules.yaml from the given path.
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

// EnabledToolsForLanguage returns tools enabled for the given file language extension.
// If a tool has an empty languages list it applies to all files.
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

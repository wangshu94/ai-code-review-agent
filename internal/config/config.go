package config

import (
	"fmt"
	"os"
	"strconv"
)

// Config holds all application configuration loaded from environment variables.
type Config struct {
	// Database
	DatabaseURL string

	// Redis
	RedisURL string

	// Object storage (S3 / MinIO)
	S3Endpoint  string
	S3AccessKey string
	S3SecretKey string
	S3Bucket    string
	S3Region    string

	// LLM Gateway
	LLMAPIKey         string
	LLMAPIBaseURL     string
	LLMPrimaryModel   string
	LLMLightweightModel string

	// Platform credentials
	GitHubWebhookSecret string
	GitHubToken         string
	GitLabWebhookToken  string
	GitLabToken         string

	// Budget defaults (cost_units)
	DefaultBudgetLimit      int64
	BudgetCompressThreshold float64 // 0.60
	BudgetDegradeThreshold  float64 // 0.80
	BudgetStopThreshold     float64 // 1.00

	// Worker
	WorkerConcurrency int
	ShardDelaySeconds int // dev mode: artificial delay between shards

	// Paths
	ToolsConfigPath  string
	RulesConfigPath  string
	ModelsConfigPath string // path to models.yaml; if set, LLM_API_KEY env var is not required

	// Agentic tool selection (openclaw-style LLM function calling over the catalog)
	AgenticTools         bool // when true, the LLM selects which catalog tools to run per shard
	AgenticMaxIterations int  // max tool-call round-trips per shard

	// Tracing
	InlineTrace bool // when true, append a collapsible full trace block to high-confidence PR comments (default on; set INLINE_TRACE=false to disable)

	// Server
	APIPort string
}

// Load reads configuration from environment variables and returns a Config.
// Returns an error if any required variable is missing.
func Load() (*Config, error) {
	c := &Config{
		DatabaseURL:             requireEnv("DATABASE_URL"),
		RedisURL:                requireEnv("REDIS_URL"),
		S3Endpoint:              getEnv("S3_ENDPOINT", "http://localhost:9000"),
		S3AccessKey:             getEnv("S3_ACCESS_KEY", "minioadmin"),
		S3SecretKey:             getEnv("S3_SECRET_KEY", "minioadmin"),
		S3Bucket:                getEnv("S3_BUCKET", "codereview-traces"),
		S3Region:                getEnv("S3_REGION", "us-east-1"),
		LLMAPIKey:               requireEnv("LLM_API_KEY"),
		LLMAPIBaseURL:           getEnv("LLM_API_BASE_URL", "https://api.openai.com/v1"),
		LLMPrimaryModel:         getEnv("LLM_PRIMARY_MODEL", "gpt-4.1"),
		LLMLightweightModel:     getEnv("LLM_LIGHTWEIGHT_MODEL", "gpt-4.1-mini"),
		GitHubWebhookSecret:     getEnv("GITHUB_WEBHOOK_SECRET", ""),
		GitHubToken:             getEnv("GITHUB_TOKEN", ""),
		GitLabWebhookToken:      getEnv("GITLAB_WEBHOOK_TOKEN", ""),
		GitLabToken:             getEnv("GITLAB_TOKEN", ""),
		DefaultBudgetLimit:      getEnvInt64("DEFAULT_BUDGET_LIMIT", 10000),
		BudgetCompressThreshold: getEnvFloat64("BUDGET_COMPRESS_THRESHOLD", 0.60),
		BudgetDegradeThreshold:  getEnvFloat64("BUDGET_DEGRADE_THRESHOLD", 0.80),
		BudgetStopThreshold:     getEnvFloat64("BUDGET_STOP_THRESHOLD", 1.00),
		WorkerConcurrency:       getEnvInt("WORKER_CONCURRENCY", 5),
		ShardDelaySeconds:       getEnvInt("DEV_SHARD_DELAY_SECONDS", 0),
		ToolsConfigPath:         getEnv("TOOLS_CONFIG_PATH", "internal/config/tools.yaml"),
		RulesConfigPath:         getEnv("RULES_CONFIG_PATH", "internal/config/rules.yaml"),
		ModelsConfigPath:        getEnv("MODELS_CONFIG_PATH", "internal/config/models.yaml"),
		AgenticTools:            getEnvBool("AGENTIC_TOOLS", true),
		AgenticMaxIterations:    getEnvInt("AGENTIC_MAX_ITERATIONS", 4),
		InlineTrace:             getEnvBool("INLINE_TRACE", true),
		APIPort:                 getEnv("API_PORT", "8080"),
	}

	var errs []string
	if c.DatabaseURL == "" {
		errs = append(errs, "DATABASE_URL is required")
	}
	if c.RedisURL == "" {
		errs = append(errs, "REDIS_URL is required")
	}
	// LLM_API_KEY is only required when not using models.yaml (legacy single-provider mode).
	// When ModelsConfigPath is set, api_key is resolved per-provider inside LoadModelRegistry.
	modelsFileExists := false
	if c.ModelsConfigPath != "" {
		if _, err := os.Stat(c.ModelsConfigPath); err == nil {
			modelsFileExists = true
		}
	}
	if !modelsFileExists && c.LLMAPIKey == "" {
		errs = append(errs, "LLM_API_KEY is required (or configure models.yaml)")
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("config errors: %v", errs)
	}
	return c, nil
}

func requireEnv(key string) string {
	return os.Getenv(key)
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func getEnvInt(key string, fallback int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return fallback
}

func getEnvBool(key string, fallback bool) bool {
	if v := os.Getenv(key); v != "" {
		switch v {
		case "1", "true", "TRUE", "yes", "Y":
			return true
		case "0", "false", "FALSE", "no", "N":
			return false
		}
	}
	return fallback
}

func getEnvInt64(key string, fallback int64) int64 {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			return n
		}
	}
	return fallback
}

func getEnvFloat64(key string, fallback float64) float64 {
	if v := os.Getenv(key); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			return f
		}
	}
	return fallback
}

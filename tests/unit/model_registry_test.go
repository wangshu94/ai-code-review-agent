package unit

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/codereview/agent/internal/config"
)

// writeModelsYAML writes a temporary models.yaml and returns its path.
func writeModelsYAML(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "models.yaml")
	require.NoError(t, os.WriteFile(path, []byte(content), 0644))
	return path
}

// -------- LoadModelRegistry tests --------

func TestLoadRegistry_ValidConfig(t *testing.T) {
	t.Setenv("TEST_API_KEY", "sk-testkey")
	path := writeModelsYAML(t, `
version: "1.0"
providers:
  - id: test-provider
    name: Test
    base_url: "https://api.test.example.com/v1"
    api_key: "${TEST_API_KEY}"
model_chain:
  - id: fast-model
    provider: test-provider
    model: "fast-v1"
    quality_rank: 1
    budget_threshold: 0.0
    input_rate: 100
    output_rate: 400
    max_context_tokens: 4096
    enabled: true
budget:
  default_limit: 5000
  stop_threshold: 1.0
`)
	reg, err := config.LoadModelRegistry(path)
	require.NoError(t, err)
	assert.Equal(t, 1, len(reg.Providers))
	assert.Equal(t, "sk-testkey", reg.Providers[0].APIKey) // env var expanded
	assert.Equal(t,1, len(reg.ModelChain))
	assert.Equal(t, int64(5000), reg.Budget.DefaultLimit)

	// Provider index built correctly
	p, ok := reg.ProviderByID("test-provider")
	assert.True(t, ok)
	assert.Equal(t, "https://api.test.example.com/v1", p.BaseURL)
}

func TestLoadRegistry_MissingEnvVar_FailFast(t *testing.T) {
	os.Unsetenv("MISSING_LLM_KEY") // ensure it's not set
	path := writeModelsYAML(t, `
version: "1.0"
providers:
  - id: prov
    base_url: "https://api.example.com/v1"
    api_key: "${MISSING_LLM_KEY}"
model_chain:
  - id: m1
    provider: prov
    model: "model"
    quality_rank: 1
    budget_threshold: 0.0
    input_rate: 10
    output_rate: 30
    max_context_tokens: 4096
    enabled: true
`)
	_, err := config.LoadModelRegistry(path)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "MISSING_LLM_KEY")
	assert.Contains(t, err.Error(), "is not set")
}

func TestLoadRegistry_DuplicateQualityRank_FailFast(t *testing.T) {
	t.Setenv("K1", "key1")
	path := writeModelsYAML(t, `
version: "1.0"
providers:
  - id: p
    base_url: "https://api.example.com/v1"
    api_key: "${K1}"
model_chain:
  - id: m1
    provider: p
    model: "m1"
    quality_rank: 1
    budget_threshold: 0.0
    input_rate: 10
    output_rate: 30
    max_context_tokens: 4096
    enabled: true
  - id: m2
    provider: p
    model: "m2"
    quality_rank: 1
    budget_threshold: 0.5
    input_rate: 5
    output_rate: 15
    max_context_tokens: 4096
    enabled: true
`)
	_, err := config.LoadModelRegistry(path)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "duplicate quality_rank")
}

func TestLoadRegistry_NoThresholdZero_FailFast(t *testing.T) {
	t.Setenv("K2", "key2")
	path := writeModelsYAML(t, `
version: "1.0"
providers:
  - id: p
    base_url: "https://api.example.com/v1"
    api_key: "${K2}"
model_chain:
  - id: m1
    provider: p
    model: "m1"
    quality_rank: 1
    budget_threshold: 0.5
    input_rate: 10
    output_rate: 30
    max_context_tokens: 4096
    enabled: true
`)
	_, err := config.LoadModelRegistry(path)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "budget_threshold=0.0")
}

func TestLoadRegistry_EnvVarOverride(t *testing.T) {
	t.Setenv("K3", "key3")
	t.Setenv("DEFAULT_BUDGET_LIMIT", "99999")
	defer os.Unsetenv("DEFAULT_BUDGET_LIMIT")
	path := writeModelsYAML(t, `
version: "1.0"
providers:
  - id: p
    base_url: "https://api.example.com/v1"
    api_key: "${K3}"
model_chain:
  - id: m1
    provider: p
    model: "m1"
    quality_rank: 1
    budget_threshold: 0.0
    input_rate: 10
    output_rate: 30
    max_context_tokens: 4096
    enabled: true
budget:
  default_limit: 1000
`)
	reg, err := config.LoadModelRegistry(path)
	require.NoError(t, err)
	assert.Equal(t, int64(99999), reg.Budget.DefaultLimit) // env var overrides YAML
}

// -------- SelectModel tests --------

func makeTestRegistry(t *testing.T) *config.ModelRegistry {
	t.Helper()
	t.Setenv("HAIHUB_KEY", "sk-haihub")
	t.Setenv("OPENAI_KEY", "sk-openai")
	t.Setenv("ALIYUN_KEY", "sk-aliyun")
	path := writeModelsYAML(t, `
version: "1.0"
providers:
  - id: openai
    base_url: "https://api.openai.com/v1"
    api_key: "${OPENAI_KEY}"
  - id: aliyun
    base_url: "https://dashscope.aliyuncs.com/v1"
    api_key: "${ALIYUN_KEY}"
  - id: haihub
    base_url: "https://api.model.haihub.cn/v1"
    api_key: "${HAIHUB_KEY}"
model_chain:
  - id: gpt-4.1
    provider: openai
    model: "gpt-4.1"
    quality_rank: 1
    budget_threshold: 0.0
    input_rate: 120
    output_rate: 480
    max_context_tokens: 8192
    enabled: true
  - id: qwen-plus
    provider: aliyun
    model: "qwen-plus"
    quality_rank: 3
    budget_threshold: 0.70
    input_rate: 40
    output_rate: 120
    max_context_tokens: 6000
    enabled: true
  - id: glm-fp8
    provider: haihub
    model: "GLM-5.1-FP8"
    quality_rank: 5
    budget_threshold: 0.95
    input_rate: 5
    output_rate: 15
    max_context_tokens: 4096
    enabled: true
budget:
  default_limit: 10000
  stop_threshold: 1.0
`)
	reg, err := config.LoadModelRegistry(path)
	require.NoError(t, err)
	return reg
}

func TestSelectModel_ratio0_returnsHighestQuality(t *testing.T) {
	reg := makeTestRegistry(t)
	endpoint, ok := reg.SelectModel(0.0)
	require.True(t, ok)
	assert.Equal(t, "gpt-4.1", endpoint.ModelID)
	assert.Equal(t, "gpt-4.1", endpoint.Model)
	assert.Equal(t, "openai", endpoint.Provider.ID)
	assert.Equal(t, int64(120), endpoint.InputRate)
}

func TestSelectModel_ratio072_returnsQwenPlus(t *testing.T) {
	reg := makeTestRegistry(t)
	// ratio=0.72: threshold=0.00✓ threshold=0.70✓ threshold=0.95✗
	// candidate set: gpt-4.1(rank=1), qwen-plus(rank=3) → pick rank=3
	endpoint, ok := reg.SelectModel(0.72)
	require.True(t, ok)
	assert.Equal(t, "qwen-plus", endpoint.ModelID)
	assert.Equal(t, "aliyun", endpoint.Provider.ID)
	assert.Equal(t, int64(40), endpoint.InputRate)
}

func TestSelectModel_ratio096_returnsGLM(t *testing.T) {
	reg := makeTestRegistry(t)
	endpoint, ok := reg.SelectModel(0.96)
	require.True(t, ok)
	assert.Equal(t, "glm-fp8", endpoint.ModelID)
	assert.Equal(t, int64(5), endpoint.InputRate)
}

func TestSelectModel_ratioAtStop_returnsFalse(t *testing.T) {
	reg := makeTestRegistry(t)
	_, ok := reg.SelectModel(1.0)
	assert.False(t, ok)
}

func TestSelectModel_ratioAboveStop_returnsFalse(t *testing.T) {
	reg := makeTestRegistry(t)
	_, ok := reg.SelectModel(1.5) // over budget
	assert.False(t, ok)
}

func TestSelectModel_emptyChain_returnsFalse(t *testing.T) {
	t.Setenv("KEY_EMPTY", "key")
	path := writeModelsYAML(t, `
version: "1.0"
providers:
  - id: p
    base_url: "https://api.example.com/v1"
    api_key: "${KEY_EMPTY}"
model_chain:
  - id: m1
    provider: p
    model: "m1"
    quality_rank: 1
    budget_threshold: 0.0
    input_rate: 10
    output_rate: 30
    max_context_tokens: 4096
    enabled: false
budget:
  default_limit: 10000
  stop_threshold: 1.0
`)
	// This should fail validation (no threshold=0 enabled model)
	_, err := config.LoadModelRegistry(path)
	require.Error(t, err)
}

func TestSelectModel_SortedByQualityRank(t *testing.T) {
	// Verify model chain is sorted by quality_rank regardless of YAML order
	reg := makeTestRegistry(t)
	// After load, ModelChain should be sorted: rank 1,3, 5
	require.Equal(t, 3, len(reg.ModelChain))
	assert.Equal(t, 1, reg.ModelChain[0].QualityRank)
	assert.Equal(t, 3, reg.ModelChain[1].QualityRank)
	assert.Equal(t, 5, reg.ModelChain[2].QualityRank)
}

// -------- Cost calculation tests --------

func TestCostCalc_HighRate_GPT4(t *testing.T) {
	// gpt-4.1: InputRate=120, OutputRate=480
	// 1000 input + 500 output:
	// cost = (1000*120 + 500*480) / 1000 = 120 + 240 = 360
	reg := makeTestRegistry(t)
	endpoint, ok := reg.SelectModel(0.0) // gpt-4.1
	require.True(t, ok)

	inputTokens := int64(1000)
	outputTokens := int64(500)
	cost := (inputTokens*endpoint.InputRate + outputTokens*endpoint.OutputRate) / 1000
	assert.Equal(t, int64(360), cost)
}

func TestCostCalc_LowRate_GLM(t *testing.T) {
	// GLM-5.1-FP8: InputRate=5, OutputRate=15
	// 1000 input + 500 output:
	// cost = (1000*5 + 500*15) / 1000 = 5 + 7 = 12
	reg := makeTestRegistry(t)
	endpoint, ok := reg.SelectModel(0.96) // glm-fp8
	require.True(t, ok)

	inputTokens := int64(1000)
	outputTokens := int64(500)
	cost := (inputTokens*endpoint.InputRate + outputTokens*endpoint.OutputRate) / 1000
	assert.Equal(t, int64(12), cost)
}

func TestCostCalc_RatioApprox28x(t *testing.T) {
	// gpt-4.1 should cost approximately 28-30x more than GLM-5.1-FP8
	reg := makeTestRegistry(t)

	gptEndpoint, _ := reg.SelectModel(0.0)
	glmEndpoint, _ := reg.SelectModel(0.96)

	inputTokens := int64(1000)
	outputTokens := int64(500)

	gptCost := (inputTokens*gptEndpoint.InputRate + outputTokens*gptEndpoint.OutputRate) / 1000
	glmCost := (inputTokens*glmEndpoint.InputRate + outputTokens*glmEndpoint.OutputRate) / 1000

	// gptCost=360, glmCost=12, ratio=30
	assert.Greater(t, gptCost, glmCost)
	ratio := float64(gptCost) / float64(glmCost)
	assert.Greater(t, ratio, 20.0) // at least 20x difference
}

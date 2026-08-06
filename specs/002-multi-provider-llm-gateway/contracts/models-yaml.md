# Contract: models.yaml Schema

**Feature**: `002-multi-provider-llm-gateway` | **Date**: 2026-08-06

`internal/config/models.yaml` 是本功能的唯一外部配置接口。以下是完整 schema 合约。

---

## 顶层结构

```yaml
version: "1.0"         # 必填，当前支持 "1.0"
providers: [...]       # 必填，供应商列表，至少一个
model_chain: [...]     # 必填，模型降级链，至少一个 threshold=0.0 且 enabled=true
budget:                # 可选，省略时使用内置默认值
  default_limit: 10000
  stop_threshold: 1.00
```

---

## providers 条目 schema

```yaml
- id: string           # 必填，唯一，被model_chain 中 provider 字段引用
  name: string         # 可选，日志用
  base_url: string     # 必填，如 "https://api.openai.com/v1"
  api_key: string      # 必填，支持 ${ENV_VAR} 展开；缺失时启动 fail-fast
```

**校验规则**:
- `id` 全局唯一，不可重复
- `base_url` 不能以 `/` 结尾（Gateway 会自动追加 `/chat/completions`）
- `api_key` 中 `${ENV_VAR}` 若对应环境变量未设置，启动时报错：`config: provider "xxx" api_key env var "ENV_VAR" is not set`

---

## model_chain 条目 schema

```yaml
- id: string                # 必填，唯一，出现在 llm_call.model 记录中
  provider: string            # 必填，必须是 providers 列表中某个 id
  model: string               # 必填，发给 API 的 "model" 字段值
  quality_rank: int           # 必填，≥1，不可重复；越小质量越高（越贵）
  budget_threshold: float     # 必填，[0.0, 1.0)；ratio >= 此值时本模型解锁为候选
  input_rate: int64           # 必填，>0；cost_units per 1k input tokens
  output_rate: int64          # 必填，>0；cost_units per 1k output tokens
  max_context_tokens: int     # 必填，>0；prompt 压缩上限（输入端，非输出端）
  enabled: bool               # 可选，默认 true；false 时永远不被选中
```

**校验规则**:
- `id` 全局唯一
- `provider` 必须在 providers 中存在
- `quality_rank` 全链唯一（重复 → fail-fast）
- `budget_threshold` 必须在 [0.0, 1.0) 范围
- 整个链中必须至少有一个 `enabled=true` 且 `budget_threshold=0.0` 的条目（否则 ratio=0 时无模型可用→ fail-fast）

---

## budget 节schema

```yaml
budget:
  default_limit: int64    # 可选，默认 10000；每个 ReviewTask 的默认 budget_limit
  stop_threshold: float   # 可选，默认 1.00；ratio >= 此值时停止所有 LLM 调用
```

**环境变量覆盖**（优先级高于 YAML）:
- `DEFAULT_BUDGET_LIMIT` →覆盖 `budget.default_limit`
- `BUDGET_STOP_THRESHOLD` → 覆盖 `budget.stop_threshold`

---

## 完整示例

```yaml
version: "1.0"

providers:
  - id: openai
    name: "OpenAI"
    base_url: "https://api.openai.com/v1"
    api_key: "${OPENAI_API_KEY}"

  - id: haihub
    name: "HaiHub"
    base_url: "https://api.model.haihub.cn/v1"
    api_key: "${HAIHUB_API_KEY}"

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

  - id: glm-5.1-fp8
    provider: haihub
    model: "GLM-5.1-FP8"
    quality_rank: 2
    budget_threshold: 0.80
    input_rate: 5
    output_rate: 15
    max_context_tokens: 4096
    enabled: true

budget:
  default_limit: 10000
  stop_threshold: 1.00
```

---

## 常见错误

| 错误 | 原因 | 修复 |
|------|------|------|
| `provider "xxx" api_key env var "KEY" is not set` | API Key 环境变量未设置 | `export KEY=sk-xxx` |
| `no model with budget_threshold=0.0 and enabled=true` | 链中没有始终可用的模型 | 确保至少一个条目 threshold=0.0 |
| `duplicate quality_rank: 2` | 两个模型 quality_rank 相同 | 修改其中一个 quality_rank |
| `provider "foo" not found` | model_chain 中引用了不存在的 provider | 在 providers 中添加对应条目 |

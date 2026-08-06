# Data Model: Multi-Provider Multi-Model LLM Gateway

**Feature**: `002-multi-provider-llm-gateway` | **Date**: 2026-08-06

---

## 配置时实体（存在于 models.yaml）

### ProviderConfig

代表一个 LLM 供应商的连接信息。

| 字段 | 类型 | 必填 | 说明 |
|------|------|------|------|
| `id` | string | 是 | 唯一标识符，被ModelEntry.provider引用 |
| `name` | string | 否 | 人类可读名称，用于日志 |
| `base_url` | string | 是 | OpenAI 兼容 API 的 endpoint，不含路径后缀 |
| `api_key` | string | 是 | 支持 `${ENV_VAR}` 语法；展开时 ENV_VAR 缺失则fail-fast |

**校验规则**:
- `id` 不能重复
- `base_url` 不能为空
- `api_key` 展开后不能为空字符串

---

### ModelEntry

代表降级链中的一个模型节点。

| 字段 | 类型 | 必填 | 说明 |
|------|------|------|------|
| `id` | string | 是 | 唯一标识符，用于日志和 llm_call 记录 |
| `provider` | string | 是 | 必须与某个 ProviderConfig.id 对应 |
| `model` | string | 是 | 发给 API 的 `"model"` 字段值 |
| `quality_rank` | int | 是 | 质量排名，1=最好最贵。SelectModel 在候选集中选最大者（最便宜） |
| `budget_threshold` | float64 | 是 | 解锁阈值，range [0.0, 1.0)。ratio >= 此值时本模型进入候选集 |
| `input_rate` | int64 | 是 | cost_units per1k input tokens |
| `output_rate` | int64 | 是 | cost_units per 1k output tokens |
| `max_context_tokens` | int | 是 | 该模型可接受的最大输入长度（用于 prompt 压缩，非 API max_tokens） |
| `enabled` | bool | 否 | 默认 true；false 时永不被选中 |

**校验规则**:
- `id` 不能重复
- `provider` 必须在 providers 列表中存在
- `quality_rank` 不能重复（重复时结果不确定，视为配置错误）
- `budget_threshold` 必须在 [0.0, 1.0) 范围内
- `input_rate` > 0，`output_rate` > 0
- `max_context_tokens` > 0
- 整个 model_chain 中必须至少有一个 `budget_threshold=0.0` 且 `enabled=true` 的条目

---

### BudgetConfig

全局预算配置，位于 models.yaml `budget` 节。

| 字段 | 类型 | 默认值 | 说明 |
|------|------|--------|------|
| `default_limit` | int64 | 10000 | 每个 ReviewTask 的默认 budget_limit（cost_units） |
| `stop_threshold` | float64 | 1.00 | ratio >= 此值时停止所有 LLM 调用 |

**优先级**:环境变量 `DEFAULT_BUDGET_LIMIT` / `BUDGET_STOP_THRESHOLD` 覆盖 YAML 值。

---

### ModelRegistry

完整的模型注册表，由 `LoadModelRegistry()` 从YAML 加载并构建。

| 字段 | 类型 | 说明 |
|------|------|------|
| `version` | string | YAML schema版本，当前 "1.0" |
| `providers` | []ProviderConfig | 供应商列表 |
| `model_chain` | []ModelEntry | 模型降级链，加载后按 quality_rank 升序排序 |
| `budget` | BudgetConfig | 全局预算配置 |
| `providerIndex` | map[string]ProviderConfig | 运行时索引（不来自 YAML），O(1) 查找 |

---

## 运行时实体（不持久化，仅存在于内存）

### ModelEndpoint

`SelectModel()` 的输出，携带选中模型的全部连接和费率信息，传给 `Gateway.Complete()`。

| 字段 | 类型 | 说明 |
|------|------|------|
| `ModelID` | string | ModelEntry.id，用于日志和 llm_call.model 记录 |
| `Model` | string | 发给 API 的字段值（如 "gpt-4.1"） |
| `Provider` | ProviderConfig | 含 BaseURL + APIKey；Provider.ID 用于查找 http.Client |
| `InputRate` | int64 | cost_units per 1k input tokens |
| `OutputRate` | int64 | cost_units per 1k output tokens |
| `MaxContextTokens` | int | 用于 ContextBuilder 压缩决策 |

---

## 现有实体（不变，仅记录影响）

### llm_call（DB 表，无结构变更）

| 字段 | 说明 | 本功能影响 |
|------|------|-----------|
| `model` | 模型名 | 现在可能是任意供应商的模型名，而非固定两个 |
| `cost_units` | 本次调用消耗 | 按选中模型的 input_rate/output_rate 计算，不同模型值不同 |

### review_task（DB 表，无结构变更）

| 字段 | 说明 | 本功能影响 |
|------|------|-----------|
| `budget_used` | 累计消耗 cost_units | 累加逻辑不变，但因模型费率可配置，相同 token 量可能产生不同值 |
| `budget_limit` | 任务预算上限 | 默认值来源从环境变量改为 BudgetConfig.default_limit（环境变量仍可覆盖） |

---

## 状态转换

### `SelectModel` 状态机

```
ratio< stop_threshold AND候选集非空 → 返回 ModelEndpoint（ok=true）
ratio >= stop_threshold               → 返回 (_, false)，停止 LLM
候选集为空（配置错误）               → 返回 (_, false)，fail-fast
```

### `EnsureAffordable` 决策

```
输入：task, initial_endpoint, userPrompt

estimate = f(len(userPrompt), initial_endpoint)
if task.BudgetUsed + estimate <= task.BudgetLimit * 1.10:
    返回 initial_endpoint（原样使用）
else:
    从 model_chain 中找下一个比initial_endpoint 便宜的候选
    if found: 返回更便宜的 endpoint
    else: 返回 (_, false)，跳过 LLM
```

---

## `budget_used` 计算（不同模型的差异）

```
cost_units = (actual_input_tokens  × endpoint.InputRate  / 1000)
           + (actual_output_tokens × endpoint.OutputRate / 1000)
```

同一 PR 中不同 shard 使用不同模型，每次调用的 cost_units 按选中模型的费率独立计算后累加到 `review_task.budget_used`。

| 示例：1000 input + 500 output tokens |
|--------------------------------------|
| gpt-4.1（120/480）→360cost_units |
| claude-3.5（90/360）→ 270 cost_units |
| qwen-plus（40/120）→ 100 cost_units |
| glm-4-flash（10/30）→ 25 cost_units |
| GLM-5.1-FP8（5/15）→ 12 cost_units |

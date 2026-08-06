# Feature Specification: Multi-Provider Multi-Model LLM Gateway

**Feature Branch**: `002-multi-provider-llm-gateway`
**Created**: 2026-08-06
**Status**: Draft
**Design Doc**: `docs/multi-provider-llm-gateway.md` (v2.1)

---

## User Scenarios & Testing

### User Story 1 —配置多供应商、多模型，零代码扩展（Priority: P1）

运维工程师在`models.yaml` 中新增一个供应商（如阿里云）和两个模型，重启 worker 后，新模型自动参与降级链，无需改任何 Go 代码。

**Why this priority**: 这是本功能的核心诉求，没有它整个方案无意义。

**Independent Test**: 在 `models.yaml` 中添加一个新provider + model条目，重启 worker，发起一次PR审查，验证 `llm_call` 表中出现对应的 `model` 字段值，且API 请求打到了新供应商的 endpoint。

**Acceptance Scenarios**:

1. **Given** `models.yaml` 中配置了 openai 和 haihub 两个 provider，**When** worker 启动，**Then** `LoadModelRegistry()` 成功加载，日志输出已注册的 provider 列表。
2. **Given** `models.yaml` 中新增一个 provider，**When** worker 重启，**Then** 无需修改任何 Go 源文件，新provider 可被使用。
3. **Given** `${OPENAI_API_KEY}` 环境变量未设置但 models.yaml 引用了它，**When** worker 启动，**Then** fail-fast 报错退出，不用空字符串静默兜底。

---

### User Story 2 — 按预算消耗自动降级到更便宜的模型（Priority: P1）

PR 审查过程中，前几个 shard 用主力模型（gpt-4.1），随着 `budget_used` 上升，系统自动切换到更便宜的供应商，超限后停止 LLM 调用。

**Why this priority**: 预算可控是系统的硬约束，没有这个功能，10 元/MR 的承诺无法兑现。

**Independent Test**: 设置极小的 `budget_limit`（如 500cost_units），审查一个有 10 个文件的 PR，查看 `llm_call` 表中每条记录的 `model` 字段，验证模型按quality_rank顺序降级，且最终 `budget_used` 不超过 `budget_limit × 1.10`。

**Acceptance Scenarios**:

1. **Given** ratio=0%，**When** SelectModel 被调用，**Then** 返回 quality_rank=1的主力模型。
2. **Given** ratio=0.72，**When** SelectModel 被调用，**Then** 返回已解锁模型中 quality_rank 最大的（qwen-plus，threshold=0.70）。
3. **Given** ratio >= stop_threshold（1.00），**When** SelectModel 被调用，**Then** 返回 false，shard 跳过 LLM，llm_status = "budget_exceeded"。
4. **Given** 剩余预算 300，预估本次调用需500，**When** EnsureAffordable 执行，**Then** 沿链向下寻找更便宜的模型，若无则跳过 LLM。

---

### User Story 3 — 不同模型独立费率，budget_used 精确反映实际消费（Priority: P1）

每个模型的 `input_rate` / `output_rate` 在 `models.yaml` 中独立配置。调用 gpt-4.1 消耗的 cost_units 远高于调用 GLM-5.1-FP8，`budget_used` 精确累加每次调用的真实成本。

**Why this priority**: 费率不可配置的话，预算保护就是假的——实际消费和预算数字脱钩。

**Independent Test**: 分别用 gpt-4.1 和 GLM-5.1-FP8 各调用一次（相同 token 量），查看 `llm_call` 表中两条记录的 `cost_units` 差值，验证比率约为 28:1（360:12.5）。

**Acceptance Scenarios**:

1. **Given** gpt-4.1 调用返回 input=1000, output=500，**When** 费率为 InputRate=120/OutputRate=480，**Then** cost_units = 360。
2. **Given** GLM-5.1-FP8 调用返回相同 token 量，**When** 费率为 InputRate=5/OutputRate=15，**Then** cost_units = 12。
3. **Given** 供应商涨价，更新 `models.yaml` 中的 `input_rate`，**When** worker 重启，**Then** 新费率生效，无需改代码。

---

### User Story 4 — 按目标模型的上下文窗口动态压缩 prompt（Priority: P2）

降级到`max_context_tokens=4096` 的模型时，系统自动压缩 prompt，防止因 prompt 超出模型限制导致 API 报错。

**Why this priority**: 没有压缩，降级到小窗口模型会直接导致 API 调用失败，整个降级链失效。

**Independent Test**: 构造一个 prompt > 4096 token 的 shard，配置 max_context_tokens=4096 的模型，验证发出的实际 HTTP 请求中 prompt 长度 < 4096×0.7 token。

**Acceptance Scenarios**:

1. **Given** 目标模型 max_context_tokens=4096，estimated_input > 2867，**When** BuildRequest 执行，**Then** 先删rawOutput详情，只保留 summary。
2. **Given** 删完 rawOutput 后仍超限，**When** 继续压缩，**Then** 截断 diff 内容，保留 hunk header +前N 行。
3. **Given** 目标模型 max_context_tokens=8192，estimated_input < 5734，**When** BuildRequest 执行，**Then** 不压缩，原样发送。

---

### Edge Cases

- `model_chain` 为空或全部`enabled: false` 时，`SelectModel` 返回 false，worker 只输出规则结果。
- 两个模型 `quality_rank` 相同时，`LoadModelRegistry()` 在启动时报错退出。
- `budget_limit=0` 时（无限制），`SelectModel` 始终返回 quality_rank=1 的主力模型。
- provider API Key 有效期过期，API 返回 401，`PromptRunner` 按重试策略处理，重试耗尽后 shard 标记 error，不影响其他 shard。

---

## Requirements

### Functional Requirements

- **FR-001**: 系统 MUST 从 `models.yaml` 加载供应商列表和模型降级链，不再从单一 `LLM_API_KEY`/`LLM_API_BASE_URL` 环境变量读取。
- **FR-002**: 每个供应商 MUST 有独立的 `base_url` 和 `api_key`（支持 `${ENV_VAR}` 语法）。
- **FR-003**: 每个模型 MUST 有独立的 `input_rate`、`output_rate`、`max_context_tokens`。
- **FR-004**: `LoadModelRegistry()` MUST 在 `${ENV_VAR}` 未设置时 fail-fast 退出，不静默兜底。
- **FR-005**: `SelectModel(ratio)` MUST 在已解锁候选集中选 quality_rank 最大的模型。
- **FR-006**: `SelectModel(ratio)` MUST 在候选集为空时返回 false，不静默回退到最贵模型。
- **FR-007**: `EnsureAffordable()` MUST 在预估单次成本超出剩余预算×1.10 时，沿链向下寻找更便宜的模型。
- **FR-008**: `ContextBuilder.BuildRequest()` MUST 按 `endpoint.MaxContextTokens` 动态截断 prompt。
- **FR-009**: `Gateway.Complete()` MUST 接收 `ModelEndpoint` 参数，用`endpoint.Provider.ID` 查找对应 `http.Client`。
- **FR-010**: `budget_used` MUST 按实际调用模型的费率累加，不同模型产生不同 cost_units。
- **FR-011**: 预算配置优先级 MUST 为：环境变量 > models.yaml。
- **FR-012**: `LoadModelRegistry()` MUST 校验至少有一个 `budget_threshold=0.0` 且 `enabled=true` 的模型。

### Key Entities

- **ProviderConfig**: 供应商连接信息（id, name, base_url, api_key）
- **ModelEntry**: 降级链节点（id, provider_id, model, quality_rank, budget_threshold, input_rate, output_rate, max_context_tokens, enabled）
- **ModelRegistry**: 注册表（providers + model_chain + BudgetConfig +运行时 providerIndex）
- **ModelEndpoint**: 运行时选出的模型+连接信息，传给 Gateway（不持久化）

---

## Success Criteria

- **SC-001**: ratio=0.72 时，SelectModel 返回 qwen-plus（threshold=0.70），不返回 gpt-4.1。
- **SC-002**: 相同 token 量，gpt-4.1 的 cost_units 约为 GLM-5.1-FP8 的 28 倍。
- **SC-003**: 在 models.yaml 中新增供应商后worker 重启，无需改 Go 代码即可使用新供应商。
- **SC-004**: max_context_tokens=4096 的模型被选中时，发出的 prompt< 2867 token。
- **SC-005**: `${MISSING_KEY}` 未设置时，worker 启动失败并输出明确错误信息。
- **SC-006**: `budget_limit=10000` 的任务，`budget_used` 不超过 11000。

---

## Assumptions

- 所有供应商提供 OpenAI 兼容的 `POST /v1/chat/completions` 接口。
- `models.yaml` 必须至少有一个 `budget_threshold=0.0` 且 `enabled=true` 的模型，否则启动失败。
- 当前版本不支持热更新，变更 models.yaml 后需重启 worker 生效。
- token 估算使用 1 token ≈ 4 字符的粗估，仅用于 EnsureAffordable 决策，实际计费以 API 返回的 usage 为准。
- 现有 `llm_call` 表结构（`model` 字段、`cost_units` 字段）无需变更。
- 现有 `review_task.budget_used` 和 `budget_limit` 字段无需变更。

# Tasks: Multi-Provider Multi-Model LLM Gateway

**Input**: Design documents from `specs/002-multi-provider-llm-gateway/`

**Prerequisites**: plan.md ✓, spec.md ✓, research.md ✓, data-model.md ✓, contracts/ ✓, quickstart.md ✓

**Organization**: Tasks grouped by user story. US1+US2+US3 = MVP (全部 P1)。

## Format: `[ID] [P?] [Story] Description`

- **[P]**:可并行（不同文件，无依赖）
- **[Story]**: 所属用户故事（US1–US4）

---

## Phase 1: Setup（共享基础，无故事标签）

**Purpose**: 新增 models.yaml配置文件和目录结构，无代码逻辑。

- [x] T001 创建 `internal/config/models.yaml`，填入设计文档中的5个provider + 5个模型链条目（含 OpenAI、Anthropic、Aliyun、ZhipuAI、HaiHub）
- [x] T002 [P] 在 `internal/config/loader.go` 中新增 `ProviderConfig`、`ModelEntry`、`BudgetConfig`、`ModelRegistry` 四个结构体定义（仅结构体，不含逻辑），对应 `data-model.md` 第一节
- [x] T003 [P] 在 `internal/llmgateway/gateway.go` 中新增 `ModelEndpoint` 结构体定义（仅结构体）
- [x] T004 [P] 更新 `internal/config/config.go`：移除 `LLMAPIKey`、`LLMAPIBaseURL`、`LLMPrimaryModel`、`LLMLightweightModel` 四个字段；保留 `DefaultBudgetLimit`、`BudgetCompressThreshold`、`BudgetDegradeThreshold`、`BudgetStopThreshold` 字段（迁移期兼容）

**Checkpoint**: 结构体定义完整，`go build ./...` 通过（功能逻辑尚未实现）

---

## Phase 2: Foundational（阻塞所有用户故事的基础设施）

**Purpose**: 实现 `LoadModelRegistry()`、多provider `Gateway`、以及 Worker 调用入口的骨架。所有用户故事依赖这层完成。

**⚠️ CRITICAL**: 无法跳过，必须在所有用户故事实现前完成。

- [x] T005 实现 `LoadModelRegistry(path string) (*ModelRegistry, error)` 在 `internal/config/loader.go`：
  - 解析 models.yaml → ModelRegistry 结构体
  - 展开 `${ENV_VAR}` 语法；缺失时fail-fast（见 contracts/models-yaml.md）
  - 应用环境变量覆盖：`DEFAULT_BUDGET_LIMIT` / `BUDGET_STOP_THRESHOLD`
  - 校验：provider 引用有效、quality_rank唯一、threshold 在 [0.0,1.0)、至少一个 threshold=0 enabled模型
  - 按quality_rank 升序排序 model_chain
  - 构建 providerIndex map（id → ProviderConfig）

- [x] T006 [P] 重构 `internal/llmgateway/gateway.go`：
  - 新结构：`Gateway{ registry *ModelRegistry; clients map[string]*http.Client }`
  - `NewGateway(registry)` 按每个 provider 初始化独立 `http.Client`
  - `Complete(ctx, endpoint ModelEndpoint, req CompletionRequest) (*CompletionResponse, error)`：用`clients[endpoint.Provider.ID]` 查找 client，向`endpoint.Provider.BaseURL/chat/completions` 发请求（见 contracts/select-model.md）
  - 从响应解析 `usage.prompt_tokens`、`usage.completion_tokens`
  - 计算 `cost_units = (input × endpoint.InputRate + output × endpoint.OutputRate) / 1000`
  - 保留旧的 `BudgetTier` 枚举和 `ErrBudgetExceeded` 供迁移期兼容（后续 Phase 3 中废弃）

- [x] T007 更新 `cmd/worker/main.go`：在 `config.Load()` 后加载 `config.LoadModelRegistry(cfg.ModelsConfigPath)`，若 models.yaml 存在则优先；失败时 fail-fast；将 `registry` 传入 `orchestrator.WorkerConfig`
- [x] T008 [P] 更新 `internal/orchestrator/worker.go` 中 `WorkerConfig` 结构体：新增 `Registry *config.ModelRegistry` 字段；Worker 持有 registry 引用

**Checkpoint**: `go build ./...` 通过；worker 启动时能加载 models.yaml 日志输出 provider 列表；旧 env-var 路径仍可用（兼容）

---

## Phase 3: US1 —零代码添加供应商（P1）🎯 MVP Part 1

**Goal**: 只修改 models.yaml 即可注册新供应商和模型，worker 重启后无需改代码就能使用。

**Independent Test**: quickstart.md Scenario 1 + Scenario 6——新增provider条目、重启worker、触发PR审查、验证 `llm_call.model` 出现新模型名且无任何.go文件改动。

### Implementation for US1

- [x] T009 [P] [US1] 为 `LoadModelRegistry` 编写单元测试 `tests/unit/model_registry_test.go`（文件新建）：
  - `TestLoadRegistry_ValidConfig`：正常加载，provider索引正确
  - `TestLoadRegistry_MissingEnvVar_FailFast`：`${MISSING}` →启动报错
  - `TestLoadRegistry_DuplicateQualityRank_FailFast`：重复 quality_rank → 报错
  - `TestLoadRegistry_NoThresholdZero_FailFast`：无 threshold=0 → 报错
  - `TestLoadRegistry_EnvVarOverride`：`DEFAULT_BUDGET_LIMIT` 环境变量覆盖YAML

- [x] T010 [US1] 将 `TestLoadRegistry_*` 全部跑通，修复 `LoadModelRegistry` 中任何失败

**Checkpoint**: US1 可以独立验证：新增 provider 到 models.yaml → 重启 → 新provider 被使用。运行 quickstart.md Scenario 1。

---

## Phase 4: US2+US3 — 按预算自动降级，不同费率精确计算（P1）🎯 MVP Part 2

**Goal**:
- US2: ratio 随 budget_used 上升，系统自动切换到更便宜的供应商
- US3: 每个模型按各自 input_rate/output_rate 计算 cost_units，budget_used 精确反映真实消费

（US2 和 US3 高度耦合，一起实现）

**Independent Test**:
- US2: quickstart.md Scenario 5——budget_limit=500，审查10文件PR，llm_call 按 quality_rank 顺序降级
- US3: quickstart.md Scenario 3——相同token量，gpt-4.1 cost_units ≈ 28× GLM-5.1-FP8

### Implementation for US2+US3

- [x] T011 [P] [US2] 实现 `ModelRegistry.SelectModel(ratio float64) (ModelEndpoint, bool)` 在 `internal/config/loader.go`（或新文件 `internal/config/registry.go`）：
  - 算法按 contracts/select-model.md 定义：找threshold<=ratio 且 quality_rank 最大的 enabled 模型
  - ratio >= stop_threshold → (_, false)
  - 候选集为空→ (_, false)，不回退到最贵模型
  - 拼装 ModelEndpoint（含 Provider 连接信息）

- [x] T012 [P] [US2] 实现 `BudgetGuard.EnsureAffordable(task *ReviewTask, endpoint ModelEndpoint, userPrompt string) (ModelEndpoint, bool)` 在 `internal/orchestrator/budget.go`：
  - 估算：estimatedInput = len(userPrompt)/4，estimatedOutput = endpoint.MaxContextTokens/4
  - estimate = (estimatedInput×InputRate + estimatedOutput×OutputRate)/1000
  - BudgetUsed + estimate <= BudgetLimit×1.10 → 返回原endpoint
  - 超支→ 沿 model_chain 向下找下一个更便宜的 endpoint（quality_rank 更大）
  - 无更便宜模型 → (_, false)

- [x] T013 [US2] 重构 `internal/orchestrator/worker.go` 的 LLM 调用入口（`processShard` 方法中）：
  - `ratio = float64(task.BudgetUsed) / float64(task.BudgetLimit)`
  - `endpoint, ok = w.registry.SelectModel(ratio)`
  - `endpoint = w.budget.EnsureAffordable(task, endpoint, userPrompt)`
  - 将 `endpoint` 传给 `w.promptRunner.Run(ctx, endpoint, req)`
  - 删除旧的 `w.budget.Tier()` 调用和 `TierNormal/TierCompress/TierDegrade/TierStop` 判断

- [x] T014 [US2] 更新 `internal/engine/runner.go` 中 `PromptRunner.Run()` 签名：增加 `endpoint ModelEndpoint` 参数，传给 `gateway.Complete(ctx, endpoint, req)`

- [x] T015 [P] [US2] 编写 `SelectModel` 单元测试（加入 `tests/unit/model_registry_test.go`）：
  - `TestSelectModel_ratio0_returnsHighestQuality`
  - `TestSelectModel_ratio072_returnsCorrectModel`
  - `TestSelectModel_ratioAtStop_returnsFalse`
  - `TestSelectModel_emptyChain_returnsFalse`

- [x] T016 [P] [US3] 编写 `Gateway v2` 单元测试 `tests/unit/llmgateway_v2_test.go`（文件新建）：
  - `TestGatewayV2_UsesEndpointProvider`：验证 HTTP 请求打到正确的 BaseURL
  - `TestGatewayV2_CostCalc_HighRate`：gpt-4.1 费率，input=1000/output=500→ cost_units=360
  - `TestGatewayV2_CostCalc_LowRate`：GLM-5.1-FP8 费率，相同token → cost_units=12
  - `TestGatewayV2_MultipleProviders`：两次调用分别打不同 provider endpoint

- [x] T017 [US3] 跑通 T015 + T016 所有测试，修复 SelectModel / Gateway 中任何失败

**Checkpoint**: US2+US3 独立验证。运行 quickstart.md Scenario 3 + Scenario 5。

---

## Phase 5: US4 — 按max_context_tokens 动态压缩 prompt（P2）

**Goal**: 降级到小窗口模型时，ContextBuilder 自动压缩 prompt，防止 API 报错。

**Independent Test**: quickstart.md Scenario 4——max_context_tokens=4096，构造超限 prompt，验证发出的请求中 prompt< 2867 token。

### Implementation for US4

- [x] T018 [P] [US4] 重构 `internal/engine/context.go` 中 `ContextBuilder.BuildRequest()`：
  - 增加 `endpoint ModelEndpoint` 参数（含 MaxContextTokens）
  - 压缩触发条件：`estimated_input = len(system+user)/4 > endpoint.MaxContextTokens × 0.70`
  - 压缩顺序（见 contracts/select-model.md §ContextBuilder）：
    1. 删除 ToolResult.RawOutput，只保留 Summary
    2. 截断 diff（保留 hunk header + 前N行）
    3. 截断 PR description（>200字符时截断）
  - 保证压缩后 `len(system+user)/4 <= MaxContextTokens × 0.70`
  - 更新 `internal/orchestrator/worker.go` 中的调用：传入 `endpoint` 参数

- [x] T019 [P] [US4] 编写 `ContextBuilder` 压缩测试（加入 `tests/unit/` 新建 `context_compress_test.go`）：
  - `TestContextBuilder_NoCompression_8192Window`
  - `TestContextBuilder_CompressRawOutput_4096Window`
  - `TestContextBuilder_CompressDiff_StillOverLimit`
  - `TestContextBuilder_GuaranteeSafeLimit`

- [x] T020 [US4] 跑通 T019 所有测试，修复 ContextBuilder 压缩逻辑中任何失败

**Checkpoint**: US4 独立验证。运行 quickstart.md Scenario 4。

---

## Phase 6: Polish & Cross-Cutting

**Purpose**: 清理兼容代码、补集成验证、更新 cmd/review。

- [x] T021 [P]更新 `cmd/api/main.go`：加载 ModelRegistry（与 worker 相同逻辑），确保 API 服务启动时也会 fail-fast 验证配置
- [x] T022 [P] 更新 `cmd/review/main.go`：移除直接读取 `LLM_API_KEY`/`LLM_PRIMARY_MODEL` 的代码，改为从 ModelRegistry 中取主力模型（quality_rank=1）的连接信息
- [x] T023 清理 `internal/llmgateway/gateway.go` 中的兼容代码：删除 `BudgetTier` 枚举、`TierNormal/TierCompress/TierDegrade/TierStop` 常量、旧 `Complete()` 重载、`ErrBudgetExceeded`（若已不被引用）
- [x] T024 清理 `internal/orchestrator/budget.go`：删除 `Tier()` 方法，保留 `EnsureAffordable()`；更新 `cmd/worker/main.go` 移除旧 `BudgetGuard.Tier` 调用
- [x] T025 [P] 运行完整测试套件并修复任何失败：`DATABASE_URL=... REDIS_URL=... go test ./... 2>&1`
- [x] T026 [P] 运行 quickstart.md Scenario 2（集成：完整 PR 审查流程，含模型切换日志）验证端到端行为

---

## Dependencies & Execution Order

### Phase Dependencies

- **Phase 1 (Setup)**: 无依赖，立即开始
- **Phase 2 (Foundational)**: 依赖 Phase 1 ；**阻塞所有用户故事**
- **Phase 3 (US1)**: 依赖 Phase 2；可与 Phase 4 并行（不同文件）
- **Phase 4 (US2+US3)**: 依赖 Phase 2；T013 依赖 T011+T012
- **Phase 5 (US4)**: 依赖 Phase 2；T018 依赖 T013（worker 调用已重构）
- **Phase 6 (Polish)**: 依赖所有 Phase 3-5 完成

### US内部依赖

- T011（SelectModel）和 T012（EnsureAffordable）可并行实现（不同函数）
- T013（Worker重构）依赖 T011+T012完成
- T014（PromptRunner 签名）依赖 T006（Gateway 新签名）

---

## Parallel Examples

### Phase 2 可并行

```
T006 internal/llmgateway/gateway.go（Gateway重构）
T008 internal/orchestrator/worker.go（WorkerConfig新增字段）
```

### Phase 3+4 可并行开始

```
T009 tests/unit/model_registry_test.go（US1 测试）
T011 internal/config/loader.go:SelectModel（US2 核心算法）
T012 internal/orchestrator/budget.go:EnsureAffordable（US2 预估）
T016 tests/unit/llmgateway_v2_test.go（US3 测试）
```

### Phase 5+6 部分可并行

```
T018 internal/engine/context.go（压缩逻辑）
T021 cmd/api/main.go（API服务配置更新）
T022 cmd/review/main.go（review CLI更新）
```

---

## Implementation Strategy

### MVP（P1 全部完成）= Phase 1 + 2 + 3 + 4

1. 完成 Phase 1：结构体定义
2. 完成 Phase 2：LoadModelRegistry + Gateway重构 + Worker骨架
3. **STOP验证**：`go build ./...` 通过，worker 能用 models.yaml 启动
4. 完成 Phase 3：LoadModelRegistry 测试通过（US1）
5. 完成 Phase 4：SelectModel + EnsureAffordable + Worker重构（US2+US3）
6. **STOP 验证**：运行 quickstart.md Scenario 3 + Scenario 5

### Incremental

1. Phase 1+2 →基础可用
2. Phase 3（US1）→ 零代码添加供应商验证
3. Phase 4（US2+US3）→ 预算降级+费率计算验证
4. Phase 5（US4）→ 小窗口模型 prompt 压缩验证
5. Phase 6（Polish）→ 清理+完整集成测试

---

## Notes

- [P] 任务= 不同文件，无相互依赖，可并行
- T023/T024（清理兼容代码）**必须等所有用户故事完成后再做**，避免破坏迁移期的向下兼容
- models.yaml 的 `api_key: "${ENV_VAR}"` 语法中，ENV_VAR 缺失时报错格式：`config: provider "ID" api_key env var "ENV_VAR" is not set`
- 每完成一个 Phase 的Checkpoint 后运行对应的 quickstart.md Scenario 验证

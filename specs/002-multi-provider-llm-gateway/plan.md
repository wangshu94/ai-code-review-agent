# Implementation Plan: Multi-Provider Multi-Model LLM Gateway

**Branch**: `002-multi-provider-llm-gateway` | **Date**: 2026-08-06 | **Spec**: [spec.md](spec.md)

**Input**: Feature specification from `specs/002-multi-provider-llm-gateway/spec.md`
**Design Doc**: `docs/multi-provider-llm-gateway.md` (v2.1)

---

## Summary

将当前单供应商、硬编码双模型的 LLM Gateway 升级为声明式多供应商多模型降级链。新增 `models.yaml` 配置注册表，重构 `LoadModelRegistry()`、`Gateway`、`BudgetGuard`，并在 Worker 和ContextBuilder 中接入新接口。改动聚焦在 `config` + `llmgateway` + `orchestrator/budget` + `engine/context` 四个包，Scorer / Trace / Adapter 不动。

---

## Technical Context

**Language/Version**: Go 1.22+（现有项目语言）

**Primary Dependencies**:
- `gopkg.in/yaml.v3` —已在项目中，用于解析 models.yaml
- `net/http` — 已有，每个 provider 独立 `http.Client`
- 无新增外部依赖

**Storage**: 无新增存储；现有 `llm_call.model` 和 `llm_call.cost_units` 字段复用

**Testing**: `go test` + `testify`；`SelectModel` 为纯函数，重点单元测试；`LoadModelRegistry` 需错误路径测试

**Target Platform**: Linux server（与现有 worker 相同）

**Project Type**: Library/service内部模块重构

**Performance Goals**: `SelectModel` 是热路径（每个 shard 调用一次），必须为 O(N) N=模型链长度，实际 N≤10

**Constraints**:
- 不改动 `adapter/`、`store/`、`trace/`、`sandbox/`、`scorer/`
- 现有 `llm_call` 表结构不变
- 向下兼容：迁移期间允许同时存在旧环境变量和新 models.yaml，新代码优先读models.yaml

**Scale/Scope**: 模型链 N≤20；供应商数≤10

---

## Constitution Check

项目 constitution 为模板占位符，无具体约束。遵循项目既有原则：
- 声明式配置，不改主流程代码
- fail-fast 配置错误
- 每个模块有对应单元测试

无违规项，无需 Complexity Tracking。

---

## Project Structure

### Documentation (this feature)

```text
specs/002-multi-provider-llm-gateway/
├── plan.md              # 本文件
├── research.md          # Phase 0输出
├── data-model.md        # Phase 1 输出
├── quickstart.md        # Phase 1 输出
├── contracts/           # Phase 1 输出
│   ├── models-yaml.md   # models.yaml schema合约
│   └── select-model.md  # SelectModel / EnsureAffordable 接口合约
└── tasks.md             # Phase 2 输出（/speckit.tasks生成）
```

### Source Code（改动范围）

```text
internal/config/
├── models.yaml          # 新增：供应商 + 模型链声明
└── loader.go            # 新增函数：LoadModelRegistry()

internal/llmgateway/
└── gateway.go           # 改：多provider client；Complete() 接收 ModelEndpoint

internal/orchestrator/
└── budget.go            # 改：Tier() → SelectModel()；新增 EnsureAffordable()

internal/engine/
└── context.go           # 小改：BuildRequest()增加 endpoint参数

cmd/worker/
└── main.go              # 小改：加载 ModelRegistry，传给 Worker

internal/orchestrator/
└── worker.go            # 小改：调用 SelectModel + EnsureAffordable

internal/config/
└── config.go            # 删减：移除 LLMAPIKey/BaseURL/PrimaryModel/LightweightModel

tests/unit/
└── model_registry_test.go  # 新增：SelectModel 单元测试

tests/unit/
└── llmgateway_v2_test.go   # 新增：多provider Gateway 测试
```

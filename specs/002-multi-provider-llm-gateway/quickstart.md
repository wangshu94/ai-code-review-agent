# Quickstart: Validation Guide

**Feature**: `002-multi-provider-llm-gateway` | **Date**: 2026-08-06

---

## Prerequisites

- Go 1.22+安装完毕
- 基础设施运行中（`docker compose up -d`，PostgreSQL + Redis + MinIO）
- 至少一个 LLM API Key（支持 OpenAI 兼容接口）

---

## Scenario 1：加载多供应商配置并验证启动

**Tests**: US1（零代码添加供应商）, FR-001, FR-002, FR-004

### 配置

创建或修改 `internal/config/models.yaml`，配置两个供应商：

```yaml
version: "1.0"

providers:
  - id: haihub
    name: "HaiHub"
    base_url: "https://api.model.haihub.cn/v1"
    api_key: "${HAIHUB_API_KEY}"
  - id: fallback
    name: "Fallback Provider"
    base_url: "https://api.openai.com/v1"
    api_key: "${FALLBACK_API_KEY}"

model_chain:
  - id: primary
    provider: haihub
    model: "GLM-5.1-FP8"
    quality_rank: 1
    budget_threshold: 0.0
    input_rate: 5
    output_rate: 15
    max_context_tokens: 8192
    enabled: true
  - id: fallback-model
    provider: fallback
    model: "gpt-4.1-mini"
    quality_rank: 2
    budget_threshold: 0.80
    input_rate: 40
    output_rate: 160
    max_context_tokens: 6000
    enabled: true

budget:
  default_limit: 10000
  stop_threshold: 1.00
```

### 启动测试

```bash
# 正常启动
HAIHUB_API_KEY=sk-xxx FALLBACK_API_KEY=sk-yyy \
  DATABASE_URL=... REDIS_URL=... S3_ENDPOINT=... \
  go run ./cmd/worker
```

**Expected**: 日志输出包含 `"msg":"worker started"` 和已加载的provider 列表，无报错。

```bash
# fail-fast 测试：缺少环境变量
HAIHUB_API_KEY="" FALLBACK_API_KEY=sk-yyy \
  DATABASE_URL=... REDIS_URL=... S3_ENDPOINT=... \
  go run ./cmd/worker
```

**Expected**: 启动失败，输出类似：
```
{"level":"ERROR","msg":"config: provider \"haihub\" api_key env var \"HAIHUB_API_KEY\" is not set"}
```

---

## Scenario 2：SelectModel 正确按比率选择模型

**Tests**: US2（自动降级）, SC-001, FR-005, FR-006

### 单元测试（无需基础设施）

```bash
cd /Users/wangshu/branch/codereview_agent
go test ./tests/unit/... -run TestSelectModel -v
```

**Expected**: 以下测试全部通过：
- `TestSelectModel_ratio0_returnsHighestQuality`：ratio=0 → quality_rank=1
- `TestSelectModel_ratio072_returnsQwen`：ratio=0.72，链中有threshold=[0.0,0.50,0.70,0.85,0.95]→返回quality_rank=3
- `TestSelectModel_ratioAtStop_returnsFalse`：ratio=1.0 → ok=false
- `TestSelectModel_emptyChain_returnsFalse`：无enabled模型 → ok=false
- `TestSelectModel_allDisabled_returnsFalse`：全disabled → ok=false

---

## Scenario 3：费率正确计算 cost_units，不同模型费率不同

**Tests**: US3（独立费率）, SC-002, FR-010

### 单元测试

```bash
go test ./tests/unit/... -run TestGateway_v2 -v
```

**Expected**:
- `TestGatewayV2_CostCalculation_HighRate`：gpt-4.1，input=1000, output=500 → cost_units=360
- `TestGatewayV2_CostCalculation_LowRate`：GLM-5.1-FP8 相同 token → cost_units=12
- 两次调用的 cost_units 比值约为 28:1

### 集成验证（需真实 API）

```bash
DATABASE_URL=... REDIS_URL=... HAIHUB_API_KEY=sk-xxx \
  go run ./cmd/review -repo wangshu94/openclaw -pr 1 -mode report_only
```

然后查询 `llm_call` 表：

```bash
docker exec codereview_agent-postgres-1 psql -U reviewer -d codereview -c \
  "SELECT model, input_tokens, output_tokens, cost_units FROM llm_call ORDER BY created_at DESC LIMIT 5;"
```

**Expected**: `cost_units` 与 `model` 对应，费率符合 models.yaml 中配置的值。

---

## Scenario 4：Prompt 压缩在小窗口模型上生效

**Tests**: US4（动态压缩）, SC-004, FR-008

### 单元测试

```bash
go test ./tests/unit/... -run TestContextBuilder_Compress -v
```

**Expected**:
- `TestContextBuilder_NoCompression_8192Window`：prompt 短于 safe_limit → 原样返回
- `TestContextBuilder_CompressRawOutput_4096Window`：超限时先删rawOutput，只保留 summary
- `TestContextBuilder_CompressDiff_4096Window`：删完 rawOutput 仍超限时截断 diff
- 最终 `len(system+user)/4 <= 4096 * 0.70 = 2867`

---

## Scenario 5：budget_limit硬约束在多模型场景下有效

**Tests**: US2（超支防护）, SC-006, FR-007

### 配置极低预算

```bash
DEFAULT_BUDGET_LIMIT=500\# 极小预算
  DATABASE_URL=... REDIS_URL=... HAIHUB_API_KEY=sk-xxx \
  go run ./cmd/review -repo wangshu94/openclaw -pr 1 -mode report_only
```

### 验证

```bash
docker exec codereview_agent-postgres-1 psql -U reviewer -d codereview -c \
  "SELECT budget_used, budget_limit, status FROM review_task ORDER BY created_at DESC LIMIT 1;"

docker exec codereview_agent-postgres-1 psql -U reviewer -d codereview -c \
  "SELECT model, cost_units, shard_id FROM llm_call ORDER BY created_at DESC LIMIT 10;"

docker exec codereview_agent-postgres-1 psql -U reviewer -d codereview -c \
  "SELECT llm_status, COUNT(*) FROM review_shard GROUP BY llm_status;"
```

**Expected**:
- `budget_used <=500 * 1.10 = 550`（10% 容忍度）
- 部分 shard 的 `llm_status = "budget_exceeded"`
- 任务最终 `status = "completed"`（确定性工具结果仍输出）

---

## Scenario 6：新增供应商零代码变更

**Tests**: US1（零代码扩展）, SC-003

### 步骤

1. 在 `internal/config/models.yaml` 中新增供应商条目
2. **不修改任何 .go 文件**
3.重启 worker
4. 触发一次 PR 审查

```bash
# 新增供应商后重启 worker
NEW_PROVIDER_API_KEY=sk-newkey go run ./cmd/worker
```

### 验证

```bash
docker exec codereview_agent-postgres-1 psql -U reviewer -d codereview -c \
  "SELECT DISTINCT model FROM llm_call ORDER BY model;"
```

**Expected**: 新模型名出现在 `llm_call.model` 字段中，且无任何 Go 源文件被修改。

---

## 参考文档

- 配置 schema：[contracts/models-yaml.md](../contracts/models-yaml.md)
- API 接口：[contracts/select-model.md](../contracts/select-model.md)
- 数据模型：[data-model.md](../data-model.md)
- 设计文档：[docs/multi-provider-llm-gateway.md](../../../docs/multi-provider-llm-gateway.md)

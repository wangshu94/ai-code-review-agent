# AI Code Review Agent

> 一个面向 GitHub / GitLab PR（MR）的自动化代码审查 Agent。它以**确定性静态分析**（类型检查、Lint、密钥扫描）为基础，必要时再调用 **LLM** 做深度审查，把高置信度的发现直接以行内评论回评到 PR，并生成一份可追溯到每条证据的全链路 Markdown 报告。

- 🔗 项目地址：<https://github.com/wangshu94/ai-code-review-agent>（获取最新更新、提交 Issue 或 PR）

---

## 目录

- [1. 项目简介](#1-项目简介)
- [2. 核心特性](#2-核心特性)
- [3. 整体架构](#3-整体架构)
- [4. 目录结构](#4-目录结构)
- [5. 快速开始](#5-快速开始)
- [6. 配置说明](#6-配置说明)
- [7. 审查工作流程](#7-审查工作流程)
- [8. 置信度分级与评论模式](#8-置信度分级与评论模式)
- [9. 预算分层与自动降级](#9-预算分层与自动降级)
- [10. 安全设计](#10-安全设计)
- [11. 数据模型](#11-数据模型)
- [12. API 接口](#12-api-接口)
- [13. 可观测性](#13-可观测性)
- [14. 测试](#14-测试)
- [15. 扩展指南](#15-扩展指南)
- [16. 技术栈](#16-技术栈)
- [17. 设计原则与非目标](#17-设计原则与非目标)

---

## 1. 项目简介

人工代码评审存在响应慢、标准不统一、大改动 PR 审查效率低、缺乏可追溯链路等问题。本项目的目标是把 AI 审查做成一个**可落地、可恢复、可控成本、可追溯、可分级、够安全、可扩展**的工程系统，而非单纯"让模型会写评论"。

单 PR（MR）的审查以"确定性优先、LLM 补充"为原则：

1. 能通过 `tsc` / `eslint` / `golangci-lint` / `semgrep` / 密钥扫描等规则直接判定的问题，**不依赖 LLM**；
2. 规则难以覆盖的逻辑缺陷、可维护性、边界条件等问题，再由 LLM 做补充审查；
3. 所有发给 LLM 的 diff 都会先做**密钥脱敏**，敏感信息绝不上传。

---

## 2. 核心特性

- **双平台接入**：同时支持 GitHub PR 与 GitLab MR 的 Webhook 接入与事件归一化。
- **确定性 + LLM 审查**：静态工具（typecheck / lint / secret scan / semgrep）先跑，LLM 作为补充路径。
- **密钥脱敏**：在任意 LLM 调用前，对 diff 中的 API Key、Token、私钥、连接串、长随机串等进行正则识别并替换为 `[REDACTED_SECRET]`。
- **置信度分级评论**：`[高置信度]`（high）带可验证证据，默认直接回评到 PR；`[仅供参考]`（reference）仅写入报告，避免噪声。
- **预算可控 + 分层降级**：以内部统一的 `cost_units` 计量成本，按预算消耗梯度执行"压缩上下文 → 切换轻量模型 → 停止 LLM"三级降级。
- **断点续跑 / 崩溃恢复**：以 shard（文件级 diff 分片）为最小粒度落 checkpoint；Worker 重启后自动扫描 `processing` 任务并从最近分片继续，幂等键去重保证不重复回评。
- **全链路 trace 可观测**：每条评论都关联 `trace_id`，可追溯原始 diff 快照、工具原始输出、LLM prompt / response、token 消耗与发布状态，产物归档到对象存储。
- **声明式工具注册**：在 `internal/config/tools.yaml` 中增删工具（命令、超时、沙箱、可用性条件）无需改 Go 代码。
- **Agentic 工具选择**：默认开启 `AGENTIC_TOOLS`，由 LLM 通过 function calling 从工具目录中按需挑选每个 shard 该跑哪些工具，而非无脑全跑（可通过配置回退到"按可用性计划全部运行"的基线）。
- **多模型 / 多供应商网关**：通过 `models.yaml` 定义 provider 与模型链，支持跨供应商、按预算阈值自动切换主模型 / 轻量模型。
- **OpenTelemetry 分布式追踪 + Prometheus 指标 + 结构化 JSON 日志**。

---

## 3. 整体架构

```
Webhook ──▶ API Service ──▶ Redis Queue ──▶ Review Worker
                ├── 事件归一化 (GitHub / GitLab → ReviewTask)
                ├── Diff 预处理器 (密钥脱敏、shard 拆分、超大 patch 截断)
                ├── Sandbox Runner (tsc / eslint / golangci-lint / semgrep / secret-scan)
                ├── LLM Gateway (OpenAI 兼容、多模型、预算感知)
                ├── 置信度评分器 (rules.yaml → high / reference)
                ├── Trace Writer (MinIO / S3)
                └── 平台发布器 (GitHub 行内评论 / GitLab 讨论)
```

**基础设施依赖**：PostgreSQL 16（任务 / shard / 评论 / trace 记录）· Redis 7（任务队列 / checkpoint 热数据 / 幂等键）· MinIO / S3（trace 产物：diff 快照、prompt、response、报告）。

**进程模型**：第一版只包含两个核心进程——`api`（接收 Webhook、提供查询接口）与 `worker`（消费审查任务、编排全流程）。两者解耦，避免 Webhook 超时并便于独立扩缩容。

---

## 4. 目录结构

```
.
├── cmd/
│   ├── api/          # API 服务：Webhook 接收 + 任务/报告查询接口
│   ├── worker/       # 审查 Worker：消费队列、编排确定性 + LLM 审查
│   ├── review/       # 一次性 CLI：直接对指定 PR 跑完整流水线（绕过 Webhook）
│   └── migrate/      # 数据库迁移
├── internal/
│   ├── adapter/      # 平台适配：github / gitlab Webhook、Client、事件归一化
│   ├── config/       # 配置加载：环境变量 + tools.yaml / rules.yaml / models.yaml
│   ├── engine/       # 审查引擎：preprocessor(脱敏/分片) · scorer(置信度) · context(上下文) · runner
│   ├── llmgateway/   # LLM 网关：单供应商 + 多供应商注册表两种实现
│   ├── logger/       # 结构化日志 (slog，带 task/shard/trace_id 字段)
│   ├── orchestrator/ # 编排层：worker · checkpoint · budget · idempotency · agentic · report · metrics
│   ├── sandbox/      # 工具沙箱执行器（白名单命令、限时、统一 ToolResult）
│   ├── store/        # 存储：db(Postgres) · cache(Redis) · object(MinIO/S3)
│   ├── telemetry/    # OpenTelemetry 初始化
│   └── trace/        # trace 写入 / 读取（对象存储目录结构）
├── migrations/       # SQL 建表脚本
├── docs/             # 设计深挖文档（含多供应商 LLM 网关说明）
├── tests/            # unit / contract / integration 测试
├── Makefile
├── docker-compose.yml
└── .env.example
```

---

## 5. 快速开始

### 5.1 启动基础设施

```bash
docker compose up -d          # PostgreSQL + Redis + MinIO
# 或：make docker-up
```

### 5.2 配置环境变量

```bash
cp .env.example .env
# 至少填写：DATABASE_URL、REDIS_URL、LLM_API_KEY（或配置 models.yaml）、GITHUB_TOKEN
```

### 5.3 执行数据库迁移

```bash
DATABASE_URL="postgres://reviewer:reviewer@localhost:5432/codereview" \
  go run ./cmd/migrate

# 或：make migrate
```

### 5.4 启动 API 与 Worker

```bash
# 终端 1 —— API 服务（Webhook 接收 / 查询）
go run ./cmd/api

# 终端 2 —— 审查 Worker
go run ./cmd/worker
```

### 5.5 直接审查某个 PR（CLI，无需 Webhook）

```bash
DATABASE_URL=... REDIS_URL=... GITHUB_TOKEN=... LLM_API_KEY=... \
  LLM_API_BASE_URL=https://api.openai.com/v1 LLM_PRIMARY_MODEL=gpt-4.1 \
  go run ./cmd/review -repo owner/repo -pr 1 -mode report_only
```

- `-platform`：默认 `github`（可选 `gitlab`）
- `-mode`：`high_inline`（高置信度回评）或 `report_only`（仅报告，适合试用）
- 报告会从对象存储拉取并打印到终端；若未命中则回退从数据库打印评论列表。

### 5.6 配置 Webhook

- **GitHub**：在仓库 Settings → Webhooks 添加 `POST <你的域名>/webhooks/github`，Secret 与 `GITHUB_WEBHOOK_SECRET` 保持一致，订阅 `pull_request` 事件。
- **GitLab**：添加 `POST <你的域名>/webhooks/gitlab`，Secret Token 与 `GITLAB_WEBHOOK_TOKEN` 保持一致，订阅 MR 事件。

> 注：当前 API 中 GitHub 默认 `trigger_mode=high_inline`（高置信度回评），GitLab 默认 `report_only`（仅出报告，行级回评在后续阶段补齐）。

---

## 6. 配置说明

### 6.1 环境变量

| 变量 | 默认值 | 说明 |
|------|--------|------|
| `DATABASE_URL` | **必填** | PostgreSQL DSN |
| `REDIS_URL` | **必填** | Redis URL |
| `LLM_API_KEY` | 必填* | LLM API Key（OpenAI 兼容）。配置了 `MODELS_CONFIG_PATH` 且文件存在时非必填 |
| `LLM_API_BASE_URL` | `https://api.openai.com/v1` | LLM 端点 |
| `LLM_PRIMARY_MODEL` | `gpt-4.1` | 主模型（单供应商模式） |
| `LLM_LIGHTWEIGHT_MODEL` | `gpt-4.1-mini` | 超预算降级用的轻量模型 |
| `GITHUB_TOKEN` | — | GitHub PAT（读 PR diff + 写评论） |
| `GITHUB_WEBHOOK_SECRET` | — | Webhook HMAC 密钥 |
| `GITLAB_TOKEN` | — | GitLab PAT |
| `GITLAB_WEBHOOK_TOKEN` | — | GitLab Webhook Token |
| `DEFAULT_BUDGET_LIMIT` | `10000` | 单 PR 的 `cost_units` 预算上限（10000 ≈ 10 元，按默认费率） |
| `BUDGET_COMPRESS_THRESHOLD` | `0.60` | 开始压缩上下文的预算比例 |
| `BUDGET_DEGRADE_THRESHOLD` | `0.80` | 开始切换轻量模型的比例 |
| `BUDGET_STOP_THRESHOLD` | `1.00` | 停止 LLM 的比例 |
| `WORKER_CONCURRENCY` | `5` | Worker 并发数 |
| `DEV_SHARD_DELAY_SECONDS` | `0` | 分片间人工延迟（用于断点恢复测试） |
| `TOOLS_CONFIG_PATH` | `internal/config/tools.yaml` | 工具注册表路径 |
| `RULES_CONFIG_PATH` | `internal/config/rules.yaml` | 置信度规则路径 |
| `MODELS_CONFIG_PATH` | `internal/config/models.yaml` | 多供应商模型链路径 |
| `AGENTIC_TOOLS` | `true` | 是否启用 LLM function calling 按需选工具 |
| `AGENTIC_MAX_ITERATIONS` | `4` | 每个 shard 的 LLM 工具调用轮次上限 |
| `S3_ENDPOINT` | `http://localhost:9000` | MinIO / S3 端点 |
| `S3_ACCESS_KEY` / `S3_SECRET_KEY` | `minioadmin` | 对象存储凭证 |
| `S3_BUCKET` | `codereview-traces` | trace 存储桶 |
| `S3_REGION` | `us-east-1` | 区域 |
| `API_PORT` | `8080` | API 服务端口 |
| `OTEL_EXPORTER` | `noop` | 追踪导出器：`otlp` / `stdout` / `noop` |
| `LOG_LEVEL` | `info` | 日志级别：`debug` / `info` / `warn` / `error` |

### 6.2 工具注册表（`internal/config/tools.yaml`）

新增工具只需在 YAML 中追加一项，主流程无需改动。关键字段说明：

- `command` / `args`：要执行的命令。
- `timeout_seconds`：超时上限。
- `sandbox`：是否容器内执行（`false` 时直接在本机以隔离子进程运行，限制只读工作目录与命令白名单）。
- `default_target`：工具运行目标，`workspace`（仓库根）/ `patch_file`（仅 diff）/ `none`。
- `availability`：基于"信号"的可用性计划，决定该工具在当前 PR 上下文是否激活——`languages`、`config_file`（如 `tsconfig.json` / `go.mod` / `package.json`）、`requires_checkout`、`env`、以及 `always` / `any_of` / `all_of` 组合。
- `parameters`：JSON Schema，描述 LLM 通过 function calling 可传入的参数（未知键会被拒绝）。
- `allowed_extra_args`：LLM 可附加的命令行白名单。

内置工具示例：

```yaml
tools:
  - name: typecheck          # tsc --noEmit，需仓库含 tsconfig.json 且已 checkout
  - name: eslint             # ESLint，需含 package.json
  - name: golangci-lint      # Go Lint，需含 go.mod
  - name: semgrep            # 作用在 diff 上，无需 checkout，始终可用
  - name: secret_scan        # 作用在 diff 上，始终可用
```

### 6.3 置信度规则（`internal/config/rules.yaml`）

将工具输出映射为置信度等级与评论模板：

```yaml
rules:
  - id: ts-type-error
    when: { tool: typecheck, status: failed, severity: error }
    output: { confidence: high, template: "TypeScript type error: {message}" }
  - id: eslint-warning
    when: { tool: eslint, severity: warning }
    output: { confidence: reference, template: "ESLint warning ({rule}): {message}" }
```

`when` 支持 `tool` / `status` / `severity` / `contains` 条件；`template` 支持 `{message}` `{rule}` `{filePath}` `{line}` 占位符（缺失时自动移除，不会残留原始占位符）。命中 `high` 的评论会携带 evidence（工具名、规则、原始输出摘要）写入数据库。

### 6.4 多模型链（`internal/config/models.yaml`）

```yaml
providers:
  - id: primary
    base_url: "${LLM_API_BASE_URL}"
    api_key:  "${LLM_API_KEY}"
model_chain:
  - id: primary-model
    provider: primary
    model: "${LLM_PRIMARY_MODEL}"
    quality_rank: 1
    budget_threshold: 0.0      # 预算 0%~ 时使用
    input_rate: 5              # 每 1k token 的 cost_units（输入）
    output_rate: 15
    max_context_tokens: 8192
  - id: lightweight-model
    provider: primary
    model: "${LLM_LIGHTWEIGHT_MODEL}"
    quality_rank: 2
    budget_threshold: 0.80     # 预算超 80% 时切换到此模型
    input_rate: 2
    output_rate: 6
    max_context_tokens: 4096
budget:
  default_limit: 10000
  stop_threshold: 1.00
```

`cost_units` 是内部统一成本单位，费率以接入模型的报价为准，在此文件中配置即可，无需改动代码。

---

## 7. 审查工作流程

### 7.1 主流程

```
1. 接收 PR/MR 的 Webhook 事件（或 CLI 直接创建任务）
2. 适配器拉取 PR 元信息与 diff，归一化为 ReviewTask 并入库、入队
3. Worker 消费任务，拉取 diff
4. Diff 预处理器：密钥脱敏、按文件拆分为 shard、超大 patch 截断
5. 对每个 shard：先执行可用性命中的确定性工具（沙箱内）
6. 评分器按 rules.yaml 将工具结果转为 high / reference 评论
7. 若规则未完全覆盖且预算允许，调用 LLM 做补充审查（Agentic 选工具）
8. LLM 输出再经评分器分级
9. 为每条评论生成 trace_id，相关产物写入对象存储
10. 按 trigger_mode 回评 PR/MR 或仅生成 Markdown 报告
11. 持久化 checkpoint 与最终任务状态
```

### 7.2 断点恢复

- Worker 启动时调用 `RecoverProcessingTasks`，扫描 `status=processing` 的任务。
- 以 shard 为最小粒度，从 `checkpoint_shard`（最近的已完成分片）继续。
- 已完成的 `tool_run` / `llm_call` 会跳过；发布前用 `dedupe_key` 去重，避免重复回评。

---

## 8. 置信度分级与评论模式

每条评论经 `Scorer` 打标为两级：

| 等级 | 前缀 | 来源 | 默认行为 |
|------|------|------|----------|
| `high`（高置信度） | `[高置信度]` | 规则命中 / typecheck / lint 直接失败，有明确证据链 | 绑定 `evidence`，默认直接回评 |
| `reference`（仅供参考） | `[仅供参考]` | LLM 逻辑推断，无法完全验证 | 仅写入 Markdown 报告 |

**评论模式（trigger_mode）**：

| 模式 | 行为 |
|------|------|
| `high_inline` | 仅 `high` 行内回评，`reference` 留在报告（**生产默认**） |
| `report_only` | 所有评论仅出报告，不回评（适合灰度 / 试用） |
| `all_inline` | 所有评论都行内回评（不建议默认开启） |

评论体统一结构（示例）：

```md
[高置信度] 这里可能存在未处理的空值分支。

证据：
- typecheck 报告该变量可能为 undefined
- 规则：no-unchecked-access

建议：在访问前添加空值判断。

trace_id: trace-123
```

---

## 9. 预算分层与自动降级

系统将 LLM 视为高成本资源，以 `cost_units` 统一计量并设单 PR 上限。Worker 在每次调用前估算 `estimate_cost(next_step) + budget_used <= budget_limit`，按梯度执行降级：

| 预算消耗 | 行为 |
|----------|------|
| 0% ~ 60% | 正常：完整上下文 + 主模型 |
| 60% ~ 80% | 压缩：上下文截断至约 60% |
| 80% ~ 100% | 降级：切换轻量模型、缩短上下文 |
| > 100% | 停止：不再调用 LLM，仅保留确定性审查结果 |

---

## 10. 安全设计

- **密钥防泄露**：在任意 LLM 调用前，对 diff 执行正则脱敏，覆盖 API Key 前缀（`sk-` / `ghp_` / `glpat_` / `AKIA` / `AIza` / `xox*` / `eyJ`）、私钥头尾、Authorization/Bearer/Token 头、带凭证的连接串、32+ 位的 base64 长随机串。命中后替换为 `[REDACTED_SECRET]` 再入模。
- **禁止任意代码执行**：工具来自 `tools.yaml` 白名单；默认只读挂载仓库工作区、禁网、限时；不执行用户自定义 shell 或任意脚本。
- **权限最小化**：平台 Token 仅授予读 PR/MR、读 diff、写评论；禁止 push / merge / close。
- **最小检出**：优先通过平台 API 获取 patch 而非 checkout 完整工作区；仅在工具确需读取文件时才创建只读临时副本。

---

## 11. 数据模型

核心表（`migrations/001_create_tables.sql`）：

- **review_task**：任务主表（platform / repo / pr_number / base_sha / head_sha / status / trigger_mode / budget_limit / budget_used / checkpoint_shard / error_message）。
- **review_shard**：文件级分片（shard_index / file_path / patch_hash / status / tool_status / llm_status）。
- **tool_run**：单次工具执行记录（tool_name / status / exit_code / raw_output_ref / summary）。
- **llm_call**：LLM 调用记录（model / prompt_ref / response_ref / input_tokens / output_tokens / cost_units / status）。
- **review_comment**：评论记录（file_path / line_no / body / confidence / evidence_json / source / trace_id / publish_status / dedupe_key，并设 `dedupe_key` 唯一约束防重）。

所有引用型产物（prompt / response / diff 快照 / 报告）只存对象存储的引用路径，数据库保持轻量。

---

## 12. API 接口

| 方法 & 路径 | 说明 |
|-------------|------|
| `POST /webhooks/github` | GitHub PR Webhook 接收 |
| `POST /webhooks/gitlab` | GitLab MR Webhook 接收 |
| `GET /api/tasks/{id}` | 任务状态 + 预算 + shard 进度 + 评论计数 |
| `GET /api/tasks/{id}/report` | Markdown 报告；`?format=json` 返回结构化评论 |
| `GET /health` | 健康检查 |

示例（`GET /api/tasks/{id}` 返回字段）：

```json
{
  "status": "completed",
  "triggerMode": "high_inline",
  "budgetLimit": 10000,
  "budgetUsed": 4230,
  "shardsTotal": 12,
  "shardsCompleted": 12,
  "commentsHigh": 5,
  "commentsReference": 9
}
```

---

## 13. 可观测性

- **Trace**：每条评论关联 `trace_id`，对象存储中按 `traces/{task_id}/` 组织（`task.json` / `shards/` / `tools/` / `llm/` / `comments/` / `report.md`），可按任务或评论完整回放。
- **Metrics**：通过 Prometheus（`/metrics`）暴露每任务耗时、token 消耗、高低置信度占比、模型调用成功率、工具失败率、断点恢复次数、重复评论拦截次数等。
- **Logs**：基于 `slog` 的结构化 JSON 日志，自动携带 `task_id` / `shard_id` / `trace_id` / `component` 字段。
- **Tracing**：OpenTelemetry 分布式追踪，导出器由 `OTEL_EXPORTER` 配置（`otlp` / `stdout` / `noop`）。

---

## 14. 测试

```bash
make build      # 构建 api + worker 二进制到 bin/
make test       # 运行全部测试（需先启动 DB + Redis）
make lint       # golangci-lint
make docker-up  # 启动 PostgreSQL + Redis + MinIO
make docker-down
```

按层级组织：

- `tests/unit/`：纯单元 / 契约测试，无需基础设施（上下文压缩、预处理器、评分器、工具注册表、LLM 网关 / 多供应商注册表、编排器、GitLab OTel 等）。
- `tests/contract/`：Webhook payload 解析、LLM function calling 契约测试。
- `tests/integration/`：需真实 DB + Redis 的端到端 Webhook 测试。

```bash
# 仅跑不需要基础设施的测试
go test ./tests/unit/... ./tests/contract/...

# 集成测试（需先 make docker-up）
DATABASE_URL=... REDIS_URL=... go test ./tests/integration/...
```

---

## 15. 扩展指南

### 15.1 新增一个静态工具

编辑 `internal/config/tools.yaml` 追加：

```yaml
- name: mytool
  command: "mytool"
  args: ["scan", "--json"]
  timeout_seconds: 120
  sandbox: false
  output_format: "json"
  default_target: patch_file
  availability: { always: true }
```

主流程无需改动；若希望它的结果自动转为高置信度评论，在 `rules.yaml` 增加一个 `when: { tool: mytool }` 的规则即可。

### 15.2 新增一条置信度规则

在 `rules.yaml` 增加 `id` / `when` / `output`，参考第 6.3 节。支持 `severity`、`status`、`contains` 等条件。

### 15.3 接入新的 LLM 供应商 / 模型

在 `models.yaml` 增加 `providers` 与 `model_chain` 项，配置 `base_url`、`api_key`（可引用环境变量）、`input_rate` / `output_rate` 与 `budget_threshold`。Worker 会自动按预算阈值在模型链间切换。

### 15.4 关闭 Agentic 选工具（回退基线）

将 `AGENTIC_TOOLS=false`，Worker 会按 `availability` 计划对命中的工具统一执行，而非由 LLM 逐 shard 决策。

---

## 16. 技术栈

- **Go 1.22+**：API 服务 + 审查 Worker（单二进制、并发稳定）。
- **PostgreSQL 16**：任务、分片、评论、trace 记录。
- **Redis 7**：任务队列、checkpoint 热数据、幂等键。
- **MinIO / S3**：trace 产物（diff 快照、prompt、response、报告）。
- **Docker**（可选）：工具沙箱执行（网络隔离、只读挂载、资源限额）。
- **OpenTelemetry**：分布式追踪。
- **Prometheus + Grafana**（可选）：指标看板。
- **go-chi**：API 路由。

---

## 17. 设计原则与非目标

### 设计原则

1. **确定性优先**：能由规则 / lint / typecheck / AST 直接判定的问题不依赖 LLM。
2. **成本可控**：LLM 是高成本资源，必须有预算守卫、上下文压缩、模型降级。
3. **可恢复**：任何阶段中断都能从断点继续，而非整单重跑。
4. **可审计**：每条评论可回放、可追踪、可解释。
5. **安全隔离**：审查默认只读、沙箱化、脱敏化。

### 当前版本非目标（不在范围内）

- 自动修改用户代码并提交 commit；
- 自动 merge / close PR；
- 作为通用代码生成 Agent 替代开发流程；
- 在仓库内执行任意自定义脚本；
- Web UI / 可视化 Dashboard（规划在后续阶段）。

---

更多设计细节见 [`ai_code_review_agent_design.md`](./ai_code_review_agent_design.md) 与 [`docs/`](./docs/) 下的深挖文档（含多供应商 LLM 网关设计）。

---

🔗 **项目地址**：<https://github.com/wangshu94/ai-code-review-agent> —— 欢迎 Star、提交 Issue 与 Pull Request，获取最新更新与参与贡献。

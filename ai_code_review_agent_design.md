# AI Code Review Agent 设计文档

## 1. 背景

当前代码评审主要依赖人工，存在以下问题：

- 评审成本高，响应慢
- 标准不统一，容易漏检
- 对大改动 PR / MR 的审查效率低
- 缺少可追溯的 AI 审查链路
- 安全边界不清晰，容易把敏感信息暴露给模型

因此需要设计一套 **AI Code Review Agent**，对 GitHub / GitLab 的 PR(MR) 进行自动审查，在保证安全、可控、可恢复的前提下输出高质量 review 评论。

## 2. 目标

### 2.1 输入

- 一个 GitHub / GitLab MR(PR) 链接

### 2.2 输出

- 产出 review 评论，支持两种形式：
  - 直接回评到 PR / MR
  - 生成 Markdown 报告

### 2.3 核心目标

系统必须满足以下能力：

1. **可恢复**
   - 断网、重启后能够继续执行
   - 支持 checkpoint / 断点续跑

2. **预算可控**
   - 支持设置单 MR 的 token / 成本预算
   - 超预算时自动降级模型或截断上下文

3. **可观测**
   - 每条评论必须关联 trace
   - trace 中可追溯 diff、prompt、工具调用、模型回复

4. **置信度分级**
   - 评论区分：
     - 高置信度，可直接采纳
     - 仅供参考
   - 高置信度需具备可验证证据

5. **安全**
   - 不将 secret 上传给 LLM
   - 不在用户仓库中执行任意代码

6. **可扩展**
   - 新增工具（如 typecheck、lint、semgrep）时支持声明式注册
   - 不修改主流程代码

## 3. 非目标

当前版本不包含以下能力：

- 自动修改用户代码并直接提交 commit
- 自动 merge / close PR
- 作为通用代码生成 Agent 替代开发流程
- 支持任意仓库内执行自定义脚本

## 4. 设计原则

### 4.1 确定性优先

能通过静态规则、lint、typecheck、AST 分析直接得到的问题，不依赖 LLM。

### 4.2 成本可控

把 LLM 当成高成本资源，必须有预算守卫、上下文压缩、模型降级策略。

### 4.3 可恢复

任何阶段中断后都能从断点继续，而不是整单重跑。

### 4.4 可审计

每条评论都必须可回放、可追踪、可解释。

### 4.5 安全隔离

审查过程默认只读、沙箱化、脱敏化。

## 5. 总体架构

```text
+----------------------------+
|   接入层 Adapter            |
| GitHub/GitLab Webhook/API  |
+----------------------------+
|   编排层 Orchestrator       |
| Queue / Checkpoint / Budget|
+----------------------------+
|   审查引擎 Engine           |
| Deterministic + LLM Review |
+----------------------------+
|   工具层 Tools              |
| Typecheck/Lint/AST/Semgrep |
+----------------------------+
|   基础设施 Infra            |
| DB / Cache / ObjectStore   |
| Trace / Metrics / Logs     |
+----------------------------+
```

## 6. 模块设计

## 6.1 接入层 Adapter

职责：统一对接 GitHub / GitLab。

### 子模块

- **Webhook Handler**
  - 接收 PR / MR 创建、更新、reopen 事件
- **Platform Client**
  - 拉取 PR 元数据
  - 获取 diff / changed files / comments
  - 回写评论或上传报告
- **Event Normalizer**
  - 将不同平台事件转换为统一内部对象 `ReviewTask`

### 输出对象示例

```json
{
  "platform": "github",
  "repo": "org/repo",
  "prNumber": 123,
  "baseSha": "xxx",
  "headSha": "yyy",
  "diffUrl": "...",
  "mode": "comment"
}
```

## 6.2 编排层 Orchestrator

职责：负责任务生命周期管理、预算控制、断点续跑。

### 子模块

#### 1) Task Queue
- 接收 `ReviewTask`
- 控制并发
- 支持重试与优先级调度

#### 2) Checkpoint Manager
- 保存当前任务处理进度
- 最小粒度建议为 **shard 级别**
- 中断后从最近 checkpoint 继续

#### 3) Budget Guard
- 管理单任务预算
- 支持以下策略：
  - 预算内：完整审查
  - 接近预算：压缩上下文
  - 超预算：模型降级
  - 仍超预算：终止深度分析，仅保留确定性检查结果

#### 4) Idempotency Manager
- 防止重复回评
- 相同评论通过幂等键去重

### 预算状态示例

- 0%~60%：正常运行
- 60%~80%：开启异步压缩
- 80%~100%：切换轻量模型 / 缩短上下文
- >100%：停止 LLM，仅输出规则结果

## 6.3 审查引擎 Engine

职责：执行实际审查。

分成两条路径：

### 6.3.1 Fast Path：确定性审查

优先执行低成本、高确定性的检查：

- lint
- typecheck
- AST 静态规则
- 安全扫描（如 secret、危险 API、硬编码凭证）
- 变更模式检测（如空指针风险、未处理异常、未 await promise）

**输出特点：**
- 高确定性
- 高置信度
- 可直接绑定规则证据

### 6.3.2 Slow Path：LLM 审查

用于处理规则难以覆盖的问题：

- 业务逻辑异常
- 可维护性问题
- 潜在边界条件
- 跨文件影响分析
- 注释 / 命名 / 设计合理性建议

### 子模块

#### 1) Diff Preprocessor
- 过滤非代码文件
- 拆分 diff 为 shard / chunk
- 对敏感内容脱敏
- 限制超大文件上下文规模

#### 2) Context Builder
组装审查上下文：

- PR 元信息
- 文件 patch
- 相关上下文代码
- 已执行工具结果
- 审查模板 / 策略

#### 3) Prompt Runner
- 调用指定模型
- 记录 prompt / response / token usage
- 支持重试、超时、fallback

#### 4) Confidence Scorer
根据证据来源对评论打标：

- **High**
  - 来自规则命中
  - 来自测试 / typecheck / lint 直接失败
  - 有明确证据链
- **Reference**
  - 基于 LLM 逻辑推断
  - 无法完全验证
  - 仅作为建议

## 6.4 工具层 Tools

职责：以声明式方式扩展审查能力。

### 核心要求

- 工具通过配置注册
- 工具在沙箱中运行
- 工具输出统一结构
- 主流程不感知具体工具实现

### 工具注册示例

```yaml
version: "1.0"
tools:
  - name: typecheck
    command: "tsc"
    args: ["--noEmit"]
    timeout_seconds: 60
    sandbox: true
    output_format: "text"

  - name: eslint
    command: "eslint"
    args: ["."]
    timeout_seconds: 60
    sandbox: true
    output_format: "json"
```

### 标准输出结构

```json
{
  "tool": "typecheck",
  "status": "failed",
  "summary": "2 type errors found",
  "artifacts": [],
  "raw": "src/a.ts:12:5 error TS2322 ..."
}
```

### 建议内置工具

- typecheck
- lint
- AST parser
- semgrep
- dependency diff analyzer
- test impact analyzer

## 6.5 基础设施层 Infra

### 1) Metadata DB
保存：

- ReviewTask
- Checkpoint
- CommentRecord
- ToolRunRecord
- BudgetUsage

### 2) Object Storage
保存：

- 原始 diff 快照
- prompt / response 归档
- markdown 报告
- trace artifacts

### 3) Cache
缓存：

- PR diff
- 仓库元信息
- 工具分析结果
- 相关代码片段

### 4) Observability
记录：

- trace
- metrics
- structured logs

## 7. 核心流程

## 7.1 主流程

```text
1. 接收 PR/MR 链接或 webhook 事件
2. 创建 ReviewTask
3. 拉取元信息与 diff
4. 做安全扫描与脱敏
5. 将 diff 按文件/块拆分为 shards
6. 对每个 shard 先执行确定性工具
7. 根据预算与策略决定是否进入 LLM 审查
8. 汇总评论并打置信度标签
9. 为每条评论生成 trace_id
10. 回写 PR/MR 或输出 markdown 报告
11. 持久化 checkpoint 与最终状态
```

## 7.2 断点恢复流程

```text
1. 服务重启或任务失败
2. 扫描 status=processing 的任务
3. 读取 checkpoint
4. 从 last_processed_shard 继续
5. 跳过已经完成的工具调用与已发布评论
6. 完成收尾与聚合
```

## 8. 数据模型

## 8.1 ReviewTask

```json
{
  "id": "uuid",
  "platform": "github",
  "repo": "org/repo",
  "prNumber": 123,
  "status": "processing",
  "budgetLimit": 100000,
  "budgetUsed": 42300,
  "checkpoint": {
    "lastShard": 7
  },
  "createdAt": "2026-08-05T10:00:00Z"
}
```

## 8.2 CommentRecord

```json
{
  "id": "uuid",
  "taskId": "uuid",
  "filePath": "src/service/a.ts",
  "line": 42,
  "content": "Possible null dereference here.",
  "confidence": "high",
  "evidence": {
    "tool": "eslint",
    "rule": "no-unsafe-optional-chaining"
  },
  "traceId": "trace-xxx"
}
```

## 8.3 TraceRecord

```json
{
  "traceId": "trace-xxx",
  "taskId": "uuid",
  "shardId": "file-3",
  "tools": ["typecheck", "ast_parser"],
  "diffSnapshotRef": "s3://...",
  "promptRef": "s3://...",
  "responseRef": "s3://..."
}
```

## 9. 评论输出规范

每条评论建议统一结构：

### 9.1 高置信度评论

- 标题：问题类型
- 描述：问题说明
- 证据：规则 / 测试 / 工具输出
- 建议：修复建议
- 置信度：高
- trace_id

示例：

```md
[高置信度] 这里可能存在未处理的空值分支。

证据：
- typecheck 报告该变量可能为 undefined
- 规则：no-unchecked-access

建议：
在访问前添加空值判断。

trace_id: trace-123
```

### 9.2 参考性评论

```md
[仅供参考] 此处分支逻辑可能遗漏异常场景，建议确认当 input 为空数组时的处理是否符合预期。

trace_id: trace-456
```

## 10. 安全设计

## 10.1 Secret 防泄露

在任何 LLM 调用前执行敏感信息过滤：

- API Key
- Token
- 密码
- 私钥片段
- 云厂商凭证
- Cookie / Session

策略：

- 命中后脱敏再入模
- 高风险内容直接阻断任务或降级为纯规则审查

## 10.2 禁止任意代码执行

- 不在用户仓库直接执行任意 shell
- 工具仅允许来自白名单注册
- 所有工具在受限沙箱中执行
- 禁止网络访问
- 禁止写回仓库工作区

## 10.3 权限最小化

平台侧权限建议最小化：

- 读 PR / MR
- 读 diff
- 写评论
- 禁止 push / merge / close

## 11. 可观测性设计

每条评论必须具备完整 trace。

### trace 中至少包括：

- task_id
- shard_id
- 工具调用列表
- 原始 diff 快照
- prompt
- 模型返回
- token 使用量
- 最终评论内容
- 置信度
- 发布状态

### metrics 建议

- 每任务平均耗时
- 每任务平均 token
- 高 / 低置信度占比
- 模型调用成功率
- 工具失败率
- 断点恢复次数
- 重复评论拦截次数

## 12. 扩展性设计

## 12.1 工具扩展

新增工具时只修改配置，不改主流程。

例如新增 `semgrep`：

```yaml
- name: semgrep
  command: "semgrep"
  args: ["scan", "--config=auto", "--json"]
  timeout_seconds: 120
  sandbox: true
  output_format: "json"
```

## 12.2 规则扩展

支持通过 YAML / DSL 定义规则：

```yaml
rules:
  - id: null-risk
    when:
      tool: typecheck
      contains: "possibly undefined"
    output:
      confidence: high
      template: "该处可能存在空值访问风险。"
```

## 12.3 模型扩展

支持配置：

- 主模型
- 降级模型
- 超预算 fallback 策略
- 不同语言仓库对应不同 prompt 模板

## 13. 技术选型建议

### 后端语言
- **Go**：适合高并发、稳定运行
- **Python**：适合快速接入 AI 能力

### 存储
- PostgreSQL：任务与记录存储
- Redis：队列、缓存、checkpoint 热数据
- S3 / MinIO：trace artifact 存储

### 可观测
- OpenTelemetry
- Prometheus + Grafana
- Loki / ELK

### 沙箱
- Docker / containerd
- 网络禁用、只读挂载、资源限额

## 14. MVP 范围

第一版建议聚焦 **"双平台基础接入 + 单平台优先回评"**：

1. GitHub PR / GitLab MR 基础接入
2. Markdown 报告输出
3. typecheck + lint + LLM 审查
4. checkpoint
5. budget guard
6. trace 归档
7. high / reference 两级置信度
8. GitHub `high` 置信度评论默认回评
9. GitLab V1 先支持报告输出，行级回评在后续阶段补齐

暂不做：

- GitLab 深度回评适配（如更完整的行级评论能力）
- Web UI
- 自动修复
- 多模型复杂路由
- 组织级策略中心

## 15. 里程碑建议

### Phase 1：最小可用
- GitHub / GitLab webhook 接入
- diff 拉取与统一事件归一化
- diff 拆分
- typecheck / lint
- markdown 输出
- GitHub `high` 评论回评

### Phase 2：工程化
- checkpoint
- trace
- budget guard
- 幂等发布
- GitLab `high` 评论回评

### Phase 3：平台化
- 工具声明式注册
- 可视化 dashboard
- 规则热更新
- 多模型策略与平台增强

## 16. 可实现方案设计

本节给出一版可以实际落地的实现方案，目标是优先做出最小闭环，而不是一开始拆成过多服务。

### 16.1 推荐落地形态

推荐采用 **"API 服务 + Review Worker + Sandbox Runner + 对象存储"** 的方案。

```text
+-------------------+        +-------------------+
|   API Service     |  --->  |   PostgreSQL      |
| webhook / query   |        | task / comment    |
+-------------------+        +-------------------+
          |                           ^
          v                           |
+-------------------+        +-------------------+
|   Redis Queue     |  --->  |  Review Worker    |
| pending / retry   |        | orchestration     |
+-------------------+        +-------------------+
                                      |
                           +----------+----------+
                           |                     |
                           v                     v
                 +-------------------+   +-------------------+
                 | Sandbox Runner    |   |   LLM Gateway     |
                 | lint/typecheck    |   | model routing     |
                 +-------------------+   +-------------------+
                           |                     |
                           +----------+----------+
                                      v
                           +-------------------+
                           | Object Storage    |
                           | trace / report    |
                           +-------------------+
```

选择这套方案的原因：

- API 与异步审查解耦，避免 webhook 超时
- Worker 单独扩缩容，便于控制成本
- 工具执行与主进程隔离，满足安全要求
- trace / prompt / diff 独立存储，便于审计
- 第一版只需要 2 个核心进程：`api` 和 `worker`

### 16.2 组件职责拆分

#### 1) API Service
职责：
- 接收 GitHub / GitLab webhook
- 校验签名
- 拉取 PR 基本信息
- 创建 `review_task`
- 推送任务到 Redis Queue
- 提供任务查询接口

建议接口：
- `POST /webhooks/github`
- `POST /webhooks/gitlab`
- `GET /api/tasks/:id`
- `GET /api/tasks/:id/report`

#### 2) Review Worker
职责：
- 消费审查任务
- 拉取 diff
- 做 secret 扫描和脱敏
- 拆分 shards
- 执行工具
- 调用 LLM
- 汇总评论
- 持久化 checkpoint
- 回写评论或生成报告

这是第一版的核心进程，建议把编排、预算、置信度、幂等逻辑都先放在这里。

#### 3) Sandbox Runner
职责：
- 在受限环境中执行 typecheck / lint / semgrep
- 仅允许白名单工具
- 默认只读挂载仓库
- 默认禁网
- 统一返回标准化 `ToolResult`

第一版可采用以下两种实现之一：
- **简单版**：Worker 本机启动隔离子进程，配合只读工作目录与命令白名单
- **标准版**：使用 Docker / containerd 启动一次性容器执行工具

如果项目一开始就强调安全隔离，优先使用容器沙箱。

#### 4) LLM Gateway
职责：
- 封装模型调用
- 记录 token 用量
- 执行预算检查
- 实现模型降级和 fallback
- 输出统一格式的模型结果

这样可以把模型厂商差异与主流程隔离，后续替换模型不影响 Worker。

### 16.3 最小闭环实现方案

建议第一版只实现下面这条闭环：

1. GitHub / GitLab Webhook 触发 PR(MR) 审查
2. API Service 创建任务并入队
3. Worker 拉取 diff 并进行 secret 脱敏
4. Worker 以文件为粒度切 shard
5. 对每个 shard 先跑 `typecheck` / `lint`
6. 若规则未覆盖且预算允许，则调用 LLM 做补充审查
7. 生成两类评论：`high` 与 `reference`
8. 对 GitHub / GitLab 都输出 Markdown 报告
9. `high` 评论默认回评到 GitHub PR；GitLab V1 可先保留在报告中，Phase 2 再补齐回评能力

这样可以先验证：
- 输入输出闭环是否成立
- 成本是否可控
- 评论质量是否可接受
- trace 是否足够支撑问题排查

### 16.4 推荐的数据表设计

建议至少建立以下表：

#### review_task
- `id`
- `platform`
- `repo`
- `pr_number`
- `base_sha`
- `head_sha`
- `status`
- `budget_limit`
- `budget_used`
- `trigger_mode` (`comment` / `report`)
- `checkpoint_shard`
- `error_message`
- `created_at`
- `updated_at`

#### review_shard
- `id`
- `task_id`
- `file_path`
- `patch_hash`
- `status`
- `tool_status`
- `llm_status`
- `started_at`
- `finished_at`

#### tool_run
- `id`
- `task_id`
- `shard_id`
- `tool_name`
- `status`
- `raw_output_ref`
- `started_at`
- `finished_at`

#### llm_call
- `id`
- `task_id`
- `shard_id`
- `model`
- `prompt_ref`
- `response_ref`
- `input_tokens`
- `output_tokens`
- `cost`
- `status`

#### review_comment
- `id`
- `task_id`
- `shard_id`
- `file_path`
- `line_no`
- `body`
- `confidence`
- `evidence_json`
- `trace_id`
- `publish_status`
- `dedupe_key`

### 16.5 关键流程细化

#### 1) Shard 切分策略
建议第一版按 **文件粒度** 切分，而不是按函数或 AST block 切分。

原因：
- 实现简单
- checkpoint 粒度足够
- 容易映射评论到文件
- 对大多数 PR 已能覆盖

后续如果遇到超大文件，再增加 chunk 策略：
- 单文件 patch 行数 < 300：整文件送审
- 300~1000 行：按 hunk 切分
- >1000 行：仅抽取高风险片段 + 周边上下文

#### 2) 规则优先策略
建议先实现 3 类高价值确定性能力：
- TypeScript / Python / Go 的 typecheck
- lint
- secret scan

因为这三类：
- 回报高
- 接入成本低
- 容易产生高置信度评论

#### 3) LLM 调用策略
只有满足以下条件时才调用 LLM：
- shard 未被规则完全覆盖
- patch 不为空
- 预算未超限
- 文件类型在支持列表中

建议 prompt 输入包含：
- PR 标题与说明
- 文件 patch
- 工具结论摘要
- 评论格式要求
- 置信度要求

### 16.6 Checkpoint 与恢复设计

建议在以下节点落 checkpoint：
- shard 开始处理前
- 工具执行完成后
- LLM 调用完成后
- 评论发布完成后

checkpoint 最小结构：

```json
{
  "taskId": "uuid",
  "currentShard": 12,
  "completedShards": [1, 2, 3],
  "publishedCommentKeys": ["abc", "def"],
  "budgetUsed": 4200
}
```

恢复时按下面顺序执行：
1. 加载 task 状态
2. 读取已完成 shard 列表
3. 跳过已成功的 tool_run / llm_call
4. 重新执行失败 shard
5. 发布前用 `dedupe_key` 去重

### 16.7 预算控制设计

建议预算控制不直接使用"token 数量"作为唯一单位，而是统一转换成内部 `cost_units`。

对外预算配置建议直接使用"元 / MR"，系统在内部换算成 `cost_units`。例如：

| 项 | 示例值 | 说明 |
| --- | --- | --- |
| 人民币换算 | `1 元 = 1000 cost_units` | 预算配置入口使用人民币更贴近业务语义 |
| 标准模型输入 | `120 cost_units / 1k token` | 适合复杂 shard |
| 标准模型输出 | `480 cost_units / 1k token` | 输出通常更贵 |
| 轻量模型输入 | `40 cost_units / 1k token` | 超预算时优先切换 |
| 轻量模型输出 | `160 cost_units / 1k token` | 用于降级策略 |

因此，`10 元 / MR` 可直接换算为 `10000 cost_units`，作为 `budget_limit` 的内部值。以上数值仅为示例，实际费率以接入模型的报价表为准。

Worker 在每次调用前执行：

```text
estimate_cost(next_step) + budget_used <= budget_limit ? continue : degrade
```

降级顺序建议：
1. 压缩上下文
2. 切换轻量模型
3. 仅保留高风险文件调用 LLM
4. 完全停止 LLM，输出规则审查结果

### 16.8 评论发布设计

建议按置信度设置默认发布策略，而不是对所有评论使用同一种模式。

#### 默认策略
- `high`：默认直接回评到 PR / MR，对应"可直接采纳"
- `reference`：默认只写入 Markdown 报告，避免噪声过高
- 两类评论都必须带 `trace_id`，且 `high` 必须绑定 `evidence`

#### 可配置模式
- `report_only`：所有评论只出报告，适合灰度期或新团队试运行
- `high_inline`：仅 `high` 直接回评，`reference` 留在报告中，建议作为默认生产模式
- `all_inline`：所有评论都直接回评，不建议默认开启

#### 平台落地节奏
- GitHub：V1 支持 `high_inline`
- GitLab：V1 至少支持报告输出，Phase 2 补齐 `high_inline`

### 16.9 trace 设计

每条评论都生成一个 `trace_id`，并关联以下产物：
- 原始 patch 快照
- 工具输出
- prompt
- response
- 最终评论
- 发布结果

推荐目录结构：

```text
traces/
  {task_id}/
    task.json
    shards/{shard_id}.json
    tools/{tool_run_id}.json
    llm/{llm_call_id}.json
    comments/{comment_id}.json
    report.md
```

这样排查线上问题时，可以直接按 task 或 comment 回放完整链路。

### 16.10 安全落地方案

为了满足"不能把 secret 上传 LLM；不能在用户仓库跑任意代码"，建议明确以下约束：

#### 1) 仓库拉取方式
- 使用只读 token 拉取 PR diff
- 不 checkout 用户完整工作区时，优先使用平台 API 获取 patch
- 只有在工具必须读取文件时，才创建只读临时副本

#### 2) 工具白名单
第一版仅允许：
- `tsc --noEmit`
- `eslint`
- `golangci-lint`
- `semgrep --config=auto`

不允许：
- 用户自定义 shell
- 任意脚本执行
- 带网络访问的命令

#### 3) Prompt 脱敏
对以下内容进行替换：
- key / token / secret
- URI 中的鉴权参数
- 私钥头尾
- 长随机串

示例：
- `sk-xxxxxx` -> `[REDACTED_SECRET]`
- `Authorization: Bearer xxx` -> `Authorization: Bearer [REDACTED]`

## 17. 推荐技术实现方案

如果目标是尽快落地且后续可扩展，推荐以下组合：

### 17.1 服务端
- **Go**：API Service + Review Worker
- 原因：
  - 并发和队列处理稳定
  - 单二进制部署简单
  - 对 webhook / worker / DB 操作足够成熟

### 17.2 Sandbox Runner
- **Docker / containerd**
- 每次工具执行启一个短生命周期容器
- 只挂载只读目录
- 关闭网络
- 设置 CPU / 内存 / 超时限制

### 17.3 数据与队列
- **PostgreSQL**：核心业务数据
- **Redis**：任务队列、短期缓存、幂等键
- **MinIO / S3**：trace 和报告产物

### 17.4 可观测性
- **OpenTelemetry**：trace
- **Prometheus**：metrics
- **Grafana**：看板
- **Loki**：日志检索

### 17.5 模型接入
- 通过统一 `LLM Gateway` 抽象接入
- 接口统一为：

```json
{
  "model": "gpt-4.1-mini",
  "systemPrompt": "...",
  "userPrompt": "...",
  "maxTokens": 2000,
  "budgetContext": {
    "taskId": "uuid",
    "budgetLimit": 10000,
    "budgetUsed": 3200
  }
}
```

## 18. 实施顺序建议

建议按下面顺序做，保证每一步都有可验证产物：

### Step 1：打通双平台任务链路
- GitHub webhook
- GitLab webhook
- Event Normalizer
- 建表
- 创建任务
- 异步消费
- 生成空报告

### Step 2：接入确定性工具
- typecheck
- lint
- secret scan
- 输出高置信度评论
- GitHub `high` 评论回评

### Step 3：接入 LLM 审查
- patch 摘要
- prompt 模板
- 参考性评论
- token / `cost_units` 记录
- Markdown 报告聚合

### Step 4：补齐工程化能力
- checkpoint
- trace
- 幂等发布
- 预算降级
- GitLab `high` 评论回评

### Step 5：平台化与扩展
- semgrep
- 声明式工具注册
- dashboard
- 配置化规则

## 19. 风险与应对

### 19.1 评论噪声过高
应对：
- 默认只回评 high
- reference 先写报告
- 增加文件类型白名单

### 19.2 成本不可控
应对：
- 文件级 shard
- patch 大小上限
- 预算分层降级
- 模型 fallback

### 19.3 工具执行不稳定
应对：
- 工具超时
- 单工具失败不阻断整单
- 输出标准错误码

### 19.4 审计信息过大
应对：
- prompt / response 存对象存储
- DB 只存引用
- 生命周期清理旧 trace

## 20. 总结

该系统的核心不是“让 AI 会评论”，而是把 AI 审查做成一个可落地的工程系统：

- **能恢复**
- **能控成本**
- **能追溯**
- **能分级**
- **够安全**
- **可扩展**

在实现路径上，建议优先采用 **单 API + 单 Worker + 沙箱执行 + 报告优先** 的方案，先做最小闭环，再逐步补齐回评、GitLab、多工具注册和可视化能力。
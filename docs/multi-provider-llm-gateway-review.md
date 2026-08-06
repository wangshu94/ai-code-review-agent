# Review：多供应商多模型 LLM Gateway 设计文档

- **评审对象**：`docs/multi-provider-llm-gateway.md`（v2.0）
- **用户诉求**：要支持多个供应商和多个模型，不同供应商和模型的费率可配置
- **评审日期**：2026-08-06
- **评审结论**：**需求覆盖到位，核心算法可工作，但有 3 处语义混淆、4 个设计缺口、若干一致性问题，建议修订后再实施**

---

## 一、需求覆盖（✅ 全满足）

| 用户诉求 | 文档落点 | 满足度 |
| --- | --- | --- |
| 多供应商 | `providers` 列表 + 按 `provider_id` 持有多个 HTTP client | ✅ |
| 多模型 | `model_chain` 有序链，数量不限 | ✅ |
| 费率可配置 | 每个 `ModelEntry` 独立 `input_rate` / `output_rate` | ✅ |
| 零代码加供应商 | 仅改 `models.yaml` | ✅ |

---

## 二、算法问题（核心，必须澄清）

### 2.1 `priority` 语义自相矛盾

文档第 5.1 节说 **"priority 越小 = 越优先使用"**，但算法选的是 **"priority 最大的"**：

```
选 priority 最大的（即 threshold 最高、最便宜的可用模型）
```

这两句话读起来冲突。"priority 1" 在通用认知里是"最高优先级"，但这里却被算法当作"最不希望选中"。实际语义其实是 **quality_rank**（质量排序，1=最好），算法在候选集里反向挑最便宜的。

**建议**：字段改名为 `quality_rank` 或 `cost_tier`，并在算法注释里写明"在解锁的候选集中选 cost_tier 最大（最便宜）者"。否则后续维护者极易误解。

### 2.2 `budget_threshold` 方向反直觉

当前语义："ratio ≥ threshold 时本模型**成为候选**"。即贵模型 threshold=0（永远候选），便宜模型 threshold=0.85（预算烧到 85% 才解锁）。

直觉上更常见的表达是 "affordable_until"：本模型在 ratio < threshold 时可用。当前写法虽能工作，但**配置者需要反向思考**，容易设错。

**建议**：要么保留现状但在注释里给一个完整例子说清楚，要么考虑改为 `budget_ceiling`（本模型可使用的预算上限）并相应调整算法为"选 ratio < ceiling 中 quality_rank 最小者"。两种都行，但语义要和团队对齐。

### 2.3 "立即切换"策略的副作用

按当前算法，ratio 一旦跨过 0.50，下一个 shard 立刻从 gpt-4.1 跳到 claude-3.5，即便预算还剩一半。这是**成本保守策略**——优点是预算能撑住更多 shard，缺点是**前几个 shard 之后质量就立刻下滑**，没有渐变。

如果用户的期望是"尽量用最好的模型，直到预算真不够才降级"，当前算法是反的。建议在文档里**显式声明这是 conservative 策略**，并提供一个 `selection_strategy: conservative | quality_first` 开关，让两种策略都可配。

---

## 三、设计缺口（必须补）

### 3.1 缺少事前成本预估

v1 有 `EstimateCost` 方法但没调用，v2 也没补。多模型场景下这个问题更严重：选中 gpt-4.1 时单次调用可能 600 cost_units，如果剩余预算只有 300，会超支。

**建议**：在 `SelectModel` 之后、`Complete` 之前加一步：

```go
estimate := (estInputTokens * endpoint.InputRate + estOutputTokens * endpoint.OutputRate) / 1000
if task.BudgetUsed + estimate > task.BudgetLimit * overshootTolerance {
    // 降级到下一个更便宜的模型，或直接跳过
}
```

否则 "10 元/MR" 的硬约束无法保证（文档第 12 节例子最终 9613 < 10000 是精心构造的，真实场景会超）。

### 3.2 缺少跨供应商失败转移

`PromptRunner.Run` 当前只对同一 endpoint 重试 3 次。如果 OpenAI 整体宕机，重试 3 次都失败后该 shard 就标记 error 了。多供应商的价值之一就是**故障切换**，但设计没体现。

**建议**：失败重试时，从 `model_chain` 里选下一个 enabled 且更便宜的候选作为 fallback endpoint。或者单独加一个 `failover_chain` 字段。

### 3.3 prompt 压缩逻辑被悄悄删除

v1 的 `TierCompress` 会把 prompt 截断到 60%。v2 第 13 节声称"按目标模型 max_tokens 动态调整"，但 `Gateway.Complete()` 和 `SelectModel` 都没描述具体怎么做。`MaxTokens` 字段只是传给 API 的 `max_tokens` 参数（控制输出长度），并不截断输入。

如果便宜模型的上下文窗口只有 4096，而 prompt 是 8000 token，API 会直接报错。

**建议**：明确压缩策略，比如：
- 在 `ContextBuilder` 里根据 `endpoint.MaxTokens` 反推可用 prompt 长度
- 或在 `Gateway.Complete` 入口按 `endpoint.MaxTokens * 0.7` 截断 user_prompt

### 3.4 配置热更新声称但无机制

第 13 节说"费率可热更新"，但 `cmd/worker/main.go` 只在启动时调一次 `LoadModelRegistry`。没有文件 watcher、没有 admin API、没有信号重载。

**建议**：要么删掉"热更新"声称，要么补一个 `SIGHUP` 重载机制或 `/admin/reload-models` 接口。

---

## 四、一致性问题

### 4.1 范围声明与实际改动不符

第 1 节说 "Worker / Scorer / Trace 不动"，但第 8 节和第 10 节都显示 `worker.go` 有改动。应改为"Worker 仅改 LLM 调用入口，Scorer/Trace 不动"。

### 4.2 预算配置来源冲突

- `models.yaml` 里 `budget.default_limit` 和 `budget.stop_threshold`
- `config.go` 里 `DEFAULT_BUDGET_LIMIT` 和 `BUDGET_STOP_THRESHOLD` 环境变量

第 10 节说删减 `config.go` 的 LLM 字段，但没说删预算字段。两套并存时谁优先？**建议**：明确 YAML 是唯一来源，或环境变量覆盖 YAML（且文档说明优先级）。

### 4.3 并发下 ratio 读陈旧

`worker.go` 当前是单 goroutine 串行（之前 review 提过 `WorkerConcurrency` 没生效），所以 v2 暂时没问题。但一旦启用并发，`SelectModel(ratio)` 用的 ratio 和 `IncrementBudgetUsed` 之间有竞态：选模型时 ratio=0.49 选了 gpt-4.1，等调用完成扣费时别的 shard 已经把预算推到 0.55，单次超支。

**建议**：在 v2 设计里显式声明"当前仅支持串行 shard 处理，并发模式需引入预算预留机制"，避免后期踩坑。

### 4.4 回退策略的危险性

```
if best == nil:
    pick min priority (最贵) enabled model
```

这是为 "ratio=0 但没有 threshold=0 的模型" 这种配置错误兜底。但**配置错误时默认选最贵模型**会让预算瞬间爆掉。**建议**：配置错误应直接返回 `(_, false)` 并启动失败，而不是静默兜底。

---

## 五、小问题

| # | 位置 | 问题 |
| --- | --- | --- |
| 1 | 第 9 节 | "Priority 不能重复" 过严，算法用 `>` 比较，重复时只是偏向先出现者；要么放宽约束，要么改用 `>=` 并明确顺序 |
| 2 | 第 4.2 节 | `clients map[string]*http.Client` 的 key 应明确是 `provider.ID`，但 `Gateway.Complete(endpoint)` 收到的 `endpoint.Provider` 是结构体，需在 Gateway 内部用 `endpoint.Provider.ID` 查找，建议在文档里点明 |
| 3 | 第 9 节 | `${ENV_VAR}` 展开遇到缺失环境变量时应 fail loudly，不要静默用空字符串 |
| 4 | 第 12 节 | 示例很完整，但没展示"预算超支"场景；建议补一个"单次调用超出剩余预算"的失败案例 |
| 5 | 第 10 节 | 没提测试计划；`SelectModel` 是纯函数，应配单元测试覆盖边界（ratio=0、ratio=1、空链、全 disabled、threshold 边界值） |
| 6 | 第 10 节 | 没提迁移路径；旧 `llm_call` 表的 `model` 字段仍兼容，但 `BudgetLimit` 默认值来源变了，建议补一段兼容性说明 |

---

## 六、建议修订清单

按优先级排序：

1. **【高】** 重命名 `priority` → `quality_rank` 或加详尽注释消除歧义
2. **【高】** 补事前成本预估机制（`EstimateCost` + 预算预留）
3. **【高】** 补 prompt 压缩策略（按 `endpoint.MaxTokens` 截断输入）
4. **【中】** 明确 `budget_threshold` 语义，配完整例子
5. **【中】** 删除"热更新"声称或补实现机制
6. **【中】** 补跨供应商 failover 策略
7. **【中】** 配置错误回退改为 fail-fast 而非选最贵模型
8. **【低】** 统一预算配置来源（YAML vs 环境变量优先级）
9. **【低】** 补 `SelectModel` 单元测试清单
10. **【低】** 修正第 1 节"Worker 不动"的表述

---

## 七、一句话总结

> **架构方向正确（声明式多供应商 + 链式降级）符合需求，但算法语义需要澄清、成本预估和 prompt 压缩两个工程缺口必须补上，否则"10 元/MR"的硬约束在真实场景下守不住。**

---

## 八、评审签出

- 需求覆盖：✅ 多供应商、多模型、费率可配置三项全部满足
- 架构方向：✅ 声明式 YAML + 链式降级 + 职责分离（SelectModel vs Gateway.Complete）合理
- 阻塞项：3 处算法语义混淆 + 2 个工程缺口（事前预估、prompt 压缩）
- 建议项：10 项（见第六节），建议在实施前至少完成高优先级 3 项
- 总体可实施性：修订后可实施，当前状态下直接落地有预算超支和模型切换行为不符合预期两项风险

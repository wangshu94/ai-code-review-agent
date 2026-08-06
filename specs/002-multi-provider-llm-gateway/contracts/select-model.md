# Contract: SelectModel / EnsureAffordable API

**Feature**: `002-multi-provider-llm-gateway` | **Date**: 2026-08-06

---

## `ModelRegistry.SelectModel(ratio float64) (ModelEndpoint, bool)`

### 输入

| 参数 | 类型 | 说明 |
|------|------|------|
| `ratio` | float64 | `budget_used / budget_limit`，范围 [0.0, ∞)（超支时可> 1.0） |

### 输出

| 返回值 | 类型 | 说明 |
|--------|------|------|
| `ModelEndpoint` | struct | 选中的模型+连接信息（见data-model.md） |
| `ok` | bool | false 表示应跳过 LLM |

### 算法保证

1. `ratio >= stop_threshold` → 返回 `(_, false)`
2. 候选集= {e∈ model_chain | e.Enabled && ratio >= e.BudgetThreshold}
3. 返回候选集中 `quality_rank` 最大的条目对应的 `ModelEndpoint`
4. 候选集为空（配置错误）→ 返回 `(_, false)`，**不回退到最贵模型**

### 决策矩阵示例

| ratio | 解锁的模型（threshold<=ratio） | 选中（quality_rank最大） |
|-------|-------------------------------|------------------------|
| 0.00 | gpt-4.1(rank=1) | gpt-4.1 |
| 0.55 | gpt-4.1(1), claude-3.5(2) | claude-3.5 |
| 0.72 | gpt-4.1(1), claude-3.5(2), qwen-plus(3) | qwen-plus |
| 0.90 | gpt-4.1(1),..., glm-4-flash(4) | glm-4-flash |
| 1.00 | (stop_threshold 触发) | (_, false) |

---

## `BudgetGuard.EnsureAffordable(task, endpoint, userPrompt) (ModelEndpoint, bool)`

### 输入

| 参数 | 类型 | 说明 |
|------|------|------|
| `task` | *ReviewTask | 含 BudgetUsed, BudgetLimit |
| `endpoint` | ModelEndpoint | SelectModel 已选出的初始 endpoint |
| `userPrompt` | string | 待发送的用户 prompt 文本 |

### 输出

| 返回值 | 类型 | 说明 |
|--------|------|------|
| `ModelEndpoint` | struct | 最终使用的 endpoint（可能与输入相同，也可能降级为更便宜的） |
| `ok` | bool | false 表示无可用模型，跳过 LLM |

### 估算公式

```
estimatedInput= int64(len(userPrompt) /4)          // 1token ≈ 4 chars
estimatedOutput = int64(endpoint.MaxContextTokens / 4)  // 悲观估算
estimate= (estimatedInput * InputRate + estimatedOutput * OutputRate) / 1000
```

### 决策逻辑

```
if BudgetUsed + estimate <= BudgetLimit * 1.10:
    return endpoint, true    // 当前 endpoint 可承受，直接使用

else:
    // 沿 model_chain 向下（quality_rank 更大），找第一个 estimate 可承受的
    for next in model_chain where next.quality_rank > endpoint.quality_rank and next.enabled:
        recompute estimate with next
        if BudgetUsed + estimate <= BudgetLimit * 1.10:
            return next_endpoint, true
    return ModelEndpoint{}, false   // 链末，无可用模型
```

---

## `Gateway.Complete(ctx, endpoint, req) (*CompletionResponse, error)`

### 输入

| 参数 | 说明 |
|------|------|
| `endpoint` | 选中的 ModelEndpoint，含 Provider.ID（用于查找 http.Client）和 Model 名 |
| `req` | CompletionRequest（SystemPrompt, UserPrompt, MaxTokens） |

### 行为

1. `clients[endpoint.Provider.ID]` 查找已初始化的 `http.Client`
2. 构造 `POST {endpoint.Provider.BaseURL}/chat/completions` 请求
3. JSON body: `{"model": endpoint.Model, "messages": [...], "max_tokens": req.MaxTokens}`
4. `Authorization: Bearer {endpoint.Provider.APIKey}`
5. 从响应解析 `usage.prompt_tokens`、`usage.completion_tokens`
6. 计算 `cost_units = (input * endpoint.InputRate + output * endpoint.OutputRate) / 1000`
7. 返回 `CompletionResponse{Content, Model, InputTokens, OutputTokens, CostUnits}`

### 不做的事（职责边界）

- **不**选择模型（由 SelectModel + EnsureAffordable 负责）
- **不**压缩 prompt（由 ContextBuilder 负责）
- **不**更新 `budget_used`（由 Worker 负责，调用 `DB.IncrementBudgetUsed`）

---

## `ContextBuilder.BuildRequest(..., endpoint ModelEndpoint) (system, user string)`

### 新增参数

| 参数 | 说明 |
|------|------|
| `endpoint` | 携带 `MaxContextTokens`，用于压缩决策 |

### 压缩触发条件

```
estimated_input = len(system + user) / 4
safe_limit= endpoint.MaxContextTokens × 0.70

if estimated_input > safe_limit → 执行压缩
```

### 压缩顺序（先删低价值内容）

1. 删除 ToolResult.RawOutput，只保留 Summary（节省 30-50%）
2. 截断 diff（保留 hunk header + 前N行）
3. 截断 PR description（>200字符时截断）
4. 不压缩：system prompt、文件路径、最关键的上下文代码

### 保证

压缩后，`len(system + user) / 4<= endpoint.MaxContextTokens × 0.70`。

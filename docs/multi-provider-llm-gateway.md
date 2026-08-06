# 多供应商多模型 LLM Gateway 设计文档

**版本**：v2.1（集成评审意见 `docs/multi-provider-llm-gateway-review.md`）
**基于**：`internal/llmgateway/gateway.go` v1（当前代码）
**范围**：仅改 llmgateway + config 两个模块，Worker仅改 LLM 调用入口，Scorer / Trace / Adapter 不动

---

## 一、当前架构的局限

```
Config {
    APIKey            string   ← 一个 Key
    BaseURL           string   ← 一个地址
    PrimaryModel      string   ← 主模型
    LightweightModel  string   ← 降级模型
    PrimaryRates      ModelRates
    LightweightRates  ModelRates
}
```

-主模型和降级模型**必须在同一 endpoint下**
- 费率**硬编码**在 `DefaultConfig()` 里（120/480，40/160）
- 只有两档，无法扩展到三个及以上模型
- 添加供应商需要改代码

---

## 二、目标

| 目标 | 说明 |
|------|------|
| 多供应商 | OpenAI、Anthropic、阿里云、智谱 AI等可同时配置 |
| 多模型 | 每个供应商可注册多个模型，每个模型有独立的 endpoint和 Key |
| 费率可配置 | 每个模型的`input_rate` / `output_rate` 在配置文件里声明，调价只改配置 |
| 降级链 | 按预算消耗自动选模型，无需改代码 |
| 零代码添加供应商 | 只改 `models.yaml` |

---

## 三、配置设计

### 3.1 新配置文件：`internal/config/models.yaml`

```yaml
version: "1.0"

# 供应商列表：每个供应商有独立的 endpoint 和 API Key
# api_key 支持 ${ENV_VAR} 语法，加载时从环境变量读取
# 注意：${ENV_VAR} 展开时若环境变量缺失，LoadModelRegistry() 会直接报错退出，
#       不会用空字符串静默兜底。
providers:
  - id: openai
    name: "OpenAI"
    base_url: "https://api.openai.com/v1"
    api_key: "${OPENAI_API_KEY}"

  - id: anthropic
    name: "Anthropic (via compatible proxy)"
    base_url: "https://api.anthropic-proxy.example.com/v1"
    api_key: "${ANTHROPIC_API_KEY}"

  - id: aliyun
    name: "阿里云 DashScope"
    base_url: "https://dashscope.aliyuncs.com/compatible-mode/v1"
    api_key: "${ALIYUN_API_KEY}"

  - id: zhipuai
    name: "智谱 AI"
    base_url: "https://open.bigmodel.cn/api/paas/v4"
    api_key: "${ZHIPUAI_API_KEY}"

  - id: haihub
    name: "HaiHub"
    base_url: "https://api.model.haihub.cn/v1"
    api_key: "${HAIHUB_API_KEY}"

# 模型降级链
#
# quality_rank：数字越小= 模型质量越高（越贵）。算法在"已解锁的候选中
#   选quality_rank 最大者"，即"在当前预算程度下最便宜的可用模型"。
#
# budget_threshold（解锁阈值）：当ratio = budget_used/budget_limit >=该值时，
#   本模型才进入候选集。
#   直觉解读：便宜模型要等预算消耗到一定程度才"解锁"，
#   贵模型从0%开始就是候选（threshold=0.0）。
#   示例（ratio=0.72）：threshold=0.00✓ threshold=0.50 ✓ threshold=0.70 ✓
#        threshold=0.85 ✗ → 选 quality_rank 最大的✓集合中的条目
#
# 降级策略：conservative（保守）— 预算一超过阈值立即切换到更便宜的模型，
#   保证后续 shard 有充足预算，但切换后每个 shard 质量立刻下滑。
#   如需"尽量用最好模型直到真不够"的策略，可通过调高 threshold 值实现。
model_chain:
  - id: gpt-4.1
    provider: openai
    model: "gpt-4.1"
    quality_rank: 1# 质量最高
    budget_threshold: 0.0       # 从0% 开始就是候选
    input_rate: 120             # cost_units per1k input tokens  (≈ 0.12RMB/1k)
    output_rate: 480            # cost_units per 1k output tokens (≈ 0.48 RMB/1k)
    max_context_tokens: 8192# 该模型可接受的最大输入 token 数（用于 prompt 截断）
    enabled: true

  - id: claude-3-5-sonnet
    provider: anthropic
    model: "claude-3-5-sonnet-20241022"
    quality_rank: 2
    budget_threshold: 0.50      # 消耗超过 50% 时解锁
    input_rate: 90
    output_rate: 360
    max_context_tokens: 8192
    enabled: true

  - id: qwen-plus
    provider: aliyun
    model: "qwen-plus"
    quality_rank: 3
    budget_threshold: 0.70
    input_rate: 40
    output_rate: 120
    max_context_tokens: 6000
    enabled: true

  - id: glm-4-flash
    provider: zhipuai
    model: "glm-4-flash"
    quality_rank: 4
    budget_threshold: 0.85
    input_rate: 10
    output_rate: 30
    max_context_tokens: 4096
    enabled: true

  - id: glm-5.1-fp8
    provider: haihub
    model: "GLM-5.1-FP8"
    quality_rank: 5             # 质量最低，成本最低
    budget_threshold: 0.95      # 只剩最后 5% 预算时解锁
    input_rate: 5
    output_rate: 15
    max_context_tokens: 4096
    enabled: true

  # ratio >= stop_threshold → 停止所有 LLM，仅输出规则结果（由代码处理，不需配置条目）

# 全局预算配置
# 优先级：YAML 中的值为默认值，可通过同名环境变量覆盖（环境变量 > YAML）
# DEFAULT_BUDGET_LIMIT 环境变量 →覆盖 budget.default_limit
# BUDGET_STOP_THRESHOLD 环境变量 → 覆盖 budget.stop_threshold
budget:
  default_limit: 10000          # cost_units（= 10 RMB，1RMB = 1000 cost_units）
  stop_threshold: 1.00# ratio >= 1.00 停止 LLM
```

---

## 四、核心数据结构

### 4.1 配置结构体（替换当前 `Config` 中的 LLM 部分）

```go
// ProviderConfig 代表一个 LLM 供应商的连接信息
type ProviderConfig struct {
    ID      string `yaml:"id"`
    Name    string `yaml:"name"`
    BaseURL string `yaml:"base_url"`
    APIKey  string `yaml:"api_key"` // 支持 ${ENV_VAR}，加载时展开；缺失时 fail-fast
}

// ModelEntry 代表降级链中的一个模型节点
type ModelEntry struct {
    ID              string  `yaml:"id"`
    ProviderID      string  `yaml:"provider"`
    Model           string  `yaml:"model"`           // 发给API 的 model 字段值
    QualityRank     int     `yaml:"quality_rank"`    // 越小质量越高；SelectModel 在候选集中选最大者
    BudgetThreshold float64 `yaml:"budget_threshold"`// ratio >= 此值时本模型解锁进入候选
    InputRate       int64   `yaml:"input_rate"`// cost_units per 1k input tokens
    OutputRate      int64   `yaml:"output_rate"`     // cost_units per 1k output tokens
    MaxContextTokens int    `yaml:"max_context_tokens"` // 用于 prompt 截断，非API max_tokens
    Enabled         bool    `yaml:"enabled"`
}

// ModelRegistry 是完整的模型配置注册表
type ModelRegistry struct {
    Versionstring           `yaml:"version"`
    Providers  []ProviderConfig `yaml:"providers"`
    ModelChain []ModelEntry     `yaml:"model_chain"`
    Budget     BudgetConfig     `yaml:"budget"`

    // 运行时内部索引，LoadModelRegistry() 构建，不来自 YAML
    providerIndex map[string]ProviderConfig // provider_id → ProviderConfig，O(1) 查找
}

type BudgetConfig struct {
    DefaultLimit  int64   `yaml:"default_limit"`
    StopThreshold float64 `yaml:"stop_threshold"`
}

// ModelEndpoint 是 SelectModel() 运行时输出的"当前要用的模型 + 连接信息"
// 传给 Gateway.Complete()，Gateway 不做任何模型策略决策
type ModelEndpoint struct {
    ModelID          string         // ModelEntry.id，用于日志和 llm_call 记录
    Model            string         // 发给 API 的字段值
    ProviderProviderConfig // 含 BaseURL + APIKey（Provider.ID 用于查找 http.Client）
    InputRate        int64
    OutputRate       int64
    MaxContextTokens int
}
```

### 4.2 Gateway 结构变化

```go
// 旧结构：单个连接
type Gateway struct {
    cfgConfig
    client *http.Client
}

// 新结构：按provider_id 持有多个 http.Client，复用连接池
// clients 的 key 是 provider.ID，在 NewGateway() 时按 registry.Providers 初始化
type Gateway struct {
    registry *config.ModelRegistry
    clients  map[string]*http.Client // key =ProviderConfig.ID
}
```

---

## 五、模型选择算法

### 5.1 字段语义说明（防歧义）

| 字段 | 含义 | 典型值 |
|------|------|-------|
| `quality_rank` | 质量排名，1 = 最好最贵，N = 最差最便宜。**算法在候选集中选 quality_rank 最大者（最便宜）** | 1, 2, 3, 4, 5 |
| `budget_threshold` | 解锁阈值。ratio达到此值时本模型才进入候选集。贵模型填 0.0（始终候选），便宜模型填较大值（晚解锁） | 0.0, 0.50, 0.70 |

### 5.2 `SelectModel(ratio float64) (ModelEndpoint, bool)`

```
输入：ratio = budget_used / budget_limit

算法步骤：
1. ratio >= stop_threshold → 返回 (_, false)，停止 LLM
2. 过滤：保留 enabled=true 且 budget_threshold <= ratio 的条目（"已解锁"）
3. 从已解锁集合中选 quality_rank 最大者（"能用的模型里最便宜的"）
4. 若集合为空（配置错误：无任何 threshold=0.0 的模型）→ fail-fast，返回 (_, false)
   注意：不回退到"最贵模型"，配置错误应在启动时检测而非运行时静默处理
```

```
示例（ratio = 0.72）：

   id=gpt-4.1        threshold=0.00  0.72>= 0.00 ✓quality_rank=1
   id=claude-3-5     threshold=0.50  0.72 >= 0.50 ✓  quality_rank=2
   id=qwen-plus      threshold=0.70  0.72 >= 0.70 ✓  quality_rank=3  ← 已解锁集合中最大，选这个
   id=glm-4-flash    threshold=0.85  0.72 >= 0.85 ✗  未解锁，跳过
   id=glm-5.1-fp8    threshold=0.95  0.72 >= 0.95 ✗  未解锁，跳过

→ 选 qwen-plus @ aliyun
```

```go
func (r *ModelRegistry) SelectModel(ratio float64) (ModelEndpoint, bool) {
    if ratio >= r.Budget.StopThreshold {
        return ModelEndpoint{}, false
    }

    var best *ModelEntry
    for i := range r.ModelChain {
        e := &r.ModelChain[i]
        if !e.Enabled {
            continue
        }
        if ratio >= e.BudgetThreshold {
            if best == nil || e.QualityRank > best.QualityRank {
                best = e
            }
        }
    }
    if best == nil {
        // 配置错误：没有任何 threshold=0.0 的模型，无法选出候选
        // 不回退到最贵模型，直接返回 false（由调用方记录错误）
        return ModelEndpoint{}, false
    }

    provider := r.providerIndex[best.ProviderID]
    return ModelEndpoint{
        ModelID:          best.ID,
        Model:            best.Model,
        Provider:         provider,  // Provider.ID 用于 Gateway 查找 http.Client
        InputRate:        best.InputRate,
        OutputRate:       best.OutputRate,
        MaxContextTokens: best.MaxContextTokens,
    }, true
}
```

### 5.3 降级策略说明（Conservative）

本方案采用 **conservative（保守）策略**：ratio一旦越过某个模型的`budget_threshold`，下一个 shard 立刻切换到更便宜的模型。

- **优点**：后续所有 shard 都有充足预算，不会出现"前几个 shard 把预算耗光后面全跳过"的情况
- **代价**：切换时机偏早，切换后每个 shard 的审查质量立刻下滑

如需更晚才降级（"尽量用好模型"），只需在配置里调高各便宜模型的 `budget_threshold` 即可，无需改代码。

---

## 六、Prompt 压缩策略

选定 `ModelEndpoint` 后，**必须**根据该模型的 `max_context_tokens` 调整 prompt 长度，防止廉价模型上下文窗口不足导致 API 报错。

> 注意：`max_context_tokens` 是约束**输入长度**（整个 prompt），与 API 的 `max_tokens` 参数（约束输出长度）不同。

### 6.1 压缩触发条件

```
estimated_input_tokens = len(systemPrompt + userPrompt) / 4（粗估，1token ≈ 4 字符）
safe_limit = endpoint.MaxContextTokens × 0.70（留 30% 给输出）

if estimated_input_tokens > safe_limit → 需要压缩
```

### 6.2 压缩优先级（先删低价值内容）

```
1. 删除工具输出的 rawOutput详情，只保留 summary（节省 30–50%）
2. 截断 diff 内容（保留 hunk header + 前N 行，丢弃尾部）
3. 缩短 PR description（超过 200 字符时截断）
4. 保留不压缩：system prompt + 文件路径 + 最关键的上下文
```

### 6.3 实现位置

压缩逻辑放在 `ContextBuilder.Build()` 中，接收 `endpoint.MaxContextTokens` 作为参数：

```go
func (b *ContextBuilder) BuildRequest(
    prTitle, prDesc, filePath, patch string,
    toolResults []*sandbox.ToolResult,
    traceID string,
    endpoint ModelEndpoint,   // 新增：携带 MaxContextTokens
) (systemP, userP string)
```

---

## 七、事前成本预估与单次超支防护

`SelectModel` 基于**已消耗 ratio** 选模型，但无法阻止"单次调用超出剩余预算"。

例：剩余预算 300cost_units，但选中的模型单次调用估算需 400。

### 7.1 预估公式

```go
// 粗估当前 shard 的 token 消耗（用于决策，非精确计费）
estimatedInput:= int64(len(userPrompt) / 4)
estimatedOutput := int64(endpoint.MaxContextTokens / 4)  // 悲观估算

estimate := (estimatedInput*endpoint.InputRate + estimatedOutput*endpoint.OutputRate) / 1000
remaining := task.BudgetLimit - task.BudgetUsed
```

### 7.2 处理策略

```go
const overshootTolerance = 1.10  // 允许 10% 超支

if task.BudgetUsed + estimate > int64(float64(task.BudgetLimit) * overshootTolerance) {
    // 预估超支：沿 model_chain 向下找下一个更便宜的模型
    // 重复直到找到 estimate 在容忍范围内的模型，或无模型可用（跳过 LLM）
}
```

此步骤在 `SelectModel` 之后、`Gateway.Complete` 之前执行，是**二次筛选**。

---

## 八、`budget_used` 与费率的关系

### 8.1 计算公式

每次LLM 调用完成后，从 API 响应取**实际消耗**的 token 数（非估算），按该模型的费率换算：

```
cost_units = (actual_input_tokens  × ModelEntry.InputRate  / 1000)
           + (actual_output_tokens × ModelEntry.OutputRate / 1000)
```

### 8.2 不同模型同等token 量的消耗对比

| 模型 | InputRate | OutputRate | 1000 input + 500 output 的 cost_units |
|------|-----------|------------|---------------------------------------|
| gpt-4.1 | 120 | 480 | **360** |
| claude-3.5-sonnet | 90 | 360 | **270** |
| qwen-plus | 40 | 120 | **100** |
| glm-4-flash | 10 | 30 | **25** |
| GLM-5.1-FP8 | 5 | 15 | **12.5** |

同样的 token 量，gpt-4.1 消耗的 cost_units 是 GLM-5.1-FP8 的 **28倍**。`budget_used` 累加每次调用的实际 cost_units，始终反映真实金额消耗。

### 8.3 费率来源与优先级

费率在 `models.yaml` 中配置，对应各供应商官方定价（1RMB = 1000 cost_units）：

```
gpt-4.1:官方 $3/$15 per M tokens ≈ 120/480 cost_units/1k（按汇率换算）
qwen-plus:       官方 ¥0.04/¥0.12 per k tokens = 40/120 cost_units/1k
glm-4-flash:     官方 ¥0.01/¥0.03 per k tokens = 10/30 cost_units/1k
GLM-5.1-FP8:     官方 ¥0.005/¥0.015 per k tokens = 5/15 cost_units/1k
```

供应商调价时只需更新 `models.yaml`，不改代码。

---

## 九、`Gateway.Complete()` 接口变化

### 当前（v1）

```go
// Tier 是抽象等级，Gateway 内部选模型，调用方不知道用了哪个模型
func (g *Gateway) Complete(ctx context.Context, req CompletionRequest) (*CompletionResponse, error)
```

### 新版（v2）

```go
//调用方传入已选好的 ModelEndpoint，Gateway 只管用该endpoint发请求
// clients[endpoint.Provider.ID] 查找对应 http.Client
func (g *Gateway) Complete(ctx context.Context, endpoint ModelEndpoint, req CompletionRequest) (*CompletionResponse, error)
```

**职责分离**：模型选择策略在 `ModelRegistry.SelectModel` 里，Gateway 不做策略决策，仅负责 HTTP 通信。

---

## 十、Worker侧改动（最小化）

### 改动前

```go
tier := w.budget.Tier(ctx, task)
if tier != llmgateway.TierStop && shard.Patch != "" {
    req.BudgetCtx.Tier = tier
    runResult, err := w.promptRunner.Run(ctx, req)
}
```

### 改动后

```go
ratio := float64(task.BudgetUsed) / float64(task.BudgetLimit)
endpoint, ok := w.registry.SelectModel(ratio)
if !ok {
    dbShard.LLMStatus = "budget_exceeded"
    continue
}
// 按 endpoint.MaxContextTokens 构建（并压缩）prompt
systemP, userP := w.ctxBuilder.BuildRequest(..., endpoint)
// 事前预估，必要时沿链降级
endpoint = w.budget.EnsureAffordable(task, endpoint, userP)
runResult, err := w.promptRunner.Run(ctx, endpoint, req)
```

Worker 里不再有`TierNormal / TierCompress / TierDegrade / TierStop` 的枚举。

---

## 十一、配置加载：`LoadModelRegistry()`

```
1. 解析 models.yaml → ModelRegistry 结构体
2. 展开 ${ENV_VAR}（供应商 api_key）
   - 环境变量缺失 → fail-fast（启动时报错，不用空字符串静默兜底）
3. 应用环境变量覆盖（DEFAULT_BUDGET_LIMIT、BUDGET_STOP_THRESHOLD）
   优先级：环境变量 > models.yaml
4. 校验：
   - 每个 ModelEntry.ProviderID 必须在 providers中存在
   - 所有 BudgetThreshold 在 [0.0, 1.0) 范围内
   - quality_rank 不能重复（重复时 SelectModel 结果取决于遍历顺序，应为配置错误）
   - 至少有一个 threshold=0.0 的 enabled模型（否则 ratio=0 时无法选模型）
5. 按 quality_rank 升序排序 model_chain（保证遍历顺序确定性）
6. 构建 providerIndex map（id → ProviderConfig），O(1) 查找
```

---

## 十二、改动范围汇总

| 文件 | 类型 | 说明 |
|------|------|------|
| `internal/config/models.yaml` | **新增** | 供应商 + 模型链声明，费率配置 |
| `internal/config/loader.go` | **新增函数** | `LoadModelRegistry()` |
| `internal/llmgateway/gateway.go` | **改** | 多provider client；`Complete()` 接收 `ModelEndpoint` |
| `internal/orchestrator/budget.go` | **改** | `Tier()` → `SelectModel(ratio)`；新增 `EnsureAffordable()` |
| `internal/orchestrator/worker.go` | **小改** | 调用 `SelectModel` + `BuildRequest(endpoint)` |
| `internal/engine/context.go` | **小改** | `BuildRequest()` 增加 `endpoint` 参数，按 `MaxContextTokens` 压缩 |
| `internal/config/config.go` | **删减** | 移除 `LLMAPIKey/BaseURL/PrimaryModel/LightweightModel` 四个字段 |

**不需要改动**：`adapter/`、`store/`、`trace/`、`sandbox/`、`scorer/`

**并发限制声明**：当前 Worker 串行处理 shard（单 goroutine），`SelectModel(ratio)` 基于内存中的 `task.BudgetUsed` 读取，无竞态。若未来启用并发shard 处理，需引入**预算预留机制**（乐观锁 + CAS 更新），否则并发读取 ratio 会导致多个 shard 同时选到贵模型从而超支。本版本暂不支持并发模式。

---

## 十三、完整数据流（改动后）

```
Worker.processShard()
  │
  ├─ ratio = task.BudgetUsed / task.BudgetLimit
  │
  ├─ endpoint, ok = registry.SelectModel(ratio)
  │     └─ 遍历 model_chain
  │     └─ 找threshold <= ratio 且 quality_rank 最大的 enabled 模型
  │     └─ 拼装 ModelEndpoint{Model, Provider{BaseURL,APIKey}, InputRate, OutputRate, MaxContextTokens}
  │
  ├─ (ok=false) → shard.llm_status = "budget_exceeded"，跳过 LLM
  │
  ├─ ctxBuilder.BuildRequest(..., endpoint)
  │     └─ 按 endpoint.MaxContextTokens 截断 prompt（压缩优先级：rawOutput > diff > desc）
  │
  ├─ budget.EnsureAffordable(task, endpoint, userPrompt)
  │     └─ 估算本次调用成本
  │     └─ 超出剩余 × 1.10 容忍度 → 沿链向下找下一个更便宜的 endpoint
  │
  └─ PromptRunner.Run(endpoint, req)
        └─ Gateway.Complete(endpoint, req)
              ├─ clients[endpoint.Provider.ID] 查找 http.Client
              ├─ 用 endpoint.Provider.BaseURL + APIKey 发请求
              ├─ model = endpoint.Model
              ├─ 从响应取实际 input_tokens, output_tokens
              ├─ cost_units = (input × InputRate + output × OutputRate) / 1000
              └─ 返回 CompletionResponse{cost_units, model, ...}

  DB.IncrementBudgetUsed(task.ID, cost_units)
  task.BudgetUsed += cost_units  （按该模型的真实费率累加）
```

---

## 十四、示例：同一PR 的混合调用记录

**配置**：`budget_limit = 10000`，PR 共 22 个 shard

| shard | ratio | 选中模型 | 供应商 | input_tokens | output_tokens | cost_units | budget_used（累计） |
|-------|-------|---------|--------|-------------|---------------|-----------|-------------------|
| 1 | 0% | gpt-4.1 | OpenAI | 1500 | 800 | 564 | 564 |
| 2 | 5.6% | gpt-4.1 | OpenAI | 1200 | 600 | 432 | 996 |
| 3 | 10% | gpt-4.1 | OpenAI | 1800 | 900 | 648 | 1644 |
| ... | ... | gpt-4.1 | OpenAI | ... | ... | ... | ... |
| 8 | 52% | claude-3.5-sonnet | Anthropic | 1200 | 600 | 324 | 6024 |
| 9 | 60% | claude-3.5-sonnet | Anthropic | 1000 | 500 | 270 | 6294 |
| 10 | 63% | claude-3.5-sonnet | Anthropic | 800 | 400 | 216 | 6510 |
| 15 | 72% | qwen-plus | 阿里云 | 900 | 500 | 96 | 7800 |
| 16 | 78% | qwen-plus | 阿里云 | 700 | 350 | 70 | 7870 |
| 20 | 88% | glm-4-flash | 智谱AI | 800 | 400 | 20 | 9600 |
| 21 | 96% | GLM-5.1-FP8 | HaiHub | 600 | 300 | 7 | 9607 |
| 22 | 96% | GLM-5.1-FP8 | HaiHub | 500 | 250 | 6 | 9613 |

**超支场景示例**（`EnsureAffordable` 的作用）：

假设 shard 21 时budget_used=9700，剩余=300，但 GLM-5.1-FP8 预估消耗 500：
```
剩余 300 < 500 × 1.10 = 550（容忍上限）
→ EnsureAffordable 无更便宜模型可选（GLM-5.1-FP8 已是链末）
→ 标记 shard.llm_status = "budget_exceeded"，跳过 LLM
→ 最终 budget_used = 9700，未超 10000
```

---

## 十五、与 v1 的核心差异

| 维度 | v1（当前） | v2.1（本方案） |
|------|-----------|------------|
| 供应商数| 1 | N（配置驱动） |
| 模型数 | 2（主/轻量） | N（有序链） |
| 降级触发 | 固定阈值 60%/80%/100% | 每个模型独立 `budget_threshold` |
| 模型切换方式 | 改model字符串（同一 endpoint） | 换整个 `ModelEndpoint`（含不同BaseURL + Key） |
| 费率来源 | 硬编码在 `DefaultConfig()` | `models.yaml` 声明式，调价只改配置 |
| 预算配置来源 | 环境变量 | YAML 为默认值，环境变量可覆盖（明确优先级） |
| Prompt 压缩 | 固定截60%（v1）| 按目标模型 `max_context_tokens` 动态截断 |
| 超支防护 | 无事前预估 | `EnsureAffordable` 事前估算 +沿链降级 |
| 配置错误处理 | 静默兜底最贵模型 | fail-fast（启动时或调用时报错） |
| 新增供应商 | 改 Go 代码 | 只改 `models.yaml` |
| 新增模型 | 改 Go 代码 | 只改 `models.yaml` |
| 热更新 | 不支持 | 不支持（启动时加载一次，重启生效） |
| 并发shard | 串行（安全） | 串行（并发需另设预算预留机制） |

---

*文档版本历史*：
- v2.0（2026-08-06）：初版，多供应商多模型设计
- v2.1（2026-08-06）：集成评审意见——字段重命名（priority→quality_rank）、budget_threshold 语义注释、保守策略声明、配置错误 fail-fast、Prompt 压缩策略补充、事前成本预估机制、预算配置优先级明确、并发限制声明、范围描述修正

# Research: Multi-Provider Multi-Model LLM Gateway

**Feature**: `002-multi-provider-llm-gateway` | **Date**: 2026-08-06

所有关键技术决策均来自设计文档 v2.1（`docs/multi-provider-llm-gateway.md`），已充分论证。以下记录决策摘要及理由。

---

## 1. 配置格式：YAML vs环境变量 vs 数据库

**Decision**: YAML 文件（`models.yaml`），环境变量仅用于 API Key 和预算覆盖。

**Rationale**:
- 环境变量不适合结构化配置（多供应商 × 多模型 =矩阵结构）
- 数据库存配置会引入启动依赖和热更新复杂度
- YAML 是项目已有依赖（`gopkg.in/yaml.v3`），无新增开销
- `${ENV_VAR}` 语法让敏感的API Key 仍走环境变量，不写死在文件里

**Alternatives considered**:
- 纯环境变量：不适合矩阵结构，配置量随模型数线性增长
- JSON：YAML 可读性更好，注释支持更好

---

## 2. `SelectModel` 算法：保守策略 vs 激进策略

**Decision**: 保守策略（Conservative）— ratio 超过阈值立即切换到更便宜的模型。

**Rationale**:
- 保证后续 shard 有充足预算，不会出现"前几个 shard 耗尽预算"的情况
- 用户可通过调整 `budget_threshold` 值来延迟降级，无需改代码
- 简单、确定性、可预期

**Alternatives considered**:
- 激进策略（最晚降级）：实现复杂，需要预测剩余 shard 消耗，超出本版本范围

---

## 3. `quality_rank` 字段命名（原`priority`）

**Decision**: 使用 `quality_rank` 而非 `priority`。

**Rationale**:
- `priority=1` 在通用认知中意味着"最高优先级、最想被选中"
- 但算法在候选集中选 priority **最大**者，与直觉相反
- `quality_rank=1` 表示"质量排名第一"，算法选最大者表示"最便宜的可用模型"，语义一致

---

## 4. `EnsureAffordable` 的估算精度

**Decision**: 使用 `len(prompt)/4` 粗估 input tokens，`max_context_tokens/4` 粗估 output tokens（悲观估算）。

**Rationale**:
- 精确tokenization 需要加载 BPE 词表，引入 ~5MB 依赖和初始化开销
- 粗估足够做"是否需要降级"的二进制决策
- 悲观估算（overestimate output）更安全，宁可早降级也不超支

**Alternatives considered**:
- `tiktoken-go`：精确但引入外部依赖，不同模型词表不同
- 不估算：依赖实际调用后超支再处理（已被评审指出为缺口）

---

## 5. Prompt 压缩的实现位置

**Decision**: 压缩逻辑放在 `ContextBuilder.BuildRequest()` 中，接收 `endpoint.MaxContextTokens` 参数。

**Rationale**:
-ContextBuilder 已经是 prompt 组装的唯一入口，职责内聚
- Gateway 不应关心 prompt 内容，只管发请求
- Worker 不应实现 prompt 压缩细节，调用 ContextBuilder 即可

---

## 6. `http.Client` 复用策略

**Decision**: 每个 provider 创建一个共享的 `http.Client`，存在 `Gateway.clients map[string]*http.Client` 中，按 provider_id 索引。

**Rationale**:
- 复用连接池，避免每次调用创建新 TCP 连接
- provider数量固定（启动时初始化），map 大小稳定

---

## 7. 环境变量覆盖 YAML 的优先级

**Decision**: 环境变量 > models.yaml（`DEFAULT_BUDGET_LIMIT` 和 `BUDGET_STOP_THRESHOLD`）。

**Rationale**:
- 运维人员在生产环境通过环境变量覆盖预算，无需修改代码仓库文件
- YAML 作为合理默认值，环境变量用于部署时动态调整
- 与现有项目的配置哲学一致（config.go 已是此模式）

---

## 8. 向下兼容迁移策略

**Decision**: 启动时若 `models.yaml` 存在则优先使用；若不存在则 fallback 到旧的 `LLM_API_KEY`/`LLM_PRIMARY_MODEL` 环境变量（迁移期间兼容）。

**Rationale**:
- 允许渐进式迁移，不需要一次性切换
- 降低上线风险：先上代码，再迁配置
- 明确废弃时间线：下一个主版本删除 fallback

---

## 总结

| 决策 | 选择 | 关键理由 |
|------|------|---------|
| 配置格式 | YAML + ${ENV_VAR} | 结构化 + 敏感字段走环境变量 |
|降级策略 | Conservative | 简单可预期，用户可调阈值 |
| 字段命名 | quality_rank | 与算法语义一致，不歧义 |
| Token估算 | len/4 粗估 | 无依赖，悲观安全 |
| 压缩位置 | ContextBuilder | 职责内聚 |
| http.Client | 按 provider 复用 | 连接池效率 |
| 配置优先级 | 环境变量 > YAML | 运维灵活性 |
| 迁移 | 渐进式 fallback | 降低上线风险 |

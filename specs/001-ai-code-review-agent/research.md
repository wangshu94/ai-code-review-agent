# Research: AI Code Review Agent

**Feature**: `001-ai-code-review-agent` | **Date**: 2026-08-05

All NEEDS CLARIFICATION items from the Technical Context are resolved below.

---

## 1. Language Choice: Go vs Python

**Decision**: Go for both API Service and Review Worker.

**Rationale**:
- Go produces a single statically-linked binary, simplifying deployment.
- Go's goroutine model handles concurrent shard processing and Redis queue consumption cleanly.
- Strong stdlib support for HTTP, JSON, and subprocess management (for sandbox invocation).
- `pgx` (PostgreSQL) and `go-redis` are mature, well-tested libraries.
- Python would simplify LLM SDK integration but adds runtime dependency management, slower startup, and GIL contention for concurrent workers.

**Alternatives considered**:
- Python + asyncio: Better ecosystem for AI/LLM SDKs (openai, anthropic), but weaker for production worker/queue patterns and more error-prone concurrency. Rejected due to deployment complexity.
- Python as a separate LLM Gateway sidecar: Possible, but adds unnecessary inter-process complexity for MVP. Go can call LLM REST APIs directly.

---

## 2. Task Queue: Redis List vs Dedicated Queue (BullMQ, Celery, NATS)

**Decision**: Redis `BRPOPLPUSH` / `LMOVE` pattern with a `pending` list and `processing` list.

**Rationale**:
- Redis is already required for cache and idempotency keys; reusing it for the queue avoids a new dependency.
- The `LMOVE pending processing` command atomically dequeues a task and places it on a `processing` list, enabling visibility into in-flight tasks.
- A recovery goroutine on startup scans the `processing` list for tasks that have been there too long (> configurable timeout) and re-queues them.
- Simple enough for MVP; can be replaced with NATS or a proper job queue later without changing Worker logic (only the queue adapter).

**Alternatives considered**:
- BullMQ (Node.js): Not applicable — language mismatch.
- Celery: Python-only.
- NATS JetStream: Excellent choice for production but adds operational overhead for MVP.
- PostgreSQL SKIP LOCKED (pg_queue pattern): Viable, but Redis is already in the stack and more appropriate for hot queue operations.

---

## 3. Checkpoint Design: Redis Hot Cache vs PostgreSQL Only

**Decision**: Dual-write — PostgreSQL is the source of truth; Redis caches the latest checkpoint for fast reads during shard processing.

**Rationale**:
- Checkpoint updates happen per-shard (after each tool run, LLM call, and publish step). Writing only to PostgreSQL would introduce latency on the critical path.
- Redis TTL of 24h on the checkpoint key ensures it doesn't live forever.
- On recovery, if the Redis key is missing (TTL expired, Redis restart), the worker falls back to reading PostgreSQL.
- The `review_shard` table's `status` field is the authoritative record; checkpoints reference shard IDs.

**Alternatives considered**:
- Redis only: Risk of data loss on Redis failure (no persistence configured for MVP). Rejected.
- PostgreSQL only: Acceptable for correctness but slower for frequent checkpoint writes during active processing. Deferred as a fallback.

---

## 4. Sandbox Runner: Subprocess vs Docker Container

**Decision**: Docker container sandbox for MVP (not "simple subprocess" mode), because security isolation is a hard requirement in the design document.

**Rationale**:
- Starting a Docker container per tool invocation adds ~1–3s overhead, which is acceptable relative to tool execution time (typically 5–60s).
- Docker provides: network isolation (--network=none), read-only filesystem mounts, CPU/memory limits, and process isolation.
- The worker manages a container per tool invocation: `docker run --rm --network=none -v /tmp/workspace:/workspace:ro --memory=512m --cpus=0.5 <tool-image> <command>`.
- Tool images are pinned by SHA to prevent supply chain issues.
- A container pool (pre-warmed) is a Phase 2 optimization.

**Alternatives considered**:
- `exec.Command` subprocess with `chroot`: Harder to configure, OS-dependent, doesn't provide network isolation without additional syscall filtering. Rejected for MVP.
- gVisor / Firecracker: More secure but operationally heavier. Phase 3 option.
- No sandbox (trust tools): Violates the security hard requirement. Rejected.

---

## 5. LLM Gateway: Unified Abstraction Design

**Decision**: A thin Go interface (`LLMGateway`) wrapping HTTP calls to provider REST APIs (OpenAI-compatible). Budget check is co-located in the gateway.

**Rationale**:
- All major LLM providers expose OpenAI-compatible APIs; a single `POST /v1/chat/completions` client handles most cases.
- The gateway intercepts calls to: check remaining budget, select model (primary vs lightweight based on budget tier), record token usage, and persist the llm_call record.
- `streaming: false` for MVP simplicity; streaming in Phase 2 for faster time-to-first-comment.

**Interface**:
```go
type LLMGateway interface {
    Complete(ctx context.Context, req CompletionRequest) (CompletionResponse, error)
}

type CompletionRequest struct {
    TaskID      string
    ShardID     string
    SystemPrompt string
    UserPrompt  string
    MaxTokens   int
    BudgetCtx   BudgetContext
}
```

**Alternatives considered**:
- langchain-go / LLM framework: Abstracts too much, limits control over prompt structure and token counting. Rejected.
- Provider SDK per model: Locks to specific providers. Rejected in favor of the REST interface pattern.

---

## 6. Secret Scanning: Regex vs External Tool (truffleHog, detect-secrets)

**Decision**: Regex-based redaction library built into the Worker's `preprocessor.go`, seeded with high-confidence patterns.

**Rationale**:
- A regex scanner runs in milliseconds with no external dependency.
- The patterns to cover for MVP (API keys, tokens, private key headers, cloud credentials, long random strings) are well-defined and stable.
- The redaction step must run before any LLM call, making a fast in-process approach preferable.
- TruffleHog / detect-secrets are more comprehensive for finding deeply embedded secrets, but they would run as tools (in the sandbox), not as pre-LLM redactors. They can supplement as a deterministic tool in Phase 2.

**Patterns for MVP**:
- Generic: `[A-Za-z0-9_\-]{20,}` prefixed with known key prefixes (`sk-`, `ghp_`, `glpat-`, `AKIA`, etc.)
- Private key headers: `-----BEGIN [A-Z]+PRIVATE KEY-----`
- Authorization headers: `Authorization: (Bearer|Token|Basic) [^\s]+`
- Connection strings with credentials: `://[^:]+:[^@]+@`

**Alternatives considered**:
- truffleHog as a pre-processing tool: Adds container startup overhead on the critical path. Better as a supplementary deterministic tool, not the primary redactor. Deferred to Phase 2.

---

## 7. Object Storage Layout for Traces

**Decision**: Hierarchical key layout under `traces/{task_id}/`, with separate keys per artifact type.

**Key schema**:
```
traces/{task_id}/task.json
traces/{task_id}/shards/{shard_id}.json
traces/{task_id}/tools/{tool_run_id}.raw
traces/{task_id}/llm/{llm_call_id}/prompt.txt
traces/{task_id}/llm/{llm_call_id}/response.json
traces/{task_id}/comments/{comment_id}.json
traces/{task_id}/report.md
```

**Rationale**:
- Task-scoped prefix enables lifecycle policies (e.g., delete all trace artifacts for a task after90 days).
- Separate objects for prompt vs response allow independent size-based tiering.
- `tool_run_id` / `llm_call_id` as path segments ensure uniqueness without collision.

**Alternatives considered**:
- Flat key layout: Harder to apply lifecycle rules, harder to enumerate per-task artifacts. Rejected.
- Single JSON blob per trace: Grows unbounded for large diffs/prompts; harder to stream. Rejected.

---

## 8. Idempotency Key Design for Comment Deduplication

**Decision**: `dedupe_key = SHA256(task_id + file_path + line_no + confidence + content[:64])`, stored in both `review_comment.dedupe_key` (PostgreSQL) and Redis SET with TTL.

**Rationale**:
- Stable across restarts: same inputs → same key.
- Redis SET membership check is O(1) and fast; PostgreSQL UNIQUE constraint is the durability backstop.
- TTL on Redis key = 7 days (comment cannot be re-published after 7 days even if DB is unavailable).
- Content truncated to 64 bytes for key stability (minor wording changes in LLM output are ignored).

**Alternatives considered**:
- Full content hash: Unstable if LLM rephrases comment on retry. Rejected.
- UUID per comment: Not deterministic; cannot deduplicate across restarts. Rejected.

---

## 9. GitHub Inline Comment API

**Decision**: Use GitHub's [Pull Request Review Comments API](https://docs.github.com/en/rest/pulls/comments) (`POST /repos/{owner}/{repo}/pulls/{pull_number}/comments`) for line-level comments.

**Key fields**:
- `commit_id`: headSha of the PR
- `path`: file path
- `line`: line number in the diff (using `position` or `line` depending on API version)
- `body`: markdown comment body with trace_id footer

**Note**: GitHub requires `position` (diff position,1-indexed from the start of the diff) for older comment APIs, or `line` + `side` for the newer "multi-line" API. The worker will use the newer API (`line` + `side=RIGHT`) which maps directly to file line numbers.

---

## 10. Cost Units Rate Calibration

**Decision**: Adopt the design document's illustrative rates as the configurable default; operators override via environment variables or config file.

| Model Tier | Input (cost_units/1k tokens) | Output (cost_units/1k tokens) |
|------------|------------------------------|-------------------------------|
| Primary (e.g., gpt-4.1) | 120| 480 |
| Lightweight (e.g., gpt-4.1-mini) | 40 | 160 |

- `1RMB = 1000 cost_units` (configurable)
- Default budget_limit per task: `10000 cost_units` (10RMB)
- Budget tiers: normal (<60%), compress (60–80%), degrade (80–100%), stop-LLM (>100%)

---

## Summary of All Decisions

| Unknown | Decision | Rationale Summary |
|---------|----------|-------------------|
| Language | Go | Concurrency, single binary, mature DB/queue libs |
| Task queue | Redis LMOVE | Already in stack, atomic dequeue, recovery via processing list |
| Checkpoint storage | PostgreSQL + Redis dual-write | Durability + speed |
| Sandbox runner | Docker container | Security hard requirement; subprocess insufficient |
| LLM Gateway | Thin Go interface + OpenAI-compatible REST | Provider agnostic, budget co-located |
| Secret scanning | In-process regex | Fast, no external dependency, runs before LLM |
| Object storage layout | Hierarchical by task_id | Lifecycle policies, per-artifact addressability |
| Idempotency key | SHA256 of stable fields | Deterministic across restarts |
| GitHub comment API | Newer `line`+`side` API | Direct line number mapping |
| Cost units rates | Configurable defaults from design doc | Operator overrideable |

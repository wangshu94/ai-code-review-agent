# Data Model: AI Code Review Agent

**Feature**: `001-ai-code-review-agent` | **Date**: 2026-08-05

---

## Entities

### 1. ReviewTask

Represents one review job for a single PR/MR event.

| Field | Type | Notes |
|-------|------|-------|
| `id` | UUID PK | Generated on task creation |
| `platform` | ENUM(`github`, `gitlab`) | Source platform |
| `repo` | VARCHAR(512) | e.g., `org/repo` |
| `pr_number` | INTEGER | PR/MR number |
| `base_sha` | VARCHAR(64) | Base commit SHA |
| `head_sha` | VARCHAR(64) | Head commit SHA |
| `status` | ENUM | `pending`, `processing`, `completed`, `failed`, `cancelled` |
| `trigger_mode` | ENUM | `high_inline`, `report_only`, `all_inline` |
| `budget_limit` | BIGINT | Max cost_units allowed |
| `budget_used` | BIGINT | cost_units consumed so far |
| `checkpoint_shard` | INTEGER | Index of last fully completed shard (0-based) |
| `error_message` | TEXT | Last error if status=`failed` |
| `created_at` | TIMESTAMPTZ | |
| `updated_at` | TIMESTAMPTZ | |

**State transitions**: `pending → processing → completed | failed`; `processing → failed` on unrecoverable error; `failed → processing` on retry.

**Validation**:
- `budget_limit` > 0
- `pr_number` > 0
- `head_sha` != `base_sha`

---

### 2. ReviewShard

One file's diff slice within a ReviewTask.

| Field | Type | Notes |
|-------|------|-------|
| `id` | UUID PK | |
| `task_id` | UUID FK → review_task | |
| `shard_index` | INTEGER | 0-based position within task |
| `file_path` | VARCHAR(2048) | Relative file path in repo |
| `patch_hash` | VARCHAR(64) | SHA256 of raw patch content |
| `status` | ENUM | `pending`, `processing`, `completed`, `skipped` |
| `tool_status` | ENUM | `pending`, `running`, `completed`, `error`, `timeout` |
| `llm_status` | ENUM | `pending`, `running`, `completed`, `error`, `skipped`, `budget_exceeded` |
| `started_at` | TIMESTAMPTZ | |
| `finished_at` | TIMESTAMPTZ | |

**Relationships**: One ReviewTask → many ReviewShards. One ReviewShard → many ToolRuns + many LLMCalls + many ReviewComments.

---

### 3. ToolRun

One execution of one registered tool against one shard.

| Field | Type | Notes |
|-------|------|-------|
| `id` | UUID PK | |
| `task_id` | UUID FK → review_task | Denormalized for easy querying |
| `shard_id` | UUID FK → review_shard | |
| `tool_name` | VARCHAR(128) | Matches tool `name` in tools.yaml |
| `status` | ENUM | `pending`, `running`, `completed`, `error`, `timeout` |
| `exit_code` | INTEGER | Container exit code; NULL if not completed |
| `raw_output_ref` | VARCHAR(2048) | Object storage key for raw tool output |
| `summary` | TEXT | Short human-readable summary (fromToolResult.summary) |
| `started_at` | TIMESTAMPTZ | |
| `finished_at` | TIMESTAMPTZ | |

---

### 4. LLMCall

One LLM API invocation for a shard.

| Field | Type | Notes |
|-------|------|-------|
| `id` | UUID PK | |
| `task_id` | UUID FK → review_task | |
| `shard_id` | UUID FK → review_shard | |
| `model` | VARCHAR(256) | Model identifier used (e.g., `gpt-4.1-mini`) |
| `prompt_ref` | VARCHAR(2048) | Object storage key for prompt text |
| `response_ref` | VARCHAR(2048) | Object storage key for raw response JSON |
| `input_tokens` | INTEGER | Tokens in prompt |
| `output_tokens` | INTEGER | Tokens in response |
| `cost_units` | BIGINT | Cost charged to task budget |
| `status` | ENUM | `pending`, `completed`, `error`, `timeout` |
| `started_at` | TIMESTAMPTZ | |
| `finished_at` | TIMESTAMPTZ | |

---

### 5. ReviewComment

A generated finding to be published or included in report.

| Field | Type | Notes |
|-------|------|-------|
| `id` | UUID PK | |
| `task_id` | UUID FK → review_task | |
| `shard_id` | UUID FK → review_shard | |
| `file_path` | VARCHAR(2048) | File path this comment refers to |
| `line_no` | INTEGER | Line number in the file; NULL for file-level comments |
| `body` | TEXT | Full comment body (Markdown) |
| `confidence` | ENUM | `high`, `reference` |
| `evidence_json` | JSONB | `{ "tool": "...", "rule": "...", "excerpt": "..." }` for `high` comments |
| `source` | ENUM | `tool`, `llm` |
| `trace_id` | VARCHAR(64) | Links to trace artifacts |
| `publish_status` | ENUM | `pending`, `published`, `skipped`, `error` |
| `dedupe_key` | VARCHAR(64) | SHA256-based deduplication key; UNIQUE constraint |
| `created_at` | TIMESTAMPTZ | |
| `published_at` | TIMESTAMPTZ | When inline comment was posted |

**Validation**:
- `confidence = high` requires `evidence_json` to be non-null and contain `tool` field.
- `dedupe_key` is UNIQUE; INSERT with conflict on `dedupe_key` is silently skipped.

---

### 6. TraceRecord (Object Storage — not a DB table)

Stored in object storage under `traces/{task_id}/`. Not a PostgreSQL table; referenced by `trace_id` in ReviewComment.

```json
{
  "traceId": "trace-{comment_id}",
  "taskId": "uuid",
  "shardId": "uuid",
  "filePath": "src/service/a.ts",
  "toolRunIds": ["uuid1", "uuid2"],
  "llmCallId": "uuid",
  "diffSnapshotRef": "traces/{task_id}/shards/{shard_id}.json",
  "promptRef": "traces/{task_id}/llm/{llm_call_id}/prompt.txt",
  "responseRef": "traces/{task_id}/llm/{llm_call_id}/response.json",
  "commentRef": "traces/{task_id}/comments/{comment_id}.json",
  "confidence": "high",
  "publishStatus": "published"
}
```

---

## Relationships Diagram

```text
ReviewTask (1)
  └── ReviewShard (N)
        ├── ToolRun (N)
        ├── LLMCall (1per shard, max)
        └── ReviewComment (N)
              └── TraceRecord (object storage,1 per comment)
```

---

## Database Indexes

| Table | Index | Reason |
|-------|-------|--------|
| `review_task` | `(platform, repo, pr_number)` | Dedup check on incoming webhook |
| `review_task` | `(status)` | Recovery scan for `status=processing` tasks |
| `review_shard` | `(task_id, shard_index)` | Ordered shard iteration |
| `review_shard` | `(task_id, status)` | Skip completed shards on recovery |
| `tool_run` | `(shard_id)` | Load all tool runs for a shard |
| `llm_call` | `(shard_id)` | Load LLM result for a shard |
| `review_comment` | `(task_id, confidence)` | Filter high vs reference for publishing |
| `review_comment` | `UNIQUE (dedupe_key)` | Idempotent publish |

---

## ToolResult (In-Memory / Wire Format)

Not persisted as a DB record; raw output stored in object storage. Used internally between sandbox runner and engine.

```go
type ToolResult struct {
    Toolstring            // matches tool name in registry
    Status    string            // "passed", "failed", "error", "timeout"
    Summary   string            // short human-readable summary
    Findings  []ToolFinding     // structured findings if tool output is parseable
    RawOutput string            // raw stdout/stderr
}

type ToolFinding struct {
    FilePath string
    Line     int
    Rule     string
    Message  string
    Severity string // "error", "warning", "info"
}
```

---

## Budget / Cost Units Model

| Concept | Description |
|---------|-------------|
| `budget_limit` | Max cost_units for a task; set at task creation from config default or per-repo override |
| `budget_used` | Cumulative cost_units across all LLMCalls for this task |
| `cost_units` per LLMCall | `(input_tokens/1000* input_rate) + (output_tokens/1000 * output_rate)` |
| Budget tiers | 0–60%: normal; 60–80%: compress context; 80–100%: lighter model; >100%: stop LLM |

**Rate config** (operator-configurable, these are defaults):

```yaml
models:
  primary:
    id: "gpt-4.1"
    input_rate: 120    # cost_units per 1k input tokens
    output_rate: 480   # cost_units per 1k output tokens
  lightweight:
    id: "gpt-4.1-mini"
    input_rate: 40
    output_rate: 160

budget:
  default_limit: 10000   # cost_units (= 10 RMB at 1000 cost_units/RMB)
  compress_threshold: 0.60
  degrade_threshold: 0.80
  stop_llm_threshold: 1.00
```

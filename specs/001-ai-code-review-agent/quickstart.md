# Quickstart: Validation Guide

**Feature**: `001-ai-code-review-agent` | **Date**: 2026-08-05

This guide describes how to validate that the AI Code Review Agent is working end-to-end. It is not a full test suite — it covers the critical paths that prove each user story delivers its expected value.

---

## Prerequisites

- Docker and Docker Compose installed
- Go 1.22+ installed (for running integration tests)
- A GitHub account with a test repository and a configured webhook
- OR a GitLab account with a test project and a configured webhook
- Environment variables set (see below)

### Required Environment Variables

```bash
# Platform credentials (at least one platform required)
export GITHUB_WEBHOOK_SECRET="your-webhook-secret"
export GITHUB_TOKEN="ghp_..."# read PR + write comments

export GITLAB_WEBHOOK_TOKEN="your-token"
export GITLAB_TOKEN="glpat-..."        # read MR + write comments (Phase 2)

# LLM Gateway
export LLM_PRIMARY_MODEL="gpt-4.1"
export LLM_LIGHTWEIGHT_MODEL="gpt-4.1-mini"
export LLM_API_KEY="sk-..."
export LLM_API_BASE_URL="https://api.openai.com/v1"

# Infrastructure (use defaults for local dev via docker-compose)
export DATABASE_URL="postgres://reviewer:reviewer@localhost:5432/codereview"
export REDIS_URL="redis://localhost:6379"
export S3_ENDPOINT="http://localhost:9000"
export S3_ACCESS_KEY="minioadmin"
export S3_SECRET_KEY="minioadmin"
export S3_BUCKET="codereview-traces"
```

### Start Local Infrastructure

```bash
docker-compose up -d   # starts PostgreSQL, Redis, MinIO
```

### Run Database Migrations

```bash
go run ./cmd/migrate up
```

---

## Validation Scenario1: GitHub PR with Type Error → Inline Comment

**Tests**: User Story 1 (Automated PR Review via Webhook)

### Setup

1. In your test GitHub repo, create a branch with a TypeScript file containing a known type error:

```typescript
// src/validate.ts
function getUser(id: string): { name: string } | undefined {
    return undefined;
}
const user = getUser("1");
console.log(user.name); // type error: Object is possibly 'undefined'
```

2. Configure a GitHub webhook pointing to `http://<your-host>/webhooks/github` with the `pull_request` event and your `GITHUB_WEBHOOK_SECRET`.

### Steps

```bash
# 1. Start the API service
go run ./cmd/api

# 2. Start the review worker (separate terminal)
go run ./cmd/worker

# 3. Open a PR from the branch with the type error via GitHub UI or CLI:
gh pr create --title "Test: type error" --body "Testing AI review"
```

### Expected Outcomes

- Within 5 minutes, an inline comment appears on the PR at `src/validate.ts` line 6.
- Comment body starts with `[高置信度]`.
- Comment includes evidence referencing `typecheck` tool and rule `TS2532`.
- Comment includes a `trace_id: trace-...` footer.
- `GET /api/tasks/:id` returns `status: "completed"`.
- `GET /api/tasks/:id/report` returns a Markdown report containing both the high-confidence finding and (if applicable) any reference findings.

---

## Validation Scenario 2: Secret in Diff → Redacted, High-Confidence Finding

**Tests**: User Story 1 (secret scan path), FR-004, SC-006

### Setup

Create a PR that adds a file with a hardcoded API key pattern:

```python
# config.py
API_KEY = "sk-1234567890abcdef1234567890abcdef"
```

### Steps

```bash
# Same startup as Scenario 1
```

### Expected Outcomes

- A `[高置信度]` comment is posted referencing `secret_scan` tool.
- The LLM prompt stored in object storage (`traces/{task_id}/llm/{id}/prompt.txt`) does NOT contain the raw value `sk-1234567890abcdef...`; it should contain `[REDACTED_SECRET]` or the entire line should be redacted.
- Worker logs show "Secret redacted before LLM call" for the affected shard.

---

## Validation Scenario 3: Checkpoint Recovery After Worker Kill

**Tests**: User Story 2 (Checkpoint Recovery)

### Setup

Use a PR with at least 5 changed files so there are multiple shards.

### Steps

```bash
# 1. Start worker with a delay injected between shards (dev mode flag)
go run ./cmd/worker --dev-shard-delay=10s

# 2. Open the PR and wait until worker logs show "Completed shard 2/5"

# 3. Kill the worker
kill<worker_pid>

# 4. Check DB state
psql $DATABASE_URL -c "SELECT shard_index, status FROM review_shard WHERE task_id='<task_id>' ORDER BY shard_index;"
# Shards 0-1 should be "completed"; shards 2+ should be "pending"

# 5. Restart the worker
go run ./cmd/worker

# 6. Wait for completion
```

### Expected Outcomes

- Worker logs show "Resuming task<id> from shard 2" (skipping shards 0-1).
- DB shows all shards eventually `completed`.
- PR has exactly the same comments as a fresh run — no duplicates.
- `GET /api/tasks/:id` returns `status: "completed"` with `budget_used` consistent with processing only shards 2–4in the second run.

---

## Validation Scenario 4: Budget Limit Enforcement

**Tests**: User Story 3 (Budget-Controlled LLM Review), SC-003

### Steps

```bash
# Configure a very low budget via env var
export DEFAULT_BUDGET_LIMIT=500# 500 cost_units≈ ~4k input tokens at primary model rate

# Open a PR with 10+ files changed

# Monitor task budget
watch -n 2 "psql $DATABASE_URL -c \"SELECT budget_used, budget_limit, status FROM review_task WHERE id='<task_id>';\""
```

### Expected Outcomes

- When `budget_used / budget_limit` crosses 60%, worker logs show "Context compression enabled".
- When it crosses 80%, worker logs show "Switching to lightweight model".
- When it crosses 100%, remaining shards show `llm_status = "budget_exceeded"` in `review_shard`.
- `budget_used` never exceeds `budget_limit * 1.10` (10% overshoot tolerance from SC-003).
- Report still contains deterministic findings (typecheck/lint) for all shards, even those where LLM was skipped.

---

## Validation Scenario 5: Declarative Tool Registration

**Tests**: User Story 5 (Declarative Tool Registration), SC-005

### Steps

```bash
# 1. Add semgrep to tools.yaml (no source code changes)
cat >> internal/config/tools.yaml << 'EOF'
  - name: semgrep
    description: "Semgrep static analysis"
    command: "semgrep"
    args: ["scan", "--config=auto", "--json"]
    timeout_seconds: 120
    sandbox: true
    output_format: "json"
    enabled: true
EOF

# 2. Restart worker
go run ./cmd/worker

# 3. Open a new PR
```

### Expected Outcomes

- Worker logs show "Running tool: semgrep" for each shard.
- `tool_run` table contains rows with `tool_name = "semgrep"`.
- Semgrep findings appear in the report under the appropriate confidence level.
- No source code changes were needed to enable the new tool.

---

## Validation Scenario 6: Trace Artifact Lookup

**Tests**: User Story 4 (Trace & Observability), SC-004

### Steps

```bash
# After Scenario 1 completes, get a comment's trace_id
psql $DATABASE_URL -c "SELECT id, trace_id FROM review_comment WHERE task_id='<task_id>' AND confidence='high' LIMIT 1;"

# Fetch trace artifacts from MinIO
mc ls local/codereview-traces/traces/<task_id>/
mc cat local/codereview-traces/traces/<task_id>/comments/<comment_id>.json
mc cat local/codereview-traces/traces/<task_id>/llm/<llm_call_id>/prompt.txt
```

### Expected Outcomes

- Trace directory contains: `task.json`, `shards/`, `tools/`, `llm/`, `comments/`, `report.md`.
- `comments/<comment_id>.json` includes `traceId`, `shardId`, `toolRunIds`, `promptRef`, `responseRef`, `confidence`, `publishStatus`.
- `llm/<id>/prompt.txt` exists and does not contain any raw secret values.
- `llm/<id>/response.json` contains the raw LLM response.

---

## Integration Test Suite

Run the automated integration test suite against the local docker-compose environment:

```bash
# Requires infrastructure running (docker-compose up -d) and migrations applied
go test ./tests/integration/... -v -timeout 10m
```

Key test files:
- `tests/integration/webhook_test.go` — webhook signature validation, task creation
- `tests/integration/worker_test.go` — shard processing, checkpoint recovery
- `tests/integration/budget_test.go` — cost_units tracking, degradation tiers
- `tests/contract/webhook_payload_test.go` — GitHub/GitLab payload parsing correctness

See [data-model.md](../data-model.md) for entity schemas and [contracts/](../contracts/) for API contracts referenced by these tests.

# Tasks: AI Code Review Agent

**Input**: Design documents from `/specs/001-ai-code-review-agent/`

**Prerequisites**: plan.md ✓, spec.md ✓, research.md ✓, data-model.md ✓, contracts/ ✓, quickstart.md ✓

**Organization**: Tasks are grouped by user story to enable independent implementation and testing of each story.

## Format: `[ID] [P?] [Story] Description`

- **[P]**: Can run in parallel (different files, no dependencies)
- **[Story]**: Which user story this task belongs to (US1–US5)
- Paths follow plan.md structure: `cmd/`, `internal/`, `migrations/`, `tests/`

---

## Phase 1: Setup (Shared Infrastructure)

**Purpose**: Project initialization, directory structure, dependency wiring, and docker-compose for local dev.

- [x] T001 Initialize Go module (`go mod init`) and create directory skeleton per plan.md: `cmd/api/`, `cmd/worker/`, `internal/`, `migrations/`, `tests/`
- [x] T002 [P] Add Go dependencies to `go.mod`: `pgx/v5`, `go-redis/v9`, `aws-sdk-go-v2/s3`, `opentelemetry-go`, `prometheus/client_golang`, `chi`, `testify`
- [x] T003 [P] Create `docker-compose.yml` with PostgreSQL 16, Redis 7, MinIO services for local dev
- [x] T004 [P] Create `internal/config/config.go` — load all env vars (DB URL, Redis URL, S3, LLM API key, webhook secrets, budget defaults)
- [x] T005 [P] Create `internal/config/tools.yaml` and `internal/config/rules.yaml` with MVP tool set (typecheck, eslint, golangci-lint, secret_scan) and confidence rules
- [x] T006 Create `Makefile` with targets: `build`, `test`, `migrate`, `lint`, `docker-up`

---

## Phase 2: Foundational (Blocking Prerequisites)

**Purpose**: Core infrastructure that ALL user stories depend on. No user story can begin until this phase is complete.

**⚠️ CRITICAL**: No user story work can begin until this phase is complete.

- [x] T007 Write and run database migrations in `migrations/`: create tables `review_task`, `review_shard`, `tool_run`, `llm_call`, `review_comment` with all fields from data-model.md; add all indexes
- [x] T008 [P] Implement `internal/store/db.go` — PostgreSQL connection pool, CRUD for all5 tables, query helpers for task/shard status updates
- [x] T009 [P] Implement `internal/store/cache.go` — Redis client wrapper: task queue list ops (`LMOVE pending processing`), idempotency key SET/GET, checkpoint hot cache GET/SET with24h TTL
- [x] T010 [P] Implement `internal/store/object.go` — S3/MinIO client: PutObject, GetObject, presigned URL; bucket bootstrap on startup
- [x] T011 [P] Implement `internal/adapter/normalizer.go` — convert GitHub PR webhook payload and GitLab MR webhook payload to unified `ReviewTask` struct (see contracts/webhooks.md)
- [x] T012 Implement `cmd/api/main.go` — HTTP server with routes: `POST /webhooks/github`, `POST /webhooks/gitlab`, `GET /api/tasks/:id`, `GET /api/tasks/:id/report`; integrate with `internal/store/db.go` and `internal/store/cache.go`
- [x] T013 Implement `cmd/worker/main.go` — Redis queue consumer loop: `BRPOPLPUSH`-style dequeue from `pending`, process task, on completion remove from `processing`; recovery goroutine on startup scans `processing` list for stale tasks and re-queues them
- [x] T014 [P] Implement `internal/engine/preprocessor.go` — parse unified diff, split into per-file `ReviewShard` structs; regex-based secret redaction (patterns: `sk-`, `ghp_`, `glpat-`, `AKIA`, private key headers, `Authorization: Bearer`, credential URI patterns); return sanitized patch per shard
- [x] T015 [P] Implement `internal/sandbox/runner.go` — Docker sandbox executor: `docker run --rm --network=none -v <workspace>:/workspace:ro --memory=512m --cpus=0.5 <tool-image> <cmd> <args>`; parse stdout into `ToolResult` based on tool's `output_format` (json or text); handle timeout via context cancellation
- [x] T016 [P] Implement `internal/llmgateway/gateway.go` — `LLMGateway` interface + OpenAI-compatible REST client; accepts `CompletionRequest{TaskID, ShardID, SystemPrompt, UserPrompt, MaxTokens, BudgetCtx}`; returns `CompletionResponse{Content, InputTokens, OutputTokens}`; persists `llm_call` record; stores prompt/response to object storage

**Checkpoint**: Foundation ready — all user story phases can now begin.

---

## Phase 3: User Story 1 — Automated PR Review via Webhook (Priority: P1)🎯 MVP

**Goal**: Receive a GitHub or GitLab webhook, run deterministic tools + optional LLM review on each shard, post `high` confidence comments inline to GitHub PR, generate Markdown report for all findings.

**Independent Test**: Open a GitHub PR with a TypeScript type error and a hardcoded secret. Verify inline `[高置信度]` comment appears on the PR and a Markdown report is accessible via `GET /api/tasks/:id/report`. Verify the LLM prompt in object storage does not contain the raw secret value.

### Implementation for User Story 1

- [x] T017 [P] [US1] Implement `internal/adapter/github/client.go` — GitHub platform client: fetch PR metadata (`GET /repos/{owner}/{repo}/pulls/{number}`), fetch diff (`GET .../files`), post inline PR review comment using `line`+`side=RIGHT` API (contracts/webhooks.md)
- [x] T018 [P] [US1] Implement `internal/adapter/gitlab/client.go` — GitLab platform client: fetch MR metadata, fetch diff; report upload (inline comments deferred to US4); validate `X-Gitlab-Token` header
- [x] T019 [US1] Implement `internal/adapter/github/webhook.go` — `POST /webhooks/github` handler: validate `X-Hub-Signature-256` (HMAC-SHA256 constant-time comparison), parse payload, call normalizer, create `review_task` in DB, enqueue to Redis `pending` list; return200 with taskId or 401/400/409
- [x] T020 [US1] Implement `internal/adapter/gitlab/webhook.go` — `POST /webhooks/gitlab` handler: validate `X-Gitlab-Token`, parse payload, normalizer → DB → Redis; same response contract as GitHub webhook
- [x] T021 [US1] Implement `internal/engine/scorer.go` — `ConfidenceScorer`: evaluate `ToolFinding` against rules.yaml; assign `high` (tool/rule evidence) or `reference` (LLM inference); build `evidence_json` for `high` comments; compute `dedupe_key` = SHA256(task_id + file_path + line_no + confidence + content[:64])
- [x] T022 [US1] Implement `internal/engine/context.go` — `ContextBuilder`: assemble LLM prompt from PR title/description, sanitized file patch, tool result summaries, comment format instructions (require `[高置信度]` or `[仅供参考]` prefix and `trace_id` footer)
- [x] T023 [US1] Implement `internal/engine/runner.go` — `PromptRunner`: call `LLMGateway.Complete`, retry up to 3 times with exponential backoff on transient errors; on all-fail set shard `llm_status=error` and continue (deterministic results are not blocked)
- [x] T024 [US1] Implement `internal/trace/tracer.go` — `TraceWriter`: generate `trace_id` = `trace-{comment_id}`; write `traces/{task_id}/comments/{comment_id}.json` with all artifact refs; store diff snapshot in `traces/{task_id}/shards/{shard_id}.json`
- [x] T025 [US1] Implement main shard processing loop in `cmd/worker/main.go`: for each shard — run all enabled deterministic tools via `sandbox/runner.go`, score findings via `scorer.go`, build context via `context.go`, call LLM via `runner.go` (if conditions met), collect all `ReviewComment` records, write traces, publish `high` comments to GitHub inline and save all to DB; update `review_shard.status=completed`
- [x] T026 [US1] Implement report generator `internal/engine/report.go` — aggregate all `ReviewComment` for a task into Markdown report (format per contracts/task-api.md §GET report); upload to `traces/{task_id}/report.md`; serve from `GET /api/tasks/:id/report`
- [x] T027 [US1] Implement `GET /api/tasks/:id` and `GET /api/tasks/:id/report` handlers in `cmd/api/main.go`; query DB for task + shard counts + comment counts; return JSON per contracts/task-api.md

**Checkpoint**: User Story 1 is fully functional. Run quickstart.md Scenario 1 and Scenario 2 to validate end-to-end.

---

## Phase 4: User Story 2 — Checkpoint Recovery After Interruption (Priority: P2)

**Goal**: Worker crash or network drop at any point during shard processing → on restart, resume from the last successfully completed shard; no duplicate comments; no re-running completed tool/LLM calls.

**Independent Test**: Start a review of a PR with10 files, kill the worker after shard 3completes, restart, verify worker logs "Resuming from shard 3", final comment count matches a full fresh run, no duplicates.

### Implementation for User Story 2

- [x] T028 [P] [US2] Implement `internal/orchestrator/checkpoint.go` — checkpoint manager: write checkpoint to both PostgreSQL (`review_task.checkpoint_shard`) and Redis key `checkpoint:{task_id}` with24h TTL after each shard completes; `Load(taskID)` reads Redis first, falls back to PostgreSQL
- [x] T029 [P] [US2] Implement `internal/orchestrator/idempotency.go` — idempotency manager: `Check(dedupeKey) bool` checks Redis SET `published_comments`; `Mark(dedupeKey)` adds to Redis SET + inserts `review_comment` with `publish_status=published`; UNIQUE constraint on `review_comment.dedupe_key` in DB is the durability backstop
- [x] T030 [US2] Integrate checkpoint into worker shard loop: before each shard, persist `checkpoint_shard=current_index` to checkpoint manager; on worker startup, call `checkpoint.Load` for any task in `status=processing`, set loop start index to `checkpoint_shard + 1`; skip shards with `review_shard.status=completed`
- [x] T031 [US2] Integrate idempotency into comment publish step: before posting inline comment or writing to DB, call `idempotency.Check(dedupeKey)`; skip publish if already marked; call `idempotency.Mark` after successful publish

**Checkpoint**: Worker is crash-safe. Run quickstart.md Scenario 3 to validate checkpoint recovery.

---

## Phase 5: User Story 3 — Budget-Controlled LLM Review (Priority: P2)

**Goal**: Per-task `budget_limit` in cost_units enforced throughout shard processing with tiered degradation: compress (60%), degrade model (80%), stop LLM (100%).

**Independent Test**: Set `DEFAULT_BUDGET_LIMIT=500`, open a PR with 10+ files, verify `budget_used` stays≤ `budget_limit * 1.10` and `llm_status=budget_exceeded` appears on shards processed after limit hit.

### Implementation for User Story 3

- [x] T032 [P] [US3] Implement `internal/orchestrator/budget.go` — `BudgetGuard`: `Remaining(taskID) int64` reads `budget_used` from DB; `Estimate(inputTokens, outputTokens, model) int64` computes cost_units using configured rates; `Consume(taskID, costUnits) error` atomically increments `budget_used` in DB; `Tier(taskID) BudgetTier` returns `Normal/Compress/Degrade/Stop` based on thresholds (0.60/0.80/1.00)
- [x] T033 [P] [US3] Implement model selection logic in `internal/llmgateway/gateway.go`: before each call, check `BudgetGuard.Tier(taskID)`; if `Compress` → trim UserPrompt to 60% of original length; if `Degrade` → switch to configured lightweight model ID; if `Stop` → return `ErrBudgetExceeded` without making API call
- [x] T034 [US3] Integrate `BudgetGuard` into worker shard loop: before calling `PromptRunner`, call `BudgetGuard.Tier`; if `Stop`, set `review_shard.llm_status=budget_exceeded` and skip LLM; after each `LLMCall` completes, call `BudgetGuard.Consume` with actual cost; log budget tier transitions
- [x] T035 [US3] Add budget summary to `GET /api/tasks/:id` response (`budgetLimit`, `budgetUsed` fields) and to Markdown report header (e.g., "Budget used: 4320 / 10000 cost_units")

**Checkpoint**: Budget enforcement is working. Run quickstart.md Scenario 4 to validate tiered degradation.

---

## Phase 6: User Story 4 — Trace & Observability per Comment (Priority: P3)

**Goal**: Every comment has a `trace_id`; trace artifacts (diff snapshot, tool outputs, prompt, response, comment JSON) are persisted to object storage and accessible by `trace_id`.

**Independent Test**: After Scenario 1 (US1), find a `high` comment's `trace_id` in DB, fetch `traces/{task_id}/comments/{comment_id}.json` from MinIO, verify all required artifact refs are present and non-empty.

### Implementation for User Story 4

- [x] T036 [P] [US4] Extend `internal/trace/tracer.go` — ensure all artifact writes are atomic (write tool output before shard JSON, write LLM prompt+response before comment JSON); add `TraceRecord` struct matching the schema in data-model.md; write `traces/{task_id}/task.json` on task creation and update on completion
- [x] T037 [P] [US4] Add OpenTelemetry span instrumentation to `cmd/worker/main.go`: create a root span per task, child spans per shard, per tool run, per LLM call; propagate `trace_id` via span attributes
- [x] T038 [US4] Add Prometheus metrics in `internal/store/db.go` and `cmd/worker/main.go`: counters for tasks processed, shards processed, comments published, tool failures, LLM errors; histograms for shard processing duration, LLM call duration, tool execution duration
- [x] T039 [US4] Expose `/metrics` endpoint (Prometheus format) in `cmd/api/main.go`; add structured JSON logging (task_id, shard_id, trace_id as log fields) throughout worker and API

**Checkpoint**: Full observability wired. Run quickstart.md Scenario 6 to validate trace artifact lookup.

---

## Phase 7: User Story 5 — Declarative Tool Registration (Priority: P4)

**Goal**: New tools are added by editing `internal/config/tools.yaml` only; the worker loads the registry at startup with no source code changes required; tool execution respects `enabled`, `languages`, and `timeout_seconds` filters.

**Independent Test**: Add `semgrep` entry to `tools.yaml`, restart worker, open a PR, verify `tool_run` rows with `tool_name=semgrep` appear in DB and semgrep findings appear in the report.

### Implementation for User Story 5

- [x] T040 [P] [US5] Implement `internal/config/loader.go` — parse `tools.yaml` into `[]ToolConfig` and `rules.yaml` into `[]RuleConfig` at startup; validate required fields; log warnings for tools with `enabled=false`; hot-reload support deferred to Phase 3(use file watcher later)
- [x] T041 [P] [US5] Refactor `internal/sandbox/runner.go` to accept a `ToolConfig` struct (from the registry) instead of hardcoded tool parameters; resolve tool image name from `<tool_name>-sandbox:latest` convention or a configurable `image` field inToolConfig
- [x] T042 [US5] Refactor `internal/engine/scorer.go` to evaluate findings against loaded `[]RuleConfig` dynamically instead of hardcoded rule checks; support `when.status`, `when.severity`, `when.tool` conditions; template expansion for `output.template`
- [x] T043 [US5] Update worker shard loop to iterate over loaded `[]ToolConfig` filtered by shard file language extension; run only tools with `enabled=true` and matching `languages` (or all-language tools)

**Checkpoint**: Tool registration is fully declarative. Run quickstart.md Scenario 5 to validate.

---

## Phase 8: Polish & Cross-Cutting Concerns

**Purpose**: Production-readiness, error handling improvements, and integration test coverage.

- [x] T044 [P] Write integration tests `tests/integration/webhook_test.go` — POST to GitHub webhook with valid and invalid signatures; verify task creation and401rejection
- [x] T045 [P] Write integration tests `tests/integration/worker_test.go` — enqueue a task, run worker, verify shard records and comments in DB; simulate shard mid-crash and verify recovery
- [x] T046 [P] Write contract tests `tests/contract/webhook_payload_test.go` — parse sample GitHub and GitLab webhook payloads, verify all fields normalized correctly into `ReviewTask` struct
- [x] T047 [P] Add graceful shutdown to `cmd/worker/main.go`: on SIGTERM, finish current shard before exiting; update `review_task.status` appropriately
- [x] T048 [P] Add request timeout middleware to `cmd/api/main.go`; add rate limiting on webhook endpoints (per-IP, configurable)
- [x] T049 Add `docker-compose.override.yml` with pre-built tool sandbox images (`tsc-sandbox`, `eslint-sandbox`, `golangci-lint-sandbox`) for local dev validation
- [x] T050 Run all six quickstart.md validation scenarios and fix any gaps found

---

## Dependencies & Execution Order

### Phase Dependencies

- **Phase 1 (Setup)**: No dependencies — start immediately
- **Phase 2 (Foundational)**: Depends on Phase 1 completion — **BLOCKS all user stories**
- **Phase 3 (US1 — MVP)**: Depends on Phase 2 — no dependency on other user story phases
- **Phase 4 (US2 — Checkpoint)**: Depends on Phase 2; integrates with Phase 3 shard loop
- **Phase 5 (US3 — Budget)**: Depends on Phase 2; integrates with Phase 3 LLM call path
- **Phase 6 (US4 — Trace)**: Depends on Phase 3(trace artifacts reference US1 outputs)
- **Phase 7 (US5 — Tool Registration)**: Depends on Phase 2(sandbox runner); refactors Phase 3 components
- **Phase 8 (Polish)**: Depends on all desired user story phases

### User Story Dependencies

- **US1 (P1)**: Can start after Phase 2 — no dependency on other stories
- **US2 (P2)**: Requires Phase 2 + integrates shard loop from US1 (T030depends on T025)
- **US3 (P2)**: Requires Phase 2 + integrates LLM path from US1 (T034 depends on T023, T025)
- **US4 (P3)**: Requires US1 complete (T036 extends T024)
- **US5 (P4)**: Requires Phase 2 + refactors US1 sandbox/scorer components (T041 refactors T015, T042 refactors T021)

### Within Each Phase

- [P]-marked tasks have no intra-phase dependencies and can run in parallel
- Non-[P] tasks within a phase depend on all [P] tasks in that phase completing first (unless otherwise noted)
- Exception: T019/T020 (webhook handlers) depend on T012 (API server); T025 (shard loop) depends on T014, T015, T016, T021, T022, T023, T024

---

## Parallel Examples

### Phase 2Foundational — parallel start

```
[P] T008 internal/store/db.go
[P] T009 internal/store/cache.go
[P] T010 internal/store/object.go
[P] T011 internal/adapter/normalizer.go
[P] T014 internal/engine/preprocessor.go
[P] T015 internal/sandbox/runner.go
[P] T016 internal/llmgateway/gateway.go
```

### Phase 3 US1 — parallel start

```
[P] T017 internal/adapter/github/client.go
[P] T018 internal/adapter/gitlab/client.go
```

### Phase 4 US2 — parallel start

```
[P] T028 internal/orchestrator/checkpoint.go
[P] T029 internal/orchestrator/idempotency.go
```

### Phase 8 Polish — fully parallel

```
[P] T044 tests/integration/webhook_test.go
[P] T045 tests/integration/worker_test.go
[P] T046 tests/contract/webhook_payload_test.go
[P] T047 graceful shutdown in cmd/worker/main.go
[P] T048 rate limiting in cmd/api/main.go
```

---

## Implementation Strategy

### MVP First (User Story 1 Only)

1. Complete Phase 1: Setup
2. Complete Phase 2: Foundational (CRITICAL — blocks all stories)
3. Complete Phase 3: User Story 1
4. **STOP and VALIDATE**: Run quickstart.md Scenarios 1 and 2
5. Deploy/demo: GitHub PR with type error → inline comment + Markdown report

### Incremental Delivery

1. Setup + Foundational → Foundation ready
2. US1 → Test independently → **Demo: end-to-end review works** (MVP)
3. US2 → Test independently → **Demo: crash-safe worker**
4. US3 → Test independently → **Demo: cost is bounded**
5. US4 → Test independently → **Demo: every comment is traceable**
6. US5 → Test independently → **Demo: add semgrep with zero code changes**
7. Polish → Production-ready

### Parallel Team Strategy

With 2+ developers:

1. Team completes Phase 1 + Phase 2 together
2. Once Foundational is done:
   - Dev A: US1 (Phase 3) — core review flow
   - Dev B: US2 (Phase 4) + US3 (Phase 5) — reliability + budget (both small phases that integrate into US1outputs)
3. Once US1 is complete:
   - Dev A: US4 (Phase 6) — trace/observability
   - Dev B: US5 (Phase 7) — declarative tools

---

## Notes

- [P] tasks = different files, no intra-phase dependencies
- [USN] label maps task to specific user story for traceability
- Each user story phase is independently completable and testable via quickstart.md
- Commit after each task or logical group
- Verify quickstart.md scenario for each story passes before moving to next priority
- Tool sandbox images (`tsc-sandbox`, etc.) need to be built separately; see T049 for local dev override
- Secret redaction (T014) MUST be implemented and verified before T023 (LLM call) ships

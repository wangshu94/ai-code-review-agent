# Feature Specification: AI Code Review Agent

**Feature Branch**: `001-ai-code-review-agent`

**Created**: 2026-08-05

**Status**: Draft

**Input**: User description: AI Code Review Agent for GitHub and GitLab PRs with deterministic and LLM-based review, checkpoint recovery, budget control, and trace observability

## User Scenarios & Testing*(mandatory)*

### User Story 1 - Automated PR Review via Webhook (Priority: P1)

A developer opens a PR on GitHub or GitLab. The system automatically receives the webhook event, creates a review task, runs deterministic checks (lint, typecheck, secret scan), and optionally runs LLM review. High-confidence findings are posted inline to the PR; all findings are included in a Markdown report.

**Why this priority**: Core end-to-end flow — without this, the agent delivers no value.

**Independent Test**: Can be fully tested by opening a PR on GitHub with known issues (type error, secret in code) and verifying inline comments and a Markdown report are generated.

**Acceptance Scenarios**:

1. **Given** a GitHub PR is opened with a TypeScript type error, **When** the webhook fires and the worker processes it, **Then** a `[高置信度]` comment with typecheck evidence is posted inline to the PR within 5 minutes.
2. **Given** a PR diff contains a hardcoded API key pattern, **When** secret scan runs, **Then** the secret is redacted before any LLM call, and a `[高置信度]` secret-detected comment is posted.
3. **Given** a GitLab MR is opened, **When** the webhook fires, **Then** a Markdown review report is uploaded (inline line comments deferred to Phase 2).
4. **Given** a PR has no code issues, **When** all tools pass, **Then** a summary report is generated indicating no issues found.

---

### User Story 2 - Checkpoint Recovery After Interruption (Priority: P2)

A review task is mid-processing when the worker crashes or the network drops. On restart, the worker resumes from the last completed shard, skipping already-processed tool runs and already-published comments.

**Why this priority**: Guarantees reliability without re-running expensive LLM calls or posting duplicate comments.

**Independent Test**: Can be tested by starting a review, killing the worker mid-flight, restarting it, and verifying no duplicate comments and correct resumption.

**Acceptance Scenarios**:

1. **Given** a task has completed shards 1–5out of 10 and the worker is killed, **When** the worker restarts, **Then** it resumes from shard 6, shards 1–5 are not re-processed, and no duplicate comments are published.
2. **Given** a comment was already published before a crash, **When** the worker restarts and reaches that comment's publish step, **Then** the dedup_key check prevents re-publishing.

---

### User Story 3 - Budget-Controlled LLM Review (Priority: P2)

A repo admin sets a per-MR budget of 10RMB (10,000 cost_units). The system tracks cost_units consumed per LLM call and degrades gracefully when the budget is nearing or exceeded.

**Why this priority**: Cost predictability is a hard requirement; without it, a single large PR could consume unbounded LLM spend.

**Independent Test**: Can be tested by configuring a very low budget_limit, submitting a large PR, and verifying the system switches to lighter model or stops LLM calls before exceeding the limit.

**Acceptance Scenarios**:

1. **Given** budget is60–80% consumed, **When** the next LLM call is estimated, **Then** the worker enables context compression before calling.
2. **Given** budget is 80–100% consumed, **When** the next shard requires LLM review, **Then** the worker switches to the lightweight model.
3. **Given** budget is exceeded, **When** more shards remain, **Then** LLM calls stop and only deterministic tool results are included in the final report.

---

### User Story 4 - Trace & Observability per Comment (Priority: P3)

Every review comment carries a trace_id. Via the trace, a developer can look up the original patch snapshot, the tool results, the prompt sent to the LLM, and the model response that produced the comment.

**Why this priority**: Required for auditability and debugging false positives; cannot retroactively add trace links.

**Independent Test**: Can be tested by looking up a comment's trace_id and verifying all trace artifacts exist in object storage.

**Acceptance Scenarios**:

1. **Given** a published comment with trace_id `trace-123`, **When** I fetch `traces/{task_id}/comments/{comment_id}.json`, **Then** it includes shard_id, tool outputs, prompt_ref, response_ref, and publish_status.
2. **Given** a `high` confidence comment, **Then** its evidence field references the specific tool and rule that triggered it.

---

### User Story 5 - Declarative Tool Registration (Priority: P4)

A platform engineer adds a new static analysis tool (e.g., semgrep) by editing a YAML config and restarting the worker — no changes to main pipeline code required.

**Why this priority**: Required for long-term extensibility; enables teams to add domain-specific checks without modifying core logic.

**Independent Test**: Can be tested by adding a semgrep entry to tools.yaml, restarting the worker, and verifying semgrep results appear in the next review output.

**Acceptance Scenarios**:

1. **Given** a new tool `semgrep` is added to `tools.yaml` with sandbox=true, **When** a PR is reviewed, **Then** semgrep runs, its output is parsed intoToolResult format, and findings are included in the report.
2. **Given** a tool entry has `enabled: false`, **When** a review runs, **Then** that tool is skipped without error.

---

### Edge Cases

- What happens when a PR diff is empty? → Task is marked `completed` with a "no changes to review" report.
- What happens when a tool times out? → The tool's ToolResult has status=`timeout`; the shard continues to LLM review; no shard-level failure.
- What happens when the LLM API is unreachable? → Prompt runner retries up to 3 times with backoff; if all fail, the shard's llm_status = `error`, shard is skipped (deterministic results still included).
- What happens when a file has >1000 changed lines? → Only high-risk hunks + surrounding context (configurable lines) are sent to LLM; full file is still linted.
- What happens when a webhook signature is invalid? → 401 is returned immediately; no task is created.
- What happens when a secret is found in the diff? → Secret is redacted to `[REDACTED_SECRET]` before any LLM call; a `high` confidence finding is generated from the secret scan tool.
- What happens when the same PR is updated (new commit pushed)? → A new ReviewTask is created; prior tasks for the same PR remain in DB but are not re-evaluated.

## Requirements *(mandatory)*

### Functional Requirements

- **FR-001**: System MUST accept GitHub PR and GitLab MR webhook events and create a ReviewTask for each.
- **FR-002**: System MUST validate webhook signatures before creating any task.
- **FR-003**: System MUST pull PR/MR diff via platform API using a read-only token.
- **FR-004**: System MUST scan diffs for secrets before any LLM call and redact detected secrets.
- **FR-005**: System MUST split diffs into per-file shards as the unit of processing and checkpointing.
- **FR-006**: System MUST run registered deterministic tools (typecheck, lint, secret scan) per shard in a sandboxed environment.
- **FR-007**: System MUST conditionally invoke LLM review per shard only when: budget not exceeded, shard non-empty, and file type is in the supported list.
- **FR-008**: System MUST assign confidence levels: `high` for rule/tool evidence, `reference` for LLM inference.
- **FR-009**: System MUST generate a trace_id for every comment and persist trace artifacts (diff snapshot, tool outputs, prompt, response) to object storage.
- **FR-010**: System MUST post `high` confidence comments inline to GitHub PRs by default (`high_inline` mode).
- **FR-011**: System MUST generate a Markdown report for all comments (both `high` and `reference`).
- **FR-012**: GitLab V1MUST output Markdown reports only; inline comment posting is deferred to Phase 2.
- **FR-013**: System MUST persist checkpoint state after each shard's tool run, LLM call, and comment publication.
- **FR-014**: System MUST resume a task from its last checkpoint on worker restart, skipping completed shards.
- **FR-015**: System MUST prevent duplicate comment publication using a dedupe_key per comment.
- **FR-016**: System MUST track cost_units per LLM call and enforce per-task budget_limit.
- **FR-017**: System MUST degrade LLM usage in order: context compression → lighter model → high-risk files only → stop LLM entirely.
- **FR-018**: System MUST support declarative tool registration via YAML; tools run in a sandboxed container.
- **FR-019**: System MUST expose HTTP endpoints: `POST /webhooks/github`, `POST /webhooks/gitlab`, `GET /api/tasks/:id`, `GET /api/tasks/:id/report`.
- **FR-020**: Sandbox runner MUST disable network access and mount repositories read-only.

### Key Entities

- **ReviewTask**: Represents a single PR/MR review job; tracks status, budget, checkpoint, and platform metadata.
- **ReviewShard**: Represents one file's diff within a ReviewTask; tracks tool and LLM processing status.
- **ToolRun**: Result of running one tool against one shard; references raw output in object storage.
- **LLMCall**: One LLM invocation for a shard; records model, token usage, cost, prompt/response refs.
- **ReviewComment**: A generated review finding; carries confidence, evidence, trace_id, publish_status, dedupe_key.
- **TraceRecord**: Links a comment to all its contributing artifacts (diff snapshot, tool outputs, prompt, response).

## Success Criteria *(mandatory)*

### Measurable Outcomes

- **SC-001**: A GitHub PR with a TypeScript type error receives an inline `[高置信度]` comment within 5 minutes of the webhook event.
- **SC-002**: A review task interrupted mid-processing resumes within 30 seconds of worker restart without duplicate comments.
- **SC-003**: A task with budget_limit=1000 cost_units never exceeds 1100 cost_units (10% guard margin).
- **SC-004**: Every published comment has a valid trace_id linking to persisted diff snapshot, tool output, and LLM response artifacts.
- **SC-005**: Adding a new tool to tools.yaml requires zero changes to worker source code.
- **SC-006**: No secret matching known patterns (API keys, tokens, private key headers) appears in any LLM prompt.
- **SC-007**: A single worker process can handle 10concurrent review tasks without OOM or timeout under typical PR sizes (<50files, <500 lines changed).

## Assumptions

- The platform (GitHub/GitLab) provides a webhook that fires on PR/MR create, update, and reopen events.
- The system operates with read-only API tokens for the source platform; no write access beyond posting comments.
- A PostgreSQL instance, Redis instance, and S3-compatible object store are available in the deployment environment.
- The sandbox runner uses Docker/containerd; a container runtime is available on the worker host.
- Cost_units rates are configured per model at deployment time; the design document values are illustrative.
- The first supported languages for deterministic tools are TypeScript, Python, and Go.
- GitLab inline comment API differences are addressed in Phase 2; V1 GitLab support is report-only.
- The system is not a replacement for human code review; it is an assistant that surfaces issues and provides evidence.

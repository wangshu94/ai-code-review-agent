# Implementation Plan: AI Code Review Agent

**Branch**: `001-ai-code-review-agent` | **Date**: 2026-08-05| **Spec**: [spec.md](spec.md)

**Input**: Feature specification from `/specs/001-ai-code-review-agent/spec.md`

## Summary

Build an AI Code Review Agent that automatically reviews GitHub and GitLab PRs/MRs. The system uses a Go-based API Service + Review Worker architecture backed by PostgreSQL, Redis, and S3-compatible object storage. Deterministic tools (typecheck, lint, secret scan) run first in Docker sandboxes; LLM review supplements findings where rules don't cover. Every comment carries a trace_id. Budget is tracked in cost_units with tiered degradation. Tasks checkpoint at shard granularity for crash recovery. High-confidence findings post inline to GitHub PRs; all findings appear in Markdown reports.

## Technical Context

**Language/Version**: Go 1.22+ (API Service + Review Worker); YAML for tool/rule config

**Primary Dependencies**:
- `net/http` + `chi` or `gin` — HTTP routing for API Service
- `lib/pq` or `pgx` — PostgreSQL driver
- `go-redis/redis` — Redis queue and cache
- `aws-sdk-go-v2/s3` — Object storage (MinIO/S3)
- `opentelemetry-go` — Distributed tracing
- `prometheus/client_golang` — Metrics

**Storage**:
- PostgreSQL: review_task, review_shard, tool_run, llm_call, review_comment tables
- Redis: task queue (`pending`/`retry` lists), idempotency keys, checkpoint hot cache
- MinIO/S3: trace artifacts (diff snapshots, prompts, responses, reports)

**Testing**: `go test` with `testify`; integration tests against real PostgreSQL + Redis (no mocks for DB); contract tests for webhook payload parsing

**Target Platform**: Linux server (Docker/containerd available for sandbox runner)

**Project Type**: Web service (API + background worker)

**Performance Goals**: Single worker handles 10 concurrent review tasks; p95 webhook-to-first-comment latency < 5minutes for typical PRs (<50 files, <500 lines changed)

**Constraints**: No secret data in LLM prompts; tool execution must be sandboxed (no network, read-only mount); worker must be restartable without duplicate comments; per-task budget enforced within 10% overshoot tolerance

**Scale/Scope**: MVP targets single-team usage (~20 PRs/day); Worker scales horizontally by adding replicas

## Constitution Check

*GATE: Must pass before Phase 0research. Re-check after Phase 1 design.*

The project constitution template is unpopulated (placeholder content). No project-specific gates apply. The following principles are adopted from the design document and will guide implementation decisions:

| Principle | Check |
|-----------|-------|
| Deterministic-first | PASS — Fast Path (lint/typecheck/secret scan) runs before LLM |
| Cost-controlled LLM | PASS — Budget guard with cost_units, tiered degradation |
| Crash recovery | PASS — Checkpoint at shard granularity, idempotent publish |
| Auditability | PASS — trace_id on every comment, artifacts in object storage |
| Security isolation | PASS — Secrets redacted pre-LLM, tools in Docker sandbox, read-only tokens |
| Extensibility | PASS — Declarative YAML tool registration, no main-flow changes for new tools |

No constitution violations detected. Complexity Tracking table not required.

## Project Structure

### Documentation (this feature)

```text
specs/001-ai-code-review-agent/
├── plan.md              # This file
├── research.md          # Phase 0 output
├── data-model.md        # Phase 1 output
├── quickstart.md        # Phase 1 output
├── contracts/# Phase 1 output
│   ├── webhooks.md      # Webhook API contracts
│   ├── task-api.md      # Task query API contracts
│   └── tool-result.md   # ToolResult output schema contract
└── tasks.md             # Phase 2 output (not created by /speckit.plan)
```

### Source Code (repository root)

```text
cmd/
├── api/
│   └── main.go          # API Service entry point
└── worker/
    └── main.go          # Review Worker entry point

internal/
├── adapter/
│   ├── github/          # GitHub webhook handler + platform client
│   ├── gitlab/          # GitLab webhook handler + platform client
│   └── normalizer.go    # Event → ReviewTask normalizer
├── orchestrator/
│   ├── queue.go         # Redis-backed task queue
│   ├── checkpoint.go    # Checkpoint manager
│   ├── budget.go        # Budget guard + cost_units accounting
│   └── idempotency.go   # Dedupe key management
├── engine/
│   ├── preprocessor.go  # Diff parsing, shard splitting, secret redaction
│   ├── context.go       # Context builder for LLM prompts
│   ├── runner.go        # Prompt runner (LLM Gateway client)
│   └── scorer.go        # Confidence scorer
├── sandbox/
│   └── runner.go        # Docker-based sandbox tool executor
├── llmgateway/
│   └── gateway.go       # LLM abstraction (model routing, token tracking)
├── store/
│   ├── db.go            # PostgreSQL access layer
│   ├── cache.go         # Redis cache
│   └── object.go        # S3/MinIO object storage
├── trace/
│   └── tracer.go        # Trace artifact writer
└── config/
    ├── tools.yaml        # Declarative tool registry
    └── rules.yaml        # Confidence rule definitions

migrations/
└── *.sql                # Database migrations

tests/
├── integration/         # Integration tests (real DB + Redis)
├── contract/            # Webhook payload contract tests
└── unit/                # Unit tests
```

**Structure Decision**: Single Go module with `cmd/` for entry points and `internal/` for all domain packages. No monorepo split needed for MVP; the API and Worker share the same module and can be extracted later if needed.

## Complexity Tracking

> No violations. Constitution placeholders do not impose gates.

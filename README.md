# AI Code Review Agent

An automated code review agent for GitHub and GitLab PRs/MRs. It runs deterministic static analysis tools (typecheck, lint, secret scan) and optionally calls an LLM for deeper review, posting high-confidence findings directly as inline PR comments and generating a full Markdown report.

## Features

- **Dual-platform**: GitHub PR and GitLab MR webhook integration
- **Deterministic + LLM review**: Static tools run first (tsc, eslint, golangci-lint, secret scan); LLM supplements where rules don't cover
- **Secret redaction**: Sensitive values are stripped from diffs before any LLM call
- **Confidence-graded comments**: `[高置信度]` (high) posted inline; `[仅供参考]` (reference) stays in the Markdown report
- **Budget-controlled LLM**: Tiered degradation — compress context → lighter model → stop LLM — with per-task `cost_units` budget
- **Crash-safe checkpoint recovery**: Resumes from the last completed shard after worker restart; idempotent comment deduplication
- **Full trace observability**: Every comment links to its diff snapshot, tool output, LLM prompt and response in object storage
- **Declarative tool registry**: Add new tools by editing `internal/config/tools.yaml` — no source changes required
- **OpenTelemetry tracing + Prometheus metrics**: Full span instrumentation and metrics endpoint
- **Structured JSON logging**: slog-based logging with task/shard/trace_id fields

## Architecture

```
Webhook → API Service → Redis Queue → Review Worker
                ├── Diff Preprocessor (secret redaction, shard split)
                                          ├── Sandbox Runner (Docker: tsc / eslint / golangci-lint)
                                          ├── LLM Gateway (OpenAI-compatible, budget-aware)
                                          ├── Confidence Scorer (rules.yaml → high/reference)
                                          ├── Trace Writer (MinIO/S3)
                                          └── Platform Publisher (GitHub inline / GitLab discussion)
```

**Infrastructure**: PostgreSQL · Redis · MinIO/S3

## Quick Start

### 1. Start infrastructure

```bash
docker compose up -d
```

### 2. Run migrations

```bash
DATABASE_URL="postgres://reviewer:reviewer@localhost:5432/codereview" \
  go run ./cmd/migrate
```

### 3. Configure environment

```bash
cp .env.example .env
# Fill in: DATABASE_URL, REDIS_URL, GITHUB_TOKEN, LLM_API_KEY, etc.
```

### 4. Start API + Worker

```bash
# Terminal 1 — API server (webhook receiver)
go run ./cmd/api

# Terminal 2 — Review worker
go run ./cmd/worker
```

### 5. Review a PR directly (CLI)

```bash
DATABASE_URL=... REDIS_URL=... GITHUB_TOKEN=... LLM_API_KEY=... \
  LLM_API_BASE_URL=https://api.openai.com/v1 LLM_PRIMARY_MODEL=gpt-4.1\
  go run ./cmd/review -repo owner/repo -pr 1-mode high_inline
```

## Configuration

### Environment variables

| Variable | Default | Description |
|----------|---------|-------------|
| `DATABASE_URL` | required | PostgreSQL DSN |
| `REDIS_URL` | required | Redis URL |
| `LLM_API_KEY` | required | LLM API key (OpenAI-compatible) |
| `LLM_API_BASE_URL` | `https://api.openai.com/v1` | LLM endpoint |
| `LLM_PRIMARY_MODEL` | `gpt-4.1` | Primary model |
| `LLM_LIGHTWEIGHT_MODEL` | `gpt-4.1-mini` | Budget-degrade fallback model |
| `GITHUB_TOKEN` | — | GitHub PAT (repo read + PR comment write) |
| `GITHUB_WEBHOOK_SECRET` | — | Webhook HMAC secret |
| `GITLAB_TOKEN` | — | GitLab PAT |
| `GITLAB_WEBHOOK_TOKEN` | — | Webhook token |
| `DEFAULT_BUDGET_LIMIT` | `10000` | Max cost_units per PR (10000 ≈ 10 RMB at default rates) |
| `S3_ENDPOINT` | `http://localhost:9000` | MinIO/S3 endpoint |
| `OTEL_EXPORTER` | `otlp` | Tracing exporter: `otlp`, `stdout`, or `noop` |
| `LOG_LEVEL` | `info` | Log level: `debug`, `info`, `warn`, `error` |

### Tool registry (`internal/config/tools.yaml`)

Add new tools without changing Go code:

```yaml
tools:
  - name: semgrep
    command: "semgrep"
    args: ["scan", "--config=auto", "--json"]
    timeout_seconds: 120
    sandbox: true
    output_format: "json"
    enabled: true
```

### Confidence rules (`internal/config/rules.yaml`)

Map tool output patterns to confidence levels:

```yaml
rules:
  - id: ts-type-error
    when:
      tool: typecheck
      status: failed
      severity: error
    output:
      confidence: high
      template: "TypeScript type error: {message}"
```

## Budget tiers

| Budget consumed | Behavior |
|----------------|----------|
| 0–60% | Normal: full context, primary model |
| 60–80% | Compress: context trimmed to 60% |
| 80–100% | Degrade: switch to lightweight model |
| >100% | Stop: no LLM calls, deterministic results only |

## Comment modes

| Mode | Behavior |
|------|----------|
| `high_inline` | Post `high` comments inline to PR; `reference` in report only (default for production) |
| `report_only` | All comments in Markdown report, nothing posted inline (useful for dry runs) |

## API

| Endpoint | Description |
|----------|-------------|
| `POST /webhooks/github` | GitHub PR webhook receiver |
| `POST /webhooks/gitlab` | GitLab MR webhook receiver |
| `GET /api/tasks/:id` | Task status + budget + comment counts |
| `GET /api/tasks/:id/report` | Markdown report (`?format=json` for structured) |
| `GET /metrics` | Prometheus metrics |
| `GET /health` | Health check |

## Development

```bash
make build      # Build api + worker + migrate binaries
make test       # Run all tests (requires running DB + Redis)
make docker-up# Start PostgreSQL + Redis + MinIO
```

### Run tests

```bash
# Unit + contract tests (no infrastructure needed)
go test ./tests/unit/... ./tests/contract/...

# Integration tests (requires running DB + Redis)
DATABASE_URL=... REDIS_URL=... go test ./tests/integration/...
```

## Tech stack

- **Go 1.22+** — API server + review worker
- **PostgreSQL 16** — task, shard, comment, trace records
- **Redis 7** — task queue, checkpoint cache, idempotency keys
- **MinIO / S3** — trace artifacts (diff snapshots, prompts, responses, reports)
- **Docker** — sandbox tool execution (network-isolated, read-only mount)
- **OpenTelemetry** — distributed tracing
- **Prometheus** — metrics

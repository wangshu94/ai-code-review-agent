# Contract: ToolResult Schema

**Feature**: `001-ai-code-review-agent` | **Date**: 2026-08-05

This contract defines the standard output format that every registered tool must produce. The sandbox runner parses tool stdout into this format before passing it to the engine.

---

## ToolResult (JSON)

Every tool's stdout MUST be parseable as one of:
1. A single `ToolResult` JSON object (for tools with `output_format: json`)
2. A line-delimited text blob (for tools with `output_format: text`) — the runner wraps this in theToolResult envelope

### Schema

```json
{
  "tool": "typecheck",
  "status": "failed",
  "summary": "2type errors found",
  "findings": [
    {
      "filePath": "src/service/user.ts",
      "line": 42,
      "rule": "TS2532",
      "message": "Object is possibly 'undefined'.",
      "severity": "error"
    }
  ],
  "rawOutput": "src/service/user.ts:42:5 errorTS2532: Object is possibly 'undefined'.\n..."
}
```

### Field Definitions

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `tool` | string | yes | Tool name; matches registered tool `name` in tools.yaml |
| `status` | string | yes | One of: `passed`, `failed`, `error`, `timeout` |
| `summary` | string | yes | Short human-readable summary (max 256 chars) |
| `findings` | array | no | Structured findings; empty array if none or tool output is unstructured |
| `rawOutput` | string | yes | Full stdout+stderr from tool execution (may be truncated at 64KB) |

###ToolFinding Fields

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `filePath` | string | yes | Repo-relative file path |
| `line` | integer | no | Line number (1-indexed); omit for file-level findings |
| `rule` | string | no | Rule/check identifier |
| `message` | string | yes | Human-readable description |
| `severity` | string | yes | One of: `error`, `warning`, `info` |

### Status Values

| Value | Meaning |
|-------|---------|
| `passed` | Tool ran successfully and found no issues |
| `failed` | Tool ran successfully and found issues (exit code != 0 or findings non-empty) |
| `error` | Tool failed to run (crash, missing binary, config error) |
| `timeout` | Tool exceeded configured `timeout_seconds` |

---

## Tool Registry Schema (tools.yaml)

The tool registry defines which tools are available and how to invoke them.

```yaml
version: "1.0"
tools:
  - name: typecheck
    description: "TypeScript type checking"
    command: "tsc"
    args: ["--noEmit", "--pretty", "false"]
    timeout_seconds: 60
    sandbox: true
    output_format: "text"
    enabled: true
    languages: ["typescript"]

  - name: eslint
    description: "JavaScript/TypeScript linting"
    command: "eslint"
    args: [".", "--format=json", "--max-warnings=0"]
    timeout_seconds: 60
    sandbox: true
    output_format: "json"
    enabled: true
    languages: ["javascript", "typescript"]

  - name: golangci-lint
    description: "Go linting"
    command: "golangci-lint"
    args: ["run", "--out-format=json"]
    timeout_seconds: 120
    sandbox: true
    output_format: "json"
    enabled: true
    languages: ["go"]
```

### Tool Registry Field Definitions

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `name` | string | yes | Unique identifier; used in ToolRun records |
| `description` | string | no | Human-readable description |
| `command` | string | yes | Executable name (must be in PATH inside sandbox image) |
| `args` | array[string] | yes | Arguments passed to command |
| `timeout_seconds` | integer | yes | Max execution time; tool is killed and status=`timeout` if exceeded |
| `sandbox` | boolean | yes | Must be `true` for MVP; false is reserved for future trusted tools |
| `output_format` | string | yes | `json` or `text`; determines how stdout is parsed |
| `enabled` | boolean | no | Defaults to `true`; set `false` to disable without removing |
| `languages` | array[string] | no | If set, tool only runs for shards whose file extension matches |

---

## Confidence Rule Schema (rules.yaml)

Rules map tool output patterns to confidence levels for comment generation.

```yaml
version: "1.0"
rules:
  - id: ts-type-error
    description: "TypeScript type errors from tsc"
    when:
      tool: typecheck
      status: failed
      severity: error
    output:
      confidence: high
      template: "TypeScript type error: {message}"

  - id: eslint-error
    description: "ESLint errors (not warnings)"
    when:
      tool: eslint
      severity: error
    output:
      confidence: high
      template: "ESLint rule violation ({rule}): {message}"

  - id: secret-detected
    description: "Secret or credential detected in diff"
    when:
      tool: secret_scan
      status: failed
    output:
      confidence: high
      template: "Possible secret or credential detected. Review this line before merging."
```

### Rule Field Definitions

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `id` | string | yes | Unique rule identifier |
| `when.tool` | string | yes | Tool name to match |
| `when.status` | string | no | Match onToolResult status (`passed`, `failed`, etc.) |
| `when.severity` | string | no | Match on ToolFinding severity |
| `output.confidence` | string | yes | `high` or `reference` |
| `output.template` | string | yes | Comment body template; supports `{message}`, `{rule}`, `{filePath}`, `{line}` |

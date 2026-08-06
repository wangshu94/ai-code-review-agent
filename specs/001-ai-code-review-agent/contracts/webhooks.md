# Contract: Webhook API

**Feature**: `001-ai-code-review-agent` | **Date**: 2026-08-05

These endpoints are called by GitHub/GitLab to notify the system of PR/MR events.

---

## POST /webhooks/github

Receives GitHub pull request webhook events.

### Request

**Headers**:
```
X-GitHub-Event: pull_request
X-Hub-Signature-256: sha256=<HMAC-SHA256 of body with webhook secret>
Content-Type: application/json
```

**Supported actions** (others are ignored with200 OK):
- `opened`
- `synchronize` (new commits pushed)
- `reopened`

**Body** (GitHub PR webhook payload, relevant fields):
```json
{
  "action": "opened",
  "number": 123,
  "pull_request": {
    "head": {
      "sha": "abc123def456",
      "repo": {
        "full_name": "org/repo"
      }
    },
    "base": {
      "sha": "def456abc123"
    },
    "title": "Add feature X",
    "body": "Description of changes"
  },
  "repository": {
    "full_name": "org/repo"
  }
}
```

### Response

| Status | Meaning |
|--------|---------|
| `200 OK` | Event received; task created or event ignored (unsupported action). |
| `400 Bad Request` | Malformed JSON or missing required fields. |
| `401 Unauthorized` | Invalid or missing `X-Hub-Signature-256`. |
| `409 Conflict` | A task for this `(repo, pr_number, head_sha)` already exists. |

**Success body**:
```json
{
  "taskId": "uuid",
  "status": "pending"
}
```

**Ignored event body** (action not in supported list):
```json
{
  "ignored": true,
  "reason": "action'labeled' not supported"
}
```

---

## POST /webhooks/gitlab

Receives GitLab merge request webhook events.

### Request

**Headers**:
```
X-Gitlab-Token: <configured secret token>
X-Gitlab-Event: Merge Request Hook
Content-Type: application/json
```

**Supported `object_attributes.action`** (others ignored):
- `open`
- `update` (new commits)
- `reopen`

**Body** (GitLab MR webhook payload, relevant fields):
```json
{
  "object_kind": "merge_request",
  "object_attributes": {
    "iid": 42,
    "action": "open",
    "last_commit": {
      "id": "abc123def456"
    },
    "target_branch": "main",
    "source_branch": "feature/x",
    "title": "Add feature X",
    "description": "Description of changes",
    "target": {
      "path_with_namespace": "org/repo"
    }
  }
}
```

### Response

Same status codes and body shape as `/webhooks/github`.

---

## Webhook Security

Both endpoints validate the request signature before processing:

- **GitHub**: HMAC-SHA256 of the raw request body using the configured `GITHUB_WEBHOOK_SECRET`. The computed signature is compared to `X-Hub-Signature-256` using constant-time comparison.
- **GitLab**: Constant-time string comparison of `X-Gitlab-Token` against configured `GITLAB_WEBHOOK_TOKEN`.

Any request failing signature validation returns `401` immediately. No task is created.

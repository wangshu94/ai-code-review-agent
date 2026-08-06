--001_create_tables.sql
CREATE EXTENSION IF NOT EXISTS "pgcrypto";

CREATE TYPE review_platform AS ENUM ('github', 'gitlab');
CREATE TYPE review_status AS ENUM ('pending', 'processing', 'completed', 'failed', 'cancelled');
CREATE TYPE trigger_mode AS ENUM ('high_inline', 'report_only', 'all_inline');

CREATE TABLE review_task (
    id               UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    platform         review_platform NOT NULL,
    repo            VARCHAR(512) NOT NULL,
    pr_number        INTEGER NOT NULL,
    base_sha         VARCHAR(64) NOT NULL,
    head_sha         VARCHAR(64) NOT NULL,
    status           review_status NOT NULL DEFAULT 'pending',
    trigger_mode     trigger_mode NOT NULL DEFAULT 'high_inline',
    budget_limit     BIGINT NOT NULL DEFAULT 10000,
    budget_used      BIGINT NOT NULL DEFAULT 0,
    checkpoint_shard INTEGER NOT NULL DEFAULT -1,
    error_message    TEXT,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_review_task_platform_repo_pr ON review_task (platform, repo, pr_number);
CREATE INDEX idx_review_task_status ON review_task (status);

CREATE TYPE shard_status AS ENUM ('pending', 'processing', 'completed', 'skipped');
CREATE TYPE tool_run_status AS ENUM ('pending', 'running', 'completed', 'error', 'timeout');
CREATE TYPE llm_status AS ENUM ('pending', 'running', 'completed', 'error', 'skipped', 'budget_exceeded');

CREATE TABLE review_shard (
    id           UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    task_id      UUID NOT NULL REFERENCES review_task(id) ON DELETE CASCADE,
    shard_index  INTEGER NOT NULL,
    file_path    VARCHAR(2048) NOT NULL,
    patch_hash   VARCHAR(64) NOT NULL,
    status       shard_status NOT NULL DEFAULT 'pending',
    tool_status  tool_run_status NOT NULL DEFAULT 'pending',
    llm_status   llm_status NOT NULL DEFAULT 'pending',
    started_at   TIMESTAMPTZ,
    finished_at  TIMESTAMPTZ
);

CREATE INDEX idx_review_shard_task_id_index ON review_shard (task_id, shard_index);
CREATE INDEX idx_review_shard_task_id_status ON review_shard (task_id, status);

CREATE TABLE tool_run (
    id             UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    task_id        UUID NOT NULL REFERENCES review_task(id) ON DELETE CASCADE,
    shard_id       UUID NOT NULL REFERENCES review_shard(id) ON DELETE CASCADE,
    tool_name      VARCHAR(128) NOT NULL,
    status         tool_run_status NOT NULL DEFAULT 'pending',
    exit_code      INTEGER,
    raw_output_ref VARCHAR(2048),
    summary        TEXT,
    started_at     TIMESTAMPTZ,
    finished_at    TIMESTAMPTZ
);

CREATE INDEX idx_tool_run_shard_id ON tool_run (shard_id);

CREATE TABLE llm_call (
    id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    task_id       UUID NOT NULL REFERENCES review_task(id) ON DELETE CASCADE,
    shard_id      UUID NOT NULL REFERENCES review_shard(id) ON DELETE CASCADE,
    model         VARCHAR(256) NOT NULL,
    prompt_ref    VARCHAR(2048),
    response_ref  VARCHAR(2048),
    input_tokens  INTEGER NOT NULL DEFAULT 0,
    output_tokens INTEGER NOT NULL DEFAULT 0,
    cost_units    BIGINT NOT NULL DEFAULT 0,
    status        tool_run_status NOT NULL DEFAULT 'pending',
    started_at    TIMESTAMPTZ,
    finished_at   TIMESTAMPTZ
);

CREATE INDEX idx_llm_call_shard_id ON llm_call (shard_id);

CREATE TYPE confidence_level AS ENUM ('high', 'reference');
CREATE TYPE comment_source AS ENUM ('tool', 'llm');
CREATE TYPE publish_status AS ENUM ('pending', 'published', 'skipped', 'error');

CREATE TABLE review_comment (
    id             UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    task_id        UUID NOT NULL REFERENCES review_task(id) ON DELETE CASCADE,
    shard_id       UUID NOT NULL REFERENCES review_shard(id) ON DELETE CASCADE,
    file_path      VARCHAR(2048) NOT NULL,
    line_no        INTEGER,
    body           TEXT NOT NULL,
    confidence     confidence_level NOT NULL,
    evidence_json JSONB,
    source         comment_source NOT NULL,
    trace_id       VARCHAR(64) NOT NULL,
    publish_status publish_status NOT NULL DEFAULT 'pending',
    dedupe_key     VARCHAR(64) NOT NULL,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    published_at   TIMESTAMPTZ,
    CONSTRAINT uq_review_comment_dedupe UNIQUE (dedupe_key)
);

CREATE INDEX idx_review_comment_task_id_confidence ON review_comment (task_id, confidence);

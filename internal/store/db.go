package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DB wraps a PostgreSQL connection pool with CRUD helpers for all domain tables.
type DB struct {
	pool *pgxpool.Pool
}

// NewDB creates a new DB connected to the given DSN.
func NewDB(ctx context.Context, dsn string) (*DB, error) {
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("pgxpool.New: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		return nil, fmt.Errorf("db ping: %w", err)
	}
	return &DB{pool: pool}, nil
}

// Close shuts down the connection pool.
func (d *DB) Close() {
	d.pool.Close()
}

// ReviewTask is the domain model for the review_task table.
type ReviewTask struct {
	ID              string
	Platform        string
	Repo            string
	PRNumber        int
	BaseSHA         string
	HeadSHA         string
	Status          string
	TriggerMode     string
	BudgetLimit     int64
	BudgetUsed      int64
	CheckpointShard int
	ErrorMessage    string
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// CreateTask inserts a new ReviewTask and returns its ID.
func (d *DB) CreateTask(ctx context.Context, t *ReviewTask) error {
	row := d.pool.QueryRow(ctx,
		`INSERT INTO review_task
		 (platform, repo, pr_number, base_sha, head_sha, status, trigger_mode, budget_limit)
		 VALUES ($1,$2,$3,$4,$5,'pending',$6,$7)
		 RETURNING id, created_at, updated_at`,
		t.Platform, t.Repo, t.PRNumber, t.BaseSHA, t.HeadSHA, t.TriggerMode, t.BudgetLimit,
	)
	return row.Scan(&t.ID, &t.CreatedAt, &t.UpdatedAt)
}

// GetTask fetches a ReviewTask by ID.
func (d *DB) GetTask(ctx context.Context, id string) (*ReviewTask, error) {
	t := &ReviewTask{}
	err := d.pool.QueryRow(ctx,
		`SELECT id, platform, repo, pr_number, base_sha, head_sha, status, trigger_mode,
		        budget_limit, budget_used, checkpoint_shard, COALESCE(error_message,''), created_at, updated_at
		 FROM review_task WHERE id=$1`, id,
	).Scan(&t.ID, &t.Platform, &t.Repo, &t.PRNumber, &t.BaseSHA, &t.HeadSHA,
		&t.Status, &t.TriggerMode, &t.BudgetLimit, &t.BudgetUsed,
		&t.CheckpointShard, &t.ErrorMessage, &t.CreatedAt, &t.UpdatedAt)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	return t, err
}

// UpdateTaskStatus updates status and optionally error_message.
func (d *DB) UpdateTaskStatus(ctx context.Context, id, status, errMsg string) error {
	_, err := d.pool.Exec(ctx,
		`UPDATE review_task SET status=$1, error_message=$2, updated_at=NOW() WHERE id=$3`,
		status, errMsg, id)
	return err
}

// IncrementBudgetUsed atomically adds delta to budget_used and returns the new value.
func (d *DB) IncrementBudgetUsed(ctx context.Context, taskID string, delta int64) (int64, error) {
	var newUsed int64
	err := d.pool.QueryRow(ctx,
		`UPDATE review_task SET budget_used=budget_used+$1, updated_at=NOW()
		 WHERE id=$2 RETURNING budget_used`,
		delta, taskID,
	).Scan(&newUsed)
	return newUsed, err
}

// UpdateCheckpointShard persists the last completed shard index.
func (d *DB) UpdateCheckpointShard(ctx context.Context, taskID string, shardIndex int) error {
	_, err := d.pool.Exec(ctx,
		`UPDATE review_task SET checkpoint_shard=$1, updated_at=NOW() WHERE id=$2`,
		shardIndex, taskID)
	return err
}

// TaskExists checks whether a task already exists for the given (platform, repo, prNumber, headSHA).
func (d *DB) TaskExists(ctx context.Context, platform, repo string, prNumber int, headSHA string) (bool, error) {
	var count int
	err := d.pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM review_task WHERE platform=$1 AND repo=$2 AND pr_number=$3 AND head_sha=$4`,
		platform, repo, prNumber, headSHA,
	).Scan(&count)
	return count > 0, err
}

// ReviewShard is the domain model for the review_shard table.
type ReviewShard struct {
	ID         string
	TaskID     string
	ShardIndex int
	FilePath   string
	PatchHash  string
	Status     string
	ToolStatus string
	LLMStatus  string
	StartedAt  *time.Time
	FinishedAt *time.Time
}

// CreateShards bulk-inserts shards for a task.
func (d *DB) CreateShards(ctx context.Context, shards []*ReviewShard) error {
	batch := &pgx.Batch{}
	for _, s := range shards {
		batch.Queue(
			`INSERT INTO review_shard (task_id, shard_index, file_path, patch_hash)
			 VALUES ($1,$2,$3,$4)
			 ON CONFLICT DO NOTHING
			 RETURNING id`,
			s.TaskID, s.ShardIndex, s.FilePath, s.PatchHash,
		)
	}
	br := d.pool.SendBatch(ctx, batch)
	defer br.Close()
	for _, s := range shards {
		if err := br.QueryRow().Scan(&s.ID); err != nil {
			return fmt.Errorf("create shard: %w", err)
		}
	}
	return nil
}

// GetShards returns all shards for a task ordered by shard_index.
func (d *DB) GetShards(ctx context.Context, taskID string) ([]*ReviewShard, error) {
	rows, err := d.pool.Query(ctx,
		`SELECT id, task_id, shard_index, file_path, patch_hash, status, tool_status, llm_status
		 FROM review_shard WHERE task_id=$1 ORDER BY shard_index`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var shards []*ReviewShard
	for rows.Next() {
		s := &ReviewShard{}
		if err := rows.Scan(&s.ID, &s.TaskID, &s.ShardIndex, &s.FilePath, &s.PatchHash,
			&s.Status, &s.ToolStatus, &s.LLMStatus); err != nil {
			return nil, err
		}
		shards = append(shards, s)
	}
	return shards, rows.Err()
}

// UpdateShardStatus updates the status fields of a shard.
func (d *DB) UpdateShardStatus(ctx context.Context, shardID, status, toolStatus, llmStatus string) error {
	_, err := d.pool.Exec(ctx,
		`UPDATE review_shard SET status=$1, tool_status=$2, llm_status=$3,
		        started_at=COALESCE(started_at, NOW()), finished_at=CASE WHEN $1='completed' THEN NOW() ELSE NULL END
		 WHERE id=$4`,
		status, toolStatus, llmStatus, shardID)
	return err
}

//ToolRun is the domain model for the tool_run table.
type ToolRun struct {
	ID          string
	TaskID      string
	ShardID     string
	ToolName    string
	Status      string
	ExitCode    *int
	RawOutputRef string
	Summary     string
	StartedAt   *time.Time
	FinishedAt  *time.Time
}

// CreateToolRun inserts a tool_run record and returns its ID.
func (d *DB) CreateToolRun(ctx context.Context, tr *ToolRun) error {
	return d.pool.QueryRow(ctx,
		`INSERT INTO tool_run (task_id, shard_id, tool_name, status, exit_code, raw_output_ref, summary, started_at, finished_at)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9) RETURNING id`,
		tr.TaskID, tr.ShardID, tr.ToolName, tr.Status, tr.ExitCode,
		tr.RawOutputRef, tr.Summary, tr.StartedAt, tr.FinishedAt,
	).Scan(&tr.ID)
}

// LLMCall is the domain model for the llm_call table.
type LLMCall struct {
	ID           string
	TaskID       string
	ShardID      string
	Model        string
	PromptRef    string
	ResponseRef  string
	InputTokens  int
	OutputTokens int
	CostUnits    int64
	Status       string
	StartedAt    *time.Time
	FinishedAt   *time.Time
}

// CreateLLMCall inserts an llm_call record.
func (d *DB) CreateLLMCall(ctx context.Context, lc *LLMCall) error {
	return d.pool.QueryRow(ctx,
		`INSERT INTO llm_call (task_id, shard_id, model, prompt_ref, response_ref,
		                       input_tokens, output_tokens, cost_units, status, started_at, finished_at)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11) RETURNING id`,
		lc.TaskID, lc.ShardID, lc.Model, lc.PromptRef, lc.ResponseRef,
		lc.InputTokens, lc.OutputTokens, lc.CostUnits, lc.Status, lc.StartedAt, lc.FinishedAt,
	).Scan(&lc.ID)
}

// ReviewComment is the domain model for the review_comment table.
type ReviewComment struct {
	ID            string
	TaskID        string
	ShardID       string
	FilePath      string
	LineNo        *int
	Body          string
	Confidence    string
	EvidenceJSON  []byte
	Source        string
	TraceID       string
	PublishStatus string
	DedupeKey     string
	CreatedAt     time.Time
	PublishedAt   *time.Time
}

// CreateComment inserts a ReviewComment, silently ignoring duplicate dedupe_key conflicts.
// Returns true if the comment was inserted (not a duplicate).
// On successful insert, c.ID and c.CreatedAt are populated from the RETURNING clause.
func (d *DB) CreateComment(ctx context.Context, c *ReviewComment) (bool, error) {
	err := d.pool.QueryRow(ctx,
		`INSERT INTO review_comment
		 (task_id, shard_id, file_path, line_no, body, confidence, evidence_json, source, trace_id, publish_status, dedupe_key)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
		 ON CONFLICT (dedupe_key) DO NOTHING
		 RETURNING id, created_at`,
		c.TaskID, c.ShardID, c.FilePath, c.LineNo, c.Body, c.Confidence,
		c.EvidenceJSON, c.Source, c.TraceID, c.PublishStatus, c.DedupeKey,
	).Scan(&c.ID, &c.CreatedAt)
	if err == pgx.ErrNoRows {
		// Conflict — duplicate, not inserted
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

//MarkCommentPublished updates publish_status and published_at.
func (d *DB) MarkCommentPublished(ctx context.Context, commentID string) error {
	_, err := d.pool.Exec(ctx,
		`UPDATE review_comment SET publish_status='published', published_at=NOW() WHERE id=$1`,
		commentID)
	return err
}

// GetCommentsByTask returns all comments for a task ordered by file_path, line_no.
func (d *DB) GetCommentsByTask(ctx context.Context, taskID string) ([]*ReviewComment, error) {
	rows, err := d.pool.Query(ctx,
		`SELECT id, task_id, shard_id, file_path, line_no, body, confidence, evidence_json,
		        source, trace_id, publish_status, dedupe_key, created_at, published_at
		 FROM review_comment WHERE task_id=$1 ORDER BY file_path, line_no NULLS LAST`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var comments []*ReviewComment
	for rows.Next() {
		c := &ReviewComment{}
		if err := rows.Scan(&c.ID, &c.TaskID, &c.ShardID, &c.FilePath, &c.LineNo, &c.Body,
			&c.Confidence, &c.EvidenceJSON, &c.Source, &c.TraceID,
			&c.PublishStatus, &c.DedupeKey, &c.CreatedAt, &c.PublishedAt); err != nil {
			return nil, err
		}
		comments = append(comments, c)
	}
	return comments, rows.Err()
}

// ListProcessingTasks returns all tasks with status='processing' for recovery.
func (d *DB) ListProcessingTasks(ctx context.Context) ([]*ReviewTask, error) {
	rows, err := d.pool.Query(ctx,
		`SELECT id, platform, repo, pr_number, base_sha, head_sha, status, trigger_mode,
		        budget_limit, budget_used, checkpoint_shard, COALESCE(error_message,''), created_at, updated_at
		 FROM review_task WHERE status='processing'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tasks []*ReviewTask
	for rows.Next() {
		t := &ReviewTask{}
		if err := rows.Scan(&t.ID, &t.Platform, &t.Repo, &t.PRNumber, &t.BaseSHA, &t.HeadSHA,
			&t.Status, &t.TriggerMode, &t.BudgetLimit, &t.BudgetUsed,
			&t.CheckpointShard, &t.ErrorMessage, &t.CreatedAt, &t.UpdatedAt); err != nil {
			return nil, err
		}
		tasks = append(tasks, t)
	}
	return tasks, rows.Err()
}

// TaskCommentCounts returns total high and reference comment counts for a task.
func (d *DB) TaskCommentCounts(ctx context.Context, taskID string) (high, reference int, err error) {
	rows, err := d.pool.Query(ctx,
		`SELECT confidence, COUNT(*) FROM review_comment WHERE task_id=$1 GROUP BY confidence`, taskID)
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var conf string
		var cnt int
		if err := rows.Scan(&conf, &cnt); err != nil {
			return 0, 0, err
		}
		if conf == "high" {
			high = cnt
		} else {
			reference = cnt
		}
	}
	return high, reference, rows.Err()
}

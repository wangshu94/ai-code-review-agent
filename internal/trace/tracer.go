package trace

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/codereview/agent/internal/store"
)

// TraceRecord links a comment to all its contributing artifacts.
type TraceRecord struct {
	TraceID         string   `json:"traceId"`
	TaskID string`json:"taskId"`
	ShardID         string   `json:"shardId"`
	FilePath        string   `json:"filePath"`
	ToolRunIDs      []string `json:"toolRunIds"`
	LLMCallID       string   `json:"llmCallId,omitempty"`
	DiffSnapshotRef string   `json:"diffSnapshotRef"`
	PromptRef       string   `json:"promptRef,omitempty"`
	ResponseRef     string   `json:"responseRef,omitempty"`
	CommentRef      string   `json:"commentRef"`
	Confidence      string   `json:"confidence"`
	PublishStatus   string   `json:"publishStatus"`
	CreatedAt       time.Time `json:"createdAt"`
}

// Writer persists trace artifacts to object storage.
type Writer struct {
	obj *store.ObjectStore
}

// NewWriter creates a trace Writer.
func NewWriter(obj *store.ObjectStore) *Writer {
	return &Writer{obj: obj}
}

// WriteTaskSummary persists a task summary JSON to object storage.
func (w *Writer) WriteTaskSummary(ctx context.Context, taskID string, summary interface{}) error {
	data, err := json.Marshal(summary)
	if err != nil {
		return err
	}
	return w.obj.PutJSON(ctx, store.KeyForTask(taskID), data)
}

// WriteDiffSnapshot stores a shard's sanitized patch in object storage.
func (w *Writer) WriteDiffSnapshot(ctx context.Context, taskID, shardID, filePath, patch string) error {
	payload := map[string]string{
		"shardId":  shardID,
		"filePath": filePath,
		"patch":    patch,
	}
	data, _ := json.Marshal(payload)
	return w.obj.PutJSON(ctx, store.KeyForDiffSnapshot(taskID, shardID), data)
}

// WriteToolOutput stores raw tool output in object storage.
func (w *Writer) WriteToolOutput(ctx context.Context, taskID, toolRunID, rawOutput string) error {
	return w.obj.PutText(ctx, store.KeyForToolOutput(taskID, toolRunID), rawOutput)
}

// WritePrompt stores an LLM prompt in object storage.
func (w *Writer) WritePrompt(ctx context.Context, taskID, llmCallID, prompt string) error {
	return w.obj.PutText(ctx, store.KeyForPrompt(taskID, llmCallID), prompt)
}

// WriteResponse stores an LLM response in object storage.
func (w *Writer) WriteResponse(ctx context.Context, taskID, llmCallID string, resp interface{}) error {
	data, err := json.Marshal(resp)
	if err != nil {
		return err
	}
	return w.obj.PutJSON(ctx, store.KeyForResponse(taskID, llmCallID), data)
}

// WriteComment stores a comment trace record in object storage.
func (w *Writer) WriteComment(ctx context.Context, taskID, commentID string, rec *TraceRecord) error {
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return w.obj.PutJSON(ctx, store.KeyForComment(taskID, commentID), data)
}

// WriteReport stores the final Markdown report in object storage.
func (w *Writer) WriteReport(ctx context.Context, taskID, report string) error {
	return w.obj.Put(ctx, store.KeyForReport(taskID), "text/markdown; charset=utf-8", []byte(report))
}

// GetReport retrieves the Markdown report from object storage.
func (w *Writer) GetReport(ctx context.Context, taskID string) (string, error) {
	data, err := w.obj.Get(ctx, store.KeyForReport(taskID))
	if err != nil {
		return "", fmt.Errorf("get report: %w", err)
	}
	return string(data), nil
}

// TraceIDForComment returns the trace ID for a comment.
func TraceIDForComment(commentID string) string {
	return fmt.Sprintf("trace-%s", commentID)
}

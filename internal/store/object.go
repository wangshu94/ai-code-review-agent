package store

import (
	"bytes"
	"context"
	"fmt"
	"io"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// ObjectStore wraps a MinIO/S3-compatible client.
type ObjectStore struct {
	client *minio.Client
	bucket string
}

// NewObjectStore creates a new ObjectStore connected to the given S3-compatible endpoint.
// endpoint should be host:port (e.g. "localhost:9000"). Pass empty string to use AWS S3 default.
func NewObjectStore(ctx context.Context, endpoint, region, accessKey, secretKey, bucket string) (*ObjectStore, error) {
	// minio-go uses host:port format; strip http:// or https:// prefix if present.
	host := endpoint
	useSSL := false
	if len(host) > 8 && host[:8] == "https://" {
		host = host[8:]
		useSSL = true
	} else if len(host) > 7 && host[:7] == "http://" {
		host = host[7:]
	}
	if host == "" {
		host = "s3.amazonaws.com"
		useSSL = true
	}

	client, err := minio.New(host, &minio.Options{
		Creds:credentials.NewStaticV4(accessKey, secretKey, ""),
		Secure: useSSL,
		Region: region,
	})
	if err != nil {
		return nil, fmt.Errorf("create minio client: %w", err)
	}

	// Ensure bucket exists.
	if err := ensureBucket(ctx, client, bucket, region); err != nil {
		return nil, err
	}
	return &ObjectStore{client: client, bucket: bucket}, nil
}

func ensureBucket(ctx context.Context, client *minio.Client, bucket, region string) error {
	exists, err := client.BucketExists(ctx, bucket)
	if err != nil {
		return fmt.Errorf("check bucket %s: %w", bucket, err)
	}
	if exists {
		return nil
	}
	if err := client.MakeBucket(ctx, bucket, minio.MakeBucketOptions{Region: region}); err != nil {
		return fmt.Errorf("create bucket %s: %w", bucket, err)
	}
	return nil
}

// Put uploads data under the given key.
func (o *ObjectStore) Put(ctx context.Context, key, contentType string, data []byte) error {
	_, err := o.client.PutObject(ctx, o.bucket, key,
		bytes.NewReader(data), int64(len(data)),
		minio.PutObjectOptions{ContentType: contentType},
	)
	if err != nil {
		return fmt.Errorf("put %s: %w", key, err)
	}
	return nil
}

// PutText is a convenience wrapper for plain text uploads.
func (o *ObjectStore) PutText(ctx context.Context, key, text string) error {
	return o.Put(ctx, key, "text/plain; charset=utf-8", []byte(text))
}

// PutJSON is a convenience wrapper for JSON uploads.
func (o *ObjectStore) PutJSON(ctx context.Context, key string, data []byte) error {
	return o.Put(ctx, key, "application/json", data)
}

// Get downloads an object and returns its bytes.
func (o *ObjectStore) Get(ctx context.Context, key string) ([]byte, error) {
	obj, err := o.client.GetObject(ctx, o.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, fmt.Errorf("get %s: %w", key, err)
	}
	defer obj.Close()
	data, err := io.ReadAll(obj)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", key, err)
	}
	return data, nil
}

// KeyForDiffSnapshot returns the object key for a shard's diff snapshot.
func KeyForDiffSnapshot(taskID, shardID string) string {
	return fmt.Sprintf("traces/%s/shards/%s.json", taskID, shardID)
}

// KeyForToolOutput returns the object key for a tool run's raw output.
func KeyForToolOutput(taskID, toolRunID string) string {
	return fmt.Sprintf("traces/%s/tools/%s.raw", taskID, toolRunID)
}

// KeyForPrompt returns the object key for an LLM call's prompt.
func KeyForPrompt(taskID, llmCallID string) string {
	return fmt.Sprintf("traces/%s/llm/%s/prompt.txt", taskID, llmCallID)
}

// KeyForResponse returns the object key for an LLM call's response.
func KeyForResponse(taskID, llmCallID string) string {
	return fmt.Sprintf("traces/%s/llm/%s/response.json", taskID, llmCallID)
}

// KeyForComment returns the object key for a comment's trace JSON.
func KeyForComment(taskID, commentID string) string {
	return fmt.Sprintf("traces/%s/comments/%s.json", taskID, commentID)
}

// KeyForReport returns the object key for the task's Markdown report.
func KeyForReport(taskID string) string {
	return fmt.Sprintf("traces/%s/report.md", taskID)
}

// KeyForTask returns the object key for the task summary JSON.
func KeyForTask(taskID string) string {
	return fmt.Sprintf("traces/%s/task.json", taskID)
}

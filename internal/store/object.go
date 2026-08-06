package store

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
)

// ObjectStore wraps an S3/MinIO client.
type ObjectStore struct {
	client *s3.Client
	bucket string
}

// NewObjectStore creates a new ObjectStore. endpoint is optional (for MinIO).
func NewObjectStore(ctx context.Context, endpoint, region, accessKey, secretKey, bucket string) (*ObjectStore, error) {
	var opts []func(*awsconfig.LoadOptions) error
	opts = append(opts, awsconfig.WithRegion(region))
	opts = append(opts, awsconfig.WithCredentialsProvider(
		credentials.NewStaticCredentialsProvider(accessKey, secretKey, ""),
	))
	cfg, err := awsconfig.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("load aws config: %w", err)
	}

	var s3Opts []func(*s3.Options)
	if endpoint != "" {
		s3Opts = append(s3Opts, func(o *s3.Options) {
			o.BaseEndpoint = aws.String(endpoint)
			o.UsePathStyle = true // required for MinIO
		})
	}
	client := s3.NewFromConfig(cfg, s3Opts...)

	// Ensure bucket exists.
	if err := ensureBucket(ctx, client, bucket, region); err != nil {
		return nil, err
	}
	return &ObjectStore{client: client, bucket: bucket}, nil
}

func ensureBucket(ctx context.Context, client *s3.Client, bucket, region string) error {
	_, err := client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(bucket)})
	if err == nil {
		return nil // already exists
	}
	_, err = client.CreateBucket(ctx, &s3.CreateBucketInput{
		Bucket: aws.String(bucket),
	})
	if err != nil && !strings.Contains(err.Error(), "BucketAlreadyOwnedByYou") {
		return fmt.Errorf("create bucket %s: %w", bucket, err)
	}
	return nil
}

// Put uploads data under the given key.
func (o *ObjectStore) Put(ctx context.Context, key, contentType string, data []byte) error {
	_, err := o.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:aws.String(o.bucket),
		Key:         aws.String(key),
		Body:        bytes.NewReader(data),
		ContentType: aws.String(contentType),
	})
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
	out, err := o.client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(o.bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		return nil, fmt.Errorf("get %s: %w", key, err)
	}
	defer out.Body.Close()
	return io.ReadAll(out.Body)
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

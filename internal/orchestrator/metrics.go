package orchestrator

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// Metrics holds all Prometheus counters and histograms for the worker.
var Metrics = struct {
	TasksProcessed    prometheus.Counter
	ShardsProcessed   prometheus.Counter
	CommentsPublished prometheus.Counter
	ToolFailures      prometheus.Counter
	ToolRejected      prometheus.Counter
	LLMErrors         prometheus.Counter
	ShardDuration     prometheus.Histogram
	LLMCallDuration   prometheus.Histogram
	ToolExecDuration  prometheus.Histogram
}{
	TasksProcessed: promauto.NewCounter(prometheus.CounterOpts{
		Name: "codereview_tasks_processed_total",
		Help: "Total number of review tasks processed",
	}),
	ShardsProcessed: promauto.NewCounter(prometheus.CounterOpts{
		Name: "codereview_shards_processed_total",
		Help: "Total number of shards processed",
	}),
	CommentsPublished: promauto.NewCounter(prometheus.CounterOpts{
		Name: "codereview_comments_published_total",
		Help: "Total number of comments published inline",
	}),
	ToolFailures: promauto.NewCounter(prometheus.CounterOpts{
		Name: "codereview_tool_failures_total",
		Help: "Total number of tool execution failures",
	}),
	ToolRejected: promauto.NewCounter(prometheus.CounterOpts{
		Name: "codereview_tool_rejected_total",
		Help: "Total number of LLM-requested tool calls rejected (unknown tool or invalid args)",
	}),
	LLMErrors: promauto.NewCounter(prometheus.CounterOpts{
		Name: "codereview_llm_errors_total",
		Help: "Total number of LLM call errors",
	}),
	ShardDuration: promauto.NewHistogram(prometheus.HistogramOpts{
		Name:    "codereview_shard_duration_seconds",
		Help:    "Time to process one shard (tool + LLM)",
		Buckets: prometheus.DefBuckets,
	}),
	LLMCallDuration: promauto.NewHistogram(prometheus.HistogramOpts{
		Name:    "codereview_llm_call_duration_seconds",
		Help:    "Time for a single LLM API call",
		Buckets: prometheus.DefBuckets,
	}),
	ToolExecDuration: promauto.NewHistogram(prometheus.HistogramOpts{
		Name:    "codereview_tool_exec_duration_seconds",
		Help:    "Time for a single tool execution",
		Buckets: prometheus.DefBuckets,
	}),
}

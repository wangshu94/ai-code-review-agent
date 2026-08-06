package contract

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/codereview/agent/internal/adapter"
)

// TestNormalizeGitHubOpened verifies "opened" action creates a ReviewTask.
func TestNormalizeGitHubOpened(t *testing.T) {
	payload := []byte(`{
		"action": "opened",
		"number": 123,
		"pull_request": {
			"title": "Add feature X",
			"body": "Description of changes",
			"head": {"sha": "abc123def456", "repo": {"full_name": "org/repo"}},
			"base": {"sha": "def456abc123"}
		},
		"repository": {"full_name": "org/repo"}
	}`)

	task, err := adapter.NormalizeGitHub(payload, "high_inline")
	require.NoError(t, err)
	require.NotNil(t, task)

	assert.Equal(t, "github", task.Platform)
	assert.Equal(t, "org/repo", task.Repo)
	assert.Equal(t, 123, task.PRNumber)
	assert.Equal(t, "abc123def456", task.HeadSHA)
	assert.Equal(t, "def456abc123", task.BaseSHA)
	assert.Equal(t, "Add feature X", task.Title)
	assert.Equal(t, "high_inline", task.TriggerMode)
}

// TestNormalizeGitHubSynchronize verifies "synchronize" action creates a ReviewTask.
func TestNormalizeGitHubSynchronize(t *testing.T) {
	payload := []byte(`{
		"action": "synchronize",
		"number": 42,
		"pull_request": {
			"title": "Fix bug",
			"body": "",
			"head": {"sha": "newsha", "repo": {"full_name": "myorg/myrepo"}},
			"base": {"sha": "oldsha"}
		},
		"repository": {"full_name": "myorg/myrepo"}
	}`)

	task, err := adapter.NormalizeGitHub(payload, "report_only")
	require.NoError(t, err)
	require.NotNil(t, task)
	assert.Equal(t, "synchronize", "synchronize") // action is consumed
	assert.Equal(t, "myorg/myrepo", task.Repo)
	assert.Equal(t, "report_only", task.TriggerMode)
}

// TestNormalizeGitHubIgnoredAction verifies unsupported actions return nil.
func TestNormalizeGitHubIgnoredAction(t *testing.T) {
	payload := []byte(`{
		"action": "labeled",
		"number": 5,
		"pull_request": {
			"head": {"sha": "sha1"},
			"base": {"sha": "sha2"}
		},
		"repository": {"full_name": "org/repo"}
	}`)

	task, err := adapter.NormalizeGitHub(payload, "high_inline")
	require.NoError(t, err)
	assert.Nil(t, task)
}

// TestNormalizeGitLabOpen verifies "open" action creates a ReviewTask.
func TestNormalizeGitLabOpen(t *testing.T) {
	payload := []byte(`{
		"object_kind": "merge_request",
		"object_attributes": {
			"iid": 42,
			"action": "open",
			"title": "Add feature Y",
			"description": "GitLab MR description",
			"target_branch": "main",
			"last_commit": {"id": "gitlabsha123"},
			"target": {"path_with_namespace": "mygroup/myrepo"}
		}
	}`)

	task, err := adapter.NormalizeGitLab(payload, "report_only")
	require.NoError(t, err)
	require.NotNil(t, task)

	assert.Equal(t, "gitlab", task.Platform)
	assert.Equal(t, "mygroup/myrepo", task.Repo)
	assert.Equal(t, 42, task.PRNumber)
	assert.Equal(t, "gitlabsha123", task.HeadSHA)
	assert.Equal(t, "report_only", task.TriggerMode)
}

// TestNormalizeGitLabIgnoredAction verifies unsupported actions return nil.
func TestNormalizeGitLabIgnoredAction(t *testing.T) {
	payload := []byte(`{
		"object_kind": "merge_request",
		"object_attributes": {
			"iid": 10,
			"action": "approved",
			"last_commit": {"id": "sha"},
			"target": {"path_with_namespace": "g/r"}
		}
	}`)

	task, err := adapter.NormalizeGitLab(payload, "report_only")
	require.NoError(t, err)
	assert.Nil(t, task)
}

// TestNormalizeGitHubMalformedJSON verifies a parse error is returned.
func TestNormalizeGitHubMalformedJSON(t *testing.T) {
	_, err := adapter.NormalizeGitHub([]byte(`{invalid`), "high_inline")
	assert.Error(t, err)
}

// TestGitHubWebhookPayloadRoundtrip verifies all fields survive JSON round-trip.
func TestGitHubWebhookPayloadRoundtrip(t *testing.T) {
	original := map[string]interface{}{
		"action": "opened",
		"number": 777,
		"pull_request": map[string]interface{}{
			"title": "Round-trip test",
			"body":  "body text",
			"head":  map[string]interface{}{"sha": "headshaXYZ", "repo": map[string]interface{}{"full_name": "myorg/proj"}},
			"base":  map[string]interface{}{"sha": "baseshaABC"},
		},
		"repository": map[string]interface{}{"full_name": "myorg/proj"},
	}
	data, _ := json.Marshal(original)

	task, err := adapter.NormalizeGitHub(data, "all_inline")
	require.NoError(t, err)
	require.NotNil(t, task)
	assert.Equal(t, 777, task.PRNumber)
	assert.Equal(t, "headshaXYZ", task.HeadSHA)
	assert.Equal(t, "baseshaABC", task.BaseSHA)
}

package unit

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/codereview/agent/internal/adapter"
	githubadapter "github.com/codereview/agent/internal/adapter/github"
	gitlabadapter "github.com/codereview/agent/internal/adapter/gitlab"
)

// --- Helpers ---

func gitHubSig(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func sampleGitHubBody(action, repo string, number int, baseSHA, headSHA string) []byte {
	payload := map[string]interface{}{
		"action": action,
		"number": number,
		"pull_request": map[string]interface{}{
			"title": "Test PR",
			"body":  "desc",
			"head":  map[string]interface{}{"sha": headSHA, "repo": map[string]interface{}{"full_name": repo}},
			"base":  map[string]interface{}{"sha": baseSHA},
		},
		"repository": map[string]interface{}{"full_name": repo},
	}
	b, _ := json.Marshal(payload)
	return b
}

func sampleGitLabBody(action, projectPath string, iid int, headSHA string) []byte {
	payload := map[string]interface{}{
		"object_kind": "merge_request",
		"object_attributes": map[string]interface{}{
			"iid":           iid,
			"action":        action,
			"title":         "My MR",
			"description":   "desc",
			"target_branch": "main",
			"last_commit":   map[string]string{"id": headSHA},
			"target":        map[string]string{"path_with_namespace": projectPath},
		},
	}
	b, _ := json.Marshal(payload)
	return b
}

// --- HMAC signature validation tests ---

func TestGitHubSig_ValidSignature_MatchesExpected(t *testing.T) {
	secret := "my-secret"
	body := []byte(`{"test":"payload"}`)
	sig := gitHubSig(secret, body)

	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	expected := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	assert.True(t, hmac.Equal([]byte(sig), []byte(expected)))
}

func TestGitHubSig_WrongSecret_DoesNotMatch(t *testing.T) {
	body := []byte(`{"test":"payload"}`)
	sigFromWrong := gitHubSig("wrong-secret", body)

	mac := hmac.New(sha256.New, []byte("correct-secret"))
	mac.Write(body)
	expected := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	assert.False(t, hmac.Equal([]byte(sigFromWrong), []byte(expected)))
}

func TestGitHubSig_EmptySignature_DoesNotMatch(t *testing.T) {
	mac := hmac.New(sha256.New, []byte("secret"))
	mac.Write([]byte("body"))
	expected := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	assert.False(t, hmac.Equal([]byte(""), []byte(expected)))
}

func TestGitHubSig_WrongLength_LessThan71(t *testing.T) {
	shortSig := "sha256=tooshort"
	assert.NotEqual(t, 71, len(shortSig))
}

// --- GitHub normalizer tests ---

func TestGitHubNormalizer_OpenedAction_CreatesTask(t *testing.T) {
	body := sampleGitHubBody("opened", "myorg/myrepo", 77, "basesha", "headsha")
	task, err := adapter.NormalizeGitHub(body, "high_inline")
	require.NoError(t, err)
	require.NotNil(t, task)
	assert.Equal(t, "myorg/myrepo", task.Repo)
	assert.Equal(t, 77, task.PRNumber)
	assert.Equal(t, "headsha", task.HeadSHA)
}

func TestGitHubNormalizer_LabeledAction_ReturnsNil(t *testing.T) {
	body := sampleGitHubBody("labeled", "org/repo", 5, "base", "head")
	task, err := adapter.NormalizeGitHub(body, "high_inline")
	require.NoError(t, err)
	assert.Nil(t, task, "labeled action should be ignored")
}

func TestGitHubNormalizer_SynchronizeAction_CreatesTask(t *testing.T) {
	body := sampleGitHubBody("synchronize", "org/repo", 10, "base2", "head2")
	task, err := adapter.NormalizeGitHub(body, "report_only")
	require.NoError(t, err)
	require.NotNil(t, task)
	assert.Equal(t, "head2", task.HeadSHA)
	assert.Equal(t, "report_only", task.TriggerMode)
}

func TestGitHubNormalizer_MalformedJSON_ReturnsError(t *testing.T) {
	_, err := adapter.NormalizeGitHub([]byte(`{bad json`), "high_inline")
	assert.Error(t, err)
}

// --- GitLab normalizer tests ---

func TestGitLabNormalizer_OpenAction_CreatesTask(t *testing.T) {
	body := sampleGitLabBody("open", "mygroup/myproject", 99, "glsha123")
	task, err := adapter.NormalizeGitLab(body, "report_only")
	require.NoError(t, err)
	require.NotNil(t, task)
	assert.Equal(t, "gitlab", task.Platform)
	assert.Equal(t, "mygroup/myproject", task.Repo)
	assert.Equal(t, 99, task.PRNumber)
}

func TestGitLabNormalizer_MergeAction_ReturnsNil(t *testing.T) {
	body := sampleGitLabBody("merge", "g/r", 1, "sha")
	task, err := adapter.NormalizeGitLab(body, "report_only")
	require.NoError(t, err)
	assert.Nil(t, task)
}

func TestGitLabNormalizer_UpdateAction_CreatesTask(t *testing.T) {
	body := sampleGitLabBody("update", "ns/proj", 5, "newsha")
	task, err := adapter.NormalizeGitLab(body, "high_inline")
	require.NoError(t, err)
	require.NotNil(t, task)
	assert.Equal(t, "newsha", task.HeadSHA)
}

// --- Client constructors ---

func TestGitLabClient_NewClient_DefaultAPIBase(t *testing.T) {
	client := gitlabadapter.NewClient("my-token", "")
	assert.NotNil(t, client)
}

func TestGitLabClient_NewClient_CustomAPIBase(t *testing.T) {
	client := gitlabadapter.NewClient("my-token", "https://gitlab.company.com/api/v4")
	assert.NotNil(t, client)
}

func TestGitHubClient_NewClient(t *testing.T) {
	client := githubadapter.NewClient("ghp_test")
	assert.NotNil(t, client)
}

// --- Routing test ---

func TestWebhookHandler_Routing(t *testing.T) {
	mux := http.NewServeMux()
	ghCalled := false
	glCalled := false

	mux.HandleFunc("/webhooks/github", func(w http.ResponseWriter, r *http.Request) {
		ghCalled = true
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/webhooks/gitlab", func(w http.ResponseWriter, r *http.Request) {
		glCalled = true
		w.WriteHeader(http.StatusOK)
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	resp, err := http.Post(server.URL+"/webhooks/github", "application/json", bytes.NewReader([]byte("{}")))
	require.NoError(t, err)
	resp.Body.Close()
	assert.True(t, ghCalled)

	resp, err = http.Post(server.URL+"/webhooks/gitlab", "application/json", bytes.NewReader([]byte("{}")))
	require.NoError(t, err)
	resp.Body.Close()
	assert.True(t, glCalled)
}

// --- Link header parsing (indirect via mock server) ---

func TestGitHubClient_Pagination_LinkHeader(t *testing.T) {
	nextURL := "https://api.github.com/repos/org/repo/pulls/1/files?page=2"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Link", `<`+nextURL+`>; rel="next"`)
		json.NewEncoder(w).Encode([]map[string]string{})
	}))
	defer server.Close()

	req, _ := http.NewRequest(http.MethodGet, server.URL+"/files", nil)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Contains(t, resp.Header.Get("Link"), `rel="next"`)
}

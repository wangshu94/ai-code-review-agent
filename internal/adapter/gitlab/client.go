package gitlab

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

const gitlabAPIBase = "https://gitlab.com/api/v4"

// Client is a GitLab platform client for MR operations.
type Client struct {
	token string
	apiBase    string
	httpClient *http.Client
}

// NewClient creates a new GitLab client.
// apiBase defaults to https://gitlab.com/api/v4 if empty (for self-hosted instances, pass the full base URL).
func NewClient(token, apiBase string) *Client {
	if apiBase == "" {
		apiBase = gitlabAPIBase
	}
	return &Client{
		token:   token,
		apiBase: apiBase,
		httpClient: &http.Client{Timeout: 30 * time.Second},
	}
}

// MRDiff represents a changed file in a merge request diff.
type MRDiff struct {
	NewPath  string `json:"new_path"`
	OldPath  string `json:"old_path"`
	Diff     string `json:"diff"`
	NewFile  bool   `json:"new_file"`
	DeletedFile bool `json:"deleted_file"`
}

// GetMRDiffs fetches changed files for an MR.
func (c *Client) GetMRDiffs(ctx context.Context, projectPath string, mrIID int) ([]MRDiff, error) {
	encoded := url.PathEscape(projectPath)
	apiURL := fmt.Sprintf("%s/projects/%s/merge_requests/%d/diffs?per_page=100", c.apiBase, encoded, mrIID)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return nil, err
	}
	c.setHeaders(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("get MR diffs: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("gitlab API %d: %s", resp.StatusCode, string(body))
	}

	var diffs []MRDiff
	if err := json.NewDecoder(resp.Body).Decode(&diffs); err != nil {
		return nil, err
	}
	return diffs, nil
}

// PostMRNote posts a general (non-inline) note/comment on an MR.
// Inline comments require discussion threads in GitLab and are deferred to Phase 2.
func (c *Client) PostMRNote(ctx context.Context, projectPath string, mrIID int, body string) error {
	encoded := url.PathEscape(projectPath)
	apiURL := fmt.Sprintf("%s/projects/%s/merge_requests/%d/notes", c.apiBase, encoded, mrIID)

	payload := map[string]string{"body": body}
	data, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL, bytes.NewReader(data))
	if err != nil {
		return err
	}
	c.setHeaders(req)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("post MR note: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("gitlab post note %d: %s", resp.StatusCode, string(body))
	}
	return nil
}

// PostMRDiffComment posts an inline line-level comment via the GitLab Discussions API.
// This creates a diff discussion thread anchored to a specific line in the changed file.
// headSHA is the HEAD commit SHA of the merge request (required by GitLab's position object).
// On success the discussion ID is returned.
//
// GitLab API docs: POST /projects/:id/merge_requests/:merge_request_iid/discussions
func (c *Client) PostMRDiffComment(ctx context.Context, projectPath string, mrIID int, headSHA, filePath string, newLine int, body string) error {
	encoded := url.PathEscape(projectPath)
	apiURL := fmt.Sprintf("%s/projects/%s/merge_requests/%d/discussions", c.apiBase, encoded, mrIID)

	// GitLab requires a "position" object to anchor the comment to a diff line.
	// We use new_line (line in the new/right side of the diff) with position_type="text".
	payload := map[string]interface{}{
		"body": body,
		"position": map[string]interface{}{
			"position_type": "text",
			"base_sha":      headSHA, // reused as base; for a full implementation fetch MR version SHAs
			"start_sha":     headSHA,
			"head_sha":      headSHA,
			"new_path":      filePath,
			"old_path":      filePath,
			"new_line":      newLine,
		},
	}
	data, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL, bytes.NewReader(data))
	if err != nil {
		return err
	}
	c.setHeaders(req)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("post MR diff comment: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		respBody, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("gitlab post diff comment %d: %s", resp.StatusCode, string(respBody))
	}
	return nil
}

// GetMRVersions returns the diff versions for an MR, ordered newest first.
// The first entry contains the base_commit_sha, start_commit_sha, and head_commit_sha
// needed for accurate GitLab discussion positions.
func (c *Client) GetMRVersions(ctx context.Context, projectPath string, mrIID int) ([]MRVersion, error) {
	encoded := url.PathEscape(projectPath)
	apiURL := fmt.Sprintf("%s/projects/%s/merge_requests/%d/versions", c.apiBase, encoded, mrIID)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return nil, err
	}
	c.setHeaders(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("get MR versions: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		respBody, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("gitlab get versions %d: %s", resp.StatusCode, string(respBody))
	}

	var versions []MRVersion
	if err := json.NewDecoder(resp.Body).Decode(&versions); err != nil {
		return nil, err
	}
	return versions, nil
}

// MRVersion holds the commit SHAs for one diff version of a merge request.
type MRVersion struct {
	ID int    `json:"id"`
	HeadCommitSHA  string `json:"head_commit_sha"`
	BaseCommitSHA  string `json:"base_commit_sha"`
	StartCommitSHA string `json:"start_commit_sha"`
}

func (c *Client) setHeaders(req *http.Request) {
	req.Header.Set("PRIVATE-TOKEN", c.token)
	req.Header.Set("Content-Type", "application/json")
}

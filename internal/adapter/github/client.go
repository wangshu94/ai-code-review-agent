package github

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

const githubAPIBase = "https://api.github.com"

// Client is a GitHub platform client for PR operations.
type Client struct {
	token string
	httpClient *http.Client
}

// NewClient creates a new GitHub client with the given personal access token.
func NewClient(token string) *Client {
	return &Client{
		token: token,
		httpClient: &http.Client{Timeout: 30 * time.Second},
	}
}

// PRFile represents a changed file in a pull request.
type PRFile struct {
	Filename string `json:"filename"`
	Patch    string `json:"patch"`
	Status   string `json:"status"` // "added", "modified", "removed"
}

// GetPRFiles fetches the list of changed files (with patches) for a PR.
func (c *Client) GetPRFiles(ctx context.Context, repo string, prNumber int) ([]PRFile, error) {
	url := fmt.Sprintf("%s/repos/%s/pulls/%d/files?per_page=100", githubAPIBase, repo, prNumber)
	var allFiles []PRFile
	for url != "" {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		c.setHeaders(req)

		resp, err := c.httpClient.Do(req)
		if err != nil {
			return nil, fmt.Errorf("get PR files: %w", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(resp.Body)
			return nil, fmt.Errorf("github API %d: %s", resp.StatusCode, string(body))
		}
		var files []PRFile
		if err := json.NewDecoder(resp.Body).Decode(&files); err != nil {
			return nil, err
		}
		allFiles = append(allFiles, files...)

		// Handle pagination via Link header
		url = extractNextLink(resp.Header.Get("Link"))
	}
	return allFiles, nil
}

// PostInlineComment posts a review comment on a specific line of a PR.
func (c *Client) PostInlineComment(ctx context.Context, repo string, prNumber int, commitID, path string, line int, body string) error {
	url := fmt.Sprintf("%s/repos/%s/pulls/%d/comments", githubAPIBase, repo, prNumber)
	payload := map[string]interface{}{
		"body":      body,
		"commit_id": commitID,
		"path":      path,
		"line":      line,
		"side":      "RIGHT",
	}
	data, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(data))
	if err != nil {
		return err
	}
	c.setHeaders(req)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("post inline comment: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("github post comment %d: %s", resp.StatusCode, string(body))
	}
	return nil
}

// PostPRComment posts a general (non-inline) comment on a PR.
func (c *Client) PostPRComment(ctx context.Context, repo string, prNumber int, body string) error {
	url := fmt.Sprintf("%s/repos/%s/issues/%d/comments", githubAPIBase, repo, prNumber)
	payload := map[string]string{"body": body}
	data, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(data))
	if err != nil {
		return err
	}
	c.setHeaders(req)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("post PR comment: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("github issue comment %d: %s", resp.StatusCode, string(body))
	}
	return nil
}

func (c *Client) setHeaders(req *http.Request) {
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
}

// PRInfo holds the metadata needed for workspace checkout.
type PRInfo struct {
	CloneURL   string // HTTPS clone URL of the head repo
	HeadBranch string // head branch name (head.ref)
	HeadSHA    string // head commit SHA
}

// GetPRInfo fetches the clone URL and head branch for a PR.
// This is used by the workspace checkout to clone the PR branch.
func (c *Client) GetPRInfo(ctx context.Context, repo string, prNumber int) (*PRInfo, error) {
	url := fmt.Sprintf("%s/repos/%s/pulls/%d", githubAPIBase, repo, prNumber)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	c.setHeaders(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("get PR info: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("github PR info %d: %s", resp.StatusCode, string(body))
	}

	var pr struct {
		Head struct {
			SHA string `json:"sha"`
			Ref string `json:"ref"` // branch name
			Repo struct {
				CloneURL string `json:"clone_url"`
			} `json:"repo"`
		} `json:"head"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&pr); err != nil {
		return nil, fmt.Errorf("decode PR info: %w", err)
	}
	return &PRInfo{
		CloneURL:   pr.Head.Repo.CloneURL,
		HeadBranch: pr.Head.Ref,
		HeadSHA:    pr.Head.SHA,
	}, nil
}

// extractNextLink parses the "next" URL from a GitHub Link header.
func extractNextLink(linkHeader string) string {
	for _, part := range bytes.Split([]byte(linkHeader), []byte(",")) {
		parts := bytes.SplitN(part, []byte(";"), 2)
		if len(parts) == 2 && bytes.Contains(parts[1], []byte(`rel="next"`)) {
			url := bytes.TrimSpace(parts[0])
			url = bytes.Trim(url, "<>")
			return string(url)
		}
	}
	return ""
}

package adapter

import (
	"encoding/json"
	"fmt"
)

// ReviewTask is the unified internal representation of a PR/MR review request.
type ReviewTask struct {
	Platform string // "github" or "gitlab"
	Repo        string // "org/repo"
	PRNumber    int
	BaseSHA     string
	HeadSHA     string
	Title       string
	Description string
	TriggerMode string // "high_inline", "report_only", "all_inline"
}

// --- GitHub payload structures ---

// GitHubPREvent is the top-level structure of a GitHub pull_request webhook event.
type GitHubPREvent struct {
	Action      string         `json:"action"`
	Number      int            `json:"number"`
	PullRequest GitHubPR       `json:"pull_request"`
	Repository GitHubRepo     `json:"repository"`
}

// GitHubPR is the pull_request object in a GitHub event.
type GitHubPR struct {
	Title string `json:"title"`
	Body  string        `json:"body"`
	Head  GitHubCommit  `json:"head"`
	Base  GitHubCommit  `json:"base"`
}

// GitHubCommit holds SHA and repo info for head/base.
type GitHubCommit struct {
	SHA  string     `json:"sha"`
	Repo GitHubRepo `json:"repo"`
}

// GitHubRepo holds repository metadata.
type GitHubRepo struct {
	FullName string `json:"full_name"`
}

// NormalizeGitHub converts a raw GitHub PR webhook payload into a ReviewTask.
// Returns an error if the action is not one of: opened, synchronize, reopened.
func NormalizeGitHub(payload []byte, defaultMode string) (*ReviewTask, error) {
	var event GitHubPREvent
	if err := json.Unmarshal(payload, &event); err != nil {
		return nil, fmt.Errorf("unmarshal github event: %w", err)
	}
	switch event.Action {
	case "opened", "synchronize", "reopened":
	default:
		return nil, nil // unsupported action; caller should return200 ignored
	}
	if event.Number == 0 || event.PullRequest.Head.SHA == "" || event.PullRequest.Base.SHA == "" {
		return nil, fmt.Errorf("missing required fields in github PR event")
	}
	return &ReviewTask{
		Platform:    "github",
		Repo:        event.Repository.FullName,
		PRNumber:    event.Number,
		BaseSHA:     event.PullRequest.Base.SHA,
		HeadSHA:     event.PullRequest.Head.SHA,
		Title:       event.PullRequest.Title,
		Description: event.PullRequest.Body,
		TriggerMode: defaultMode,
	}, nil
}

// --- GitLab payload structures ---

// GitLabMREvent is the top-level structure of a GitLab merge_request webhook event.
type GitLabMREvent struct {
	ObjectKind       string           `json:"object_kind"`
	ObjectAttributes GitLabMRAttribs  `json:"object_attributes"`
}

// GitLabMRAttribs holds merge request attributes.
type GitLabMRAttribs struct {
	IID        int              `json:"iid"`
	Action     string           `json:"action"`
	Title      string           `json:"title"`
	Description string          `json:"description"`
	TargetBranch string         `json:"target_branch"`
	LastCommit GitLabCommit     `json:"last_commit"`
	Target     GitLabNamespace  `json:"target"`
}

// GitLabCommit holds the latest commit info.
type GitLabCommit struct {
	ID string `json:"id"`
}

// GitLabNamespace holds the project namespace.
type GitLabNamespace struct {
	PathWithNamespace string `json:"path_with_namespace"`
}

// NormalizeGitLab converts a raw GitLab MR webhook payload into a ReviewTask.
// Returns nil, nil for unsupported actions.
func NormalizeGitLab(payload []byte, defaultMode string) (*ReviewTask, error) {
	var event GitLabMREvent
	if err := json.Unmarshal(payload, &event); err != nil {
		return nil, fmt.Errorf("unmarshal gitlab event: %w", err)
	}
	switch event.ObjectAttributes.Action {
	case "open", "update", "reopen":
	default:
		return nil, nil // unsupported action
	}
	if event.ObjectAttributes.IID == 0 || event.ObjectAttributes.LastCommit.ID == "" {
		return nil, fmt.Errorf("missing required fields in gitlab MR event")
	}
	return &ReviewTask{
		Platform:    "gitlab",
		Repo:        event.ObjectAttributes.Target.PathWithNamespace,
		PRNumber:    event.ObjectAttributes.IID,
		BaseSHA:     event.ObjectAttributes.TargetBranch, // GitLab uses branch name; head SHA is enough for routing
		HeadSHA:     event.ObjectAttributes.LastCommit.ID,
		Title:       event.ObjectAttributes.Title,
		Description: event.ObjectAttributes.Description,
		TriggerMode: defaultMode,
	}, nil
}

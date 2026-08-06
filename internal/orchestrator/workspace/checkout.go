// Package workspace provides helpers for checking out a PR branch into a
// temporary directory so that tools like tsc and eslint can run against
// the full project source tree.
package workspace

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// CheckoutResult holds the outcome of a workspace checkout attempt.
type CheckoutResult struct {
	Dir string // absolute path to the temp directory; empty on failure
	Success bool
	Output  string // combined stdout+stderr from git clone (useful for logging)
}

// Checkout shallow-clones branchRef of repoURL into a fresh os.MkdirTemp directory.
// On success, Dir is populated and Success is true.
// On failure, Dir is empty and the temp directory has been removed.
// The caller MUST call Delete(result.Dir) when finished — typically via defer.
func Checkout(ctx context.Context, repoURL, branchRef, taskID string) *CheckoutResult {
	prefix := "cr-ws-"
	if len(taskID) >= 8 {
		prefix = "cr-ws-" + taskID[:8] + "-"
	}

	dir, err := os.MkdirTemp("", prefix+"*")
	if err != nil {
		return &CheckoutResult{Output: fmt.Sprintf("MkdirTemp: %v", err)}
	}

	cmd := exec.CommandContext(ctx, "git", "clone",
		"--depth=1",
		"--branch", branchRef,
		"--single-branch",
		repoURL, dir,
	)
	cmd.Env = os.Environ() // inherit GITHUB_TOKEN, GIT_* etc. from process env

	out, runErr := cmd.CombinedOutput()
	if runErr != nil {
		_ = os.RemoveAll(dir) // clean up the empty temp dir on failure
		return &CheckoutResult{Output: string(out)}
	}
	return &CheckoutResult{Dir: dir, Success: true, Output: string(out)}
}

// Delete removes the temporary workspace directory.
// Safe to call with an empty string (no-op).
func Delete(dir string) error {
	if dir == "" {
		return nil
	}
	return os.RemoveAll(dir)
}

// InjectToken rewrites an HTTPS clone URL to embed a personal access token:
//
//	https://github.com/org/repo.git  →  https://TOKEN@github.com/org/repo.git
//
// Returns the original URL unchanged if token is empty or URL is not HTTPS.
func InjectToken(cloneURL, token string) string {
	if token == "" || !strings.HasPrefix(cloneURL, "https://") {
		return cloneURL
	}
	return "https://" + token + "@" + cloneURL[len("https://"):]
}

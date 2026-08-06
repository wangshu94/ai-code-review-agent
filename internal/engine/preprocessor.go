package engine

import (
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

// Shard represents one file's diff extracted from a PR.
type Shard struct {
	FilePath       string
	Language       string // detected from file extension
	Patch          string // sanitized unified diff hunk(s)
	PatchHash      string // SHA256 of the sanitized patch
	RedactedCount  int    // number of secrets redacted
}

// secretPatterns is the list of regex patterns used to detect and redact secrets.
var secretPatterns = []*regexp.Regexp{
	// API key prefixes
	regexp.MustCompile(`(?i)(sk|ghp|glpat|AKIA|AIza|xox[baprs]|eyJ)[A-Za-z0-9_\-]{16,}`),
	// Private key headers
	regexp.MustCompile(`-----BEGIN [A-Z]+PRIVATE KEY-----[\s\S]*?-----END [A-Z ]+PRIVATE KEY-----`),
	// Authorization headers
	regexp.MustCompile(`(?i)(Authorization|Bearer|Token):\s*[A-Za-z0-9_\-\.]{20,}`),
	// Connection strings with credentials
	regexp.MustCompile(`[a-z]+://[^:\s]+:[^@\s]+@[^\s]+`),
	// Long random-looking strings (base64-ish, 32+ chars)
	regexp.MustCompile(`[A-Za-z0-9+/]{32,}={0,2}`),
}

const redactionPlaceholder = "[REDACTED_SECRET]"

// redactSecrets replaces all detected secret patterns in text.
// Returns the sanitized text and the number of replacements made.
func redactSecrets(text string) (string, int) {
	count := 0
	for _, re := range secretPatterns {
		replaced := re.ReplaceAllStringFunc(text, func(match string) string {
			count++
			return redactionPlaceholder
		})
		text = replaced
	}
	return text, count
}

// languageFromExtension maps common file extensions to language names.
func languageFromExtension(ext string) string {
	switch strings.ToLower(ext) {
	case ".ts", ".tsx":
		return "typescript"
	case ".js", ".jsx", ".mjs", ".cjs":
		return "javascript"
	case ".go":
		return "go"
	case ".py":
		return "python"
	case ".rb":
		return "ruby"
	case ".rs":
		return "rust"
	case ".java":
		return "java"
	case ".cs":
		return "csharp"
	case ".cpp", ".cc", ".cxx":
		return "cpp"
	case ".c":
		return "c"
	case ".kt":
		return "kotlin"
	case ".swift":
		return "swift"
	default:
		return "unknown"
	}
}

// parsePatchFile is a minimal unified diff parser that extracts per-file patches.
// It splits on "diff --git" or "--- a/" boundary lines.
type filePatch struct {
	filePath string
	content  strings.Builder
}

// SplitDiff parses a unified diff string and splits it into per-file shards.
// Each shard's patch is sanitized for secrets.
func SplitDiff(diff string) ([]*Shard, error) {
	lines := strings.Split(diff, "\n")
	var patches []*filePatch
	var current *filePatch

	for _, line := range lines {
		if strings.HasPrefix(line, "diff --git ") {
			if current != nil {
				patches = append(patches, current)
			}
			current = &filePatch{}
			// Extract file path from "diff --git a/path b/path" — take b/path
			parts := strings.Fields(line)
			if len(parts) >= 4 {
				bPath := strings.TrimPrefix(parts[3], "b/")
				current.filePath = bPath
			}
		}
		if current != nil {
			current.content.WriteString(line)
			current.content.WriteString("\n")
		}
	}
	if current != nil {
		patches = append(patches, current)
	}

	var shards []*Shard
	for _, p := range patches {
		if p.filePath == "" {
			continue
		}
		rawPatch := p.content.String()
		if strings.TrimSpace(rawPatch) == "" {
			continue
		}
		sanitized, redacted := redactSecrets(rawPatch)
		hash := fmt.Sprintf("%x", sha256.Sum256([]byte(sanitized)))
		ext := filepath.Ext(p.filePath)
		shards = append(shards, &Shard{
			FilePath:      p.filePath,
			Language:      languageFromExtension(ext),
			Patch:         sanitized,
			PatchHash:     hash[:16], // first 16 hex chars for DB storage
			RedactedCount: redacted,
		})
	}
	return shards, nil
}

// TruncatePatch trims a patch to at most maxLines diff lines while preserving hunk headers.
func TruncatePatch(patch string, maxLines int) string {
	lines := strings.Split(patch, "\n")
	if len(lines) <= maxLines {
		return patch
	}
	return strings.Join(lines[:maxLines], "\n") + "\n[... truncated ...]"
}

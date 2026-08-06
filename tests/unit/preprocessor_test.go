package unit

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/codereview/agent/internal/engine"
)

func TestSplitDiff_BasicTypeScriptFile(t *testing.T) {
	diff := `diff --git a/src/user.ts b/src/user.ts
--- a/src/user.ts
+++ b/src/user.ts
@@ -1,5 +1,7 @@
 function getUser(): string | undefined {
     return undefined;
 }
-const user = getUser();
+const user = getUser()
+console.log(user.name); // possible null dereference
`
	shards, err := engine.SplitDiff(diff)
	require.NoError(t, err)
	assert.Len(t, shards, 1)
	assert.Equal(t, "src/user.ts", shards[0].FilePath)
	assert.Equal(t, "typescript", shards[0].Language)
	assert.NotEmpty(t, shards[0].PatchHash)
}

func TestSplitDiff_MultipleFiles(t *testing.T) {
	diff := `diff --git a/src/a.ts b/src/a.ts
--- a/src/a.ts
+++ b/src/a.ts
@@ -1,3 +1,3 @@
+export const x = 1;
diff --git a/src/b.go b/src/b.go
--- a/src/b.go
+++ b/src/b.go
@@ -1,3 +1,3 @@
+package main
`
	shards, err := engine.SplitDiff(diff)
	require.NoError(t, err)
	assert.Len(t, shards, 2)
	assert.Equal(t, "typescript", shards[0].Language)
	assert.Equal(t, "go", shards[1].Language)
}

func TestSplitDiff_SecretRedaction(t *testing.T) {
	diff := `diff --git a/config.py b/config.py
--- a/config.py
+++ b/config.py
@@ -1,3 +1,4 @@
+API_KEY = "sk-1234567890abcdef1234567890abcdef"
+TOKEN = "ghp_abcdefghijklmnopqrstuvwxyz123456"
`
	shards, err := engine.SplitDiff(diff)
	require.NoError(t, err)
	require.Len(t, shards, 1)
	assert.Greater(t, shards[0].RedactedCount, 0)
	assert.NotContains(t, shards[0].Patch, "sk-1234567890abcdef")
	assert.NotContains(t, shards[0].Patch, "ghp_abcdefghijklmnopqrstuvwxyz")
	assert.Contains(t, shards[0].Patch, "[REDACTED_SECRET]")
}

func TestSplitDiff_EmptyDiff(t *testing.T) {
	shards, err := engine.SplitDiff("")
	require.NoError(t, err)
	assert.Empty(t, shards)
}

func TestTruncatePatch_UnderLimit(t *testing.T) {
	patch := "line1\nline2\nline3"
	assert.Equal(t, patch, engine.TruncatePatch(patch, 100))
}

func TestTruncatePatch_OverLimit(t *testing.T) {
	lines := make([]string, 20)
	for i := range lines {
		lines[i] = "some code line"
	}
	patch := strings.Join(lines, "\n")
	result := engine.TruncatePatch(patch, 5)
	assert.Contains(t, result, "[... truncated ...]")
	assert.Less(t, len(strings.Split(result, "\n")), 20)
}

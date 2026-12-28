package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func messagesFileForTest(t *testing.T, lines ...any) string {
	t.Helper()
	var content bytes.Buffer
	for _, line := range lines {
		if text, ok := line.(string); ok {
			content.WriteString(text + "\n")
			continue
		}
		data, err := json.Marshal(line)
		if err != nil {
			t.Fatal(err)
		}
		content.Write(append(data, '\n'))
	}
	path := filepath.Join(t.TempDir(), "messages.jsonl")
	if err := os.WriteFile(path, content.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// The tests here have no AI settings, so any use of the built-in AI fails.
func withoutAISettingsForTest(t *testing.T) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("GIT_WRANGLER_AI_API_KEY", "")
	t.Setenv("NO_COLOR", "1")
}

func TestRewriteCommitsWithSuppliedMessages(t *testing.T) {
	requireGitFilterRepoForTest(t)
	withoutAISettingsForTest(t)
	dir := twoAuthorRepositoryForTest(t)
	mine := strings.TrimSpace(runGitForTest(t, dir, "rev-parse", "HEAD~1"))
	theirs := strings.TrimSpace(runGitForTest(t, dir, "rev-parse", "HEAD"))
	file := messagesFileForTest(t,
		suppliedMessage{Path: dir, Commit: mine, Message: "feat(ui): add mine\n\nWhy it matters."},
		"",
		suppliedMessage{Path: dir + "/", Commit: theirs[:10], Message: "theirs, reworded"},
	)

	doc := runJSONForTest(t, "rewrite-commits", "--messages", file, "--repo", dir, "--dry-run")
	if !doc.OK || doc.Summary["planned"] != 1 || doc.Repositories[0].Commits != 2 {
		t.Fatalf("plan = %+v", doc)
	}
	if got, want := doc.Repositories[0].Messages[0], (messageChange{
		Commit: mine,
		From:   "mine\n\nCo-authored-by: Bot <bot@example.test>",
		To:     "feat(ui): add mine\n\nWhy it matters.\n\nCo-authored-by: Bot <bot@example.test>",
	}); got != want {
		t.Fatalf("message = %+v, want %+v", got, want)
	}
	if !strings.Contains(strings.Join(doc.Warnings, "\n"), "1 of 2 messages are not in Conventional Commits format") {
		t.Fatalf("warnings = %v", doc.Warnings)
	}

	// The author filter leaves the other commit alone.
	doc = runJSONForTest(t, "rewrite-commits", "--messages", file, "--repo", dir, "--author", "me@example.test", "--remove-coauthors", "--yes")
	if !doc.OK || doc.Summary["changed"] != 1 || doc.Repositories[0].Commits != 1 || !strings.Contains(strings.Join(doc.Warnings, "\n"), "1 message is left out") {
		t.Fatalf("result = %+v", doc)
	}
	if got := runGitForTest(t, dir, "log", "-1", "--format=%B", "HEAD~1"); strings.TrimSpace(got) != "feat(ui): add mine\n\nWhy it matters." {
		t.Fatalf("rewritten message = %q", got)
	}
	if got := runGitForTest(t, dir, "log", "-1", "--format=%s"); strings.TrimSpace(got) != "theirs" {
		t.Fatalf("commit of another author = %q", got)
	}

	// Hashes changed, so the old file no longer fits. It must not be applied in part.
	doc = runJSONForTest(t, "rewrite-commits", "--messages", file, "--repo", dir, "--yes")
	if doc.OK || doc.Error.Code != codeInvalidUsage || !strings.Contains(doc.Error.Message, "2 lines are invalid") || !strings.Contains(doc.Error.Message, "hashes change with every rewrite") {
		t.Fatalf("stale file = %+v", doc)
	}

	if doc = runJSONForTest(t, "rollback-rewrites", "--repo", dir, "--yes"); !doc.OK {
		t.Fatalf("rollback = %+v", doc)
	}
	if got := strings.TrimSpace(runGitForTest(t, dir, "rev-parse", "HEAD")); got != theirs {
		t.Fatalf("HEAD after rollback = %s, want %s", got, theirs)
	}
}

func TestSuppliedMessagesReportEveryBadLine(t *testing.T) {
	requireGitFilterRepoForTest(t)
	withoutAISettingsForTest(t)
	dir := twoAuthorRepositoryForTest(t)
	head := strings.TrimSpace(runGitForTest(t, dir, "rev-parse", "HEAD"))
	for _, tc := range []struct {
		name  string
		args  []string
		lines []any
		want  []string
	}{
		{
			name:  "shape",
			lines: []any{"nonsense", `{"commit":"abc","message":"x"}`, `{"path":".","commit":"abc"}`, `["path"]`},
			want:  []string{"4 lines are invalid", "line 1: not a JSON object", "line 2: path is missing", "line 3: message is missing", "line 4: not a JSON object"},
		},
		{
			name: "references",
			lines: []any{
				suppliedMessage{Path: dir, Commit: head, Message: "one"},
				suppliedMessage{Path: dir, Commit: head[:8], Message: "two"},
				suppliedMessage{Path: dir, Commit: strings.Repeat("0", 40), Message: "three"},
			},
			want: []string{"2 lines are invalid", "line 2: commit " + head[:8] + " already has a message on line 1", "line 3: commit 0000"},
		},
		{
			name:  "missing commit and unknown path",
			lines: []any{suppliedMessage{Path: dir, Message: "one"}, suppliedMessage{Path: filepath.Join(dir, "missing"), Commit: head, Message: "two"}},
			want:  []string{"line 1: commit is missing", "line 2: ", "is not a target repository"},
		},
		{name: "empty", want: []string{"contains no messages"}},
		{name: "built-in AI options", args: []string{"--batch-size", "5"}, want: []string{"--batch-size belongs to the built-in AI"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{"rewrite-commits", "--repo", dir, "--no-fetch", "--yes", "--messages", messagesFileForTest(t, tc.lines...)}, tc.args...)
			doc := runJSONForTest(t, args...)
			if doc.OK || doc.Error == nil || doc.Error.Code != codeInvalidUsage {
				t.Fatalf("result = %+v", doc)
			}
			for _, want := range tc.want {
				if !strings.Contains(doc.Error.Message, want) {
					t.Fatalf("missing %q in:\n%s", want, doc.Error.Message)
				}
			}
			if got := strings.TrimSpace(runGitForTest(t, dir, "rev-parse", "HEAD")); got != head {
				t.Fatal("an invalid file changed the history")
			}
		})
	}
	if doc := runJSONForTest(t, "rewrite-commits", "--messages", filepath.Join(dir, "missing.jsonl")); doc.OK || doc.Error.Code != codeInvalidUsage {
		t.Fatalf("missing file = %+v", doc)
	}
}

func TestCommitWithSuppliedMessages(t *testing.T) {
	withoutAISettingsForTest(t)
	root := t.TempDir()
	t.Chdir(root)
	for _, name := range []string{"changed", "clean", "unlisted"} {
		clone, _ := cloneWithOriginForTest(t, root, name)
		if name != "clean" {
			writeFilesForTest(t, clone, map[string]string{"new.txt": "x\n"})
		}
	}
	messages := messagesFileForTest(t, suppliedMessage{Path: "changed", Message: "feat(ui): add file\n\n# not a comment"}, suppliedMessage{Path: "clean", Message: "fix: nothing"})
	data, err := os.ReadFile(messages)
	if err != nil {
		t.Fatal(err)
	}

	doc := runJSONForTest(t, "commit", "--messages", messages)
	if doc.OK || doc.Error.Code != codeConfirmationRequired || doc.Summary["planned"] != 1 || doc.Summary["unchanged"] != 1 {
		t.Fatalf("missing confirmation = %+v", doc)
	}
	var stdout, stderr bytes.Buffer
	err = ExecuteWithRunner(context.Background(), nil, []string{"commit", "--messages", "-", "--coauthor", "Bot <bot@example.test>", "--yes"}, bytes.NewReader(data), &stdout, &stderr)
	if err != nil || !strings.Contains(stdout.String(), "OK changed: feat(ui): add file\nSummary: 1 committed, 1 unchanged, 0 failed") {
		t.Fatalf("commit: %v\nstdout: %s\nstderr: %s", err, stdout.String(), stderr.String())
	}
	if got := runGitForTest(t, "changed", "log", "-1", "--format=%B"); strings.TrimSpace(got) != "feat(ui): add file\n\n# not a comment\n\nCo-authored-by: Bot <bot@example.test>" {
		t.Fatalf("message = %q", got)
	}
	if status := runGitForTest(t, "unlisted", "status", "--porcelain"); !strings.Contains(status, "new.txt") {
		t.Fatal("a repository without a message was committed")
	}

	// With --repo, one file can be applied step by step.
	doc = runJSONForTest(t, "commit", "--messages", messages, "--repo", "clean", "--yes")
	if !doc.OK || doc.Summary["unchanged"] != 1 || len(doc.Repositories) != 0 {
		t.Fatalf("limited to one repository = %+v", doc)
	}
	bad := messagesFileForTest(t, suppliedMessage{Path: "changed", Message: "a"}, suppliedMessage{Path: "./changed", Message: "b"}, suppliedMessage{Path: "clean", Commit: "abc", Message: "c"})
	doc = runJSONForTest(t, "commit", "--messages", bad, "--yes")
	if doc.OK || !strings.Contains(doc.Error.Message, "line 2: ./changed already has a message on line 1") || !strings.Contains(doc.Error.Message, "line 3: commit is only for rewrite-commits") {
		t.Fatalf("invalid file = %+v", doc)
	}
}

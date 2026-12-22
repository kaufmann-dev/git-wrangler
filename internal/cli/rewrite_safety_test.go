package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newRewriteSafetyRepoForTest(t *testing.T) string {
	t.Helper()
	requireGitFilterRepoForTest(t)
	t.Setenv("NO_COLOR", "1")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	repoDir := filepath.Join(t.TempDir(), "repo")
	runGitForTest(t, "", "init", "-b", "main", repoDir)
	runGitForTest(t, repoDir, "config", "user.name", "Test User")
	runGitForTest(t, repoDir, "config", "user.email", "test@example.test")
	return repoDir
}

func commitFileForTest(t *testing.T, repoDir, name, content string) {
	t.Helper()
	path := filepath.Join(repoDir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitForTest(t, repoDir, "add", "-A")
	runGitForTest(t, repoDir, "commit", "-m", "add "+name)
}

func TestHistoryRewritesKeepUncommittedChanges(t *testing.T) {
	commands := map[string][]string{
		"rewrite-authors":   {"rewrite-authors", "--name", "New", "--email", "new@example.test"},
		"rewrite-coauthors": {"rewrite-coauthors", "add", "--coauthor", "New <new@example.test>"},
		"remove-secrets":    {"remove-secrets"},
	}
	for name, args := range commands {
		t.Run(name, func(t *testing.T) {
			repoDir := newRewriteSafetyRepoForTest(t)
			commitFileForTest(t, repoDir, ".env", "SECRET=1\n")
			commitFileForTest(t, repoDir, "main.go", "package main\n")
			head := runGitForTest(t, repoDir, "rev-parse", "HEAD")
			edited := filepath.Join(repoDir, "main.go")
			if err := os.WriteFile(edited, []byte("package edited\n"), 0o644); err != nil {
				t.Fatal(err)
			}

			stdout, stderr, err := runRealCLIForTest(append(args, "--repo", repoDir, "--no-fetch", "--yes"))
			if err == nil {
				t.Fatalf("rewrite succeeded with uncommitted changes\nstdout:\n%s\nstderr:\n%s", stdout, stderr)
			}
			if !strings.Contains(stderr, "commit or stash them first") {
				t.Fatalf("missing uncommitted changes error:\n%s", stderr)
			}
			if got := runGitForTest(t, repoDir, "rev-parse", "HEAD"); got != head {
				t.Fatalf("HEAD moved from %s to %s", head, got)
			}
			if data, _ := os.ReadFile(edited); string(data) != "package edited\n" {
				t.Fatalf("uncommitted edit was lost: %q", data)
			}

			runGitForTest(t, repoDir, "checkout", "--", "main.go")
			if err := os.WriteFile(filepath.Join(repoDir, "untracked.txt"), []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
			if stdout, stderr, err := runRealCLIForTest(append(args, "--repo", repoDir, "--no-fetch", "--yes")); err != nil {
				t.Fatalf("rewrite failed with only untracked files: %v\nstdout:\n%s\nstderr:\n%s", err, stdout, stderr)
			}
		})
	}
}

package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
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

func TestRemoveSecretsPurgesEveryListedFile(t *testing.T) {
	repoDir := newRewriteSafetyRepoForTest(t)
	runGitForTest(t, repoDir, "remote", "add", "origin", "https://example.test/repo.git")
	secrets := []string{".env", "packages/api/.env", ".config/gcloud/legacy/x/adc.json", "schlüssel/größe.pem", "it's a \"key\".pem"}
	for _, secret := range secrets {
		commitFileForTest(t, repoDir, secret, "secret "+secret+"\n")
	}
	commitFileForTest(t, repoDir, "keep.txt", "keep\n")
	runGitForTest(t, repoDir, "checkout", "-b", "topic", "HEAD~1")
	commitFileForTest(t, repoDir, "topic.txt", "topic\n")
	runGitForTest(t, repoDir, "merge", "--no-commit", "main")
	if err := os.WriteFile(filepath.Join(repoDir, "merged.pem"), []byte("secret merge\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitForTest(t, repoDir, "add", "-A")
	runGitForTest(t, repoDir, "commit", "-m", "merge")

	stdout, stderr, err := runRealCLIForTest([]string{"remove-secrets", "--repo", repoDir, "--no-fetch", "--yes"})
	if err != nil {
		t.Fatalf("remove-secrets failed: %v\nstdout:\n%s\nstderr:\n%s", err, stdout, stderr)
	}
	if !strings.Contains(stderr, "Run git-wrangler fetch, then git-wrangler push --force") {
		t.Fatalf("missing push instructions:\n%s", stderr)
	}
	for _, secret := range append(secrets, "merged.pem") {
		if !strings.Contains(stdout, "  "+secret+"\n") {
			t.Fatalf("listing missing %q:\n%s", secret, stdout)
		}
	}
	names := runGitForTest(t, repoDir, "log", "--all", "-m", "--format=", "--name-only", "-z")
	files := sortedUnique(strings.Split(names, "\x00"))
	if strings.Join(files, ",") != "keep.txt,topic.txt" {
		t.Fatalf("files left in history = %q", files)
	}
}

func TestRollbackRestoresOriginalSignedCommits(t *testing.T) {
	repoDir := newRewriteSafetyRepoForTest(t)
	commitFileForTest(t, repoDir, "a.txt", "a\n")
	commitFileForTest(t, repoDir, "b.txt", "b\n")
	raw := runGitForTest(t, repoDir, "cat-file", "commit", "HEAD")
	signed := strings.Replace(raw, "\n\n", "\ngpgsig -----BEGIN SSH SIGNATURE-----\n test\n -----END SSH SIGNATURE-----\n\n", 1)
	object := filepath.Join(t.TempDir(), "commit")
	if err := os.WriteFile(object, []byte(signed), 0o644); err != nil {
		t.Fatal(err)
	}
	head := strings.TrimSpace(runGitForTest(t, repoDir, "hash-object", "-t", "commit", "-w", object))
	runGitForTest(t, repoDir, "reset", "--hard", head)

	for _, args := range [][]string{
		{"rewrite-authors", "--name", "New", "--email", "new@example.test", "--no-fetch"},
		{"rollback-rewrites"},
	} {
		if stdout, stderr, err := runRealCLIForTest(append(args, "--repo", repoDir, "--yes")); err != nil {
			t.Fatalf("%s failed: %v\nstdout:\n%s\nstderr:\n%s", args[0], err, stdout, stderr)
		}
	}
	if got := strings.TrimSpace(runGitForTest(t, repoDir, "rev-parse", "HEAD")); got != head {
		t.Fatalf("rollback restored %s, want signed commit %s", got, head)
	}
}

func TestHistoryRewriteTargetsSharedHistoryOnce(t *testing.T) {
	repoDir := newRewriteSafetyRepoForTest(t)
	commitFileForTest(t, repoDir, "a.txt", "a\n")
	runGitForTest(t, repoDir, "worktree", "add", "-b", "topic", filepath.Join(filepath.Dir(repoDir), "a-linked"))
	head := runGitForTest(t, repoDir, "rev-parse", "topic")
	t.Chdir(filepath.Dir(repoDir))

	stdout, stderr, err := runRealCLIForTest([]string{"rewrite-authors", "--name", "New", "--email", "new@example.test", "--no-fetch", "--yes"})
	if err != nil || !strings.Contains(stdout, "1 rewritten, 0 unchanged, 0 failed") {
		t.Fatalf("shared history was not rewritten once: %v\nstdout:\n%s\nstderr:\n%s", err, stdout, stderr)
	}
	if stdout, stderr, err := runRealCLIForTest([]string{"rollback-rewrites", "--yes"}); err != nil {
		t.Fatalf("rollback failed: %v\nstdout:\n%s\nstderr:\n%s", err, stdout, stderr)
	}
	if got := runGitForTest(t, repoDir, "rev-parse", "topic"); got != head {
		t.Fatalf("topic = %s, want %s", got, head)
	}
}

func TestRewriteCommitsOnlyTouchesLocalBranches(t *testing.T) {
	repoDir := newRewriteSafetyRepoForTest(t)
	requestedCommits := 0
	idPattern := regexp.MustCompile(`c\d{6}`)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		content := "ok"
		if ids := sortedUnique(idPattern.FindAllString(string(body), -1)); len(ids) > 0 {
			requestedCommits = len(ids)
			messages := []map[string]string{}
			for _, id := range ids {
				messages = append(messages, map[string]string{"id": id, "subject": "chore(test): message " + id})
			}
			data, _ := json.Marshal(map[string]any{"messages": messages})
			content = string(data)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": content}}}})
	}))
	defer server.Close()
	t.Setenv("GIT_WRANGLER_AI_API_KEY", "test-key")
	for key, value := range map[string]string{"ai.base-url": server.URL, "ai.model": "test-model"} {
		if _, stderr, err := runRealCLIForTest([]string{"config", "set", key, value}); err != nil {
			t.Fatalf("config set %s: %v\n%s", key, err, stderr)
		}
	}
	remote := filepath.Join(t.TempDir(), "remote.git")
	runGitForTest(t, "", "init", "--bare", remote)
	runGitForTest(t, repoDir, "remote", "add", "origin", remote)
	commitFileForTest(t, repoDir, "a.txt", "a\n")
	runGitForTest(t, repoDir, "push", "-u", "origin", "main")
	runGitForTest(t, repoDir, "commit", "--amend", "-m", "local version")
	if err := os.WriteFile(filepath.Join(repoDir, "a.txt"), []byte("stashed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitForTest(t, repoDir, "stash")
	others := runGitForTest(t, repoDir, "rev-parse", "origin/main", "refs/stash")

	for _, args := range [][]string{{"rewrite-commits"}, {"push", "--force"}} {
		if stdout, stderr, err := runRealCLIForTest(append(args, "--repo", repoDir, "--yes")); err != nil {
			t.Fatalf("%s failed: %v\nstdout:\n%s\nstderr:\n%s", args[0], err, stdout, stderr)
		}
		if args[0] == "rewrite-commits" {
			if got := runGitForTest(t, repoDir, "rev-parse", "origin/main", "refs/stash"); got != others {
				t.Fatalf("remote-tracking or stash refs changed from %s to %s", others, got)
			}
		}
	}
	if requestedCommits != 1 {
		t.Fatalf("sent %d commits to the AI endpoint, want 1", requestedCommits)
	}
}

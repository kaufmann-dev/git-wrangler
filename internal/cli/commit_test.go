package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kaufmann-dev/git-wrangler/internal/ai"
	"github.com/kaufmann-dev/git-wrangler/internal/config"
	"github.com/kaufmann-dev/git-wrangler/internal/credentials"
	"github.com/kaufmann-dev/git-wrangler/internal/trailers"
)

func TestCommitMessageArgsAppendOneLocalCoauthorBlock(t *testing.T) {
	identities, err := trailers.ValidateIdentities([]string{
		"Jane Q. Doe <Jane@Example.test>",
		"John Smith <john@example.test>",
	})
	if err != nil {
		t.Fatal(err)
	}
	got := commitMessageArgs(ai.Message{Subject: "feat(cli): add thing", Body: "Explain the change."}, true, identities)
	want := []string{
		"commit", "-m", "feat(cli): add thing",
		"-m", "Explain the change.",
		"-m", "Co-authored-by: Jane Q. Doe <Jane@Example.test>\nCo-authored-by: John Smith <john@example.test>",
	}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("args = %#v, want %#v", got, want)
	}
}

func TestCommitRejectsDuplicateCoauthorEmailsCaseInsensitively(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	var stdout, stderr bytes.Buffer
	err := ExecuteWithRunner(context.Background(), fakeRunner{}, []string{
		"commit",
		"--coauthor", "First <same@example.test>",
		"--coauthor", "Second <SAME@example.test>",
	}, strings.NewReader(""), &stdout, &stderr)
	if err == nil || !strings.Contains(stderr.String(), "duplicate coauthor email") {
		t.Fatalf("error = %v, stderr = %q", err, stderr.String())
	}
}

func TestCommitStagesSkipsCommitsAndReportsSummary(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	server := aiResponseServerInspect(t, `{"messages":[{"id":"c000001","subject":"feat(dirty): update file"}]}`, func(body []byte) {
		if bytes.Contains(body, []byte("Local Coauthor")) || bytes.Contains(body, []byte("local@example.test")) {
			t.Fatalf("coauthor identity was sent to AI endpoint: %s", body)
		}
	})
	defer server.Close()
	saveAIConfig(t, server.URL)

	root := t.TempDir()
	makeGitDir(t, root, "dirty")
	makeGitDir(t, root, "clean")
	var commits []string
	var countMu sync.Mutex
	realAdds := 0
	tempAdds := 0
	runner := fakeRunner{
		lookPath: func(name string) (string, error) {
			if name == "git" {
				return "/usr/bin/git", nil
			}
			return "", errors.New("unexpected lookpath")
		},
		run: func(ctx context.Context, dir string, env []string, name string, args ...string) (string, string, error) {
			if name != "git" {
				return "", "", errors.New("unexpected command: " + name)
			}
			joined := strings.Join(args, " ")
			repoName := filepath.Base(dir)
			tempIndex := hasGitIndexEnv(env)
			switch {
			case joined == "rev-parse --verify --quiet HEAD":
				return "head\n", "", nil
			case tempIndex && joined == "read-tree HEAD":
				return "", "", nil
			case tempIndex && joined == "add -A":
				countMu.Lock()
				tempAdds++
				countMu.Unlock()
				return "", "", nil
			case !tempIndex && joined == "add -A":
				countMu.Lock()
				realAdds++
				countMu.Unlock()
				return "", "", nil
			case tempIndex && repoName == "clean" && joined == "diff --cached --quiet":
				return "", "", nil
			case tempIndex && repoName == "dirty" && joined == "diff --cached --quiet":
				return "", "", errors.New("dirty")
			case tempIndex && repoName == "dirty" && joined == "-c core.quotePath=false diff --cached --name-status":
				return "M\tfile.txt\n", "", nil
			case tempIndex && repoName == "dirty" && joined == "-c core.quotePath=false diff --cached --numstat":
				return "1\t0\tfile.txt\n", "", nil
			case tempIndex && repoName == "dirty" && joined == "-c core.quotePath=false diff --cached --no-color --no-ext-diff --find-renames --find-copies --unified=3 -- file.txt":
				return "diff --git a/file.txt b/file.txt\n+hello\n", "", nil
			case !tempIndex && repoName == "dirty" && joined == "commit -m feat(dirty): update file -m Co-authored-by: Local Coauthor <local@example.test>":
				commits = append(commits, joined)
				return "committed\n", "", nil
			default:
				return "", "", errors.New("unexpected git command in " + dir + ": " + joined)
			}
		},
	}
	var stdout, stderr bytes.Buffer
	a := newApp(context.Background(), runner, strings.NewReader(""), &stdout, &stderr)
	a.creds = &fakeCredentialStore{values: map[string]string{credentials.AIAccount("openai"): "test-key"}}
	cmd := newRootCommand(a)
	cmd.SetArgs([]string{"commit", "--yes", "--coauthor", "Local Coauthor <local@example.test>"})
	cmd.SetIn(a.stdin)
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	t.Chdir(root)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("commit returned error: %v\nstdout: %s\nstderr: %s", err, stdout.String(), stderr.String())
	}
	if len(commits) != 1 {
		t.Fatalf("commits = %#v", commits)
	}
	countMu.Lock()
	gotTempAdds := tempAdds
	gotRealAdds := realAdds
	countMu.Unlock()
	if gotTempAdds != 2 {
		t.Fatalf("temp-index adds = %d, want 2", gotTempAdds)
	}
	if gotRealAdds != 1 {
		t.Fatalf("real-index adds = %d, want 1", gotRealAdds)
	}
	if !strings.Contains(stdout.String(), "OK dirty: feat(dirty): update file\nSummary: 1 committed, 1 unchanged, 0 failed") {
		t.Fatalf("missing summary:\nstdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
	}
}

func TestCommitWithBodyUsesSecondCommitMessageFlag(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	server := aiResponseServer(t, `{"messages":[{"id":"c000001","subject":"feat(dirty): update file","body":"Explain why this change was made."}]}`)
	defer server.Close()
	saveAIConfig(t, server.URL)

	root := t.TempDir()
	makeGitDir(t, root, "dirty")
	var commitArgs []string
	realAdds := 0
	runner := fakeRunner{
		lookPath: func(name string) (string, error) {
			if name == "git" {
				return "/usr/bin/git", nil
			}
			return "", errors.New("unexpected lookpath")
		},
		run: func(ctx context.Context, dir string, env []string, name string, args ...string) (string, string, error) {
			joined := strings.Join(args, " ")
			tempIndex := hasGitIndexEnv(env)
			switch {
			case joined == "rev-parse --verify --quiet HEAD":
				return "head\n", "", nil
			case tempIndex && joined == "read-tree HEAD":
				return "", "", nil
			case tempIndex && joined == "add -A":
				return "", "", nil
			case !tempIndex && joined == "add -A":
				realAdds++
				return "", "", nil
			case tempIndex && joined == "diff --cached --quiet":
				return "", "", errors.New("dirty")
			case tempIndex && joined == "-c core.quotePath=false diff --cached --name-status":
				return "M\tfile.txt\n", "", nil
			case tempIndex && joined == "-c core.quotePath=false diff --cached --numstat":
				return "1\t0\tfile.txt\n", "", nil
			case tempIndex && joined == "-c core.quotePath=false diff --cached --no-color --no-ext-diff --find-renames --find-copies --unified=3 -- file.txt":
				return "diff --git a/file.txt b/file.txt\n+hello\n", "", nil
			case !tempIndex && strings.HasPrefix(joined, "commit "):
				commitArgs = append(commitArgs, joined)
				return "committed\n", "", nil
			default:
				return "", "", errors.New("unexpected git command in " + dir + ": " + joined)
			}
		},
	}
	var stdout, stderr bytes.Buffer
	a := newApp(context.Background(), runner, strings.NewReader(""), &stdout, &stderr)
	a.creds = &fakeCredentialStore{values: map[string]string{credentials.AIAccount("openai"): "test-key"}}
	cmd := newRootCommand(a)
	cmd.SetArgs([]string{"commit", "--yes", "--body"})
	cmd.SetIn(a.stdin)
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	t.Chdir(root)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("commit returned error: %v\nstdout: %s\nstderr: %s", err, stdout.String(), stderr.String())
	}
	if len(commitArgs) != 1 || commitArgs[0] != "commit -m feat(dirty): update file -m Explain why this change was made." {
		t.Fatalf("commit args = %#v", commitArgs)
	}
	if realAdds != 1 {
		t.Fatalf("real-index adds = %d, want 1", realAdds)
	}
}

func TestCommitInvalidOutputRetriesAndDoesNotCommit(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	requests := 0
	server := aiResponseServerFunc(t, func() string {
		requests++
		return `{"messages":[{"id":"c000001","subject":"not conventional"}]}`
	})
	defer server.Close()
	saveAIConfig(t, server.URL)

	root := t.TempDir()
	makeGitDir(t, root, "dirty")
	committed := false
	realAdd := false
	runner := fakeRunner{
		lookPath: func(name string) (string, error) {
			if name == "git" {
				return "/usr/bin/git", nil
			}
			return "", errors.New("unexpected lookpath")
		},
		run: func(ctx context.Context, dir string, env []string, name string, args ...string) (string, string, error) {
			joined := strings.Join(args, " ")
			tempIndex := hasGitIndexEnv(env)
			switch {
			case joined == "rev-parse --verify --quiet HEAD":
				return "head\n", "", nil
			case tempIndex && joined == "read-tree HEAD":
				return "", "", nil
			case tempIndex && joined == "add -A":
				return "", "", nil
			case !tempIndex && joined == "add -A":
				realAdd = true
				return "", "", errors.New("should not stage real index")
			case tempIndex && joined == "diff --cached --quiet":
				return "", "", errors.New("dirty")
			case tempIndex && joined == "-c core.quotePath=false diff --cached --name-status":
				return "M\tfile.txt\n", "", nil
			case tempIndex && joined == "-c core.quotePath=false diff --cached --numstat":
				return "1\t0\tfile.txt\n", "", nil
			case tempIndex && joined == "-c core.quotePath=false diff --cached --no-color --no-ext-diff --find-renames --find-copies --unified=3 -- file.txt":
				return "diff --git a/file.txt b/file.txt\n+hello\n", "", nil
			case !tempIndex && strings.HasPrefix(joined, "commit "):
				committed = true
				return "", "", errors.New("should not commit")
			default:
				return "", "", errors.New("unexpected git command: " + joined)
			}
		},
	}
	var stdout, stderr bytes.Buffer
	a := newApp(context.Background(), runner, strings.NewReader(""), &stdout, &stderr)
	a.creds = &fakeCredentialStore{values: map[string]string{credentials.AIAccount("openai"): "test-key"}}
	cmd := newRootCommand(a)
	cmd.SetArgs([]string{"commit", "--yes"})
	cmd.SetIn(a.stdin)
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	t.Chdir(root)
	err := cmd.Execute()
	if err == nil {
		t.Fatal("expected generation failure")
	}
	if requests != 8 {
		t.Fatalf("requests = %d, want 8", requests)
	}
	if committed {
		t.Fatal("commit should not run after invalid AI output")
	}
	if realAdd {
		t.Fatal("real index should not be staged after invalid AI output")
	}
	if !strings.Contains(stdout.String(), "Summary: 0 committed, 0 unchanged, 1 failed") {
		t.Fatalf("missing summary:\nstdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
	}
}

func TestCommitCancelBeforeAPIDoesNotStageRealIndex(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	server := aiResponseServer(t, `{"messages":[{"id":"c000001","subject":"feat(dirty): update file"}]}`)
	defer server.Close()
	saveAIConfig(t, server.URL)

	root := t.TempDir()
	makeGitDir(t, root, "dirty")
	realAdd := false
	committed := false
	runner := fakeRunner{
		lookPath: func(name string) (string, error) {
			if name == "git" {
				return "/usr/bin/git", nil
			}
			return "", errors.New("unexpected lookpath")
		},
		run: func(ctx context.Context, dir string, env []string, name string, args ...string) (string, string, error) {
			joined := strings.Join(args, " ")
			tempIndex := hasGitIndexEnv(env)
			switch {
			case joined == "rev-parse --verify --quiet HEAD":
				return "head\n", "", nil
			case tempIndex && joined == "read-tree HEAD":
				return "", "", nil
			case tempIndex && joined == "add -A":
				return "", "", nil
			case !tempIndex && joined == "add -A":
				realAdd = true
				return "", "", errors.New("should not stage real index")
			case tempIndex && joined == "diff --cached --quiet":
				return "", "", errors.New("dirty")
			case tempIndex && joined == "-c core.quotePath=false diff --cached --name-status":
				return "M\tfile.txt\n", "", nil
			case tempIndex && joined == "-c core.quotePath=false diff --cached --numstat":
				return "1\t0\tfile.txt\n", "", nil
			case tempIndex && joined == "-c core.quotePath=false diff --cached --no-color --no-ext-diff --find-renames --find-copies --unified=3 -- file.txt":
				return "diff --git a/file.txt b/file.txt\n+hello\n", "", nil
			case !tempIndex && strings.HasPrefix(joined, "commit "):
				committed = true
				return "", "", errors.New("should not commit")
			default:
				return "", "", errors.New("unexpected git command: " + joined)
			}
		},
	}
	var stdout, stderr bytes.Buffer
	a := newApp(context.Background(), runner, strings.NewReader("n\n"), &stdout, &stderr)
	makeInteractive(a)
	a.creds = &fakeCredentialStore{values: map[string]string{credentials.AIAccount("openai"): "test-key"}}
	cmd := newRootCommand(a)
	cmd.SetArgs([]string{"commit"})
	cmd.SetIn(a.stdin)
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	t.Chdir(root)
	err := cmd.Execute()
	if err != nil {
		t.Fatalf("declined confirmation should be a successful no-op: %v", err)
	}
	if realAdd {
		t.Fatal("real index should not be staged before API-send confirmation")
	}
	if committed {
		t.Fatal("commit should not run before API-send confirmation")
	}
	if len(columnValues(stdout.String())) != 1 {
		t.Fatalf("repository was not named before the prompt:\n%s", stdout.String())
	}
	if !strings.Contains(stdout.String(), "SKIP stopped before sending any data\nSummary: 0 committed, 0 unchanged, 1 skipped, 0 failed") {
		t.Fatalf("missing cancellation output:\nstdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
	}
}

func TestCommitPreparationUsesMutationWorkerCap(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	root := t.TempDir()
	repos := make([]repo, 8)
	for i := range repos {
		dir := makeGitDir(t, root, "repo-"+string(rune('a'+i)))
		repos[i] = repo{dir: dir, display: filepath.Base(dir)}
	}
	var mu sync.Mutex
	activeAdds := 0
	maxActiveAdds := 0
	runner := fakeRunner{
		run: func(ctx context.Context, dir string, env []string, name string, args ...string) (string, string, error) {
			joined := strings.Join(args, " ")
			tempIndex := hasGitIndexEnv(env)
			switch {
			case joined == "rev-parse --verify --quiet HEAD":
				return "head\n", "", nil
			case tempIndex && joined == "read-tree HEAD":
				return "", "", nil
			case tempIndex && joined == "add -A":
				mu.Lock()
				activeAdds++
				if activeAdds > maxActiveAdds {
					maxActiveAdds = activeAdds
				}
				mu.Unlock()
				time.Sleep(20 * time.Millisecond)
				mu.Lock()
				activeAdds--
				mu.Unlock()
				return "", "", nil
			case tempIndex && joined == "diff --cached --quiet":
				return "", "", nil
			default:
				return "", "", errors.New("unexpected git command: " + joined)
			}
		},
	}
	var stdout, stderr bytes.Buffer
	a := newApp(context.Background(), runner, strings.NewReader(""), &stdout, &stderr)

	changes, unchanged, failed := collectCommitChanges(a, repos)
	if len(changes) != 0 || unchanged != len(repos) || failed != 0 {
		t.Fatalf("changes=%d unchanged=%d failed=%d", len(changes), unchanged, failed)
	}
	if maxActiveAdds > gitMutationWorkerCount(len(repos)) {
		t.Fatalf("active temp-index adds = %d, want <= %d", maxActiveAdds, gitMutationWorkerCount(len(repos)))
	}
}

func saveAIConfig(t *testing.T, baseURL string) {
	t.Helper()
	cfg := config.Defaults()
	cfg.AI.BaseURL = baseURL
	cfg.AI.Model = "gpt-test"
	if err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}
}

func hasGitIndexEnv(env []string) bool {
	for _, entry := range env {
		if strings.HasPrefix(entry, "GIT_INDEX_FILE=") {
			return true
		}
	}
	return false
}

func makeGitDir(t *testing.T, root, name string) string {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := writeFakeGitDirForTest(filepath.Join(dir, ".git")); err != nil {
		t.Fatal(err)
	}
	return dir
}

func aiResponseServer(t *testing.T, content string) *httptest.Server {
	t.Helper()
	return aiResponseServerInspect(t, content, nil)
}

func aiResponseServerFunc(t *testing.T, content func() string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Fatalf("method = %s", r.Method)
		}
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			t.Fatal(err)
		}
		envelope := map[string]any{
			"choices": []map[string]any{
				{"message": map[string]string{"content": content()}},
			},
		}
		var buf bytes.Buffer
		if err := json.NewEncoder(&buf).Encode(envelope); err != nil {
			t.Fatal(err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(buf.Bytes())
	}))
}

func aiResponseServerInspect(t *testing.T, content string, inspect func([]byte)) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Fatalf("method = %s", r.Method)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		if inspect != nil {
			inspect(body)
		}
		envelope := map[string]any{
			"choices": []map[string]any{
				{"message": map[string]string{"content": content}},
			},
		}
		var buf bytes.Buffer
		if err := json.NewEncoder(&buf).Encode(envelope); err != nil {
			t.Fatal(err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(buf.Bytes())
	}))
}

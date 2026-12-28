package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kaufmann-dev/git-wrangler/internal/config"
	"github.com/kaufmann-dev/git-wrangler/internal/run"
)

func TestRemoteAwareCommandsFetchOriginBeforeInspection(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	for _, tc := range []struct {
		name       string
		args       []string
		inspection string
	}{
		{name: "status", args: []string{"status"}, inspection: "status --porcelain=v2 --branch"},
		{name: "info", args: []string{"info"}, inspection: "status --porcelain"},
		{name: "review", args: []string{"review"}, inspection: "diff --no-ext-diff --no-textconv --find-renames --name-status -z --cached --"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := tempGitRepos(t, "repo")
			t.Chdir(root)
			commands := []string{}
			runner := fakeRunner{
				lookPath: fakeGitLookPath,
				run: func(ctx context.Context, dir string, env []string, name string, args ...string) (string, string, error) {
					joined := strings.Join(args, " ")
					if joined == "remote get-url origin" {
						return "https://example.test/repo.git\n", "", nil
					}
					commands = append(commands, joined)
					return remoteAwareCommandOutput(joined)
				},
				pipe: fakeLargestFilesPipe,
			}

			var stdout, stderr bytes.Buffer
			if err := ExecuteWithRunner(context.Background(), runner, tc.args, strings.NewReader(""), &stdout, &stderr); err != nil {
				t.Fatalf("%s returned error: %v\nstdout: %s\nstderr: %s", tc.name, err, stdout.String(), stderr.String())
			}
			if len(commands) < 2 {
				t.Fatalf("commands = %v, want fetch and inspection", commands)
			}
			if commands[0] != "fetch --prune origin" {
				t.Fatalf("first command = %q, want auto-fetch", commands[0])
			}
			if commands[1] != tc.inspection {
				t.Fatalf("second command = %q, want %q; all commands: %v", commands[1], tc.inspection, commands)
			}
		})
	}
}

func TestAutomaticOriginRefreshUsesShortGitTimeout(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	root := tempGitRepos(t, "repo")
	t.Chdir(root)
	fetches := 0
	runner := fakeRunner{
		lookPath: fakeGitLookPath,
		run: func(ctx context.Context, dir string, env []string, name string, args ...string) (string, string, error) {
			joined := strings.Join(args, " ")
			if joined == "fetch --prune origin" {
				assertRemoteGitDeadline(t, ctx)
				fetches++
			}
			return remoteAwareCommandOutput(joined)
		},
	}

	var stdout, stderr bytes.Buffer
	if err := ExecuteWithRunner(context.Background(), runner, []string{"status"}, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("status returned error: %v\nstdout: %s\nstderr: %s", err, stdout.String(), stderr.String())
	}
	if fetches != 1 {
		t.Fatalf("auto-fetch calls = %d, want 1", fetches)
	}
}

func TestRemoteAwareNoFetchSkipsOriginRefresh(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "status", args: []string{"status", "--no-fetch"}},
		{name: "info", args: []string{"info", "--no-fetch"}},
		{name: "review", args: []string{"review", "--no-fetch"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := tempGitRepos(t, "repo")
			t.Chdir(root)
			runner := fakeRunner{
				lookPath: fakeGitLookPath,
				run: func(ctx context.Context, dir string, env []string, name string, args ...string) (string, string, error) {
					joined := strings.Join(args, " ")
					if joined == "fetch --prune origin" {
						return "", "", errors.New("fetch should not run")
					}
					return remoteAwareCommandOutput(joined)
				},
				pipe: fakeLargestFilesPipe,
			}

			var stdout, stderr bytes.Buffer
			if err := ExecuteWithRunner(context.Background(), runner, tc.args, strings.NewReader(""), &stdout, &stderr); err != nil {
				t.Fatalf("%s returned error: %v\nstdout: %s\nstderr: %s", tc.name, err, stdout.String(), stderr.String())
			}
		})
	}
}

func TestRemoteAwareJSONFetchFailureRowsAreSilent(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "status", args: []string{"status", "--json"}},
		{name: "info", args: []string{"info", "--json"}},
		{name: "review", args: []string{"review", "--json"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := tempGitRepos(t, "repo")
			t.Chdir(root)
			inspected := false
			runner := fakeRunner{
				lookPath: fakeGitLookPath,
				run: func(ctx context.Context, dir string, env []string, name string, args ...string) (string, string, error) {
					joined := strings.Join(args, " ")
					if joined == "fetch --prune origin" {
						return "", "offline", errors.New("fetch failed")
					}
					if joined == "remote get-url origin" {
						return "https://example.test/repo.git\n", "", nil
					}
					inspected = true
					return remoteAwareCommandOutput(joined)
				},
				pipe: fakeLargestFilesPipe,
			}

			var stdout, stderr bytes.Buffer
			err := ExecuteWithRunner(context.Background(), runner, tc.args, strings.NewReader(""), &stdout, &stderr)
			assertExitCode(t, err, 1)
			if stderr.Len() != 0 {
				t.Fatalf("stderr = %q, want empty", stderr.String())
			}
			if inspected != (tc.name == "review") {
				t.Fatalf("local inspection after fetch failure = %v", inspected)
			}

			var doc struct {
				OK           bool `json:"ok"`
				Repositories []struct {
					Error *jsonError `json:"error"`
				} `json:"repositories"`
			}
			if err := json.Unmarshal(stdout.Bytes(), &doc); err != nil {
				t.Fatalf("invalid json: %v\n%s", err, stdout.String())
			}
			if strings.Contains(stdout.String(), "up to date") {
				t.Fatalf("failed row reports a state: %s", stdout.String())
			}
			if doc.OK || len(doc.Repositories) != 1 || doc.Repositories[0].Error == nil {
				t.Fatalf("unexpected json document: %+v", doc)
			}
			if !strings.Contains(doc.Repositories[0].Error.Message, "git fetch failed") || !strings.Contains(doc.Repositories[0].Error.Message, "offline") {
				t.Fatalf("unexpected fetch error message: %+v", doc.Repositories[0].Error)
			}
		})
	}
}

func TestRemoveSecretsFetchFailureStopsBeforeScan(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	root := tempGitRepos(t, "repo")
	t.Chdir(root)
	scanned := false
	runner := fakeRunner{
		lookPath: fakeGitAndFilterRepoLookPath,
		run: func(ctx context.Context, dir string, env []string, name string, args ...string) (string, string, error) {
			joined := name + " " + strings.Join(args, " ")
			if joined == "git remote get-url origin" {
				return "https://example.test/repo.git\n", "", nil
			}
			if joined == "git fetch --prune origin" {
				return "", "offline", errors.New("fetch failed")
			}
			scanned = true
			return "", "", errors.New("unexpected command: " + joined)
		},
	}

	var stdout, stderr bytes.Buffer
	err := ExecuteWithRunner(context.Background(), runner, []string{"remove-secrets", "--yes"}, strings.NewReader(""), &stdout, &stderr)
	assertExitCode(t, err, 1)
	if scanned {
		t.Fatal("history scan should not run after fetch failure")
	}
	if !strings.Contains(stderr.String(), "git fetch failed") {
		t.Fatalf("missing fetch failure output:\nstdout: %s\nstderr: %s", stdout.String(), stderr.String())
	}
}

func TestRewriteCommitsFetchFailureStopsBeforeAIGeneration(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	configDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", configDir)
	t.Setenv("GIT_WRANGLER_AI_API_KEY", "test-key")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	cfg := config.Defaults()
	cfg.AI.BaseURL = server.URL
	cfg.AI.Model = "test-model"
	if err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}
	root := tempGitRepos(t, "repo")
	t.Chdir(root)
	aiScanned := false
	runner := fakeRunner{
		lookPath: fakeGitAndFilterRepoLookPath,
		run: func(ctx context.Context, dir string, env []string, name string, args ...string) (string, string, error) {
			joined := name + " " + strings.Join(args, " ")
			if joined == "git remote get-url origin" {
				return "https://example.test/repo.git\n", "", nil
			}
			if joined == "git fetch --prune origin" {
				return "", "offline", errors.New("fetch failed")
			}
			aiScanned = true
			return "", "", errors.New("unexpected command: " + joined)
		},
	}

	var stdout, stderr bytes.Buffer
	err := ExecuteWithRunner(context.Background(), runner, []string{"rewrite-commits", "--yes"}, strings.NewReader(""), &stdout, &stderr)
	assertExitCode(t, err, 1)
	if aiScanned {
		t.Fatal("AI scanning or generation should not start after fetch failure")
	}
	if !strings.Contains(stderr.String(), "git fetch failed") {
		t.Fatalf("missing fetch failure output:\nstdout: %s\nstderr: %s", stdout.String(), stderr.String())
	}
}

func TestRewriteCoauthorsFetchFailureStopsBeforeScan(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	root := tempGitRepos(t, "repo")
	t.Chdir(root)
	scanned := false
	runner := fakeRunner{
		lookPath: fakeGitAndFilterRepoLookPath,
		run: func(ctx context.Context, dir string, env []string, name string, args ...string) (string, string, error) {
			joined := name + " " + strings.Join(args, " ")
			if joined == "git remote get-url origin" {
				return "https://example.test/repo.git\n", "", nil
			}
			if joined == "git fetch --prune origin" {
				return "", "offline", errors.New("fetch failed")
			}
			scanned = true
			return "", "", errors.New("unexpected command: " + joined)
		},
	}

	var stdout, stderr bytes.Buffer
	err := ExecuteWithRunner(context.Background(), runner, []string{
		"rewrite-coauthors", "add", "--coauthor", "Test User <test@example.test>", "--yes",
	}, strings.NewReader(""), &stdout, &stderr)
	assertExitCode(t, err, 1)
	if scanned {
		t.Fatal("coauthor history scan should not run after fetch failure")
	}
	if !strings.Contains(stderr.String(), "git fetch failed") {
		t.Fatalf("missing fetch failure output:\nstdout: %s\nstderr: %s", stdout.String(), stderr.String())
	}
}

func TestRewriteDatesFetchFailureStopsBeforePlanning(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "rewrite", args: []string{"rewrite-dates", "--yes"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := tempGitRepos(t, "repo")
			t.Chdir(root)
			scanned := false
			runner := fakeRunner{
				lookPath: fakeGitAndFilterRepoLookPath,
				run: func(ctx context.Context, dir string, env []string, name string, args ...string) (string, string, error) {
					joined := name + " " + strings.Join(args, " ")
					if joined == "git remote get-url origin" {
						return "https://example.test/repo.git\n", "", nil
					}
					if joined == "git fetch --prune origin" {
						return "", "offline", errors.New("fetch failed")
					}
					scanned = true
					return "", "", errors.New("unexpected command: " + joined)
				},
			}

			var stdout, stderr bytes.Buffer
			err := ExecuteWithRunner(context.Background(), runner, tc.args, strings.NewReader(""), &stdout, &stderr)
			assertExitCode(t, err, 1)
			if scanned {
				t.Fatalf("%v scanned history after fetch failure", tc.args)
			}
			if !strings.Contains(stderr.String(), "git fetch failed") {
				t.Fatalf("missing fetch failure output for %v:\nstdout: %s\nstderr: %s", tc.args, stdout.String(), stderr.String())
			}
		})
	}
}

func TestRewriteDatesNoFetchWarnsAndSkipsFetch(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	root := tempGitRepos(t, "repo")
	t.Chdir(root)
	fetched := false
	runner := fakeRunner{
		lookPath: fakeGitAndFilterRepoLookPath,
		run: func(ctx context.Context, dir string, env []string, name string, args ...string) (string, string, error) {
			joined := strings.Join(args, " ")
			if joined == "fetch --prune origin" {
				fetched = true
				return "", "", errors.New("fetch should not run")
			}
			if joined == "rev-parse HEAD" {
				return "", "", errors.New("unborn branch")
			}
			return "", "", errors.New("unexpected git args: " + joined)
		},
	}

	var stdout, stderr bytes.Buffer
	if err := ExecuteWithRunner(context.Background(), runner, []string{"rewrite-dates", "--no-fetch", "--yes"}, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("rewrite-dates returned error: %v\nstdout: %s\nstderr: %s", err, stdout.String(), stderr.String())
	}
	if fetched {
		t.Fatal("fetch should not run with --no-fetch")
	}
	if !strings.Contains(stderr.String(), "remote-only commits may be missed") {
		t.Fatalf("missing no-fetch warning:\n%s", stderr.String())
	}
}

func remoteAwareCommandOutput(joined string) (string, string, error) {
	if out, stderr, err, ok := originFixture(joined, "0", "0", false); ok {
		return out, stderr, err
	}
	if strings.HasPrefix(joined, "diff --no-ext-diff ") || joined == "ls-files --others --exclude-standard -z" {
		return "", "", nil
	}

	switch joined {
	case "fetch --prune origin":
		return "fetched\n", "", nil
	case "status --porcelain=v2 --branch":
		return "# branch.upstream origin/main\n# branch.ab +0 -0\n", "", nil
	case "status --porcelain":
		return "", "", nil
	case "rev-parse --abbrev-ref HEAD":
		return "main\n", "", nil
	case "rev-parse HEAD":
		return "head\n", "", nil
	case "rev-list --left-right --count HEAD...@{u}":
		return "0 0\n", "", nil
	case "for-each-ref --format=%(refname:short) refs/heads":
		return "main\n", "", nil
	case "remote -v":
		return "", "", nil
	case "log --reverse --format=%ci - %s":
		return "2024-01-01 00:00:00 +0000 - first\n", "", nil
	case "rev-list --all --count":
		return "1\n", "", nil
	case "log --since=1 month ago --format=%ci":
		return "", "", nil
	case "log -1 --format=%ci - %s":
		return "2024-01-02 00:00:00 +0000 - last\n", "", nil
	case "log --format=%an <%ae>":
		return "A <a@example.test>\n", "", nil
	case "rev-list HEAD --not --remotes":
		return "", "", nil
	default:
		return "", "", errors.New("unexpected git args: " + joined)
	}
}

func fakeLargestFilesPipe(ctx context.Context, dir string, env []string, left run.Command, right run.Command, consume func(io.Reader) error) error {
	return consume(strings.NewReader("100 hash file.txt\n"))
}

func fakeGitAndFilterRepoLookPath(name string) (string, error) {
	if name == "git" || name == "git-filter-repo" {
		return "/usr/bin/" + name, nil
	}
	return "", errors.New("unexpected command")
}

func TestRemoteWorkRunsManyHTTPButFewSSHConnectionsAtOnce(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	for _, tc := range []struct {
		name, url string
		want      int
	}{
		{name: "https", url: "https://example.test/repo.git", want: remoteWorkerLimit},
		{name: "ssh", url: "ssh://git@example.test/repo.git", want: sshConnectionLimit},
		{name: "scp-like ssh", url: "git@example.test:repo.git", want: sshConnectionLimit},
	} {
		for _, command := range []string{"fetch", "pull", "push", "reset"} {
			t.Run(tc.name+" "+command, func(t *testing.T) {
				names := make([]string, remoteWorkerLimit+8)
				for i := range names {
					names[i] = fmt.Sprintf("repo-%02d", i)
				}
				t.Chdir(tempGitRepos(t, names...))
				var mu sync.Mutex
				active, maxActive := 0, 0
				full := make(chan struct{})
				runner := fakeRunner{
					lookPath: fakeGitLookPath,
					run: func(ctx context.Context, dir string, env []string, name string, args ...string) (string, string, error) {
						switch args[0] {
						case "remote":
							return tc.url + "\n", "", nil
						case "rev-list":
							return "0\n", "", nil
						case "fetch", "pull", "push":
						default:
							return "main\n", "", nil
						}
						mu.Lock()
						active++
						maxActive = max(maxActive, active)
						if active == tc.want {
							select {
							case <-full:
							default:
								close(full)
							}
						}
						mu.Unlock()
						select {
						case <-full:
							time.Sleep(5 * time.Millisecond) // lets a missing limit show up
						case <-time.After(2 * time.Second):
						}
						mu.Lock()
						active--
						mu.Unlock()
						return "", "", nil
					},
				}
				var stdout, stderr bytes.Buffer
				if err := ExecuteWithRunner(context.Background(), runner, []string{command}, strings.NewReader(""), &stdout, &stderr); err != nil {
					t.Fatalf("%s returned error: %v\nstdout: %s\nstderr: %s", command, err, stdout.String(), stderr.String())
				}
				if maxActive != tc.want {
					t.Fatalf("connections at once = %d, want %d", maxActive, tc.want)
				}
			})
		}
	}
}

func TestResetRunsConcurrentlyAndPreservesOutputOrder(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	t.Chdir(tempGitRepos(t, "a-slow", "b-fast", "c-current", "d-detached"))
	runner := fakeRunner{
		lookPath: fakeGitLookPath,
		run: func(ctx context.Context, dir string, env []string, name string, args ...string) (string, string, error) {
			repoName := filepath.Base(dir)
			switch joined := strings.Join(args, " "); {
			case strings.HasPrefix(joined, "rev-parse --abbrev-ref"):
				if repoName == "d-detached" {
					return "HEAD\n", "", nil
				}
				return "main\n", "", nil
			case joined == "remote get-url origin":
				return "https://example.com/repo.git\n", "", nil
			case joined == "fetch --prune origin" && repoName == "a-slow":
				time.Sleep(30 * time.Millisecond)
			case joined == "rev-list --count main..origin/main" && repoName != "c-current":
				return "2\n", "", nil
			case strings.HasPrefix(joined, "rev-list --count"):
				return "0\n", "", nil
			}
			return "", "", nil
		},
	}
	var stdout, stderr bytes.Buffer
	if err := ExecuteWithRunner(context.Background(), runner, []string{"reset", "--yes"}, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("reset returned error: %v\nstdout: %s\nstderr: %s", err, stdout.String(), stderr.String())
	}
	if names := columnValues(stdout.String()); !slices.Equal(names, []string{"a-slow", "b-fast"}) {
		t.Fatalf("preview order = %v:\n%s", names, stdout.String())
	}
	want := "OK a-slow: reset main to origin/main\nOK b-fast: reset main to origin/main\nSummary: 2 reset, 1 up to date, 1 skipped, 0 failed\n"
	if !strings.HasSuffix(stdout.String(), want) || !strings.Contains(stdout.String(), "SKIP d-detached: no branch is checked out (detached HEAD)\n") {
		t.Fatalf("stdout = %q, want suffix %q", stdout.String(), want)
	}
}

package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kaufmann-dev/git-wrangler/internal/git"
)

func TestPullSummaryCountsOutcomes(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	root := tempGitRepos(t, "ahead", "current", "failed", "updated")
	t.Chdir(root)

	heads := &fakeHeads{}
	runner := fakeRunner{
		lookPath: fakeGitLookPath,
		run: func(ctx context.Context, dir string, env []string, name string, args ...string) (string, string, error) {
			joined := strings.Join(args, " ")
			if out, ok := heads.answer(dir, joined); ok {
				return out, "", nil
			}
			if name != "git" || joined != "pull --rebase" {
				return "", "", errors.New("unexpected command")
			}
			switch filepath.Base(dir) {
			case "failed":
				return "", "pull failed", errors.New("pull failed")
			case "ahead":
				return "Current branch main is up to date.\n", "", nil
			case "current":
				return "Already up to date.\n", "", nil
			case "updated":
				heads.move(dir)
				return "Successfully rebased and updated refs/heads/main.\n", "", nil
			default:
				return "", "", errors.New("unexpected repo")
			}
		},
	}

	var stdout, stderr bytes.Buffer
	err := ExecuteWithRunner(context.Background(), runner, []string{"pull", "--rebase"}, strings.NewReader(""), &stdout, &stderr)
	assertExitCode(t, err, 1)
	if want := "OK updated: pulled 2 commits\nSummary: 1 updated, 2 up to date, 1 failed\n"; stdout.String() != want {
		t.Fatalf("stdout = %q, want %q\nstderr:\n%s", stdout.String(), want, stderr.String())
	}
}

func TestPullRunsConcurrentlyAndPreservesOutputOrder(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	root := tempGitRepos(t, "a-slow", "b-fast")
	t.Chdir(root)

	var mu sync.Mutex
	active := 0
	maxActive := 0
	release := make(chan struct{})
	var releaseOnce sync.Once
	heads := &fakeHeads{}
	runner := fakeRunner{
		lookPath: fakeGitLookPath,
		run: func(ctx context.Context, dir string, env []string, name string, args ...string) (string, string, error) {
			joined := strings.Join(args, " ")
			if out, ok := heads.answer(dir, joined); ok {
				return out, "", nil
			}
			if name != "git" || joined != "pull" {
				return "", "", errors.New("unexpected command")
			}
			heads.move(dir)
			done := trackConcurrentStart(&mu, &active, &maxActive, release, &releaseOnce)
			defer done()
			return "updated\n", "", nil
		},
	}

	var stdout, stderr bytes.Buffer
	if err := ExecuteWithRunner(context.Background(), runner, []string{"pull"}, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("pull returned error: %v\nstdout: %s\nstderr: %s", err, stdout.String(), stderr.String())
	}
	if maxActive < 2 {
		t.Fatalf("pull did not run concurrently; max active = %d", maxActive)
	}
	if want := "OK a-slow: pulled 2 commits\nOK b-fast: pulled 2 commits\nSummary: 2 updated, 0 up to date, 0 failed\n"; stdout.String() != want {
		t.Fatalf("stdout = %q, want %q", stdout.String(), want)
	}
}

func TestRemoteCommandsUseShortGitTimeout(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	for _, tc := range []struct {
		name     string
		args     []string
		gitArgs  string
		output   string
		expected string
	}{
		{name: "pull", args: []string{"pull", "--rebase"}, gitArgs: "pull --rebase", output: "Already up to date.\n", expected: "Summary: 0 updated, 1 up to date, 0 failed"},
		{name: "fetch", args: []string{"fetch", "--prune"}, gitArgs: "fetch --prune origin", output: "   1111111..2222222  main -> origin/main\n", expected: "OK repo: 1 ref updated\nSummary: 1 updated, 0 up to date, 0 failed"},
		{name: "push", args: []string{"push", "--force"}, gitArgs: "push --porcelain --force-with-lease --force-if-includes origin HEAD", output: "+\tHEAD:refs/heads/main\t1111111...2222222 (forced update)\n", expected: "OK repo: force-pushed main\nSummary: 1 pushed, 0 up to date, 0 failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := tempGitRepos(t, "repo")
			t.Chdir(root)
			calls := 0
			heads := &fakeHeads{}
			runner := fakeRunner{
				lookPath: fakeGitLookPath,
				run: func(ctx context.Context, dir string, env []string, name string, args ...string) (string, string, error) {
					if out, ok := heads.answer(dir, strings.Join(args, " ")); ok {
						return out, "", nil
					}
					if name != "git" || strings.Join(args, " ") != tc.gitArgs {
						return "", "", errors.New("unexpected command")
					}
					assertRemoteGitDeadline(t, ctx)
					calls++
					return tc.output, "", nil
				},
			}

			var stdout, stderr bytes.Buffer
			if err := ExecuteWithRunner(context.Background(), runner, tc.args, strings.NewReader(""), &stdout, &stderr); err != nil {
				t.Fatalf("%s returned error: %v\nstdout: %s\nstderr: %s", tc.name, err, stdout.String(), stderr.String())
			}
			if calls != 1 {
				t.Fatalf("remote git calls = %d, want 1", calls)
			}
			if !strings.Contains(stdout.String(), tc.expected) {
				t.Fatalf("missing summary:\nstdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
			}
		})
	}
}

func TestPullForceIsRejected(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	var stdout, stderr bytes.Buffer
	err := ExecuteWithRunner(context.Background(), fakeRunner{lookPath: fakeGitLookPath}, []string{"pull", "--force"}, strings.NewReader(""), &stdout, &stderr)
	if err == nil || !strings.Contains(stderr.String(), "unknown flag: --force") {
		t.Fatalf("pull --force error = %v\nstdout: %s\nstderr: %s", err, stdout.String(), stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("pull --force wrote stdout:\n%s", stdout.String())
	}
}

func TestRewriteAuthorsForceIsRejected(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	var stdout, stderr bytes.Buffer
	err := ExecuteWithRunner(context.Background(), fakeRunner{lookPath: fakeGitLookPath}, []string{"rewrite-authors", "--force"}, strings.NewReader(""), &stdout, &stderr)
	if err == nil || !strings.Contains(stderr.String(), "unknown flag: --force") {
		t.Fatalf("rewrite-authors --force error = %v\nstdout: %s\nstderr: %s", err, stdout.String(), stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("rewrite-authors --force wrote stdout:\n%s", stdout.String())
	}
}

func TestPullTimeoutCountsFailureAndPrintsSummary(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	root := tempGitRepos(t, "golden-blog", "updated")
	t.Chdir(root)

	heads := &fakeHeads{}
	runner := fakeRunner{
		lookPath: fakeGitLookPath,
		run: func(ctx context.Context, dir string, env []string, name string, args ...string) (string, string, error) {
			joined := strings.Join(args, " ")
			if out, ok := heads.answer(dir, joined); ok {
				return out, "", nil
			}
			if name != "git" || joined != "pull" {
				return "", "", errors.New("unexpected command")
			}
			switch filepath.Base(dir) {
			case "golden-blog":
				return "", "", git.RemoteTimeoutError{Operation: "pull", Timeout: git.RemoteTimeout}
			case "updated":
				heads.move(dir)
				return "updated\n", "", nil
			default:
				return "", "", errors.New("unexpected repo")
			}
		},
	}

	var stdout, stderr bytes.Buffer
	err := ExecuteWithRunner(context.Background(), runner, []string{"pull"}, strings.NewReader(""), &stdout, &stderr)
	assertExitCode(t, err, 1)
	if !strings.Contains(stderr.String(), "ERROR golden-blog: git pull timed out after 30s") {
		t.Fatalf("missing timeout error:\nstdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "Summary: 1 updated, 0 up to date, 1 failed") {
		t.Fatalf("missing pull summary:\nstdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
	}
}

func TestPullCancellationPrintsNoSummary(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	root := tempGitRepos(t, "repo")
	t.Chdir(root)
	ctx, cancel := context.WithCancel(context.Background())

	heads := &fakeHeads{}
	runner := fakeRunner{
		lookPath: fakeGitLookPath,
		run: func(ctx context.Context, dir string, env []string, name string, args ...string) (string, string, error) {
			joined := strings.Join(args, " ")
			if out, ok := heads.answer(dir, joined); ok {
				return out, "", nil
			}
			if name != "git" || joined != "pull" {
				return "", "", errors.New("unexpected command")
			}
			cancel()
			return "", "", context.Canceled
		},
	}

	var stdout, stderr bytes.Buffer
	err := ExecuteWithRunner(ctx, runner, []string{"pull"}, strings.NewReader(""), &stdout, &stderr)
	assertExitCode(t, err, 1)
	if got := strings.Count(stdout.String(), "SKIP stopped: operation cancelled"); got != 1 {
		t.Fatalf("cancellation status count = %d\nstdout:\n%s\nstderr:\n%s", got, stdout.String(), stderr.String())
	}
	if strings.Contains(stdout.String(), "Summary:") || strings.Contains(stderr.String(), "Summary:") {
		t.Fatalf("summary printed after cancellation:\nstdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
	}
}

func TestFetchRunsOriginFetchAndCountsFailures(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	root := tempGitRepos(t, "failed", "fetched")
	t.Chdir(root)

	runner := fakeRunner{
		lookPath: fakeGitLookPath,
		run: func(ctx context.Context, dir string, env []string, name string, args ...string) (string, string, error) {
			if name != "git" || strings.Join(args, " ") != "fetch origin" {
				return "", "", errors.New("unexpected command")
			}
			switch filepath.Base(dir) {
			case "failed":
				return "fatal: 'origin' does not appear to be a git repository", "", errors.New("fetch failed")
			case "fetched":
				return "", "From example\n   1111111..2222222  main -> origin/main\n * [new tag] v1 -> v1\n", nil
			default:
				return "", "", errors.New("unexpected repo")
			}
		},
	}

	var stdout, stderr bytes.Buffer
	err := ExecuteWithRunner(context.Background(), runner, []string{"fetch"}, strings.NewReader(""), &stdout, &stderr)
	assertExitCode(t, err, 1)
	if !strings.Contains(stdout.String(), "OK fetched: 2 refs updated\nSummary: 1 updated, 0 up to date, 1 failed\n") {
		t.Fatalf("missing fetch summary:\nstdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
	}
}

func assertRemoteGitDeadline(t *testing.T, ctx context.Context) {
	t.Helper()
	deadline, ok := ctx.Deadline()
	if !ok {
		t.Fatal("remote git command ran without a deadline")
	}
	remaining := time.Until(deadline)
	if remaining <= 25*time.Second || remaining > git.RemoteTimeout {
		t.Fatalf("remote git deadline remaining = %s, want close to %s", remaining, git.RemoteTimeout)
	}
}

func TestFetchPruneUsesPruneFlag(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	root := tempGitRepos(t, "repo")
	t.Chdir(root)

	runner := fakeRunner{
		lookPath: fakeGitLookPath,
		run: func(ctx context.Context, dir string, env []string, name string, args ...string) (string, string, error) {
			if name != "git" || strings.Join(args, " ") != "fetch --prune origin" {
				return "", "", errors.New("unexpected command")
			}
			return "fetched\n", "", nil
		},
	}

	var stdout, stderr bytes.Buffer
	if err := ExecuteWithRunner(context.Background(), runner, []string{"fetch", "--prune"}, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("fetch returned error: %v\nstdout: %s\nstderr: %s", err, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "Summary: 0 updated, 1 up to date, 0 failed") {
		t.Fatalf("missing fetch summary:\nstdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
	}
}

func TestFetchRunsConcurrentlyAndPreservesOutputOrder(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	root := tempGitRepos(t, "a-slow", "b-fast")
	t.Chdir(root)

	var mu sync.Mutex
	active := 0
	maxActive := 0
	release := make(chan struct{})
	var releaseOnce sync.Once
	runner := fakeRunner{
		lookPath: fakeGitLookPath,
		run: func(ctx context.Context, dir string, env []string, name string, args ...string) (string, string, error) {
			if name != "git" || strings.Join(args, " ") != "fetch origin" {
				return "", "", errors.New("unexpected command")
			}
			done := trackConcurrentStart(&mu, &active, &maxActive, release, &releaseOnce)
			defer done()
			return "fetched\n", "", nil
		},
	}

	var stdout, stderr bytes.Buffer
	if err := ExecuteWithRunner(context.Background(), runner, []string{"fetch"}, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("fetch returned error: %v\nstdout: %s\nstderr: %s", err, stdout.String(), stderr.String())
	}
	if maxActive < 2 {
		t.Fatalf("fetch did not run concurrently; max active = %d", maxActive)
	}
	if !strings.Contains(stdout.String(), "Summary: 0 updated, 2 up to date, 0 failed") {
		t.Fatalf("missing fetch summary:\n%s", stdout.String())
	}
}

func TestPushSummaryCountsOutcomes(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	root := tempGitRepos(t, "failed", "pushed", "current")
	t.Chdir(root)

	runner := fakeRunner{
		lookPath: fakeGitLookPath,
		run: func(ctx context.Context, dir string, env []string, name string, args ...string) (string, string, error) {
			if name != "git" || strings.Join(args, " ") != "push --porcelain --force origin HEAD" {
				return "", "", errors.New("unexpected command")
			}
			switch filepath.Base(dir) {
			case "failed":
				return "", "push failed", errors.New("push failed")
			case "pushed":
				return "+\tHEAD:refs/heads/main\t1111111...2222222 (forced update)\nDone\n", "", nil
			case "current":
				return "=\tHEAD:refs/heads/main\t[up to date]\nDone\n", "", nil
			default:
				return "", "", errors.New("unexpected repo")
			}
		},
	}

	var stdout, stderr bytes.Buffer
	err := executeInteractive(t, context.Background(), runner, []string{"push", "--force-unsafe"}, strings.NewReader("y\n"), &stdout, &stderr)
	assertExitCode(t, err, 1)
	if strings.Count(stderr.String(), "Raw force push") != 1 {
		t.Fatalf("expected one confirmation prompt:\n%s", stderr.String())
	}
	if names := columnValues(stdout.String()); !slices.Equal(names, []string{"current", "failed", "pushed"}) {
		t.Fatalf("repositories listed before the prompt = %v:\n%s", names, stdout.String())
	}
	if !strings.Contains(stdout.String(), "OK pushed: force-pushed main\nSummary: 1 pushed, 1 up to date, 1 failed") {
		t.Fatalf("missing push summary:\nstdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
	}
}

func TestDescribePush(t *testing.T) {
	a := newApp(context.Background(), fakeRunner{run: func(ctx context.Context, dir string, env []string, name string, args ...string) (string, string, error) {
		if strings.Join(args, " ") == "rev-list --count 1111111..2222222" {
			return "3\n", "", nil
		}
		return "", "", errors.New("unknown range")
	}}, strings.NewReader(""), io.Discard, io.Discard)
	for _, tc := range []struct {
		name, line, detail string
		upToDate           bool
	}{
		{name: "normal", line: " \tHEAD:refs/heads/main\t1111111..2222222", detail: "push 3 commits to main"},
		{name: "uncountable", line: " \tHEAD:refs/heads/main\t3333333..4444444", detail: "push to main"},
		{name: "new branch", line: "*\tHEAD:refs/heads/feat/x\t[new branch]", detail: "push new branch feat/x"},
		{name: "forced", line: "+\tHEAD:refs/heads/main\t1111111...2222222 (forced update)", detail: "force-push main"},
		{name: "current", line: "=\tHEAD:refs/heads/main\t[up to date]", upToDate: true},
		{name: "unknown", line: "something else", detail: "push"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			push := describePush(a, "repo", "remote: note\nTo /tmp/remote.git\n"+tc.line+"\nDone\n")
			if detail := strings.TrimSpace(push.verb + " " + push.target); detail != tc.detail || push.upToDate != tc.upToDate {
				t.Fatalf("describePush = %q, %v; want %q, %v", detail, push.upToDate, tc.detail, tc.upToDate)
			}
		})
	}
}

func TestStatusSummaryUsesStdoutAndCountsFailures(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	root := tempGitRepos(t, "behind", "clean", "dirty", "failed", "noremote")
	t.Chdir(root)

	runner := fakeRunner{
		lookPath: fakeGitLookPath,
		run: func(ctx context.Context, dir string, env []string, name string, args ...string) (string, string, error) {
			behind := "0"
			if filepath.Base(dir) == "behind" {
				behind = "2"
			}
			if out, stderr, err, ok := originFixture(strings.Join(args, " "), "0", behind, filepath.Base(dir) == "noremote"); ok {
				return out, stderr, err
			}

			if name != "git" {
				return "", "", errors.New("unexpected command")
			}
			if strings.Join(args, " ") == "fetch --prune origin" {
				return "fetched\n", "", nil
			}
			if strings.Join(args, " ") != "status --porcelain=v2 --branch" {
				return "", "", errors.New("unexpected git args")
			}
			switch filepath.Base(dir) {
			case "behind":
				return "# branch.upstream origin/main\n# branch.ab +0 -2\n", "", nil
			case "clean":
				return "# branch.upstream origin/main\n# branch.ab +0 -0\n", "", nil
			case "dirty":
				return "# branch.upstream origin/main\n# branch.ab +0 -0\n1 .M N... 100644 100644 100644 abc abc main.go\n", "", nil
			case "failed":
				return "", "status failed", errors.New("status failed")
			case "noremote":
				return "# branch.head main\n", "", nil
			default:
				return "", "", errors.New("unexpected repo")
			}
		},
	}

	var stdout, stderr bytes.Buffer
	err := ExecuteWithRunner(context.Background(), runner, []string{"status"}, strings.NewReader(""), &stdout, &stderr)
	assertExitCode(t, err, 1)
	if !strings.Contains(stdout.String(), "Summary: 3 clean, 1 dirty, 1 behind, 1 no remote, 1 failed") {
		t.Fatalf("missing status summary:\nstdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
	}
	if names := columnValues(stdout.String()); !slices.Equal(names, []string{"failed", "behind", "dirty", "noremote", "clean"}) {
		t.Fatalf("status row order = %v:\n%s", names, stdout.String())
	}
	if strings.Contains(stderr.String(), "Summary:") {
		t.Fatalf("status summary should be on stdout, got stderr:\n%s", stderr.String())
	}
}

func TestReviewRunsConcurrentlyAndPreservesOutputOrder(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	root := tempGitRepos(t, "a-slow", "b-fast")
	t.Chdir(root)

	var mu sync.Mutex
	activeRevLists := 0
	maxActiveRevLists := 0
	release := make(chan struct{})
	var releaseOnce sync.Once
	runner := fakeRunner{
		lookPath: fakeGitLookPath,
		run: func(ctx context.Context, dir string, env []string, name string, args ...string) (string, string, error) {
			if name != "git" {
				return "", "", errors.New("unexpected command")
			}
			switch {
			case strings.Join(args, " ") == "fetch --prune origin":
				return "fetched\n", "", nil
			case strings.Join(args, " ") == "rev-list --left-right --count HEAD...refs/remotes/origin/main":
				done := trackConcurrentStart(&mu, &activeRevLists, &maxActiveRevLists, release, &releaseOnce)
				defer done()
				return "1 0\n", "", nil
			case strings.HasPrefix(strings.Join(args, " "), "rev-parse --verify commit^"):
				return "", "", errors.New("no parent")
			case len(args) >= 1 && args[0] == "diff":
				if strings.Contains(strings.Join(args, " "), "--numstat") {
					return "1\t0\tfile.go\x00", "", nil
				}
				return "A\x00file.go\x00", "", nil
			case args[0] == "ls-files":
				return "", "", nil
			default:
				if out, stderr, err, ok := originFixture(strings.Join(args, " "), "1", "0", false); ok {
					return out, stderr, err
				}
				return "", "", errors.New("unexpected git args")
			}
		},
	}

	var stdout, stderr bytes.Buffer
	if err := ExecuteWithRunner(context.Background(), runner, []string{"review"}, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("review returned error: %v\nstdout: %s\nstderr: %s", err, stdout.String(), stderr.String())
	}
	if maxActiveRevLists < 2 {
		t.Fatalf("review did not run concurrently; max active rev-lists = %d", maxActiveRevLists)
	}
	out := stdout.String()
	first := strings.Index(out, "a-slow")
	second := strings.Index(out, "b-fast")
	if first < 0 || second < 0 || first > second {
		t.Fatalf("review output not in repo order:\n%s", out)
	}
}

func TestCloneRunsConcurrentlyAndPreservesOutputOrder(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Chdir(t.TempDir())
	names := []string{}
	for i := range cloneWorkerLimit + 4 {
		names = append(names, fmt.Sprintf("owner/repo-%02d", i))
	}

	var mu sync.Mutex
	active, maxActive := 0, 0
	runner := fakeRunner{
		lookPath: func(name string) (string, error) {
			return "/usr/bin/" + name, nil
		},
		run: func(ctx context.Context, dir string, env []string, name string, args ...string) (string, string, error) {
			joined := strings.Join(args, " ")
			if strings.HasPrefix(joined, "repo list user ") {
				return strings.Join(names, "\tdescription\n") + "\tdescription\n", "", nil
			}
			if name != "gh" || !strings.HasPrefix(joined, "repo clone owner/repo-") {
				return "", "", errors.New("unexpected command: " + joined)
			}
			mu.Lock()
			active++
			maxActive = max(maxActive, active)
			mu.Unlock()
			time.Sleep(25 * time.Millisecond)
			mu.Lock()
			active--
			mu.Unlock()
			return "cloned\n", "", nil
		},
	}

	var stdout, stderr bytes.Buffer
	if err := ExecuteWithRunner(context.Background(), runner, []string{"clone", "--user", "user", "--visibility", "public", "--into", "clones"}, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("clone returned error: %v\nstdout: %s\nstderr: %s", err, stdout.String(), stderr.String())
	}
	if maxActive < 2 || maxActive > cloneWorkerLimit {
		t.Fatalf("clones at once = %d, want 2..%d", maxActive, cloneWorkerLimit)
	}
	lines := splitLines(stdout.String())
	for i, name := range names {
		if want := "OK " + strings.TrimPrefix(name, "owner/") + ": cloned into "; !strings.HasPrefix(lines[i], want) {
			t.Fatalf("line %d = %q, want prefix %q", i, lines[i], want)
		}
	}
}

func TestRenameRepoRunsGitHubMutationsSerially(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("GIT_WRANGLER_GITHUB_TOKEN", "token")
	root := tempGitRepos(t, "a-slow", "b-fast")
	t.Chdir(root)

	var mu sync.Mutex
	activeRenames := 0
	maxActiveRenames := 0
	runner := fakeRunner{
		lookPath: func(name string) (string, error) {
			if name == "git" || name == "gh" {
				return "/usr/bin/" + name, nil
			}
			return "", errors.New("unexpected command")
		},
		run: func(ctx context.Context, dir string, env []string, name string, args ...string) (string, string, error) {
			if name != "gh" {
				return "", "", errors.New("unexpected command")
			}
			joined := strings.Join(args, " ")
			switch {
			case joined == "api user -q .login":
				return "octo\n", "", nil
			case joined == "repo view --json name -q .name":
				return filepath.Base(dir) + "\n", "", nil
			case strings.HasPrefix(joined, "repo rename "):
				mu.Lock()
				activeRenames++
				if activeRenames > maxActiveRenames {
					maxActiveRenames = activeRenames
				}
				mu.Unlock()
				time.Sleep(25 * time.Millisecond)
				mu.Lock()
				activeRenames--
				mu.Unlock()
				return "renamed\n", "", nil
			default:
				return "", "", errors.New("unexpected gh args: " + joined)
			}
		},
	}

	var stdout, stderr bytes.Buffer
	if err := executeInteractive(t, context.Background(), runner, []string{"rename-repo"}, strings.NewReader("new-a\nnew-b\n"), &stdout, &stderr); err != nil {
		t.Fatalf("rename-repo returned error: %v\nstdout: %s\nstderr: %s", err, stdout.String(), stderr.String())
	}
	if maxActiveRenames != 1 {
		t.Fatalf("rename-repo mutations overlapped; max active = %d", maxActiveRenames)
	}
}

func TestRewriteAuthorsRunsFilterRepoConcurrentlyAndPreservesOutputOrder(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	root := tempGitRepos(t, "a-slow", "b-fast")
	t.Chdir(root)

	var mu sync.Mutex
	activeFilters := 0
	maxActiveFilters := 0
	release := make(chan struct{})
	var releaseOnce sync.Once
	runner := fakeRunner{
		lookPath: func(name string) (string, error) {
			if name == "git" || name == "git-filter-repo" {
				return "/usr/bin/" + name, nil
			}
			return "", errors.New("unexpected command")
		},
		run: func(ctx context.Context, dir string, env []string, name string, args ...string) (string, string, error) {
			joined := name + " " + strings.Join(args, " ")
			hash := fakeRewriteAuthorHash(dir)
			switch {
			case joined == "git fetch --prune origin":
				return "fetched\n", "", nil
			case joined == "git remote get-url origin":
				return "https://example.test/" + filepath.Base(dir) + ".git\n", "", nil
			case joined == "git rev-parse HEAD":
				return hash + "\n", "", nil
			case joined == "git for-each-ref --format=%(refname)%00%(objectname) refs/heads":
				return "refs/heads/main\x00" + hash + "\n", "", nil
			case joined == "git status --porcelain --untracked-files=no":
				return "", "", nil
			case strings.HasPrefix(joined, "git log --topo-order --reverse --format="):
				return fakeRewriteAuthorLog(hash), "", nil
			case strings.HasPrefix(joined, "git update-ref refs/git-wrangler/baseline-capture/"):
				return "", "", nil
			case strings.HasPrefix(joined, "git update-ref -d refs/git-wrangler/baseline-capture/"):
				return "", "", nil
			case strings.HasPrefix(joined, "git bundle create "):
				if err := os.WriteFile(args[2], []byte("bundle\n"), 0o644); err != nil {
					return "", "", err
				}
				return "", "", nil
			case joined == "git cat-file -p "+hash:
				return fakeRewriteAuthorCatFile(hash), "", nil
			case name == "/usr/bin/git-filter-repo" && strings.Contains(strings.Join(args, " "), "--commit-callback"):
				if !containsString(args, "--force") {
					return "", "", errors.New("rewrite-authors did not pass internal --force")
				}
				metadataDir := filepath.Join(dir, ".git", "filter-repo")
				if err := os.MkdirAll(metadataDir, 0o755); err != nil {
					return "", "", err
				}
				if err := os.WriteFile(filepath.Join(metadataDir, "commit-map"), []byte("old new\n"+hash+" "+hash+"new\n"), 0o644); err != nil {
					return "", "", err
				}
				done := trackConcurrentStart(&mu, &activeFilters, &maxActiveFilters, release, &releaseOnce)
				defer done()
				return "rewritten\n", "", nil
			default:
				return "", "", errors.New("unexpected command: " + joined)
			}
		},
	}

	var stdout, stderr bytes.Buffer
	err := ExecuteWithRunner(context.Background(), runner, []string{"rewrite-authors", "--name", "New Name", "--email", "new@example.test", "--yes"}, strings.NewReader(""), &stdout, &stderr)
	if err != nil {
		t.Fatalf("rewrite-authors returned error: %v\nstdout: %s\nstderr: %s", err, stdout.String(), stderr.String())
	}
	if maxActiveFilters < 2 {
		t.Fatalf("filter-repo runs did not overlap; max active = %d", maxActiveFilters)
	}
	if !strings.Contains(stdout.String(), "OK a-slow: rewrote 1 commit\nOK b-fast: rewrote 1 commit\nSummary: 2 rewritten, 0 unchanged, 0 failed") {
		t.Fatalf("missing rewrite-authors summary:\n%s", stdout.String())
	}
}

func fakeRewriteAuthorHash(dir string) string {
	return "hash-" + filepath.Base(dir)
}

func fakeRewriteAuthorLog(hash string) string {
	return hash + "\x00\x00" + "1700000000\x002023-11-14 22:13:20 +0000\x001700000000\x002023-11-14 22:13:20 +0000\x00N\x00dev@example.test\x1e"
}

func fakeRewriteAuthorCatFile(hash string) string {
	return "tree tree-" + hash + "\nauthor Test User <test@example.test> 1700000000 +0000\ncommitter Test User <test@example.test> 1700000000 +0000\n\nmessage\n"
}

func tempGitRepos(t *testing.T, names ...string) string {
	t.Helper()
	root := t.TempDir()
	for _, name := range names {
		if err := writeFakeGitDirForTest(filepath.Join(root, name, ".git")); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func trackConcurrentStart(mu *sync.Mutex, active, maxActive *int, release chan struct{}, releaseOnce *sync.Once) func() {
	mu.Lock()
	(*active)++
	if *active > *maxActive {
		*maxActive = *active
	}
	if *active >= 2 {
		releaseOnce.Do(func() { close(release) })
	}
	mu.Unlock()
	select {
	case <-release:
	case <-time.After(500 * time.Millisecond):
	}
	return func() {
		mu.Lock()
		*active--
		mu.Unlock()
	}
}

func fakeGitLookPath(name string) (string, error) {
	if name == "git" {
		return "/usr/bin/git", nil
	}
	return "", errors.New("unexpected command")
}

func assertExitCode(t *testing.T, err error, code int) {
	t.Helper()
	var exit exitError
	if !errors.As(err, &exit) || exit.code != code {
		t.Fatalf("expected exitError(%d), got %T %v", code, err, err)
	}
}

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kaufmann-dev/git-wrangler/internal/git"
)

// failureWorkspace creates one repository for each common reason why pull, push,
// fetch, or reset cannot work, and changes into the folder that holds them.
func failureWorkspace(t *testing.T) {
	t.Helper()
	t.Setenv("NO_COLOR", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	root, remotes := t.TempDir(), t.TempDir()
	clone := func(name string) string {
		origin := filepath.Join(remotes, name+".git")
		dir := filepath.Join(root, name)
		runGitForTest(t, "", "init", "--quiet", "--bare", "--initial-branch=main", origin)
		runGitForTest(t, "", "init", "--quiet", "--initial-branch=main", dir)
		configureGitUserForTest(t, dir)
		runGitForTest(t, dir, "remote", "add", "origin", origin)
		return dir
	}
	pushed := func(name string) string {
		dir := clone(name)
		commitFileForTest(t, dir, "a.txt", "a\n")
		runGitForTest(t, dir, "push", "--quiet", "--set-upstream", "origin", "main")
		return dir
	}
	// remoteCommit adds a commit to origin that the repository does not know yet.
	remoteCommit := func(dir, file string) {
		other := filepath.Join(t.TempDir(), "other")
		runGitForTest(t, "", "clone", "--quiet", filepath.Join(remotes, filepath.Base(dir)+".git"), other)
		configureGitUserForTest(t, other)
		commitFileForTest(t, other, file, "remote\n")
		runGitForTest(t, other, "push", "--quiet", "origin", "HEAD:main")
	}
	rewrite := func(dir string) {
		runGitForTest(t, dir, "commit", "--quiet", "--amend", "-m", "rewritten")
	}

	runGitForTest(t, "", "init", "--quiet", "--initial-branch=main", filepath.Join(root, "new"))
	local := filepath.Join(root, "local-only")
	runGitForTest(t, "", "init", "--quiet", "--initial-branch=main", local)
	configureGitUserForTest(t, local)
	commitFileForTest(t, local, "a.txt", "a\n")
	clone("empty")
	pushed("current")
	remoteCommit(pushed("behind"), "b.txt")
	unlinked := pushed("unlinked")
	remoteCommit(unlinked, "b.txt")
	runGitForTest(t, unlinked, "branch", "--unset-upstream")
	runGitForTest(t, pushed("detached"), "checkout", "--quiet", "--detach")
	diverged := pushed("diverged")
	remoteCommit(diverged, "b.txt")
	commitFileForTest(t, diverged, "c.txt", "c\n")
	conflict := pushed("conflict")
	remoteCommit(conflict, "a.txt")
	commitFileForTest(t, conflict, "a.txt", "local\n")
	dirty := pushed("dirty")
	remoteCommit(dirty, "a.txt")
	writeFileForTest(t, filepath.Join(dirty, "a.txt"), "unsaved\n")
	untracked := pushed("untracked")
	remoteCommit(untracked, "b.txt")
	writeFileForTest(t, filepath.Join(untracked, "b.txt"), "unsaved\n")
	rewrite(pushed("rewritten"))
	stale := pushed("rewritten-behind")
	remoteCommit(stale, "b.txt")
	rewrite(stale)
	pushed("gone")
	if err := os.RemoveAll(filepath.Join(remotes, "gone.git")); err != nil {
		t.Fatal(err)
	}
	refused := pushed("refused")
	commitFileForTest(t, refused, "b.txt", "b\n")
	hook := "#!/bin/sh\necho 'error: this branch is protected' >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(remotes, "refused.git", "hooks", "pre-receive"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
}

func writeFileForTest(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// assertFailureOutput checks that every line is there and that nothing is left
// of the messages Git writes for people who work in one repository.
func assertFailureOutput(t *testing.T, output string, want []string) {
	t.Helper()
	for _, line := range want {
		if !strings.Contains(output, line) {
			t.Errorf("missing %q", line)
		}
	}
	for _, noise := range []string{"hint:", "fatal:", "error:", "From ", "git config", "refspec", "git pull <", "[rejected]"} {
		if strings.Contains(output, noise) {
			t.Errorf("output still contains Git's own text %q", noise)
		}
	}
	if t.Failed() {
		t.Fatalf("output:\n%s", output)
	}
}

func TestPullExplainsWhyItCannotWork(t *testing.T) {
	failureWorkspace(t)
	stdout, stderr, err := runRealCLIForTest([]string{"pull"})
	assertExitCode(t, err, 1)
	assertFailureOutput(t, stdout+stderr, []string{
		"OK behind: pulled 1 commit\n",
		"OK unlinked: pulled 1 commit\n",
		"SKIP detached: no branch is checked out (detached HEAD)\n",
		"ERROR diverged: you and origin both have new commits; run git-wrangler pull --rebase --repo diverged\n",
		"ERROR dirty: uncommitted changes to a.txt are in the way; commit or stash them first\n",
		"ERROR untracked: untracked files are in the way, because origin has them too: b.txt; move or commit them first\n",
		"ERROR rewritten: this branch was rewritten after its last push, and a pull would bring the old commits back; run git-wrangler push --force --repo rewritten to replace them on origin, or git-wrangler reset --repo rewritten to return to them\n",
		"ERROR rewritten-behind: origin has commits that this branch never contained",
		"ERROR gone: origin was not found at ",
		// new and local-only have no origin; current, empty, and refused have nothing to pull.
		"Summary: 2 updated, 3 up to date, 2 no remote, 1 skipped, 7 failed\n",
	})
}

func TestPullRebaseExplainsConflicts(t *testing.T) {
	failureWorkspace(t)
	stdout, stderr, err := runRealCLIForTest([]string{"pull", "--rebase", "--repo", "conflict", "--repo", "dirty", "--repo", "diverged"})
	assertExitCode(t, err, 1)
	assertFailureOutput(t, stdout+stderr, []string{
		"ERROR conflict: your commits and those on origin conflict in a.txt; resolve this, or undo the pull with git -C conflict rebase --abort\n",
		"ERROR dirty: uncommitted changes are in the way; commit or stash them first\n",
		"OK diverged: pulled 1 commit\n",
	})
	_, stderr, _ = runRealCLIForTest([]string{"pull", "--repo", "conflict"})
	assertFailureOutput(t, stderr, []string{"ERROR conflict: "})
	runGitForTest(t, "conflict", "rebase", "--abort")
}

func TestPushExplainsWhyItCannotWork(t *testing.T) {
	for _, args := range [][]string{{"push"}, {"push", "--force"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			failureWorkspace(t)
			stdout, stderr, err := runRealCLIForTest(args)
			assertExitCode(t, err, 1)
			want := []string{
				"SKIP behind: nothing to push, but origin has new commits; run git-wrangler pull --repo behind\n",
				"SKIP detached: no branch is checked out (detached HEAD)\n",
				"ERROR diverged: origin has new commits; run git-wrangler pull --rebase --repo diverged first\n",
				"ERROR rewritten-behind: origin has commits that this branch never contained; a force push would delete them\n" +
					"  To keep them, run git-wrangler rollback-rewrites --repo rewritten-behind, then git-wrangler pull --repo rewritten-behind, and rewrite again.\n" +
					"  To delete them, run git-wrangler push --force-unsafe --repo rewritten-behind.\n",
				"ERROR refused: origin refused the push: this branch is protected\n",
				" 2 up to date, 2 no remote, 5 skipped, ",
			}
			if len(args) == 1 {
				want = append(want, "ERROR rewritten: this branch was rewritten after its last push; run git-wrangler push --force --repo rewritten to")
			} else {
				want = append(want, "OK rewritten: force-pushed main\n")
			}
			assertFailureOutput(t, stdout+stderr, want)
		})
	}
}

// Dropping the newest commit leaves a branch that looks as if it was only
// behind. Pulling would bring the dropped commit back.
func TestPushRecognizesRewriteThatDroppedTheNewestCommit(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	clone, _ := cloneWithOriginForTest(t, t.TempDir(), "repo")
	commitFileForTest(t, clone, "secret.txt", "secret\n")
	runGitForTest(t, clone, "push", "--quiet", "origin", "main")
	runGitForTest(t, clone, "reset", "--quiet", "--hard", "HEAD~1")
	_, stderr, err := runRealCLIForTest([]string{"push", "--repo", clone})
	assertExitCode(t, err, 1)
	assertFailureOutput(t, stderr, []string{"ERROR repo: this branch was rewritten after its last push; run git-wrangler push --force --repo "})
}

// Git itself would return to the old commits here: it discards the rewritten
// commit as a duplicate, or fast-forwards to the dropped one.
func TestPullKeepsRewrittenHistory(t *testing.T) {
	for name, rewrite := range map[string][]string{
		"changed": {"commit", "--quiet", "--amend", "-m", "rewritten"},
		"dropped": {"reset", "--quiet", "--hard", "HEAD~1"},
	} {
		for _, args := range [][]string{{"pull"}, {"pull", "--rebase"}} {
			t.Run(name+" "+strings.Join(args, " "), func(t *testing.T) {
				t.Setenv("NO_COLOR", "1")
				clone, _ := cloneWithOriginForTest(t, t.TempDir(), "repo")
				commitFileForTest(t, clone, "a.txt", "a\n")
				runGitForTest(t, clone, "push", "--quiet", "origin", "main")
				runGitForTest(t, clone, "branch", "--set-upstream-to=origin/main")
				runGitForTest(t, clone, rewrite...)
				before := runGitForTest(t, clone, "rev-parse", "HEAD")

				_, stderr, err := runRealCLIForTest(append(args, "--repo", clone))
				assertExitCode(t, err, 1)
				assertFailureOutput(t, stderr, []string{"a pull would bring the old commits back; run git-wrangler push --force --repo "})
				if after := runGitForTest(t, clone, "rev-parse", "HEAD"); after != before {
					t.Fatalf("pull moved the branch from %s to %s", before, after)
				}

				stdout, stderr, err := runRealCLIForTest([]string{"push", "--force", "--repo", clone})
				if err != nil {
					t.Fatalf("push: %v\n%s%s", err, stdout, stderr)
				}
				if stdout, stderr, err = runRealCLIForTest(append(args, "--repo", clone)); err != nil || !strings.Contains(stdout, "1 up to date") {
					t.Fatalf("pull after the push: %v\n%s%s", err, stdout, stderr)
				}
			})
		}
	}
}

// A topic branch that follows main is often rebased. Pulling main into it
// brings none of its own old commits back.
func TestPullFromAnotherBranchWorksAfterRewrite(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	clone, _ := cloneWithOriginForTest(t, t.TempDir(), "repo")
	runGitForTest(t, clone, "checkout", "--quiet", "-b", "topic", "--track", "origin/main")
	commitFileForTest(t, clone, "a.txt", "a\n")
	runGitForTest(t, clone, "push", "--quiet", "origin", "topic")
	runGitForTest(t, clone, "commit", "--quiet", "--amend", "-m", "rewritten")
	stdout, stderr, err := runRealCLIForTest([]string{"pull", "--repo", clone})
	if err != nil || !strings.Contains(stdout, "1 up to date") {
		t.Fatalf("%v\n%s%s", err, stdout, stderr)
	}
}

// Git deletes log entries after some time and then no longer knows that the
// branch once contained the commits on origin.
func TestForcePushWorksAfterGitExpiredTheLog(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	clone, origin := cloneWithOriginForTest(t, t.TempDir(), "repo")
	runGitForTest(t, clone, "reflog", "expire", "--expire=now", "--all")
	runGitForTest(t, clone, "commit", "--quiet", "--amend", "--allow-empty", "-m", "rewritten")
	runGitForTest(t, clone, "commit", "--quiet", "--amend", "--allow-empty", "-m", "rewritten again")

	_, stderr, err := runRealCLIForTest([]string{"push", "--repo", clone})
	assertExitCode(t, err, 1)
	assertFailureOutput(t, stderr, []string{"ERROR repo: this branch was rewritten after its last push; run git-wrangler push --force --repo "})

	stdout, stderr, err := runRealCLIForTest([]string{"push", "--force", "--dry-run", "--repo", clone})
	if err != nil || !strings.Contains(stdout, "would force-push main") {
		t.Fatalf("dry run: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
	if subject := runGitForTest(t, origin, "log", "-1", "--format=%s", "main"); strings.TrimSpace(subject) != "first" {
		t.Fatalf("dry run changed origin to %q", subject)
	}
	stdout, stderr, err = runRealCLIForTest([]string{"push", "--force", "--repo", clone})
	if err != nil || !strings.Contains(stdout, "OK repo: force-pushed main") {
		t.Fatalf("push: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
	if subject := runGitForTest(t, origin, "log", "-1", "--format=%s", "main"); strings.TrimSpace(subject) != "rewritten again" {
		t.Fatalf("origin has %q", subject)
	}
}

func TestMissingRemoteIsNoFailure(t *testing.T) {
	failureWorkspace(t)
	for _, args := range [][]string{{"pull"}, {"fetch"}, {"push"}, {"reset", "--yes"}} {
		args = append(args, "--repo", "new", "--repo", "local-only")
		stdout, stderr, err := runRealCLIForTest(args)
		if err != nil || !strings.HasSuffix(stdout, " 0 up to date, 2 no remote, 0 failed\n") || strings.Contains(stdout+stderr, "ERROR") {
			t.Fatalf("%s: %v\nstdout:\n%s\nstderr:\n%s", args[0], err, stdout, stderr)
		}
		stdout, _, err = runRealCLIForTest(append(args, "--json"))
		var document struct {
			OK           bool
			Summary      map[string]int
			Repositories []any
		}
		if jsonErr := json.Unmarshal([]byte(stdout), &document); err != nil || jsonErr != nil {
			t.Fatalf("%s --json: %v, %v\n%s", args[0], err, jsonErr, stdout)
		}
		if !document.OK || document.Summary["noRemote"] != 2 || document.Summary["failed"] != 0 || len(document.Repositories) != 0 {
			t.Fatalf("%s --json:\n%s", args[0], stdout)
		}
	}
}

func TestStatusCountsOnlyRepositoriesWithoutOriginAsNoRemote(t *testing.T) {
	failureWorkspace(t)
	args := []string{"status", "--no-fetch"}
	for _, name := range []string{"new", "local-only", "empty", "detached", "current"} {
		args = append(args, "--repo", name)
	}
	stdout, _, err := runRealCLIForTest(args)
	if err != nil || !strings.Contains(stdout, ", 2 no remote, 0 failed\n") || !strings.Contains(stdout, "no commits, no remote") {
		t.Fatalf("%v\n%s", err, stdout)
	}
	stdout, _, err = runRealCLIForTest(append(args, "--json"))
	if err != nil || !strings.Contains(stdout, `"noRemote":2`) {
		t.Fatalf("%v\n%s", err, stdout)
	}
}

func TestExplainRemoteFailureWithoutNetwork(t *testing.T) {
	const github = "https://user:token@github.com/owner/repo.git"
	for name, tc := range map[string]struct {
		url, output string
		err         error
		problem     string
		details     string
	}{
		"no login for GitHub": {url: github, output: "fatal: could not read Username for 'https://github.com': terminal prompts disabled",
			problem: "could not sign in to open https://github.com/owner/repo.git; check that it exists, then run gh auth login and gh auth setup-git"},
		"wrong login elsewhere": {url: "https://git.example.com/repo.git", output: "remote: Invalid username or token.\nfatal: Authentication failed for 'https://git.example.com/repo.git/'",
			problem: "could not sign in to open https://git.example.com/repo.git; check your Git credentials"},
		"unknown repository": {url: github, output: "remote: Repository not found.\nfatal: repository 'https://github.com/owner/repo.git/' not found",
			problem: "origin was not found at https://github.com/owner/repo.git; check the address and your access"},
		"offline": {url: github, output: "fatal: unable to access 'https://github.com/owner/repo.git/': Could not resolve host: github.com",
			problem: "could not reach github.com; check your connection"},
		"offline over SSH": {url: "git@example.com:owner/repo.git", output: "ssh: Could not resolve hostname example.com: Name or service not known\nfatal: Could not read from remote repository.",
			problem: "could not reach example.com; check your connection"},
		"SSH key refused": {url: "git@github.com:owner/repo.git", output: "git@github.com: Permission denied (publickey).\nfatal: Could not read from remote repository.\n\nPlease make sure you have the correct access rights\nand the repository exists.",
			problem: "could not sign in to github.com; check your SSH key"},
		"unknown SSH server": {url: "ssh://git@example.com:2222/repo.git", output: "Host key verification failed.\nfatal: Could not read from remote repository.",
			problem: "SSH does not know example.com yet; connect once with ssh to confirm its key"},
		"changed SSH server": {url: "ssh://git@example.com/repo.git", output: "@ WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED! @\nHost key verification failed.",
			problem: "git fetch failed", details: "@ WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED! @\nHost key verification failed."},
		"timeout": {url: github, err: git.RemoteTimeoutError{Operation: "fetch", Timeout: git.RemoteTimeout},
			problem: "git fetch timed out after 30s"},
		"unknown problem": {url: github, output: "From https://github.com/owner/repo\n   1111111..2222222  main -> origin/main\nhint: Try something else.\nerror: something new happened",
			problem: "git fetch failed", details: "error: something new happened"},
		"only a hint": {url: github, output: "hint: Try something else.",
			problem: "git fetch failed", details: "hint: Try something else."},
		"no output": {url: github, err: errors.New("exit status 128"),
			problem: "git fetch failed", details: "exit status 128"},
	} {
		t.Run(name, func(t *testing.T) {
			runner := fakeRunner{run: func(ctx context.Context, dir string, env []string, name string, args ...string) (string, string, error) {
				if strings.Join(args, " ") == "remote get-url origin" {
					return tc.url + "\n", "", nil
				}
				return "", "", errors.New("unexpected command")
			}}
			a := newApp(context.Background(), runner, strings.NewReader(""), io.Discard, io.Discard)
			if tc.err == nil {
				tc.err = errors.New("exit status 1")
			}
			got := explainRemoteFailure(a, repo{dir: "repo", display: "repo"}, "fetch", tc.output, tc.err)
			if got.outcome != remoteFailed || got.problem != tc.problem || got.output != tc.details {
				t.Fatalf("got %+v\nwant problem %q, details %q", got, tc.problem, tc.details)
			}
		})
	}
}

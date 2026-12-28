package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kaufmann-dev/git-wrangler/internal/run"
)

// cloneWithOriginForTest returns a clone with one pushed commit and its bare origin.
func cloneWithOriginForTest(t *testing.T, root, name string) (string, string) {
	t.Helper()
	origin := filepath.Join(root, name+".git")
	clone := filepath.Join(root, name)
	runGitForTest(t, root, "init", "--bare", "--quiet", "--initial-branch=main", origin)
	runGitForTest(t, root, "clone", "--quiet", origin, clone)
	runGitForTest(t, clone, "symbolic-ref", "HEAD", "refs/heads/main")
	configureGitUserForTest(t, clone)
	runGitForTest(t, clone, "commit", "--allow-empty", "--quiet", "-m", "first")
	runGitForTest(t, clone, "push", "--quiet", "origin", "main")
	return clone, origin
}

func configureGitUserForTest(t *testing.T, dir string) {
	t.Helper()
	runGitForTest(t, dir, "config", "user.name", "Test")
	runGitForTest(t, dir, "config", "user.email", "test@example.com")
}

func TestForcePushKeepsRemoteCommitsTheBranchNeverContained(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	root := t.TempDir()
	clone, origin := cloneWithOriginForTest(t, root, "repo")
	push := func() (string, string, error) {
		var stdout, stderr bytes.Buffer
		err := ExecuteWithRunner(context.Background(), run.New(), []string{"push", "--force", "--repo", clone}, strings.NewReader(""), &stdout, &stderr)
		return stdout.String(), stderr.String(), err
	}

	runGitForTest(t, clone, "commit", "--amend", "--allow-empty", "--quiet", "-m", "rewritten")
	stdout, stderr, err := push()
	if err != nil || !strings.Contains(stdout, "OK repo: force-pushed main") {
		t.Fatalf("push of rewritten history: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}

	other := filepath.Join(root, "other")
	runGitForTest(t, root, "clone", "--quiet", origin, other)
	configureGitUserForTest(t, other)
	runGitForTest(t, other, "commit", "--allow-empty", "--quiet", "-m", "newer remote work")
	runGitForTest(t, other, "push", "--quiet")
	if err := os.RemoveAll(other); err != nil {
		t.Fatal(err)
	}

	runGitForTest(t, clone, "fetch", "--quiet", "origin")
	runGitForTest(t, clone, "commit", "--amend", "--allow-empty", "--quiet", "-m", "rewritten again")
	stdout, stderr, err = push()
	assertExitCode(t, err, 1)
	for _, want := range []string{"ERROR repo: origin has commits that this branch never contained", "would delete them", "rollback-rewrites", "Summary: 0 pushed"} {
		if !strings.Contains(stdout+stderr, want) {
			t.Fatalf("missing %q:\nstdout: %s\nstderr: %s", want, stdout, stderr)
		}
	}
	if strings.Contains(stderr, "hint:") {
		t.Fatalf("Git's advice to pull would merge the old history back:\n%s", stderr)
	}
	if subject := runGitForTest(t, origin, "log", "-1", "--format=%s", "main"); strings.TrimSpace(subject) != "newer remote work" {
		t.Fatalf("remote tip = %q, want the newer remote commit", subject)
	}
}

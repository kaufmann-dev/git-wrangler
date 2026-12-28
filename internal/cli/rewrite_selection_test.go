package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func commitAsForTest(t *testing.T, dir, email, message string) {
	t.Helper()
	cmd := exec.Command("git", "commit", "--allow-empty", "--quiet", "-m", message)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_EMAIL="+email, "GIT_AUTHOR_DATE=2024-01-02T03:04:05Z", "GIT_COMMITTER_DATE=2024-01-02T03:04:05Z")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git commit failed: %v\n%s", err, out)
	}
}

func twoAuthorRepositoryForTest(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "repo")
	runGitForTest(t, "", "init", "--quiet", "--initial-branch=main", dir)
	configureGitUserForTest(t, dir)
	commitAsForTest(t, dir, "me@example.test", "mine\n\nCo-authored-by: Bot <bot@example.test>")
	commitAsForTest(t, dir, "other@example.test", "theirs\n\nCo-authored-by: Bot <bot@example.test>")
	return dir
}

func TestAuthorFilterLimitsEveryRewrite(t *testing.T) {
	requireGitFilterRepoForTest(t)
	t.Setenv("NO_COLOR", "1")
	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "rewrite-authors", args: []string{"rewrite-authors", "--name", "New", "--email", "new@example.test"}},
		{name: "rewrite-coauthors", args: []string{"rewrite-coauthors", "remove", "--all"}},
		{name: "rewrite-hours", args: []string{"rewrite-hours", "--window", "18:00-19:00"}},
		{name: "rewrite-dates", args: []string{"rewrite-dates", "--start-date", "2020-01-01", "--end-date", "2024-01-01"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := twoAuthorRepositoryForTest(t)
			const format = "--format=%an|%ae|%aI|%B"
			mine := runGitForTest(t, dir, "log", "-1", format, "HEAD~1")
			theirs := runGitForTest(t, dir, "log", "-1", format, "HEAD")
			stdout, stderr, err := runRealCLIForTest(append(tc.args, "--repo", dir, "--no-fetch", "--yes", "--author", "ME@example.test"))
			if err != nil {
				t.Fatalf("%v\nstdout: %s\nstderr: %s", err, stdout, stderr)
			}
			if !strings.Contains(stdout+stderr, "by ME@example.test") {
				t.Fatalf("preview does not name the filter:\nstdout: %s\nstderr: %s", stdout, stderr)
			}
			if got := runGitForTest(t, dir, "log", "-1", format, "HEAD~1"); got == mine {
				t.Fatalf("selected commit is unchanged: %q", got)
			}
			if got := runGitForTest(t, dir, "log", "-1", format, "HEAD"); got != theirs {
				t.Fatalf("commit of another author changed:\ngot  %q\nwant %q", got, theirs)
			}
		})
	}
}

func TestAuthorFilterRequiresEmail(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	for _, command := range []string{"log", "rewrite-hours"} {
		_, stderr, err := runRealCLIForTest([]string{command, "--author", "Some Name"})
		if err == nil || !strings.Contains(stderr, `--author must be an email address, not "Some Name"`) {
			t.Fatalf("%s: err = %v, stderr = %s", command, err, stderr)
		}
	}
}

func TestRepeatedRepoTargetsEachRepositoryOnce(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	root := tempGitRepos(t, "one", "two", "three")
	t.Chdir(root)
	a := newApp(t.Context(), fakeRunner{}, strings.NewReader(""), nil, nil)
	targets, err := resolveRepositoryTargets(a, []string{"two", "one", "./two", filepath.Join(root, "one")})
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, target := range targets {
		names = append(names, target.display)
	}
	if got := strings.Join(names, " "); got != "two one" {
		t.Fatalf("targets = %q, want %q", got, "two one")
	}
	if _, err := resolveRepositoryTargets(a, []string{"one", "missing"}); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("missing repository error = %v", err)
	}
}

func TestLogSelectsUnconventionalCommitsOnAllBranches(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	dir := filepath.Join(t.TempDir(), "repo")
	runGitForTest(t, "", "init", "--quiet", "--initial-branch=main", dir)
	configureGitUserForTest(t, dir)
	commitAsForTest(t, dir, "me@example.test", "feat: conventional")
	commitAsForTest(t, dir, "me@example.test", "Add things")
	runGitForTest(t, dir, "switch", "--quiet", "-c", "topic")
	commitAsForTest(t, dir, "other@example.test", "Topic work")
	runGitForTest(t, dir, "switch", "--quiet", "main")
	commitAsForTest(t, dir, "me@example.test", `Revert "Add things"`)
	runGitForTest(t, dir, "merge", "--quiet", "--no-ff", "-m", "Join topic", "topic")
	runGitForTest(t, dir, "switch", "--quiet", "-c", "local-only")
	commitAsForTest(t, dir, "me@example.test", "Unmerged work")
	runGitForTest(t, dir, "switch", "--quiet", "main")

	for _, tc := range []struct {
		args []string
		want []string
	}{
		{args: []string{"--unconventional"}, want: []string{"Add things", "Topic work"}},
		{args: []string{"--unconventional", "--branches"}, want: []string{"Add things", "Topic work", "Unmerged work"}},
		{args: []string{"--unconventional", "--branches", "--author", "ME@example.test"}, want: []string{"Add things", "Unmerged work"}},
	} {
		stdout, stderr, err := runRealCLIForTest(append([]string{"log", "--repo", dir}, tc.args...))
		if err != nil {
			t.Fatalf("%v: %v\n%s", tc.args, err, stderr)
		}
		for _, subject := range []string{"conventional", "Add things", "Topic work", "Revert", "Join topic", "Unmerged work"} {
			if got, want := strings.Contains(stdout, subject), containsString(tc.want, subject); got != want {
				t.Fatalf("%v: %q listed = %v, want %v:\n%s", tc.args, subject, got, want, stdout)
			}
		}
	}
}

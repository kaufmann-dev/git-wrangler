package cli

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/spf13/cobra"
)

type jsonDocument struct {
	OK           bool           `json:"ok"`
	DryRun       *bool          `json:"dryRun"`
	Error        *jsonError     `json:"error"`
	Summary      map[string]int `json:"summary"`
	Repositories []reportRow    `json:"repositories"`
	Commits      []logJSONCommit
	Warnings     []string `json:"warnings"`
}

// runJSONForTest runs a command with --json and checks what holds for every
// document: it is the only output, and ok matches the exit code.
func runJSONForTest(t *testing.T, args ...string) jsonDocument {
	t.Helper()
	stdout, stderr, err := runRealCLIForTest(append(args, "--json"))
	if stderr != "" {
		t.Fatalf("%v wrote to stderr:\n%s", args, stderr)
	}
	var doc jsonDocument
	decoder := json.NewDecoder(strings.NewReader(stdout))
	if decodeErr := decoder.Decode(&doc); decodeErr != nil {
		t.Fatalf("%v did not print a JSON document: %v\n%s", args, decodeErr, stdout)
	}
	if _, extra := decoder.Token(); extra != io.EOF {
		t.Fatalf("%v printed more than one document:\n%s", args, stdout)
	}
	if doc.OK != (err == nil) {
		t.Fatalf("%v: ok = %v, but error = %v\n%s", args, doc.OK, err, stdout)
	}
	return doc
}

// jsonRepositoryForTest returns a clone that every command has work to do in.
// Without uncommitted changes it can also be rewritten.
func jsonRepositoryForTest(t *testing.T, dirty bool) (string, string) {
	t.Helper()
	clone, origin := cloneWithOriginForTest(t, t.TempDir(), "repo")
	runGitForTest(t, clone, "fetch", "--quiet", "--prune", "origin") // previews fetch, which may set origin/HEAD
	files := map[string]string{".env": "SECRET=1\n", ".gitignore": "build/\n", "build/out.txt": "out\n", "main.go": "package main\n"}
	if !dirty {
		files["LICENSE"] = "old license\n"
	}
	writeFilesForTest(t, clone, files)
	runGitForTest(t, clone, "add", "-A", "--force")
	runGitForTest(t, clone, "commit", "--quiet", "-m", "messy work\n\nCo-authored-by: Bot <bot@example.test>")
	if dirty {
		writeFilesForTest(t, clone, map[string]string{"main.go": "package changed\n", ".DS_Store": "x"})
	}
	return clone, origin
}

func writeFilesForTest(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// snapshotForTest describes everything a preview must not touch.
func snapshotForTest(t *testing.T, clone, origin string) string {
	t.Helper()
	var state strings.Builder
	for _, args := range [][]string{{"symbolic-ref", "HEAD"}, {"for-each-ref"}, {"ls-files", "-s"}, {"status", "--porcelain", "--ignored"}, {"diff"}} {
		state.WriteString(runGitForTest(t, clone, args...))
	}
	state.WriteString(runGitForTest(t, origin, "for-each-ref"))
	err := filepath.WalkDir(clone, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() && entry.Name() == ".git" {
			return filepath.SkipDir
		}
		if !entry.IsDir() {
			data, _ := os.ReadFile(path)
			state.WriteString(path + "\n" + string(data))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	manifest, _ := os.ReadFile(filepath.Join(clone, ".git", "git-wrangler", "baseline", "manifest.json"))
	return state.String() + string(manifest)
}

func TestJSONDryRunConfirmationAndResult(t *testing.T) {
	requireGitFilterRepoForTest(t)
	for _, tc := range []struct {
		args    []string
		dirty   bool
		direct  bool // changes something without a confirmation
		prepare []string
	}{
		{args: []string{"push"}, direct: true},
		{args: []string{"push", "--force"}, direct: true},
		{args: []string{"push", "--force-unsafe"}},
		{args: []string{"fix-gitignore"}, dirty: true},
		{args: []string{"license", "--type", "mit", "--name", "Ada"}, dirty: true, direct: true},
		{args: []string{"license", "--type", "mit", "--name", "Ada", "--overwrite"}},
		{args: []string{"license", "remove"}},
		{args: []string{"rename-branch", "--oldbranch", "main", "--newbranch", "trunk"}},
		{args: []string{"reset"}, dirty: true},
		{args: []string{"untrack"}, dirty: true},
		{args: []string{"remove-secrets"}},
		{args: []string{"rewrite-authors", "--name", "New", "--email", "new@example.test"}},
		{args: []string{"rewrite-coauthors", "add", "--coauthor", "New <new@example.test>"}},
		{args: []string{"rewrite-coauthors", "replace", "--email", "bot@example.test", "--coauthor", "New <new@example.test>"}},
		{args: []string{"rewrite-coauthors", "remove", "--all"}},
		{args: []string{"rewrite-dates", "--start-date", "2020-01-01", "--end-date", "2020-02-01"}},
		{args: []string{"rewrite-hours", "--window", "03:00-03:30"}},
		{args: []string{"rollback-rewrites"}, prepare: []string{"rewrite-coauthors", "remove", "--all", "--yes"}},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			t.Parallel()
			clone, origin := jsonRepositoryForTest(t, tc.dirty)
			if tc.prepare != nil {
				if _, stderr, err := runRealCLIForTest(append(tc.prepare, "--repo", clone)); err != nil {
					t.Fatalf("%v: %v\n%s", tc.prepare, err, stderr)
				}
			}
			args := append(tc.args, "--repo", clone)
			before := snapshotForTest(t, clone, origin)
			planned := func(doc jsonDocument) {
				t.Helper()
				if doc.Summary["planned"] != 1 || doc.Summary["changed"] != 0 || len(doc.Repositories) != 1 || doc.Repositories[0].Status != rowPlanned || doc.Repositories[0].Path != clone || doc.Repositories[0].Detail == "" {
					t.Fatalf("plan = %+v", doc)
				}
				if after := snapshotForTest(t, clone, origin); after != before {
					t.Fatalf("a preview changed the repository:\n%s\nwas:\n%s", after, before)
				}
			}

			doc := runJSONForTest(t, append(args, "--dry-run", "--yes")...)
			if !doc.OK || doc.DryRun == nil || !*doc.DryRun || doc.Error != nil {
				t.Fatalf("dry run = %+v", doc)
			}
			planned(doc)

			stdout, stderr, err := runRealCLIForTest(append(args, "--dry-run"))
			if err != nil || !strings.Contains(stdout, "SKIP dry run: ") || !strings.Contains(stdout, "Summary: 1 planned") {
				t.Fatalf("dry run for people: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
			}

			if !tc.direct {
				doc = runJSONForTest(t, args...)
				if doc.OK || doc.Error == nil || doc.Error.Code != codeConfirmationRequired || *doc.DryRun {
					t.Fatalf("missing confirmation = %+v", doc)
				}
				planned(doc)
			}

			doc = runJSONForTest(t, append(args, "--yes")...)
			if !doc.OK || doc.Summary["changed"] != 1 || len(doc.Repositories) != 1 || doc.Repositories[0].Status != rowChanged {
				t.Fatalf("result = %+v", doc)
			}
			if after := snapshotForTest(t, clone, origin); after == before {
				t.Fatal("the command reported a change, but nothing changed")
			}
		})
	}
}

func TestAIDryRunSendsNothing(t *testing.T) {
	requireGitFilterRepoForTest(t)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("GIT_WRANGLER_AI_API_KEY", "test-key")
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
	defer server.Close()
	saveAIConfig(t, server.URL)
	for _, tc := range []struct {
		command string
		dirty   bool
	}{{"commit", true}, {"rewrite-commits", false}} {
		clone, origin := jsonRepositoryForTest(t, tc.dirty)
		before := snapshotForTest(t, clone, origin)
		doc := runJSONForTest(t, tc.command, "--repo", clone, "--dry-run", "--yes")
		if !doc.OK || doc.Summary["planned"] != 1 || doc.Repositories[0].Commits < 1 {
			t.Fatalf("%s plan = %+v", tc.command, doc)
		}
		if after := snapshotForTest(t, clone, origin); after != before {
			t.Fatalf("%s --dry-run changed the repository", tc.command)
		}
	}
	if requests.Load() != 0 {
		t.Fatalf("dry runs sent %d API requests", requests.Load())
	}
}

func TestJSONRowsNameWhatChanges(t *testing.T) {
	requireGitFilterRepoForTest(t)
	clone, _ := jsonRepositoryForTest(t, false)
	secrets := runJSONForTest(t, "remove-secrets", "--repo", clone, "--dry-run").Repositories[0]
	if len(secrets.Files) != 1 || secrets.Files[0] != ".env" {
		t.Fatalf("remove-secrets row = %+v", secrets)
	}
	if untrack := runJSONForTest(t, "untrack", "--repo", clone, "--dry-run").Repositories[0]; len(untrack.Files) != 1 || untrack.Files[0] != "build/out.txt" {
		t.Fatalf("untrack row = %+v", untrack)
	}
	if coauthors := runJSONForTest(t, "rewrite-coauthors", "remove", "--all", "--repo", clone, "--dry-run").Repositories[0]; coauthors.Commits != 1 {
		t.Fatalf("rewrite-coauthors row = %+v", coauthors)
	}
}

func TestJSONFailuresHaveCodes(t *testing.T) {
	clone, _ := jsonRepositoryForTest(t, true)
	for _, tc := range []struct {
		args []string
		code errorCode
	}{
		{args: []string{"push", "--nope"}, code: codeInvalidUsage},
		{args: []string{"status", "--nope"}, code: codeInvalidUsage},
		{args: []string{"log", "--limit", "-1"}, code: codeInvalidUsage},
		{args: []string{"license"}, code: codeInvalidUsage},
		{args: []string{"fetch", "--guided"}, code: codeInvalidUsage},
		{args: []string{"status", "--repo", filepath.Join(clone, "missing")}, code: codeInvalidUsage},
		{args: []string{"fetch", "--repo", filepath.Join(clone, "missing")}, code: codeInvalidUsage},
	} {
		doc := runJSONForTest(t, tc.args...)
		if doc.OK || doc.Error == nil || doc.Error.Code != tc.code || doc.Error.Message == "" {
			t.Fatalf("%v = %+v, want code %s", tc.args, doc, tc.code)
		}
	}

	runGitForTest(t, clone, "remote", "set-url", "origin", filepath.Join(clone, "missing"))
	for _, command := range []string{"fetch", "pull", "push"} {
		doc := runJSONForTest(t, command, "--repo", clone)
		if doc.OK || len(doc.Repositories) != 1 || doc.Repositories[0].Error == nil {
			t.Fatalf("%s without a reachable origin = %+v", command, doc)
		}
	}
}

func TestJSONReportsDirtyRepositoryAsRow(t *testing.T) {
	requireGitFilterRepoForTest(t)
	clone, _ := jsonRepositoryForTest(t, true)
	// A problem in one repository is a row, not an error of the command.
	doc := runJSONForTest(t, "rewrite-coauthors", "remove", "--all", "--repo", clone, "--dry-run")
	if doc.OK || doc.Error != nil || doc.Summary["failed"] != 1 || doc.Repositories[0].Status != rowFailed || !strings.Contains(doc.Repositories[0].Error.Message, "commit or stash them first") {
		t.Fatalf("dirty repository = %+v", doc)
	}
}

func TestJSONWithoutRepositories(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, args := range [][]string{{"fetch"}, {"push"}, {"log"}, {"untrack"}, {"rollback-rewrites"}} {
		doc := runJSONForTest(t, args...)
		if !doc.OK || len(doc.Warnings) != 1 || doc.Repositories == nil {
			t.Fatalf("%v = %+v", args, doc)
		}
	}
}

func TestLogJSON(t *testing.T) {
	clone, _ := jsonRepositoryForTest(t, false)
	runGitForTest(t, clone, "checkout", "--quiet", "-b", "topic")
	runGitForTest(t, clone, "commit", "--allow-empty", "--quiet", "-m", "feat(ui)!: add thing")

	doc := runJSONForTest(t, "log", "--repo", clone, "--unconventional", "--branches", "--diff")
	if doc.Summary["commits"] != 2 || doc.Summary["matched"] != 2 || len(doc.Commits) != 2 {
		t.Fatalf("log = %+v", doc)
	}
	commit := doc.Commits[slices.IndexFunc(doc.Commits, func(commit logJSONCommit) bool { return commit.Subject == "messy work" })]
	if commit.Path != clone || len(commit.Commit) != 40 || commit.Email != "test@example.com" || commit.Conventional || commit.Generated {
		t.Fatalf("commit = %+v", commit)
	}
	if len(commit.Coauthors) != 1 || commit.Coauthors[0] != "Bot <bot@example.test>" {
		t.Fatalf("coauthors = %v", commit.Coauthors)
	}
	for _, want := range []string{"A\tmain.go", "1\t0\tmain.go", "+package main"} {
		if !strings.Contains(commit.Diff, want) {
			t.Fatalf("diff is missing %q:\n%s", want, commit.Diff)
		}
	}
	if strings.Contains(commit.Diff, "SECRET=1") {
		t.Fatalf("diff exposes a secret:\n%s", commit.Diff)
	}

	doc = runJSONForTest(t, "log", "--repo", clone, "--branches", "--limit", "1")
	if doc.Summary["commits"] != 1 || doc.Summary["matched"] != 3 || len(doc.Commits) != 1 {
		t.Fatalf("a cut list must say so: %+v", doc.Summary)
	}
	doc = runJSONForTest(t, "log", "--repo", clone, "--branches", "--type", "feat")
	if commit := doc.Commits[0]; commit.Type != "feat" || commit.Scope != "ui" || !commit.Breaking || !commit.Conventional || commit.Diff != "" {
		t.Fatalf("commit = %+v", commit)
	}
	if _, stderr, err := runRealCLIForTest([]string{"log", "--repo", clone, "--diff"}); err == nil || !strings.Contains(stderr, "--diff requires --json") {
		t.Fatalf("--diff without --json: %v\n%s", err, stderr)
	}
}

func TestReviewAndActivityJSON(t *testing.T) {
	clone, origin := jsonRepositoryForTest(t, true)
	before := snapshotForTest(t, clone, origin)
	stdout, _, err := runRealCLIForTest([]string{"review", "--repo", clone, "--json", "--diff"})
	if err != nil || !strings.Contains(stdout, "+package changed") {
		t.Fatalf("review --diff: %v\n%s", err, stdout)
	}
	if after := snapshotForTest(t, clone, origin); after != before {
		t.Fatal("review --diff changed the repository")
	}
	stdout, _, err = runRealCLIForTest([]string{"activity", "--repo", clone, "--all", "--json"})
	if err != nil || !strings.Contains(stdout, `"summary": {"commits":2,"failed":0,"repositories":1}`) || !strings.Contains(stdout, `"days": {"20`) {
		t.Fatalf("activity: %v\n%s", err, stdout)
	}
}

func TestEveryNoninteractiveCommandHasJSON(t *testing.T) {
	interactive := map[string]bool{"init": true, "config set": true, "config unset": true}
	var check func(*cobra.Command)
	check = func(cmd *cobra.Command) {
		name := strings.TrimPrefix(cmd.CommandPath(), "git-wrangler ")
		if name == "completion" || name == "help" || name == "agents" || strings.HasPrefix(name, "config file") {
			return
		}
		for _, child := range cmd.Commands() {
			check(child)
		}
		if hasJSON := cmd.Flags().Lookup("json") != nil; hasJSON == interactive[name] && !cmd.HasSubCommands() {
			t.Errorf("%s: has --json = %v", name, hasJSON)
		}
		if cmd.Flags().Lookup("yes") != nil && cmd.Flags().Lookup("dry-run") == nil {
			t.Errorf("%s has --yes but no --dry-run", name)
		}
	}
	for _, cmd := range newRootCommand(newApp(context.Background(), fakeRunner{}, strings.NewReader(""), io.Discard, io.Discard)).Commands() {
		check(cmd)
	}
}

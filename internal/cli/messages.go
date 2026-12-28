package cli

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/kaufmann-dev/git-wrangler/internal/ai"
	"github.com/kaufmann-dev/git-wrangler/internal/repos"
	"github.com/kaufmann-dev/git-wrangler/internal/trailers"
	"github.com/spf13/cobra"
)

// suppliedMessage is one line of a --messages file: a commit message written by
// an agent or a person instead of the built-in AI.
type suppliedMessage struct {
	line    int
	Path    string `json:"path"`
	Commit  string `json:"commit"`
	Message string `json:"message"`
}

// lineProblems collects what is wrong in a --messages file, so that one run
// reports all of it.
type lineProblems map[int]string

func (problems lineProblems) add(line int, format string, args ...any) {
	if problems[line] == "" {
		problems[line] = fmt.Sprintf(format, args...)
	}
}

// report prints the problems as one error and tells whether there were any.
func (problems lineProblems) report(a *app, file string) bool {
	if len(problems) == 0 {
		return false
	}
	const shown = 20
	lines := make([]int, 0, len(problems))
	for line := range problems {
		lines = append(lines, line)
	}
	slices.Sort(lines)
	text := fmt.Sprintf("%s in %s; nothing was changed.", countOf(len(lines), "line is invalid", "lines are invalid"), file)
	for i, line := range lines {
		if i == shown {
			text += fmt.Sprintf("\n  and %d more", len(lines)-shown)
			break
		}
		text += fmt.Sprintf("\n  line %d: %s", line, problems[line])
	}
	a.plainErrorf("%s", text)
	return true
}

// messageFileFromCommand reads --messages and rejects options that only the
// built-in AI understands.
func messageFileFromCommand(a *app, cmd *cobra.Command) (string, bool) {
	file := stringFlagValue(cmd, "messages")
	if !flagChanged(cmd, "messages") {
		return "", true
	}
	if file == "" {
		a.plainErrorf("--messages needs a file, or - for stdin.")
		return "", false
	}
	for _, name := range []string{"body", "rpm", "concurrency", "timeout", "batch-size", "skip-conventional", "require-scope"} {
		if flagChanged(cmd, name) {
			a.plainErrorf("--%s belongs to the built-in AI and cannot be combined with --messages.", name)
			return "", false
		}
	}
	return file, true
}

// readSuppliedMessages parses the JSON Lines of a --messages file.
func readSuppliedMessages(a *app, file string) ([]suppliedMessage, bool) {
	input := a.stdin
	if file != "-" {
		opened, err := os.Open(file)
		if err != nil {
			a.plainErrorf("could not read --messages: %s", err.Error())
			return nil, false
		}
		defer opened.Close()
		input = opened
	}
	messages := []suppliedMessage{}
	problems := lineProblems{}
	reader := bufio.NewReader(input)
	for line := 1; ; line++ {
		text, err := reader.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			a.plainFailf(codeFailed, "could not read --messages: %s", err.Error())
			return nil, false
		}
		if strings.TrimSpace(text) != "" {
			message := suppliedMessage{line: line}
			decodeErr := json.Unmarshal([]byte(text), &message)
			message.Message = strings.TrimSpace(strings.ReplaceAll(message.Message, "\r\n", "\n"))
			switch {
			case decodeErr != nil:
				problems.add(line, "not a JSON object with path, commit, and message as text: %s", decodeErr.Error())
			case message.Path == "":
				problems.add(line, "path is missing")
			case message.Message == "":
				problems.add(line, "message is missing or empty")
			case strings.Contains(message.Message, "\x00"):
				problems.add(line, "message contains a NUL character")
			}
			messages = append(messages, message)
		}
		if err != nil {
			break
		}
	}
	if problems.report(a, messageFileName(file)) {
		return nil, false
	}
	if len(messages) == 0 {
		a.plainErrorf("%s contains no messages.", messageFileName(file))
		return nil, false
	}
	return messages, true
}

func messageFileName(file string) string {
	if file == "-" {
		return "stdin"
	}
	return file
}

// messagesByRepository assigns messages to the target repositories in their
// order. With --repo, messages for other repositories are left out, so that one
// file can be applied step by step.
func messagesByRepository(targets []repo, limited bool, messages []suppliedMessage, problems lineProblems) ([]repo, map[string][]suppliedMessage) {
	byPath := map[string]repo{}
	for _, target := range targets {
		byPath[repos.CanonicalPath(target.dir)] = target
	}
	byRepo := map[string][]suppliedMessage{}
	for _, message := range messages {
		target, ok := byPath[repos.CanonicalPath(message.Path)]
		if ok {
			byRepo[target.dir] = append(byRepo[target.dir], message)
			continue
		}
		if _, err := repos.ResolveExact(message.Path); err != nil || !limited {
			problems.add(message.line, "%s is not a target repository; use the path from the JSON output and the same directory", message.Path)
		}
	}
	involved := []repo{}
	for _, target := range targets {
		if len(byRepo[target.dir]) > 0 {
			involved = append(involved, target)
		}
	}
	return involved, byRepo
}

// runRewriteSuppliedMessages is rewrite-commits --messages. It needs no AI
// settings and sends nothing.
func runRewriteSuppliedMessages(a *app, opts rewriteCommitsOptions) int {
	messages, ok := readSuppliedMessages(a, opts.messages)
	if !ok {
		return 1
	}
	if !requireGit(a, "rewrite-commits") {
		return 1
	}
	filterCmd, ok := filterRepoCommand(a, "rewrite-commits")
	if !ok {
		return 1
	}
	targets, code := selectRepositories(a, opts.target.historyRepositories)
	if len(targets) == 0 {
		return code
	}
	problems := lineProblems{}
	for _, message := range messages {
		if message.Commit == "" {
			problems.add(message.line, "commit is missing")
		}
	}
	involved, byRepo := messagesByRepository(targets, len(opts.target.repos) > 0, messages, problems)
	if problems.report(a, messageFileName(opts.messages)) {
		return 1
	}
	if len(involved) == 0 {
		reportNothing(a, "no message is for a repository selected by --repo")
		return finishMessageRewrite(a)
	}
	if !refreshOriginForRewriteOptions(a, opts.fetch, involved) {
		return 1
	}

	type commitScan struct {
		repo    repo
		commits []coauthorCommit
		err     error
	}
	scans := parallelReposProgress(a.ctx, involved, newProgress(a, "Reading commits", len(involved)), func(r repo) commitScan {
		commits := []coauthorCommit{}
		branches, err := localBranchRefs(a, r.dir)
		if err == nil {
			commits, err = collectCoauthorCommits(a, r.dir, branchRefNames(branches))
		}
		return commitScan{repo: r, commits: commits, err: err}
	})
	if interrupted(a) {
		return 1
	}
	rewrites := []ai.Rewrite{}
	leftOut := 0
	for _, scan := range scans {
		if scan.err != nil {
			reportFailed(a, scan.repo, "could not read commits", scan.err.Error())
			continue
		}
		if err := a.git.RequireNoTrackedChanges(a.ctx, scan.repo.dir); err != nil {
			reportFailed(a, scan.repo, cannotRewrite, err.Error())
		}
		used := map[string]int{}
		for _, message := range byRepo[scan.repo.dir] {
			commit, problem := findCommit(scan.commits, message.Commit)
			if problem == "" && used[commit.hash] > 0 {
				problem = fmt.Sprintf("commit %s already has a message on line %d", message.Commit, used[commit.hash])
			}
			if problem != "" {
				problems.add(message.line, "%s", problem)
				continue
			}
			used[commit.hash] = message.line
			if !opts.selection.selects(commit.authorEpoch, commit.authorEmail) {
				leftOut++
				continue
			}
			rewrites = append(rewrites, ai.Rewrite{
				Repo: ai.Repository{Dir: scan.repo.dir, Name: scan.repo.display, GitDir: scan.repo.gitDir},
				Hash: commit.hash, Old: commit.message, New: message.Message,
			})
		}
	}
	if problems.report(a, messageFileName(opts.messages)) {
		return 1
	}
	failed := map[string]bool{}
	for _, row := range a.report.rows {
		failed[row.Path] = true
	}
	rewrites = slices.DeleteFunc(rewrites, func(rewrite ai.Rewrite) bool { return failed[rewrite.Repo.Dir] })

	workDir, err := os.MkdirTemp("", "git-wrangler-messages-*")
	if err != nil {
		a.plainFailf(codeFailed, "%s", err.Error())
		return 1
	}
	defer os.RemoveAll(workDir)
	plan, err := ai.PlanMessages(rewrites, workDir, opts.removeCoauthors)
	if err != nil {
		a.plainFailf(codeFailed, "%s", err.Error())
		return 1
	}
	reportUnchanged(a, len(involved)-len(failed)-len(plan.Repos))
	if leftOut > 0 {
		renderWarning(a, fmt.Sprintf("%s left out, because the commit filter is: %s.", countOf(leftOut, "message is", "messages are"), opts.selection.description()))
	}
	if plan.GeneratedCount == 0 {
		return finishMessageRewrite(a)
	}
	renderNotice(a, "Commit Message Rewrite", []keyValueRow{
		{key: "Messages from", value: messageFileName(opts.messages)},
		{key: "Repositories", value: fmt.Sprintf("%d", len(plan.Repos))},
		{key: "Commits", value: fmt.Sprintf("%d", plan.GeneratedCount)},
		{key: "Commit filter", value: opts.selection.description()},
	}, nil)
	if opts.confirmation.listsTargets() {
		fmt.Fprintln(a.stdout, "Sample messages:")
		fmt.Fprintln(a.stdout, strings.Join(plan.Samples(), "\n"))
	}
	unconventional := 0
	for _, repoPlan := range plan.Repos {
		for _, change := range repoPlan.Changes {
			if !ai.IsConventional(change.New) {
				unconventional++
			}
		}
	}
	warnUnconventional(a, unconventional, plan.GeneratedCount)
	return applyMessagePlan(a, opts.confirmation, plan, filterCmd, nothingChanged)
}

func warnUnconventional(a *app, unconventional, total int) {
	if unconventional > 0 {
		renderWarning(a, fmt.Sprintf("%d of %s not in Conventional Commits format.", unconventional, countOf(total, "message is", "messages are")))
	}
}

// findCommit looks up a full or abbreviated hash.
func findCommit(commits []coauthorCommit, hash string) (coauthorCommit, string) {
	matches := []coauthorCommit{}
	for _, commit := range commits {
		if commit.hash == hash {
			return commit, ""
		}
		if len(hash) >= 7 && strings.HasPrefix(commit.hash, strings.ToLower(hash)) {
			matches = append(matches, commit)
		}
	}
	switch len(matches) {
	case 0:
		return coauthorCommit{}, fmt.Sprintf("commit %s is not on a local branch; hashes change with every rewrite, so list the commits again with git-wrangler log --branches", hash)
	case 1:
		return matches[0], ""
	}
	return coauthorCommit{}, fmt.Sprintf("commit %s is ambiguous; use the full hash", hash)
}

// runCommitSuppliedMessages is commit --messages. Only the repositories in the
// file are committed.
func runCommitSuppliedMessages(a *app, opts commitOptions) int {
	messages, ok := readSuppliedMessages(a, opts.messages)
	if !ok {
		return 1
	}
	if !requireGit(a, "commit") {
		return 1
	}
	targets, code := selectRepositories(a, opts.target.repositories)
	if len(targets) == 0 {
		return code
	}
	problems := lineProblems{}
	involved, byRepo := messagesByRepository(targets, len(opts.target.repos) > 0, messages, problems)
	for _, entries := range byRepo {
		for _, message := range entries[1:] {
			problems.add(message.line, "%s already has a message on line %d", message.Path, entries[0].line)
		}
	}
	for _, message := range messages {
		if message.Commit != "" {
			problems.add(message.line, "commit is only for rewrite-commits; commit creates a new commit")
		}
	}
	if problems.report(a, messageFileName(opts.messages)) {
		return 1
	}
	if len(involved) == 0 {
		reportNothing(a, "no message is for a repository selected by --repo")
		return finishReport(a, "committed", "unchanged")
	}

	type changeScan struct {
		repo    repo
		changed string
		problem string
		err     error
	}
	scans := parallelGitMutationsProgress(a.ctx, involved, newProgress(a, "Checking changes", len(involved)), func(r repo) changeScan {
		changed, problem, err := describeUncommitted(a, r, func([]string) (string, error) { return "changed", nil })
		return changeScan{repo: r, changed: changed, problem: problem, err: err}
	})
	if interrupted(a) {
		return 1
	}
	planned := []repoChange{}
	rows := [][]string{}
	unconventional := 0
	for _, scan := range scans {
		switch {
		case scan.err != nil:
			reportFailed(a, scan.repo, scan.problem, scan.err.Error())
		case scan.changed == "":
			reportUnchanged(a, 1)
		default:
			message, _ := trailers.AddCoauthors(byRepo[scan.repo.dir][0].Message, opts.coauthors)
			if !ai.IsConventional(message) {
				unconventional++
			}
			planned = append(planned, repoChange{repo: scan.repo, detail: firstLine(message), commits: 1, messages: []messageChange{{To: message}}})
			rows = append(rows, []string{scan.repo.display, firstLine(message)})
		}
	}
	if len(planned) == 0 {
		return finishReport(a, "committed", "unchanged")
	}
	if opts.confirmation.listsTargets() {
		renderTable(a, []tableColumn{{header: "Repository", max: repositoryColumnWidth}, {header: "Message"}}, rows)
		fmt.Fprintln(a.stdout)
	}
	warnUnconventional(a, unconventional, len(planned))
	if !confirmChanges(a, opts.confirmation, fmt.Sprintf("Commit all changes in %s?", repositoryCount(len(planned))), nothingChanged, planned) {
		return finishReport(a, "committed", "unchanged")
	}
	return createCommits(a, planned, func(change repoChange) []string {
		return []string{"commit", "-m", change.messages[0].To}
	})
}

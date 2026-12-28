package cli

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
)

type pullOptions struct {
	target targetOptions
	rebase bool
}

type fetchCommandOptions struct {
	target targetOptions
	prune  bool
}

type pushOptions struct {
	target       targetOptions
	confirmation confirmationOptions
	force        bool
	forceUnsafe  bool
}

func pullOptionsFromCommand(cmd *cobra.Command) pullOptions {
	return pullOptions{
		target: targetOptionsFromCommand(cmd),
		rebase: boolFlagValue(cmd, "rebase"),
	}
}

func fetchCommandOptionsFromCommand(cmd *cobra.Command) fetchCommandOptions {
	return fetchCommandOptions{
		target: targetOptionsFromCommand(cmd),
		prune:  boolFlagValue(cmd, "prune"),
	}
}

func pushOptionsFromCommand(cmd *cobra.Command) pushOptions {
	return pushOptions{
		target:       targetOptionsFromCommand(cmd),
		confirmation: confirmationOptionsFromCommand(cmd),
		force:        boolFlagValue(cmd, "force"),
		forceUnsafe:  boolFlagValue(cmd, "force-unsafe"),
	}
}

func runPull(a *app, cmd *cobra.Command, args []string) int {
	opts := pullOptionsFromCommand(cmd)
	if !requireGit(a, "pull") {
		return 1
	}
	repos, code := selectRepositories(a, opts.target.repositories)
	if len(repos) == 0 {
		return code
	}
	type pullResult struct {
		repo    repo
		out     string
		err     error
		changed bool
		commits int
	}
	results := parallelRemoteProgress(a.ctx, repos, newProgress(a, "Pulling repositories", len(repos)), func(r repo) pullResult {
		pullArgs := []string{"pull"}
		if opts.rebase {
			pullArgs = append(pullArgs, "--rebase")
		}
		// Git words "nothing to pull" differently for merges and rebases, so
		// compare HEAD instead of reading its message.
		before := headCommit(a, r.dir)
		out, err := captureRemoteGit(a, r.dir, pullArgs...)
		if err != nil || headCommit(a, r.dir) == before {
			return pullResult{repo: r, out: out, err: err}
		}
		return pullResult{repo: r, changed: true, commits: rangeCommitCount(a, r.dir, before+"..@{upstream}")}
	})
	if interrupted(a) {
		return 1
	}
	updated, upToDate, failed := 0, 0, 0
	for _, result := range results {
		switch {
		case result.err != nil:
			renderRemoteGitFailure(a, result.repo, "pull", result.out, result.err)
			failed++
		case result.changed:
			detail := "updated"
			if result.commits > 0 {
				detail = "pulled " + countOf(result.commits, "commit", "commits")
			}
			renderChanged(a, result.repo.display, detail)
			updated++
		default:
			upToDate++
		}
	}
	renderSummary(a, changedCount(a, "updated", updated), unchangedCount(a, "up to date", upToDate), failedCount(a, failed))
	return failureCode(failed)
}

func headCommit(a *app, dir string) string {
	out, err := a.git.Stdout(a.ctx, dir, nil, "rev-parse", "--verify", "--quiet", "HEAD")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// rangeCommitCount returns 0 when the range cannot be counted.
func rangeCommitCount(a *app, dir, commitRange string) int {
	out, err := a.git.Stdout(a.ctx, dir, nil, "rev-list", "--count", commitRange)
	if err != nil {
		return 0
	}
	count, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil {
		return 0
	}
	return count
}

func failureCode(failed int) int {
	if failed > 0 {
		return 1
	}
	return 0
}

func runFetch(a *app, cmd *cobra.Command, args []string) int {
	opts := fetchCommandOptionsFromCommand(cmd)
	if !requireGit(a, "fetch") {
		return 1
	}
	repos, code := selectRepositories(a, opts.target.repositories)
	if len(repos) == 0 {
		return code
	}
	type fetchResult struct {
		repo repo
		out  string
		err  error
	}
	results := parallelRemoteProgress(a.ctx, repos, newProgress(a, "Fetching repositories", len(repos)), func(r repo) fetchResult {
		fetchArgs := []string{"fetch", "origin"}
		if opts.prune {
			fetchArgs = []string{"fetch", "--prune", "origin"}
		}
		out, err := captureRemoteGitWithRetry(a, r.dir, fetchArgs...)
		return fetchResult{repo: r, out: out, err: err}
	})
	if interrupted(a) {
		return 1
	}
	updated, upToDate, failed := 0, 0, 0
	for _, result := range results {
		refs := strings.Count(result.out, " -> ")
		switch {
		case result.err != nil:
			renderRemoteGitFailure(a, result.repo, "fetch", result.out, result.err)
			failed++
		case refs > 0:
			renderChanged(a, result.repo.display, countOf(refs, "ref", "refs")+" updated")
			updated++
		default:
			upToDate++
		}
	}
	renderSummary(a, changedCount(a, "updated", updated), unchangedCount(a, "up to date", upToDate), failedCount(a, failed))
	return failureCode(failed)
}

func runPush(a *app, cmd *cobra.Command, args []string) int {
	opts := pushOptionsFromCommand(cmd)
	if opts.force && opts.forceUnsafe {
		a.plainErrorf("Use either --force or --force-unsafe, not both.")
		return 1
	}
	if !requireGit(a, "push") {
		return 1
	}
	repos, code := selectRepositories(a, opts.target.repositories)
	if len(repos) == 0 {
		return code
	}
	summary := func(pushed, upToDate, skipped, failed int) {
		renderSummary(a, changedCount(a, "pushed", pushed), unchangedCount(a, "up to date", upToDate), skippedCount(a, skipped), failedCount(a, failed))
	}
	if opts.forceUnsafe && !opts.confirmation.yes {
		renderTargets(a, repositoryTargets(repos))
	}
	if opts.forceUnsafe {
		confirmation := confirmOrSkip(a, opts.confirmation.yes, fmt.Sprintf("Raw force push %s with --force?", repositoryCount(len(repos))))
		if confirmation == confirmationUnavailable || confirmation == confirmationCancelled {
			return 1
		}
		if confirmation == confirmationDeclined {
			renderDeclined(a)
			summary(0, 0, len(repos), 0)
			return 0
		}
	}
	pushArgs := []string{"push", "--porcelain", "origin", "HEAD"}
	workers := remoteWorkerLimit
	switch {
	case opts.force:
		// Rewrites fetch first, so the lease alone would accept overwriting
		// remote commits that the branch never contained.
		pushArgs = []string{"push", "--porcelain", "--force-with-lease", "--force-if-includes", "origin", "HEAD"}
	case opts.forceUnsafe:
		pushArgs = []string{"push", "--porcelain", "--force", "origin", "HEAD"}
		workers = 1
	}
	results := parallelReposWithWorkersProgress(a.ctx, repos, workers, newProgress(a, "Pushing repositories", len(repos)), func(r repo) pushResult {
		out, err := captureRemoteGit(a, r.dir, pushArgs...)
		result := pushResult{repo: r, out: out, err: err}
		if err == nil {
			result.detail, result.upToDate = describePush(a, r.dir, out)
		}
		return result
	})
	if interrupted(a) {
		return 1
	}
	pushed, upToDate, failed := 0, 0, 0
	for _, result := range results {
		switch {
		case result.err != nil:
			renderRemoteGitFailure(a, result.repo, "push", readablePushOutput(result.out), result.err)
			failed++
		case result.upToDate:
			upToDate++
		default:
			renderChanged(a, result.repo.display, result.detail)
			pushed++
		}
	}
	summary(pushed, upToDate, 0, failed)
	return failureCode(failed)
}

type pushResult struct {
	repo     repo
	out      string
	err      error
	detail   string
	upToDate bool
}

// describePush reads the ref line of git push --porcelain:
// "<flag>\t<from>:<to>\t<summary>".
func describePush(a *app, dir, output string) (detail string, upToDate bool) {
	for _, line := range splitLines(output) {
		fields := strings.SplitN(line, "\t", 3)
		if len(fields) != 3 || len(fields[0]) != 1 {
			continue
		}
		_, ref, ok := strings.Cut(fields[1], ":")
		if !ok {
			continue
		}
		branch := strings.TrimPrefix(ref, "refs/heads/")
		switch fields[0] {
		case "=":
			return "", true
		case "*":
			return "pushed new branch " + branch, false
		case "+":
			return "force-pushed " + branch, false
		}
		if commits := rangeCommitCount(a, dir, fields[2]); commits > 0 {
			return fmt.Sprintf("pushed %s to %s", countOf(commits, "commit", "commits"), branch), false
		}
		return "pushed to " + branch, false
	}
	return "pushed", false
}

// readablePushOutput drops the machine-readable parts of a failed porcelain push.
// Git advises to pull when origin has unknown commits, which would merge the old
// history back after a rewrite, so that advice is replaced.
func readablePushOutput(output string) string {
	unknownCommits := strings.Contains(output, "(remote ref updated since checkout)")
	lines := []string{}
	for _, line := range splitLines(output) {
		if line == "Done" || (unknownCommits && strings.HasPrefix(line, "hint:")) {
			continue
		}
		lines = append(lines, strings.ReplaceAll(line, "\t", " "))
	}
	if unknownCommits {
		lines = append(lines,
			"origin has commits that this branch never contained. A force push would delete them.",
			"To keep them, run git-wrangler rollback-rewrites, then git-wrangler pull, and rewrite again.",
			"To delete them, use --force-unsafe.")
	}
	return strings.Join(lines, "\n")
}

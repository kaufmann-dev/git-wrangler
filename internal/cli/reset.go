package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"
)

type resetOptions struct {
	target       targetOptions
	confirmation confirmationOptions
}

func resetOptionsFromCommand(cmd *cobra.Command) resetOptions {
	return resetOptions{
		target:       targetOptionsFromCommand(cmd),
		confirmation: confirmationOptionsFromCommand(cmd),
	}
}

func runReset(a *app, cmd *cobra.Command, args []string) int {
	opts := resetOptionsFromCommand(cmd)
	if !requireGit(a, "reset") {
		return 1
	}
	repos, code := selectRepositories(a, opts.target.repositories)
	if len(repos) == 0 {
		return code
	}
	type resetApply struct {
		repo   repo
		branch string
		ahead  string
		behind string
		dirty  bool
	}
	type resetSkip struct {
		repo   string
		reason string
	}
	type resetFailure struct {
		subject string
		output  string
	}
	summary := func(reset, upToDate, skipped, failed int) {
		renderSummary(a, changedCount(a, "reset", reset), unchangedCount(a, "up to date", upToDate), skippedCount(a, skipped), failedCount(a, failed))
	}
	upToDate := 0
	applies := []resetApply{}
	skips := []resetSkip{}
	failures := []resetFailure{}
	progress := newProgress(a, "Preparing resets", len(repos))
	for _, r := range repos {
		if a.ctx.Err() != nil {
			break
		}
		progress.start(r.display)
		branchOut, err := a.git.CurrentBranch(a.ctx, r.dir)
		if err != nil {
			failures = append(failures, resetFailure{subject: r.display + ": could not determine current branch", output: err.Error()})
			progress.advance(r.display)
			continue
		}
		branch := strings.TrimSpace(branchOut)
		if branch == "HEAD" {
			skips = append(skips, resetSkip{repo: r.display, reason: "detached HEAD"})
			progress.advance(r.display)
			continue
		}
		if out, err := captureRemoteGitWithRetry(a, r.dir, nil, "fetch", "--prune", "origin"); err != nil {
			failures = append(failures, resetFailure{subject: r.display + ": fetch failed", output: outputOrError(out, err)})
			progress.advance(r.display)
			continue
		}
		if !a.git.VerifyRef(a.ctx, r.dir, "origin/"+branch) {
			skips = append(skips, resetSkip{repo: r.display, reason: "branch '" + branch + "' has no remote counterpart"})
			progress.advance(r.display)
			continue
		}
		ahead, err := a.git.Stdout(a.ctx, r.dir, nil, "rev-list", "--count", "origin/"+branch+".."+branch)
		if err != nil {
			failures = append(failures, resetFailure{subject: r.display + ": could not calculate ahead count", output: err.Error()})
			progress.advance(r.display)
			continue
		}
		behind, err := a.git.Stdout(a.ctx, r.dir, nil, "rev-list", "--count", branch+"..origin/"+branch)
		if err != nil {
			failures = append(failures, resetFailure{subject: r.display + ": could not calculate behind count", output: err.Error()})
			progress.advance(r.display)
			continue
		}
		ahead = strings.TrimSpace(ahead)
		behind = strings.TrimSpace(behind)
		if ahead == "0" && behind == "0" {
			upToDate++
			progress.advance(r.display)
			continue
		}
		dirty, err := a.git.StatusPorcelain(a.ctx, r.dir)
		if err != nil {
			failures = append(failures, resetFailure{subject: r.display + ": could not inspect working tree", output: err.Error()})
			progress.advance(r.display)
			continue
		}
		applies = append(applies, resetApply{repo: r, branch: branch, ahead: ahead, behind: behind, dirty: strings.TrimSpace(dirty) != ""})
		progress.advance(r.display)
	}
	finishProgressBeforeOutput(progress)
	if interrupted(a) {
		return 1
	}
	for _, failure := range failures {
		renderErrorBlock(a, failure.subject, failure.output)
	}
	for _, skip := range skips {
		renderStatusLine(a, a.stdout, statusSkip, skip.repo, skip.reason)
	}
	if len(applies) == 0 {
		summary(0, upToDate, len(skips), len(failures))
		return failureCode(len(failures))
	}
	tableRows := make([][]string, 0, len(applies))
	for _, apply := range applies {
		dirty := "no"
		if apply.dirty {
			dirty = a.ui.Red + "yes" + a.ui.Reset
		}
		tableRows = append(tableRows, []string{apply.repo.display, apply.branch, apply.ahead, apply.behind, dirty})
	}
	renderTable(a, []tableColumn{{header: "Repository"}, {header: "Branch"}, {header: "Ahead"}, {header: "Behind"}, {header: "Dirty"}}, tableRows)
	fmt.Fprintln(a.stdout)
	renderWarning(a, fmt.Sprintf("This will hard reset %s and discard local commits or working tree changes.", repositoryCount(len(applies))))
	confirmation := confirmOrSkip(a, opts.confirmation.yes, fmt.Sprintf("Proceed with reset for %s?", repositoryCount(len(applies))))
	if confirmation == confirmationUnavailable || confirmation == confirmationCancelled {
		return 1
	}
	if confirmation == confirmationDeclined {
		renderDeclined(a)
		summary(0, upToDate, len(skips)+len(applies), len(failures))
		return failureCode(len(failures))
	}
	type resetResult struct {
		apply resetApply
		out   string
		err   error
	}
	results := make([]resetResult, 0, len(applies))
	applyProgress := newProgress(a, "Resetting repositories", len(applies))
	for _, apply := range applies {
		applyProgress.start(apply.repo.display)
		out, err := a.git.Capture(a.ctx, apply.repo.dir, nil, "reset", "--hard", "origin/"+apply.branch)
		results = append(results, resetResult{apply: apply, out: out, err: err})
		applyProgress.advance(apply.repo.display)
	}
	finishProgressBeforeOutput(applyProgress)
	if interrupted(a) {
		return 1
	}
	reset, failed := 0, len(failures)
	for _, result := range results {
		name, branch := result.apply.repo.display, result.apply.branch
		if result.err != nil {
			renderErrorBlock(a, name+": reset failed", outputOrError(result.out, result.err))
			failed++
			continue
		}
		renderChanged(a, name, fmt.Sprintf("reset %s to origin/%s", branch, branch))
		reset++
	}
	summary(reset, upToDate, len(skips), failed)
	return failureCode(failed)
}

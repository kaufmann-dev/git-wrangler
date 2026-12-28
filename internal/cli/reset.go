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
	summary := func(reset, upToDate, skipped, failed int) {
		renderSummary(a, changedCount(a, "reset", reset), unchangedCount(a, "up to date", upToDate), skippedCount(a, skipped), failedCount(a, failed))
	}
	scans := parallelRemoteProgress(a.ctx, repos, newProgress(a, "Preparing resets", len(repos)), func(r repo) resetScan {
		return scanReset(a, r)
	})
	if interrupted(a) {
		return 1
	}
	applies := []resetScan{}
	upToDate, skipped, failed := 0, 0, 0
	for _, scan := range scans {
		switch {
		case scan.failure != "":
			renderErrorBlock(a, scan.repo.display+": "+scan.failure, scan.detail)
			failed++
		case scan.skipReason != "":
			renderStatusLine(a, a.stdout, statusSkip, scan.repo.display, scan.skipReason)
			skipped++
		case scan.ahead == "0" && scan.behind == "0":
			upToDate++
		default:
			applies = append(applies, scan)
		}
	}
	if len(applies) == 0 {
		summary(0, upToDate, skipped, failed)
		return failureCode(failed)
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
		summary(0, upToDate, skipped+len(applies), failed)
		return failureCode(failed)
	}
	type resetResult struct {
		scan resetScan
		out  string
		err  error
	}
	results := parallelItemsWithWorkersProgress(a.ctx, applies, gitMutationWorkerCount(len(applies)), newProgress(a, "Resetting repositories", len(applies)), func(scan resetScan) (string, string) {
		return scan.repo.display, scan.repo.display
	}, func(scan resetScan) resetResult {
		out, err := a.git.Capture(a.ctx, scan.repo.dir, nil, "reset", "--hard", "origin/"+scan.branch)
		return resetResult{scan: scan, out: out, err: err}
	})
	if interrupted(a) {
		return 1
	}
	reset := 0
	for _, result := range results {
		name, branch := result.scan.repo.display, result.scan.branch
		if result.err != nil {
			renderErrorBlock(a, name+": reset failed", outputOrError(result.out, result.err))
			failed++
			continue
		}
		renderChanged(a, name, fmt.Sprintf("reset %s to origin/%s", branch, branch))
		reset++
	}
	summary(reset, upToDate, skipped, failed)
	return failureCode(failed)
}

type resetScan struct {
	repo       repo
	branch     string
	ahead      string
	behind     string
	dirty      bool
	skipReason string
	failure    string
	detail     string
}

func scanReset(a *app, r repo) resetScan {
	fail := func(failure, detail string) resetScan {
		return resetScan{repo: r, failure: failure, detail: detail}
	}
	branchOut, err := a.git.CurrentBranch(a.ctx, r.dir)
	if err != nil {
		return fail("could not determine current branch", err.Error())
	}
	branch := strings.TrimSpace(branchOut)
	if branch == "HEAD" {
		return resetScan{repo: r, skipReason: "detached HEAD"}
	}
	if out, err := captureRemoteGitWithRetry(a, r.dir, "fetch", "--prune", "origin"); err != nil {
		return fail("fetch failed", outputOrError(out, err))
	}
	if !a.git.VerifyRef(a.ctx, r.dir, "origin/"+branch) {
		return resetScan{repo: r, skipReason: "branch '" + branch + "' has no remote counterpart"}
	}
	ahead, err := a.git.Stdout(a.ctx, r.dir, nil, "rev-list", "--count", "origin/"+branch+".."+branch)
	if err != nil {
		return fail("could not calculate ahead count", err.Error())
	}
	behind, err := a.git.Stdout(a.ctx, r.dir, nil, "rev-list", "--count", branch+"..origin/"+branch)
	if err != nil {
		return fail("could not calculate behind count", err.Error())
	}
	scan := resetScan{repo: r, branch: branch, ahead: strings.TrimSpace(ahead), behind: strings.TrimSpace(behind)}
	if scan.ahead == "0" && scan.behind == "0" {
		return scan
	}
	dirty, err := a.git.StatusPorcelain(a.ctx, r.dir)
	if err != nil {
		return fail("could not inspect working tree", err.Error())
	}
	scan.dirty = strings.TrimSpace(dirty) != ""
	return scan
}

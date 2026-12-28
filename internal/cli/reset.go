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
	scans := parallelRemoteProgress(a.ctx, repos, newProgress(a, "Preparing resets", len(repos)), func(r repo) resetScan {
		return scanReset(a, r)
	})
	if interrupted(a) {
		return 1
	}
	applies := []resetScan{}
	for _, scan := range scans {
		switch {
		case scan.noRemote:
			a.report.noRemote++
		case scan.noCommits:
			reportUnchanged(a, 1)
		case scan.fetchErr != nil:
			reportRemoteGitFailure(a, scan.repo, "fetch", scan.detail, scan.fetchErr)
		case scan.failure != "":
			reportFailed(a, scan.repo, scan.failure, scan.detail)
		case scan.skipReason != "":
			reportSkipped(a, scan.repo, scan.skipReason)
		case scan.ahead == "0" && scan.behind == "0":
			reportUnchanged(a, 1)
		default:
			applies = append(applies, scan)
		}
	}
	if len(applies) == 0 {
		return finishReport(a, "reset", "up to date")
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
	changes := changesOf(applies, func(scan resetScan) repoChange {
		detail := fmt.Sprintf("reset %s to origin/%s, %s ahead and %s behind", scan.branch, scan.branch, scan.ahead, scan.behind)
		if scan.dirty {
			detail += ", discarding uncommitted changes"
		}
		return repoChange{repo: scan.repo, detail: detail}
	})
	if !confirmChanges(a, opts.confirmation, fmt.Sprintf("Proceed with reset for %s?", repositoryCount(len(applies))), nothingChanged, changes) {
		return finishReport(a, "reset", "up to date")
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
	for _, result := range results {
		r, branch := result.scan.repo, result.scan.branch
		if result.err != nil {
			reportFailed(a, r, "reset failed", outputOrError(result.out, result.err))
			continue
		}
		reportChanged(a, repoChange{repo: r}, fmt.Sprintf("reset %s to origin/%s", branch, branch))
	}
	return finishReport(a, "reset", "up to date")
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
	fetchErr   error
	noRemote   bool
	noCommits  bool
}

func scanReset(a *app, r repo) resetScan {
	fail := func(failure, detail string) resetScan {
		return resetScan{repo: r, failure: failure, detail: detail}
	}
	branchOut, err := a.git.CurrentBranch(a.ctx, r.dir)
	if err != nil {
		if unborn := currentBranch(a, r.dir); unborn != "" {
			if a.git.VerifyRef(a.ctx, r.dir, "origin/"+unborn) {
				return resetScan{repo: r, skipReason: "no commits yet; run git-wrangler pull --repo " + shellWord(r.dir)}
			}
			return resetScan{repo: r, noRemote: originURL(a, r.dir) == "", noCommits: true}
		}
		return fail("could not determine current branch", err.Error())
	}
	branch := strings.TrimSpace(branchOut)
	if branch == "HEAD" {
		return resetScan{repo: r, skipReason: detachedHead, noRemote: originURL(a, r.dir) == ""}
	}
	if out, err := captureRemoteGitWithRetry(a, r.dir, "fetch", "--prune", "origin"); err != nil {
		return resetScan{repo: r, detail: out, fetchErr: err}
	}
	if !a.git.VerifyRef(a.ctx, r.dir, "origin/"+branch) {
		return resetScan{repo: r, skipReason: notOnOrigin(branch)}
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

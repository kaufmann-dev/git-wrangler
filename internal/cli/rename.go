package cli

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
)

type renameBranchOptions struct {
	target       targetOptions
	confirmation confirmationOptions
	oldBranch    string
	newBranch    string
}

type renameRepoOptions struct {
	target          targetOptions
	editDescription bool
}

func renameBranchOptionsFromCommand(a *app, cmd *cobra.Command) (renameBranchOptions, bool) {
	oldBranch, ok := requiredStringFlag(a, cmd, "oldbranch", "Existing branch name: ")
	if !ok {
		return renameBranchOptions{}, false
	}
	newBranch, ok := requiredStringFlag(a, cmd, "newbranch", "New branch name: ")
	if !ok {
		return renameBranchOptions{}, false
	}
	return renameBranchOptions{
		target:       targetOptionsFromCommand(cmd),
		confirmation: confirmationOptionsFromCommand(cmd),
		oldBranch:    oldBranch,
		newBranch:    newBranch,
	}, true
}

func renameRepoOptionsFromCommand(cmd *cobra.Command) renameRepoOptions {
	return renameRepoOptions{
		target:          targetOptionsFromCommand(cmd),
		editDescription: boolFlagValue(cmd, "description"),
	}
}

func runRenameBranch(a *app, cmd *cobra.Command, args []string) int {
	opts, ok := renameBranchOptionsFromCommand(a, cmd)
	if !ok {
		return 1
	}
	if !requireGit(a, "rename-branch") {
		return 1
	}
	repos, code := selectRepositories(a, opts.target.repositories)
	if len(repos) == 0 {
		return code
	}
	type renameBranchScan struct {
		repo       repo
		out        string
		err        error
		unchanged  bool
		failed     bool
		accessible bool
		validRepo  bool
		candidate  bool
	}
	type renameBranchResult struct {
		scan renameBranchScan
		out  string
		err  error
	}
	summary := func(renamed, unchanged, skipped, failed int) {
		renderSummary(a, changedCount(a, "renamed", renamed), unchangedCount(a, "unchanged", unchanged), skippedCount(a, skipped), failedCount(a, failed))
	}
	unchanged, skipped, failed := 0, 0, 0
	candidates := []renameBranchScan{}
	scans := parallelReposProgress(a.ctx, repos, newProgress(a, "Checking branches", len(repos)), func(r repo) renameBranchScan {
		if _, err := os.Stat(r.dir); err != nil {
			return renameBranchScan{repo: r, err: err, failed: true}
		}
		if out, err := a.git.Capture(a.ctx, r.dir, nil, "rev-parse", "--is-inside-work-tree"); err != nil {
			return renameBranchScan{repo: r, out: out, err: err, failed: true, accessible: true}
		}
		if !a.git.VerifyRef(a.ctx, r.dir, "refs/heads/"+opts.oldBranch) {
			return renameBranchScan{repo: r, unchanged: true, accessible: true, validRepo: true}
		}
		if a.git.VerifyRef(a.ctx, r.dir, "refs/heads/"+opts.newBranch) {
			return renameBranchScan{repo: r, accessible: true, validRepo: true}
		}
		return renameBranchScan{repo: r, accessible: true, validRepo: true, candidate: true}
	})
	if interrupted(a) {
		return 1
	}
	for _, result := range scans {
		switch {
		case result.failed && !result.accessible:
			renderErrorBlock(a, result.repo.display+": directory is inaccessible", result.err.Error())
			failed++
		case result.failed && !result.validRepo:
			renderErrorBlock(a, result.repo.display+": not a valid git repository", outputOrError(result.out, result.err))
			failed++
		case result.failed:
			renderErrorBlock(a, result.repo.display+": failed to rename branch", outputOrError(result.out, result.err))
			failed++
		case result.candidate:
			candidates = append(candidates, result)
		case result.unchanged:
			unchanged++
		default:
			renderStatusLine(a, a.stdout, statusSkip, result.repo.display, fmt.Sprintf("new branch '%s' already exists", opts.newBranch))
			skipped++
		}
	}
	if unchanged == len(repos) {
		renderStatusLine(a, a.stdout, statusSkip, fmt.Sprintf("no repository has a branch '%s'", opts.oldBranch), "")
	}
	if len(candidates) == 0 {
		summary(0, unchanged, skipped, failed)
		return failureCode(failed)
	}
	tableRows := make([][]string, 0, len(candidates))
	for _, candidate := range candidates {
		tableRows = append(tableRows, []string{candidate.repo.display, opts.oldBranch, opts.newBranch})
	}
	renderTable(a, []tableColumn{{header: "Repository", max: 30}, {header: "Old branch"}, {header: "New branch"}}, tableRows)
	fmt.Fprintln(a.stdout)
	renderWarning(a, fmt.Sprintf("This operation will rename local branches in %s.", repositoryCount(len(candidates))))
	confirmation := confirmOrSkip(a, opts.confirmation.yes, fmt.Sprintf("Rename branches in %s?", repositoryCount(len(candidates))))
	if confirmation == confirmationUnavailable || confirmation == confirmationCancelled {
		return 1
	}
	if confirmation == confirmationDeclined {
		renderDeclined(a)
		summary(0, unchanged, skipped+len(candidates), failed)
		return failureCode(failed)
	}
	results := parallelItemsWithWorkersProgress(a.ctx, candidates, gitMutationWorkerCount(len(candidates)), newProgress(a, "Renaming branches", len(candidates)), func(scan renameBranchScan) (string, string) {
		return scan.repo.display, scan.repo.display
	}, func(scan renameBranchScan) renameBranchResult {
		out, err := a.git.Capture(a.ctx, scan.repo.dir, nil, "branch", "-m", opts.oldBranch, opts.newBranch)
		return renameBranchResult{scan: scan, out: out, err: err}
	})
	if interrupted(a) {
		return 1
	}
	renamed := 0
	for _, result := range results {
		if result.err == nil {
			renderChanged(a, result.scan.repo.display, fmt.Sprintf("renamed %s to %s", opts.oldBranch, opts.newBranch))
			renamed++
			continue
		}
		renderErrorBlock(a, result.scan.repo.display+": failed to rename branch", outputOrError(result.out, result.err))
		failed++
	}
	summary(renamed, unchanged, skipped, failed)
	return failureCode(failed)
}

func runRenameRepo(a *app, cmd *cobra.Command, args []string) int {
	if !requireInteractive(a, "rename-repo") {
		return 1
	}
	opts := renameRepoOptionsFromCommand(cmd)
	if !requireGit(a, "rename-repo") || !requireCommand(a, "gh", "rename-repo") {
		return 1
	}
	ghEnv, authSource, ok, err := githubAuthEnv(a)
	if err != nil {
		if errors.Is(err, errGitHubCredentialStorageUnavailable) {
			a.error("Secure credential storage is unavailable. Set GIT_WRANGLER_GITHUB_TOKEN.")
		} else {
			a.error(err.Error())
		}
		return 1
	}
	if !ok {
		a.error("Git Wrangler GitHub auth is required for rename-repo. Run 'git-wrangler init' or 'git-wrangler config set github.auth'.")
		return 1
	}
	progress := newActivity(a, "Checking GitHub authentication")
	err = a.gh.ValidateAuth(a.ctx, ghEnv)
	progress.done()
	if err != nil {
		a.plainErrorf("GitHub authentication failed: %s", err.Error())
		return 1
	}
	renderStatusLine(a, a.stdout, statusInfo, "GitHub auth", string(authSource))
	repos, code := selectRepositories(a, opts.target.repositories)
	if len(repos) == 0 {
		return code
	}
	status := 0
	renamed := 0
	descriptionUpdated := 0
	skipped := 0
	failed := 0
	for i, r := range repos {
		progress := newActivity(a, "Looking up "+r.display+" on GitHub")
		oldName, err := a.gh.StdoutEnv(a.ctx, r.dir, ghEnv, "repo", "view", "--json", "name", "-q", ".name")
		progress.done()
		if err != nil {
			renderStatusLine(a, a.stdout, statusSkip, r.display, "no remote or not a GitHub repository")
			skipped++
			continue
		}
		oldName = strings.TrimSpace(oldName)
		if i > 0 {
			fmt.Fprintln(a.stdout)
		}
		renderRepoHeader(a, oldName)
		newName, err := promptRead(a, "New name (leave blank to skip): ")
		if errors.Is(err, errPromptCancelled) {
			return 1
		}
		if err != nil {
			a.plainErrorf("could not read new repository name: %s", err.Error())
			return 1
		}
		newDesc := ""
		if opts.editDescription {
			oldDesc, _ := a.gh.StdoutEnv(a.ctx, r.dir, ghEnv, "repo", "view", "--json", "description", "-q", ".description")
			oldDesc = strings.TrimSpace(oldDesc)
			if oldDesc == "" {
				fmt.Fprintln(a.stdout, "Current description: <none>")
			} else {
				fmt.Fprintf(a.stdout, "Current description: %s\n", oldDesc)
			}
			newDesc, err = promptRead(a, "New description (leave blank to skip): ")
			if errors.Is(err, errPromptCancelled) {
				return 1
			}
			if err != nil {
				a.plainErrorf("could not read new repository description: %s", err.Error())
				return 1
			}
		}
		if opts.editDescription && newDesc != "" {
			if out, err := a.gh.CaptureEnv(a.ctx, r.dir, ghEnv, "repo", "edit", "--description", newDesc); err == nil {
				renderStatusLine(a, a.stdout, statusOK, oldName, "description updated")
				descriptionUpdated++
			} else {
				renderErrorBlock(a, oldName+": failed to update description", out)
				status = 1
				failed++
			}
		}
		if newName != "" {
			if out, err := a.gh.CaptureEnv(a.ctx, r.dir, ghEnv, "repo", "rename", newName, "--yes"); err == nil {
				renderStatusLine(a, a.stdout, statusOK, oldName, "renamed to "+newName)
				renamed++
			} else {
				renderErrorBlock(a, oldName+": failed to rename", out)
				status = 1
				failed++
			}
		}
		if newName == "" && (!opts.editDescription || newDesc == "") {
			skipped++
		}
	}
	renderSummary(a, changedCount(a, "renamed", renamed), changedCount(a, "description updated", descriptionUpdated), skippedCount(a, skipped), failedCount(a, failed))
	return status
}

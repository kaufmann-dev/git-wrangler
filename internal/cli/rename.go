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
	name            string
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

func renameRepoOptionsFromCommand(a *app, cmd *cobra.Command) (renameRepoOptions, bool) {
	opts := renameRepoOptions{
		target:          targetOptionsFromCommand(cmd),
		editDescription: boolFlagValue(cmd, "description"),
		name:            strings.TrimSpace(stringFlagValue(cmd, "name")),
	}
	if !flagChanged(cmd, "name") {
		if a.json {
			a.plainErrorf("rename-repo --json needs --name and one --repo, because it cannot ask for names.")
			return renameRepoOptions{}, false
		}
		return opts, requireInteractive(a, "rename-repo without --name")
	}
	switch {
	case opts.name == "":
		a.plainErrorf("--name must not be empty.")
	case len(opts.target.repos) != 1:
		a.plainErrorf("--name renames one repository and needs exactly one --repo.")
	case opts.editDescription:
		a.plainErrorf("--description asks for a text and cannot be combined with --name.")
	default:
		return opts, true
	}
	return renameRepoOptions{}, false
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
			reportFailed(a, result.repo, "directory is inaccessible", result.err.Error())
		case result.failed && !result.validRepo:
			reportFailed(a, result.repo, "not a valid git repository", outputOrError(result.out, result.err))
		case result.candidate:
			candidates = append(candidates, result)
		case result.unchanged:
			reportUnchanged(a, 1)
		default:
			reportSkipped(a, result.repo, fmt.Sprintf("new branch '%s' already exists", opts.newBranch))
		}
	}
	if a.report.unchanged == len(repos) {
		reportNothing(a, fmt.Sprintf("no repository has a branch '%s'", opts.oldBranch))
	}
	if len(candidates) == 0 {
		return finishReport(a, "renamed", "unchanged")
	}
	tableRows := make([][]string, 0, len(candidates))
	for _, candidate := range candidates {
		tableRows = append(tableRows, []string{candidate.repo.display, opts.oldBranch, opts.newBranch})
	}
	renderTable(a, []tableColumn{{header: "Repository", max: repositoryColumnWidth}, {header: "Old branch"}, {header: "New branch"}}, tableRows)
	fmt.Fprintln(a.stdout)
	renderWarning(a, fmt.Sprintf("This operation will rename local branches in %s.", repositoryCount(len(candidates))))
	changes := changesOf(candidates, func(scan renameBranchScan) repoChange {
		return repoChange{repo: scan.repo, detail: fmt.Sprintf("rename %s to %s", opts.oldBranch, opts.newBranch)}
	})
	if !confirmChanges(a, opts.confirmation, fmt.Sprintf("Rename branches in %s?", repositoryCount(len(candidates))), nothingChanged, changes) {
		return finishReport(a, "renamed", "unchanged")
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
	for _, result := range results {
		if result.err != nil {
			reportFailed(a, result.scan.repo, "failed to rename branch", outputOrError(result.out, result.err))
			continue
		}
		reportChanged(a, repoChange{repo: result.scan.repo}, fmt.Sprintf("renamed %s to %s", opts.oldBranch, opts.newBranch))
	}
	return finishReport(a, "renamed", "unchanged")
}

func runRenameRepo(a *app, cmd *cobra.Command, args []string) int {
	opts, ok := renameRepoOptionsFromCommand(a, cmd)
	if !ok {
		return 1
	}
	if !requireGit(a, "rename-repo") || !requireCommand(a, "gh", "rename-repo") {
		return 1
	}
	ghEnv, authSource, ok, err := githubAuthEnv(a)
	if err != nil {
		if errors.Is(err, errGitHubCredentialStorageUnavailable) {
			a.errorf(codeMissingCredentials, "Secure credential storage is unavailable. Set GIT_WRANGLER_GITHUB_TOKEN.")
		} else {
			a.errorf(codeFailed, "%s", err.Error())
		}
		return 1
	}
	if !ok {
		a.errorf(codeMissingCredentials, "Git Wrangler GitHub auth is required for rename-repo. Run 'git-wrangler init' or 'git-wrangler config set github.auth'.")
		return 1
	}
	progress := newActivity(a, "Checking GitHub authentication")
	err = a.gh.ValidateAuth(a.ctx, ghEnv)
	progress.done()
	if err != nil {
		a.plainFailf(codeMissingCredentials, "GitHub authentication failed: %s", err.Error())
		return 1
	}
	renderStatusLine(a, a.stdout, statusInfo, "GitHub auth", string(authSource))
	repos, code := selectRepositories(a, opts.target.repositories)
	if len(repos) == 0 {
		return code
	}
	if opts.name != "" {
		return renameOneRepo(a, repos[0], ghEnv, opts.name)
	}
	renamed := 0
	descriptionUpdated := 0
	for i, r := range repos {
		progress := newActivity(a, "Looking up "+r.display+" on GitHub")
		oldName, err := a.gh.StdoutEnv(a.ctx, r.dir, ghEnv, "repo", "view", "--json", "name", "-q", ".name")
		progress.done()
		if err != nil {
			reportSkipped(a, r, "no remote or not a GitHub repository")
			continue
		}
		oldName = strings.TrimSpace(oldName)
		change := repoChange{repo: repo{dir: r.dir, gitDir: r.gitDir, display: oldName}}
		if i > 0 {
			fmt.Fprintln(a.stdout)
		}
		renderRepoHeader(a, oldName)
		newName, err := promptRead(a, "New name (leave blank to skip): ")
		if errors.Is(err, errPromptCancelled) {
			return 1
		}
		if err != nil {
			a.plainFailf(codeFailed, "could not read new repository name: %s", err.Error())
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
				a.plainFailf(codeFailed, "could not read new repository description: %s", err.Error())
				return 1
			}
		}
		if opts.editDescription && newDesc != "" {
			if out, err := a.gh.CaptureEnv(a.ctx, r.dir, ghEnv, "repo", "edit", "--description", newDesc); err == nil {
				reportChanged(a, change, "description updated")
				descriptionUpdated++
			} else {
				reportFailed(a, change.repo, "failed to update description", out)
			}
		}
		if newName != "" {
			if out, err := a.gh.CaptureEnv(a.ctx, r.dir, ghEnv, "repo", "rename", newName, "--yes"); err == nil {
				reportChanged(a, change, "renamed to "+newName)
				renamed++
			} else {
				reportFailed(a, change.repo, "failed to rename", out)
			}
		}
		if newName == "" && (!opts.editDescription || newDesc == "") {
			a.report.set(change, rowSkipped, "", "")
		}
	}
	return finishReportCounts(a, "", changedCount(a, "renamed", renamed), changedCount(a, "description updated", descriptionUpdated))
}

// renameOneRepo is rename-repo --name.
func renameOneRepo(a *app, r repo, ghEnv []string, name string) int {
	oldName, err := a.gh.StdoutEnv(a.ctx, r.dir, ghEnv, "repo", "view", "--json", "name", "-q", ".name")
	switch oldName = strings.TrimSpace(oldName); {
	case err != nil:
		reportFailed(a, r, "could not find the repository on GitHub", outputOrError("", err))
	case oldName == name:
		reportUnchanged(a, 1)
	default:
		if out, err := a.gh.CaptureEnv(a.ctx, r.dir, ghEnv, "repo", "rename", name, "--yes"); err != nil {
			reportFailed(a, r, "failed to rename", outputOrError(out, err))
		} else {
			reportChanged(a, repoChange{repo: r}, "renamed "+oldName+" to "+name)
		}
	}
	return finishReport(a, "renamed", "unchanged")
}

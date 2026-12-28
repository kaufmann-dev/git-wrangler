package cli

import (
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/kaufmann-dev/git-wrangler/internal/ai"
	"github.com/kaufmann-dev/git-wrangler/internal/ui"
	"github.com/spf13/cobra"
)

type rewriteCommitsOptions struct {
	target           targetOptions
	fetch            fetchOptions
	confirmation     confirmationOptions
	ai               aiRequestOptions
	bounds           currentRewriteDateBounds
	batchSize        int
	skipConventional bool
	requireScope     bool
	removeCoauthors  bool
}

func rewriteCommitsOptionsFromCommand(a *app, cmd *cobra.Command) (rewriteCommitsOptions, bool) {
	boundOpts, err := rewriteBoundOptionsFromCommand(cmd)
	if err != nil {
		a.plainErrorf("%s", err.Error())
		return rewriteCommitsOptions{}, false
	}
	opts := rewriteCommitsOptions{
		target:           targetOptionsFromCommand(cmd),
		fetch:            fetchOptionsFromCommand(cmd),
		confirmation:     confirmationOptionsFromCommand(cmd),
		ai:               aiRequestOptionsFromCommand(cmd),
		bounds:           boundOpts.bounds,
		batchSize:        intFlagValue(cmd, "batch-size"),
		skipConventional: boolFlagValue(cmd, "skip-conventional"),
		requireScope:     boolFlagValue(cmd, "require-scope"),
		removeCoauthors:  boolFlagValue(cmd, "remove-coauthors"),
	}
	if opts.requireScope {
		opts.skipConventional = true
	}
	for _, check := range []error{
		validatePositiveIntFlag("batch-size", opts.batchSize),
		validateMaxIntFlag("batch-size", opts.batchSize, 50),
		validatePositiveIntFlag("rpm", opts.ai.rpm),
		validatePositiveIntFlag("concurrency", opts.ai.concurrency),
		validateMaxIntFlag("concurrency", opts.ai.concurrency, 64),
		validatePositiveIntFlag("timeout", opts.ai.timeout),
	} {
		if check != nil {
			a.plainErrorf("%s", check.Error())
			return rewriteCommitsOptions{}, false
		}
	}
	return opts, true
}

func runRewriteCommits(a *app, cmd *cobra.Command, args []string) int {
	opts, ok := rewriteCommitsOptionsFromCommand(a, cmd)
	if !ok {
		return 1
	}
	settings, ok := loadAISettings(a)
	if !ok {
		return 1
	}
	if !preflightAI(a, settings, time.Duration(opts.ai.timeout)*time.Second) {
		return 1
	}

	if !requireGit(a, "rewrite-commits") {
		return 1
	}
	filterCmd, ok := filterRepoCommand(a, "rewrite-commits")
	if !ok {
		return 1
	}

	repos, code := selectRepositories(a, opts.target.historyRepositories)
	if len(repos) == 0 {
		return code
	}
	if !refreshOriginForRewriteOptions(a, opts.fetch, repos) {
		return 1
	}
	aiRepos, ok := rewriteCommitAIRepositories(a, repos, opts.bounds)
	if !ok {
		return 1
	}
	workDir, err := os.MkdirTemp("", "git-wrangler-ai-*")
	if err != nil {
		a.plainErrorf("%s", err.Error())
		return 1
	}
	defer os.RemoveAll(workDir)

	scanProgress := newProgress(a, "Scanning repositories", len(aiRepos))
	apiProgress := (*progress)(nil)
	closeProgress := func() {
		scanProgress.done()
		apiProgress.done()
	}
	plan, err := ai.Generate(a.ctx, aiRepos, ai.Config{
		BaseURL:          settings.Config.AI.BaseURL,
		Model:            settings.Config.AI.Model,
		APIKey:           settings.APIKey,
		Headers:          settings.Headers,
		BatchSize:        opts.batchSize,
		RPM:              opts.ai.rpm,
		Concurrency:      opts.ai.concurrency,
		Timeout:          time.Duration(opts.ai.timeout) * time.Second,
		SkipConventional: opts.skipConventional,
		RequireScope:     opts.requireScope,
		Body:             opts.ai.body,
		RemoveCoauthors:  opts.removeCoauthors,
		WorkDir:          workDir,
		Git:              a.git,
		Progress: func(event ai.ProgressEvent) {
			switch event.Phase {
			case "Sending API requests":
				updateAIRequestProgress(a, &apiProgress, event)
			case "Scanning repositories":
				if event.Current == 0 {
					scanProgress.startWork(progressEventKey(event), progressEventDetail(event))
					return
				}
				scanProgress.finish(progressEventKey(event), progressEventDetail(event))
			case "Scanning commits":
				if event.Current > 0 {
					scanProgress.update(progressEventKey(event), progressEventDetail(event))
				}
			}
		},
	}, progressClosingWriter{writer: a.stderr, close: closeProgress}, func(question string) bool {
		if opts.confirmation.yes {
			return true
		}
		return confirm(a, question) == confirmationAccepted
	})
	closeProgress()
	if a.promptFailed {
		return 1
	}
	if errors.Is(err, ai.ErrCancelled) {
		renderStatusLine(a, a.stdout, statusSkip, "stopped before sending any data", "")
		renderMessageRewriteSummary(a, 0, 0, len(repos)-len(aiRepos), len(aiRepos), 0)
		return 0
	}
	if errors.Is(err, ai.ErrAPICancelled) {
		renderStatusLine(a, a.stdout, statusSkip, "stopped while sending API requests", "no history was changed")
		return 1
	}
	if err != nil {
		a.plainErrorf("%s", err.Error())
		return 1
	}
	fmt.Fprint(a.stdout, plan.Summary)
	unchanged := len(repos) - len(plan.Repos)
	if plan.GeneratedCount == 0 {
		renderMessageRewriteSummary(a, 0, 0, unchanged, 0, 0)
		return 0
	}
	if !opts.confirmation.yes {
		targets := make([]targetRow, 0, len(plan.Repos))
		for _, repoPlan := range plan.Repos {
			targets = append(targets, targetRow{name: repoPlan.Name, commits: repoPlan.ChangedCount})
		}
		fmt.Fprintln(a.stdout)
		renderTargets(a, targets)
	}
	renderWarning(a, fmt.Sprintf("This operation rewrites Git history in %s. A force push will be required to update any remote. Tags may still point at old history, and commit or tag signatures may become invalid.", repositoryCount(len(plan.Repos))))
	confirmation := confirmOrSkip(a, opts.confirmation.yes, "Apply these generated commit messages to all listed repositories?")
	if confirmation == confirmationUnavailable || confirmation == confirmationCancelled {
		return 1
	}
	if confirmation == confirmationDeclined {
		renderStatusLine(a, a.stdout, statusSkip, "declined", "nothing was changed, and the generated messages were discarded")
		renderMessageRewriteSummary(a, 0, 0, unchanged, len(plan.Repos), 0)
		return 0
	}
	return applyAIPlan(a, plan, filterCmd, unchanged)
}

func rewriteCommitAIRepositories(a *app, repos []repo, bounds currentRewriteDateBounds) ([]ai.Repository, bool) {
	if !bounds.enabled() {
		aiRepos := make([]ai.Repository, 0, len(repos))
		for _, r := range repos {
			aiRepos = append(aiRepos, ai.Repository{Dir: r.dir, Name: r.display, GitDir: r.gitDir})
		}
		return aiRepos, true
	}
	scans := parallelReposProgress(a.ctx, repos, newProgress(a, "Selecting commits by current author date", len(repos)), func(r repo) currentRewriteDateSelectionScan {
		return scanCurrentRewriteDateSelection(a, r, bounds)
	})
	if interrupted(a) {
		return nil, false
	}
	aiRepos := make([]ai.Repository, 0, len(repos))
	for _, scan := range scans {
		if scan.err != nil {
			renderErrorBlock(a, scan.repo.display+": "+scan.errLabel, scan.err.Error())
			return nil, false
		}
		if !scan.hasHead || scan.noBranches || scan.noCommits || len(scan.selected) == 0 {
			continue
		}
		aiRepos = append(aiRepos, ai.Repository{
			Dir:            scan.repo.dir,
			Name:           scan.repo.display,
			GitDir:         scan.repo.gitDir,
			SelectedHashes: selectedRewriteDateHashSet(scan.commits, scan.selected),
		})
	}
	return aiRepos, true
}

type aiApplyResult struct {
	plan       ai.RepoPlan
	output     string
	err        error
	restoreErr error
}

func applyAIPlan(a *app, plan *ai.Plan, filterCmd []string, unchanged int) int {
	progress := newProgress(a, "Applying AI rewrites", len(plan.Repos))
	results := parallelItemsWithWorkersProgress(a.ctx, plan.Repos, gitMutationWorkerCount(len(plan.Repos)), progress, func(repoPlan ai.RepoPlan) (string, string) {
		return repoPlan.Name, repoPlan.Name
	}, func(repoPlan ai.RepoPlan) aiApplyResult {
		if err := a.git.RequireNoTrackedChanges(a.ctx, repoPlan.Dir); err != nil {
			return aiApplyResult{plan: repoPlan, err: err}
		}
		branches, err := localBranchRefs(a, repoPlan.Dir)
		if err != nil {
			return aiApplyResult{plan: repoPlan, err: fmt.Errorf("could not list local branches: %w", err)}
		}
		if err := captureRewriteBaselineForHashes(a, repo{dir: repoPlan.Dir, gitDir: repoPlan.GitDir, display: repoPlan.Name}, repoPlan.ChangedHashes); err != nil {
			return aiApplyResult{plan: repoPlan, err: err}
		}
		out, err, restoreErr := runFilterRepoRestoringOrigin(a, repoPlan.Dir, repoPlan.GitDir, filterCmd, commitCallbackFilterArgs(branches, repoPlan.CallbackFile), nil)
		if err == nil {
			if updateErr := updateRewriteBaselineFromFilterRepoMap(repoPlan.GitDir); updateErr != nil {
				return aiApplyResult{plan: repoPlan, output: out, err: fmt.Errorf("could not update rewrite baseline: %w", updateErr), restoreErr: restoreErr}
			}
		}
		return aiApplyResult{plan: repoPlan, output: out, err: err, restoreErr: restoreErr}
	})
	if interrupted(a) {
		return 1
	}

	succeededRepos := 0
	succeededCommits := 0
	failed := 0
	for _, result := range results {
		if result.err == nil {
			if result.restoreErr != nil {
				renderErrorBlock(a, result.plan.Name+": commit rewrite completed, but origin could not be restored", result.restoreErr.Error())
				failed++
				continue
			}
			renderChanged(a, result.plan.Name, "rewrote "+countOf(result.plan.ChangedCount, "commit message", "commit messages"))
			succeededRepos++
			succeededCommits += result.plan.ChangedCount
			continue
		}
		renderErrorBlock(a, result.plan.Name+": could not rewrite commit messages", outputOrError(result.output, result.err))
		if result.restoreErr != nil {
			renderErrorBlock(a, result.plan.Name+": commit rewrite failed, and origin could not be restored", result.restoreErr.Error())
		}
		failed++
	}
	renderMessageRewriteSummary(a, succeededCommits, succeededRepos, unchanged, 0, failed)
	return failureCode(failed)
}

func updateAIRequestProgress(a *app, apiProgress **progress, event ai.ProgressEvent) {
	if *apiProgress == nil {
		*apiProgress = newProgress(a, event.Phase, event.Total)
	}
	detail := aiProgressDetail(a, event)
	if *apiProgress == nil {
		if event.Error && detail != "" {
			fmt.Fprintln(a.stderr, detail)
		}
		return
	}
	if event.Error {
		(*apiProgress).log(detail)
		return
	}
	if event.Current == 0 {
		if detail != "" {
			(*apiProgress).startWork(progressEventKey(event), detail)
		}
		return
	}
	(*apiProgress).finish(progressEventKey(event), detail)
}

func aiProgressDetail(a *app, event ai.ProgressEvent) string {
	if event.Detail == "" {
		return ""
	}
	if event.Error {
		theme := ui.New(a.stderr)
		return theme.Red + event.Detail + theme.Reset
	}
	return event.Detail
}

func progressEventKey(event ai.ProgressEvent) string {
	if event.Key != "" {
		return event.Key
	}
	if event.RepoName != "" {
		return event.RepoName
	}
	return event.Detail
}

func progressEventDetail(event ai.ProgressEvent) string {
	if event.Detail != "" {
		return event.Detail
	}
	return event.RepoName
}

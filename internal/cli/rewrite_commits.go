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
	selection        rewriteSelection
	batchSize        int
	skipConventional bool
	requireScope     bool
	removeCoauthors  bool
	messages         string
}

func rewriteCommitsOptionsFromCommand(a *app, cmd *cobra.Command) (rewriteCommitsOptions, bool) {
	selection, err := rewriteSelectionFromCommand(cmd)
	if err != nil {
		a.plainErrorf("%s", err.Error())
		return rewriteCommitsOptions{}, false
	}
	opts := rewriteCommitsOptions{
		target:           targetOptionsFromCommand(cmd),
		fetch:            fetchOptionsFromCommand(cmd),
		confirmation:     confirmationOptionsFromCommand(cmd),
		ai:               aiRequestOptionsFromCommand(cmd),
		selection:        selection,
		batchSize:        intFlagValue(cmd, "batch-size"),
		skipConventional: boolFlagValue(cmd, "skip-conventional"),
		requireScope:     boolFlagValue(cmd, "require-scope"),
		removeCoauthors:  boolFlagValue(cmd, "remove-coauthors"),
	}
	var ok bool
	if opts.messages, ok = messageFileFromCommand(a, cmd); !ok {
		return rewriteCommitsOptions{}, false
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
	if opts.messages != "" {
		return runRewriteSuppliedMessages(a, opts)
	}
	settings, ok := loadAISettings(a)
	if !ok {
		return 1
	}
	if !opts.confirmation.dryRun && !preflightAI(a, settings, time.Duration(opts.ai.timeout)*time.Second) {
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
	aiRepos, ok := rewriteCommitAIRepositories(a, repos, opts.selection)
	if !ok {
		return 1
	}
	workDir, err := os.MkdirTemp("", "git-wrangler-ai-*")
	if err != nil {
		a.plainFailf(codeFailed, "%s", err.Error())
		return 1
	}
	defer os.RemoveAll(workDir)

	scanProgress := newProgress(a, "Scanning repositories", len(aiRepos))
	apiProgress := (*progress)(nil)
	closeProgress := func() {
		scanProgress.done()
		apiProgress.done()
	}
	config := ai.Config{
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
		Filter:           opts.selection.description(),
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
	}
	stderr := progressClosingWriter{writer: a.stderr, close: closeProgress}
	selection, err := ai.Select(a.ctx, aiRepos, config, stderr)
	closeProgress()
	if err != nil {
		a.plainFailf(codeFailed, "%s", err.Error())
		return 1
	}
	selected := selection.Repositories()
	reportUnchanged(a, len(repos)-len(selected))
	if len(selected) == 0 {
		if opts.skipConventional {
			fmt.Fprintln(a.stdout, "No commits require AI rewriting. Existing Conventional Commit messages were skipped.")
		} else {
			fmt.Fprintln(a.stdout, "No commits with usable file context were found for AI rewriting.")
		}
		return finishMessageRewrite(a)
	}
	selection.WriteNotice(config, a.stderr)
	toSend := changesOf(selected, func(r ai.SelectedRepository) repoChange {
		return repoChange{
			repo:    repo{dir: r.Dir, gitDir: r.GitDir, display: r.Name},
			detail:  "generate " + countOf(r.Commits, "commit message", "commit messages"),
			commits: r.Commits,
		}
	})
	if !confirmChanges(a, opts.confirmation, "Send this data to the configured API endpoint?", "stopped before sending any data", toSend) {
		return finishMessageRewrite(a)
	}
	plan, err := ai.Generate(a.ctx, selection, config, stderr)
	closeProgress()
	if errors.Is(err, ai.ErrAPICancelled) {
		renderStatusLine(a, a.stdout, statusSkip, "stopped while sending API requests", "no history was changed")
		a.report.stop(codeCancelled, "stopped while sending API requests; no history was changed")
		return 1
	}
	if err != nil {
		a.plainFailf(codeFailed, "%s", err.Error())
		return 1
	}
	fmt.Fprint(a.stdout, plan.Summary)
	reportUnchanged(a, len(selected)-len(plan.Repos))
	if plan.GeneratedCount == 0 {
		return finishMessageRewrite(a)
	}
	return applyMessagePlan(a, opts.confirmation, plan, filterCmd, "nothing was changed, and the generated messages were discarded")
}

// applyMessagePlan asks for confirmation and rewrites the planned messages.
func applyMessagePlan(a *app, confirmation confirmationOptions, plan *ai.Plan, filterCmd []string, declined string) int {
	changes := changesOf(plan.Repos, func(repoPlan ai.RepoPlan) repoChange {
		messages := make([]messageChange, 0, len(repoPlan.Changes))
		for _, change := range repoPlan.Changes {
			messages = append(messages, messageChange{Commit: change.Hash, From: change.Old, To: change.New})
		}
		return repoChange{
			repo:     repo{dir: repoPlan.Dir, gitDir: repoPlan.GitDir, display: repoPlan.Name},
			detail:   "rewrite " + countOf(len(messages), "commit message", "commit messages"),
			commits:  len(messages),
			messages: messages,
		}
	})
	if confirmation.listsTargets() {
		fmt.Fprintln(a.stdout)
		renderTargets(a, changes)
	}
	renderWarning(a, fmt.Sprintf("This operation rewrites Git history in %s. A force push will be required to update any remote. Tags may still point at old history, and commit or tag signatures may become invalid.", repositoryCount(len(changes))))
	if !confirmChanges(a, confirmation, "Apply these commit messages to all listed repositories?", declined, changes) {
		return finishMessageRewrite(a)
	}
	return applyAIPlan(a, plan, changes, filterCmd)
}

func rewriteCommitAIRepositories(a *app, repos []repo, selection rewriteSelection) ([]ai.Repository, bool) {
	if !selection.enabled() {
		aiRepos := make([]ai.Repository, 0, len(repos))
		for _, r := range repos {
			aiRepos = append(aiRepos, ai.Repository{Dir: r.dir, Name: r.display, GitDir: r.gitDir})
		}
		return aiRepos, true
	}
	scans := parallelReposProgress(a.ctx, repos, newProgress(a, "Selecting commits", len(repos)), func(r repo) rewriteSelectionScan {
		return scanRewriteSelection(a, r, selection)
	})
	if interrupted(a) {
		return nil, false
	}
	aiRepos := make([]ai.Repository, 0, len(repos))
	for _, scan := range scans {
		if scan.err != nil {
			reportFailed(a, scan.repo, scan.errLabel, scan.err.Error())
			continue
		}
		if len(scan.selected) == 0 {
			continue
		}
		aiRepos = append(aiRepos, ai.Repository{
			Dir:            scan.repo.dir,
			Name:           scan.repo.display,
			GitDir:         scan.repo.gitDir,
			SelectedHashes: selectedCommitHashSet(scan.commits, scan.selected),
		})
	}
	if a.report.count(rowFailed) > 0 {
		a.errorf(codeFailed, "Nothing was sent or changed, because some repositories cannot be rewritten.")
		return nil, false
	}
	return aiRepos, true
}

type aiApplyResult struct {
	output     string
	err        error
	restoreErr error
}

func applyAIPlan(a *app, plan *ai.Plan, changes []repoChange, filterCmd []string) int {
	progress := newProgress(a, "Applying AI rewrites", len(plan.Repos))
	results := parallelItemsWithWorkersProgress(a.ctx, plan.Repos, gitMutationWorkerCount(len(plan.Repos)), progress, func(repoPlan ai.RepoPlan) (string, string) {
		return repoPlan.Name, repoPlan.Name
	}, func(repoPlan ai.RepoPlan) aiApplyResult {
		if err := a.git.RequireNoTrackedChanges(a.ctx, repoPlan.Dir); err != nil {
			return aiApplyResult{err: err}
		}
		branches, err := localBranchRefs(a, repoPlan.Dir)
		if err != nil {
			return aiApplyResult{err: fmt.Errorf("could not list local branches: %w", err)}
		}
		hashes := make([]string, 0, len(repoPlan.Changes))
		for _, change := range repoPlan.Changes {
			hashes = append(hashes, change.Hash)
		}
		if err := captureRewriteBaselineForHashes(a, repo{dir: repoPlan.Dir, gitDir: repoPlan.GitDir, display: repoPlan.Name}, hashes); err != nil {
			return aiApplyResult{err: err}
		}
		out, err, restoreErr := runFilterRepoRestoringOrigin(a, repoPlan.Dir, repoPlan.GitDir, filterCmd, commitCallbackFilterArgs(branches, repoPlan.CallbackFile), nil)
		if err == nil {
			if updateErr := updateRewriteBaselineFromFilterRepoMap(repoPlan.GitDir); updateErr != nil {
				return aiApplyResult{output: out, err: fmt.Errorf("could not update rewrite baseline: %w", updateErr), restoreErr: restoreErr}
			}
		}
		return aiApplyResult{output: out, err: err, restoreErr: restoreErr}
	})
	if interrupted(a) {
		return 1
	}

	for i, result := range results {
		if !reportRewriteFailure(a, changes[i].repo, "could not rewrite commit messages", result.output, result.err, result.restoreErr) {
			reportChanged(a, changes[i], "rewrote "+countOf(changes[i].commits, "commit message", "commit messages"))
		}
	}
	return finishMessageRewrite(a)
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

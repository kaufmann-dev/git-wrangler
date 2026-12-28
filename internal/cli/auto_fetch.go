package cli

type originRefreshResult struct {
	repo repo
	out  string
	err  error
}

func refreshOrigin(a *app, repos []repo) []originRefreshResult {
	return parallelRemoteProgress(a.ctx, repos, newProgress(a, "Fetching repositories", len(repos)), func(r repo) originRefreshResult {
		out, err := captureRemoteGitWithRetry(a, r.dir, "fetch", "--prune", "origin")
		return originRefreshResult{repo: r, out: out, err: err}
	})
}

// refreshFailuresByDir leaves out repositories without an origin, because there
// is nothing to refresh.
func refreshFailuresByDir(a *app, results []originRefreshResult) map[string]originRefreshResult {
	failures := map[string]originRefreshResult{}
	for _, result := range results {
		if result.err != nil && originURL(a, result.repo.dir) != "" {
			failures[result.repo.dir] = result
		}
	}
	return failures
}

func fetchFailureMessage(a *app, result originRefreshResult) string {
	failure := explainRemoteFailure(a, result.repo, "fetch", result.out, result.err)
	return joinNonEmpty(": ", failure.problem, failure.output)
}

func refreshOriginForRewriteOptions(a *app, opts fetchOptions, repos []repo) bool {
	if opts.noFetch {
		renderWarning(a, "Using local remote-tracking refs without fetching first; remote-only commits may be missed.")
		return true
	}
	results := refreshOrigin(a, repos)
	if interrupted(a) {
		return false
	}
	failures := refreshFailuresByDir(a, results)
	if len(failures) == 0 {
		return true
	}
	for _, result := range results {
		if _, failed := failures[result.repo.dir]; failed {
			reportRemoteGitFailure(a, result.repo, "fetch", result.out, result.err)
		}
	}
	renderSummary(a, summaryCount{label: "fetch failed", value: len(failures), color: a.ui.Red})
	message := "fetching origin failed, so nothing was changed. Use --no-fetch only when local remote-tracking refs are acceptable."
	renderStatusLine(a, a.stderr, statusWarn, message, "")
	a.report.stop(codeFailed, message)
	return false
}

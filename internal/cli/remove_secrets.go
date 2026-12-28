package cli

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	configpkg "github.com/kaufmann-dev/git-wrangler/internal/config"
	"github.com/kaufmann-dev/git-wrangler/internal/git"
	"github.com/spf13/cobra"
)

type removeSecretsOptions struct {
	target       targetOptions
	fetch        fetchOptions
	confirmation confirmationOptions
}

func removeSecretsOptionsFromCommand(cmd *cobra.Command) removeSecretsOptions {
	return removeSecretsOptions{
		target:       targetOptionsFromCommand(cmd),
		fetch:        fetchOptionsFromCommand(cmd),
		confirmation: confirmationOptionsFromCommand(cmd),
	}
}

func runRemoveSecrets(a *app, cmd *cobra.Command, args []string) int {
	opts := removeSecretsOptionsFromCommand(cmd)
	patterns, err := configpkg.LoadRemoveSecretsPaths()
	if err != nil {
		a.plainFailf(codeFailed, "%s", err.Error())
		return 1
	}
	if !requireGit(a, "remove-secrets") {
		return 1
	}
	filterCmd, ok := filterRepoCommand(a, "remove-secrets")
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
	type secretScan struct {
		repo            repo
		err             error
		problem         string
		matchedPatterns []string
		matchedFiles    []string
	}
	scans := parallelReposProgress(a.ctx, repos, newProgress(a, "Scanning history for secrets", len(repos)), func(r repo) secretScan {
		if _, err := a.git.Capture(a.ctx, r.dir, nil, "rev-parse", "--is-inside-work-tree"); err != nil {
			return secretScan{repo: r, err: err, problem: "not a valid or accessible git repository"}
		}
		args := append([]string{"log", "--all", "-m", "--format=", "--name-only", "-z", "--"}, patterns...)
		files, err := a.git.Stdout(a.ctx, r.dir, nil, args...)
		if err != nil {
			return secretScan{repo: r, err: err, problem: "could not scan history"}
		}
		matchedFiles := sortedUnique(strings.Split(files, "\x00"))
		if len(matchedFiles) > 0 {
			if err := a.git.RequireNoTrackedChanges(a.ctx, r.dir); err != nil {
				return secretScan{repo: r, err: err, problem: cannotRewrite}
			}
		}
		return secretScan{
			repo:            r,
			matchedFiles:    matchedFiles,
			matchedPatterns: matchedSecretPatterns(patterns, matchedFiles),
		}
	})
	if interrupted(a) {
		return 1
	}
	type secretApply struct {
		repo         repo
		matchedFiles []string
	}
	type secretApplyResult struct {
		apply      secretApply
		output     string
		err        error
		restoreErr error
	}
	applies := []secretApply{}
	for _, scan := range scans {
		r := scan.repo
		if scan.err != nil {
			reportFailed(a, r, scan.problem, scan.err.Error())
			continue
		}
		matchedPatterns := scan.matchedPatterns
		matchedFiles := scan.matchedFiles
		if len(matchedFiles) == 0 {
			reportUnchanged(a, 1)
			continue
		}
		renderRepoHeader(a, r.display)
		fmt.Fprintf(a.stdout, "  %sMatched files:%s %d across %d pattern(s)\n", a.ui.Yellow, a.ui.Reset, len(matchedFiles), len(matchedPatterns))
		for _, file := range matchedFiles {
			fmt.Fprintf(a.stdout, "  %s\n", file)
		}
		fmt.Fprintln(a.stdout)
		applies = append(applies, secretApply{repo: r, matchedFiles: matchedFiles})
	}
	if len(applies) == 0 {
		return finishReport(a, "rewritten", "clean")
	}
	renderWarning(a, fmt.Sprintf("This operation rewrites Git history in %s. A force push will be required to update any remote.", repositoryCount(len(applies))))
	changes := changesOf(applies, func(apply secretApply) repoChange {
		return repoChange{repo: apply.repo, detail: "remove " + countOf(len(apply.matchedFiles), "file", "files") + " from history", files: apply.matchedFiles}
	})
	if !confirmChanges(a, opts.confirmation, fmt.Sprintf("Purge these files from history in %s?", repositoryCount(len(applies))), nothingChanged, changes) {
		return finishReport(a, "rewritten", "clean")
	}
	results := parallelItemsWithWorkersProgress(a.ctx, applies, gitMutationWorkerCount(len(applies)), newProgress(a, "Removing secrets", len(applies)), func(apply secretApply) (string, string) {
		return apply.repo.display, apply.repo.display
	}, func(apply secretApply) secretApplyResult {
		if err := a.git.RequireNoTrackedChanges(a.ctx, apply.repo.dir); err != nil {
			return secretApplyResult{apply: apply, err: err}
		}
		if err := clearManagedRewriteMetadata(a, apply.repo.dir, apply.repo.gitDir); err != nil {
			return secretApplyResult{apply: apply, err: err}
		}
		callback, err := writeRemoveSecretsCallback(apply.matchedFiles)
		if err != nil {
			return secretApplyResult{apply: apply, err: fmt.Errorf("could not create filename callback: %w", err)}
		}
		defer os.Remove(callback)
		out, err, restoreErr := runFilterRepoRestoringOrigin(a, apply.repo.dir, apply.repo.gitDir, filterCmd, []string{"--filename-callback", callback, "--partial", "--force"}, nil)
		return secretApplyResult{apply: apply, output: out, err: err, restoreErr: restoreErr}
	})
	if interrupted(a) {
		return 1
	}
	withOrigin := 0
	for i, result := range results {
		r := result.apply.repo
		if reportRewriteFailure(a, r, "rewrite failed", result.output, result.err, result.restoreErr) {
			continue
		}
		reportChanged(a, changes[i], "removed "+countOf(len(result.apply.matchedFiles), "file", "files")+" from history")
		if originURL(a, r.dir) != "" {
			withOrigin++
		}
	}
	if withOrigin > 0 {
		renderWarning(a, "The removed files stay on origin until every affected branch and tag is force-pushed. Run git-wrangler fetch, then git-wrangler push --force, which pushes only the checked-out branch.")
	}
	return finishReport(a, "rewritten", "clean")
}

func matchedSecretPatterns(patterns, files []string) []string {
	matched := []string{}
	for _, pattern := range patterns {
		for _, file := range files {
			if secretPatternMatches(pattern, file) {
				matched = append(matched, pattern)
				break
			}
		}
	}
	return matched
}

// secretPatternMatches follows Git pathspecs, which selected the files: wildcards
// also match slashes, and a plain path covers everything below it.
func secretPatternMatches(pattern, file string) bool {
	if pattern == file || strings.HasPrefix(file, strings.TrimSuffix(pattern, "/")+"/") {
		return true
	}
	ok, _ := path.Match(strings.ReplaceAll(pattern, "/", "\x00"), strings.ReplaceAll(file, "/", "\x00"))
	return ok
}

// writeRemoveSecretsCallback removes exactly the listed files, so what is purged
// cannot differ from what the user confirmed.
func writeRemoveSecretsCallback(files []string) (string, error) {
	f, err := os.CreateTemp("", "git-wrangler-secrets-callback-*")
	if err != nil {
		return "", err
	}
	defer f.Close()
	literals := make([]string, 0, len(files))
	for _, file := range files {
		literals = append(literals, git.PythonBytesLiteral(file))
	}
	fmt.Fprintf(f, "return None if filename in {%s} else filename\n", strings.Join(literals, ", "))
	return f.Name(), nil
}

func runFilterRepo(a *app, dir, gitDir string, filterCmd []string, args []string, env []string) (string, error) {
	if len(filterCmd) == 0 {
		return "", errors.New("missing filter command")
	}
	if err := removeFilterRepoAlreadyRan(gitDir); err != nil {
		return "", err
	}
	return a.runCapture(dir, env, filterCmd[0], append(filterCmd[1:], args...)...)
}

func removeFilterRepoAlreadyRan(gitDir string) error {
	if gitDir == "" {
		return nil
	}
	metadataDir := gitDir
	if info, err := os.Stat(gitDir); err != nil {
		return fmt.Errorf("could not inspect git-filter-repo state: %w", err)
	} else if !info.IsDir() {
		data, err := os.ReadFile(gitDir)
		if err != nil {
			return fmt.Errorf("could not inspect git-filter-repo state: %w", err)
		}
		target, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir:")
		if !ok {
			return nil
		}
		metadataDir = strings.TrimSpace(target)
		if !filepath.IsAbs(metadataDir) {
			metadataDir = filepath.Join(filepath.Dir(gitDir), metadataDir)
		}
	}
	marker := filepath.Join(metadataDir, "filter-repo", "already_ran")
	if err := os.Remove(marker); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("could not clear git-filter-repo continuation marker: %w", err)
	}
	return nil
}

func runFilterRepoRestoringOrigin(a *app, dir, gitDir string, filterCmd []string, args []string, env []string) (string, error, error) {
	remoteURL := originURL(a, dir)
	out, err := runFilterRepo(a, dir, gitDir, filterCmd, args, env)
	restoreErr := restoreOrigin(a, dir, remoteURL)
	return out, err, restoreErr
}

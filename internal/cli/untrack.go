package cli

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
)

type untrackOptions struct {
	target       targetOptions
	confirmation confirmationOptions
}

func untrackOptionsFromCommand(cmd *cobra.Command) untrackOptions {
	return untrackOptions{
		target:       targetOptionsFromCommand(cmd),
		confirmation: confirmationOptionsFromCommand(cmd),
	}
}

func runUntrack(a *app, cmd *cobra.Command, args []string) int {
	opts := untrackOptionsFromCommand(cmd)
	if !requireGit(a, "untrack") {
		return 1
	}
	repos, code := selectRepositories(a, opts.target.repositories)
	if len(repos) == 0 {
		return code
	}
	type untrackScan struct {
		repo         repo
		out          string
		err          error
		hasGitignore bool
	}
	scans := parallelReposProgress(a.ctx, repos, newProgress(a, "Scanning ignored tracked files", len(repos)), func(r repo) untrackScan {
		if !fileExists(filepath.Join(r.dir, ".gitignore")) {
			return untrackScan{repo: r}
		}
		out, err := a.git.Stdout(a.ctx, r.dir, nil, "ls-files", "--ignored", "--cached", "--exclude-standard")
		return untrackScan{repo: r, out: out, err: err, hasGitignore: true}
	})
	if interrupted(a) {
		return 1
	}
	summary := func(updated, unchanged, skipped, failed int) {
		renderSummary(a, changedCount(a, "updated", updated), unchangedCount(a, "unchanged", unchanged), skippedCount(a, skipped), failedCount(a, failed))
	}
	applies := []untrackScan{}
	unchanged, failed := 0, 0
	for _, scan := range scans {
		r := scan.repo
		if !scan.hasGitignore {
			unchanged++
			continue
		}
		if scan.err != nil {
			renderErrorBlock(a, r.display+": could not list ignored tracked files", scan.err.Error())
			failed++
			continue
		}
		if strings.TrimSpace(scan.out) == "" {
			unchanged++
			continue
		}
		renderRepoHeader(a, r.display)
		fmt.Fprintf(a.stdout, "  %sTracked ignored files:%s %d\n", a.ui.Yellow, a.ui.Reset, lineCount(scan.out))
		fmt.Fprintln(a.stdout)
		applies = append(applies, scan)
	}
	if len(applies) == 0 {
		summary(0, unchanged, 0, failed)
		return failureCode(failed)
	}
	renderWarning(a, fmt.Sprintf("This operation will stop tracking ignored files in %s.", repositoryCount(len(applies))))
	confirmation := confirmOrSkip(a, opts.confirmation.yes, fmt.Sprintf("Stop tracking ignored files for %s?", repositoryCount(len(applies))))
	if confirmation == confirmationUnavailable || confirmation == confirmationCancelled {
		return 1
	}
	if confirmation == confirmationDeclined {
		renderDeclined(a)
		summary(0, unchanged, len(applies), failed)
		return failureCode(failed)
	}
	type untrackResult struct {
		repo   repo
		files  int
		label  string
		output string
		err    error
	}
	results := make([]untrackResult, 0, len(applies))
	progress := newProgress(a, "Untracking ignored files", len(applies))
	for _, apply := range applies {
		r := apply.repo
		progress.start(r.display)
		result := untrackResult{repo: r}
		zout, err := a.git.Stdout(a.ctx, r.dir, nil, "ls-files", "--ignored", "--cached", "--exclude-standard", "-z")
		if err != nil {
			result.err, result.label = err, "could not list ignored tracked files"
		} else {
			files := strings.Split(strings.TrimRight(zout, "\x00"), "\x00")
			result.files = len(files)
			for _, chunk := range chunkStrings(files, 100) {
				rmArgs := append([]string{"rm", "--cached", "-q", "--"}, chunk...)
				if out, err := a.git.Capture(a.ctx, r.dir, nil, rmArgs...); err != nil {
					result.output, result.err, result.label = out, err, "could not untrack files"
					break
				}
			}
		}
		results = append(results, result)
		progress.advance(r.display)
	}
	finishProgressBeforeOutput(progress)
	updated := 0
	for _, result := range results {
		if result.err != nil {
			renderErrorBlock(a, result.repo.display+": "+result.label, outputOrError(result.output, result.err))
			failed++
			continue
		}
		renderChanged(a, result.repo.display, "untracked "+countOf(result.files, "file", "files"))
		updated++
	}
	summary(updated, unchanged, 0, failed)
	return failureCode(failed)
}

func chunkStrings(items []string, size int) [][]string {
	var chunks [][]string
	if size <= 0 {
		size = len(items)
	}
	for start := 0; start < len(items); start += size {
		end := start + size
		if end > len(items) {
			end = len(items)
		}
		chunk := items[start:end]
		if len(chunk) == 1 && chunk[0] == "" {
			continue
		}
		chunks = append(chunks, chunk)
	}
	return chunks
}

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
		repo  repo
		files []string
		err   error
	}
	scans := parallelReposProgress(a.ctx, repos, newProgress(a, "Scanning ignored tracked files", len(repos)), func(r repo) untrackScan {
		if !fileExists(filepath.Join(r.dir, ".gitignore")) {
			return untrackScan{repo: r}
		}
		files, err := ignoredTrackedFiles(a, r.dir)
		return untrackScan{repo: r, files: files, err: err}
	})
	if interrupted(a) {
		return 1
	}
	applies := []untrackScan{}
	for _, scan := range scans {
		r := scan.repo
		if scan.err != nil {
			reportFailed(a, r, "could not list ignored tracked files", scan.err.Error())
			continue
		}
		if len(scan.files) == 0 {
			reportUnchanged(a, 1)
			continue
		}
		renderRepoHeader(a, r.display)
		fmt.Fprintf(a.stdout, "  %sTracked ignored files:%s %d\n", a.ui.Yellow, a.ui.Reset, len(scan.files))
		fmt.Fprintln(a.stdout)
		applies = append(applies, scan)
	}
	if len(applies) == 0 {
		return finishReport(a, "updated", "unchanged")
	}
	renderWarning(a, fmt.Sprintf("This operation will stop tracking ignored files in %s.", repositoryCount(len(applies))))
	changes := changesOf(applies, func(scan untrackScan) repoChange {
		return repoChange{repo: scan.repo, detail: "untrack " + countOf(len(scan.files), "file", "files"), files: scan.files}
	})
	if !confirmChanges(a, opts.confirmation, fmt.Sprintf("Stop tracking ignored files for %s?", repositoryCount(len(applies))), nothingChanged, changes) {
		return finishReport(a, "updated", "unchanged")
	}
	type untrackResult struct {
		output string
		err    error
	}
	results := make([]untrackResult, 0, len(applies))
	progress := newProgress(a, "Untracking ignored files", len(applies))
	for _, apply := range applies {
		r := apply.repo
		progress.start(r.display)
		result := untrackResult{}
		for _, chunk := range chunkStrings(apply.files, 100) {
			rmArgs := append([]string{"rm", "--cached", "-q", "--"}, chunk...)
			if out, err := a.git.Capture(a.ctx, r.dir, nil, rmArgs...); err != nil {
				result = untrackResult{output: out, err: err}
				break
			}
		}
		results = append(results, result)
		progress.advance(r.display)
	}
	finishProgressBeforeOutput(progress)
	for i, result := range results {
		if result.err != nil {
			reportFailed(a, changes[i].repo, "could not untrack files", outputOrError(result.output, result.err))
			continue
		}
		reportChanged(a, changes[i], "untracked "+countOf(len(changes[i].files), "file", "files"))
	}
	return finishReport(a, "updated", "unchanged")
}

func ignoredTrackedFiles(a *app, dir string) ([]string, error) {
	out, err := a.git.Stdout(a.ctx, dir, nil, "ls-files", "--ignored", "--cached", "--exclude-standard", "-z")
	if err != nil {
		return nil, err
	}
	return sortedUnique(strings.Split(out, "\x00")), nil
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

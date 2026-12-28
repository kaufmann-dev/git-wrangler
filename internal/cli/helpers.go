package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/kaufmann-dev/git-wrangler/internal/repos"
	"github.com/kaufmann-dev/git-wrangler/internal/run"
	"github.com/spf13/cobra"
)

func (a *app) ok(message string) { renderStatusLine(a, a.stdout, statusOK, message, "") }

// errorf reports an error that stops the command.
func (a *app) errorf(code errorCode, format string, args ...any) {
	message := fmt.Sprintf(format, args...)
	renderStatusLine(a, a.stderr, statusError, message, "")
	a.report.stop(code, message)
}

// errorBlock is errorf with the output of a failed step below the message.
func (a *app) errorBlock(message, output string) {
	renderErrorBlock(a, message, output)
	a.report.stop(codeFailed, message+": "+strings.TrimSpace(output))
}

// plainErrorf reports a usage error in the style of Cobra's parse errors.
func (a *app) plainErrorf(format string, args ...any) {
	a.plainFailf(codeInvalidUsage, format, args...)
}

// plainFailf is plainErrorf for errors that better arguments cannot fix.
func (a *app) plainFailf(code errorCode, format string, args ...any) {
	message := fmt.Sprintf(format, args...)
	fmt.Fprintf(a.stderr, "%sError: %s%s\n", a.ui.Red, message, a.ui.Reset)
	a.report.stop(code, message)
}

func requireCommand(a *app, name, context string) bool {
	if _, err := a.runner.LookPath(name); err != nil {
		a.errorf(codeMissingDependency, "'%s' is required for %s. Install it and make sure it is on PATH.", name, context)
		return false
	}
	return true
}

func requireGit(a *app, context string) bool {
	return requireCommand(a, "git", context)
}

func filterRepoCommand(a *app, commandContext string) ([]string, bool) {
	if cmd, ok := a.git.FilterRepoCommand(a.ctx); ok {
		return cmd, true
	}
	a.errorf(codeMissingDependency, "'git-filter-repo' or 'git filter-repo' is required for %s.", commandContext)
	return nil, false
}

func (a *app) runCapture(dir string, env []string, name string, args ...string) (string, error) {
	return run.Capture(a.ctx, a.runner, dir, env, name, args...)
}

func findGitRepositories(a *app, root string) ([]repo, error) {
	progress := newActivity(a, "Finding repositories")
	defer progress.done()
	discovered, err := repos.Discover(a.ctx, root, func(count int) {
		progress.message(fmt.Sprintf("%d found", count))
	})
	if err != nil {
		return nil, err
	}
	result := make([]repo, 0, len(discovered))
	for _, r := range discovered {
		result = append(result, repo{gitDir: r.GitDir, dir: r.Dir, display: r.Display})
	}
	return result, nil
}

// usageError marks an error that is caused by the arguments.
type usageError struct{ error }

func codeOf(err error) errorCode {
	if errors.As(err, &usageError{}) {
		return codeInvalidUsage
	}
	return codeFailed
}

// resolveRepositoryTargets returns the named repositories, or every repository
// below the current directory when none is named.
func resolveRepositoryTargets(a *app, names []string) ([]repo, error) {
	if len(names) == 0 {
		found, err := findGitRepositories(a, ".")
		distinguishNames(found)
		return found, err
	}
	targets := make([]repo, 0, len(names))
	seen := map[string]bool{}
	for _, name := range names {
		r, err := repos.ResolveExact(name)
		if err != nil {
			return nil, usageError{err}
		}
		if path := repos.CanonicalPath(r.Dir); !seen[path] {
			seen[path] = true
			targets = append(targets, repo{gitDir: r.GitDir, dir: r.Dir, display: r.Display})
		}
	}
	distinguishNames(targets)
	return targets, nil
}

// distinguishNames puts as many parent folders before equal names as it takes
// to tell the repositories apart.
func distinguishNames(targets []repo) {
	for folders, changed := 2, true; changed; folders++ {
		uses := map[string]int{}
		for _, target := range targets {
			uses[target.display]++
		}
		changed = false
		for i, target := range targets {
			parts := strings.Split(filepath.ToSlash(target.dir), "/")
			if uses[target.display] < 2 || len(parts) < folders {
				continue
			}
			targets[i].display = strings.Join(parts[len(parts)-folders:], "/")
			changed = true
		}
	}
}

// selectRepositories loads the repositories a command works on. When the list
// is empty it has reported the reason, and the command returns the exit code.
func selectRepositories(a *app, load func(*app) ([]repo, error)) ([]repo, int) {
	repos, err := load(a)
	switch {
	case a.ctx.Err() != nil:
		return nil, 1
	case err != nil:
		a.errorf(codeOf(err), "%s", err.Error())
		return nil, 1
	case len(repos) == 0:
		renderWarning(a, "No Git repositories found in the specified directory.")
		return nil, 0
	}
	return repos, 0
}

func confirm(a *app, question string) confirmationResult {
	result, err := a.prompts.confirm(question)
	if err != nil {
		a.plainFailf(codeFailed, "could not read confirmation: %s", err.Error())
		a.promptFailed = true
		return confirmationUnavailable
	}
	if result == confirmationUnavailable {
		a.plainFailf(codeConfirmationRequired, "confirmation requires an interactive terminal; pass --yes to confirm noninteractively, or --dry-run to only preview.")
		a.promptFailed = true
	}
	return result
}

func confirmOrSkip(a *app, opts confirmationOptions, question string) confirmationResult {
	switch {
	case opts.dryRun:
		return confirmationDryRun
	case opts.yes:
		return confirmationAccepted
	}
	return confirm(a, question)
}

func promptRead(a *app, prompt string) (string, error) {
	return a.prompts.read(prompt)
}

func promptSecret(a *app, prompt string) (string, error) {
	return a.prompts.secret(prompt)
}

func interactive(a *app) bool {
	return a.prompts.available()
}

func requireInteractive(a *app, command string) bool {
	if interactive(a) {
		return true
	}
	a.plainErrorf("%s requires an interactive terminal for stdin and stderr.", command)
	return false
}

func requiredStringFlag(a *app, cmd *cobra.Command, name, prompt string) (string, bool) {
	value := stringFlagValue(cmd, name)
	if value != "" {
		return value, true
	}
	if !interactive(a) {
		a.plainErrorf("--%s is required.", name)
		return "", false
	}
	answer, err := promptRead(a, prompt)
	if errors.Is(err, errPromptCancelled) {
		return "", false
	}
	if err != nil {
		a.plainFailf(codeFailed, "could not read --%s: %s", name, err.Error())
		return "", false
	}
	if answer == "" {
		a.plainErrorf("--%s is required.", name)
		return "", false
	}
	return answer, true
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	if n <= 3 {
		return s[:n]
	}
	return s[:n-3] + "..."
}

func prefix(s string) string {
	const n = 8
	if len(s) <= n {
		return s
	}
	return s[:n]
}

func splitLines(s string) []string {
	s = strings.TrimRight(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func lineCount(s string) int {
	count := 0
	for _, line := range splitLines(s) {
		if strings.TrimSpace(line) != "" {
			count++
		}
	}
	return count
}

func firstLine(s string) string {
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		return s[:idx]
	}
	return s
}

func sortedUnique(lines []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if line == "" || seen[line] {
			continue
		}
		seen[line] = true
		out = append(out, line)
	}
	sort.Strings(out)
	return out
}

func originURL(a *app, dir string) string {
	return a.git.RemoteURL(a.ctx, dir, "origin")
}

func restoreOrigin(a *app, dir, remoteURL string) error {
	return a.git.RestoreRemote(a.ctx, dir, "origin", remoteURL)
}

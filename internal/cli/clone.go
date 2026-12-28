package cli

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/kaufmann-dev/git-wrangler/internal/config"
	"github.com/kaufmann-dev/git-wrangler/internal/credentials"
	"github.com/kaufmann-dev/git-wrangler/internal/githubcli"
	"github.com/spf13/cobra"
)

type cloneOptions struct {
	visibility string
	user       string
	limit      int
	into       string
	dryRun     bool
}

func cloneOptionsFromCommand(a *app, cmd *cobra.Command) (cloneOptions, bool) {
	user, ok := requiredStringFlag(a, cmd, "user", "GitHub user or organization: ")
	if !ok {
		return cloneOptions{}, false
	}
	return cloneOptions{
		visibility: stringFlagValue(cmd, "visibility"),
		user:       user,
		limit:      intFlagValue(cmd, "limit"),
		into:       stringFlagValue(cmd, "into"),
		dryRun:     confirmationOptionsFromCommand(cmd).dryRun,
	}, true
}

func runClone(a *app, cmd *cobra.Command, args []string) int {
	opts, ok := cloneOptionsFromCommand(a, cmd)
	if !ok {
		return 1
	}
	if !requireCommand(a, "gh", "clone") || !requireGit(a, "clone") {
		return 1
	}
	if opts.limit < 1 {
		a.plainErrorf("--limit must be 1 or greater.")
		return 1
	}
	if !validateStringEnum(opts.visibility, "all", "public", "private") {
		a.plainErrorf("Invalid visibility option. Use 'all', 'public', or 'private'.")
		return 1
	}
	ghEnv := githubcli.UnauthenticatedEnv()
	if opts.visibility == "private" || opts.visibility == "all" {
		resolvedEnv, authSource, ok, err := githubAuthEnv(a)
		if err != nil {
			if errors.Is(err, errGitHubCredentialStorageUnavailable) {
				a.errorf(codeMissingCredentials, "Secure credential storage is unavailable. Set GIT_WRANGLER_GITHUB_TOKEN, or use --visibility public to clone only public repositories.")
			} else {
				a.errorf(codeFailed, "%s", err.Error())
			}
			return 1
		}
		if !ok {
			a.errorf(codeMissingCredentials, "Git Wrangler GitHub auth is required for %s repository cloning. Run 'git-wrangler init' or 'git-wrangler config set github.auth'.", opts.visibility)
			return 1
		}
		ghEnv = resolvedEnv
		renderStatusLine(a, a.stdout, statusInfo, "GitHub auth", string(authSource))
	}

	listArgs := githubcli.RepoListArgs(opts.user, opts.visibility, "1")
	out, err := listGitHubRepositories(a, ghEnv, listArgs)
	if err != nil {
		a.errorBlock("could not list repositories", err.Error())
		return 1
	}
	if lineCount(out) == 0 {
		if opts.visibility == "public" || opts.visibility == "private" {
			reportNothing(a, fmt.Sprintf("no %s repositories found for '%s'", opts.visibility, opts.user))
		} else {
			reportNothing(a, fmt.Sprintf("no repositories found for '%s'", opts.user))
		}
		return finishReport(a, "cloned", "already present")
	}

	if opts.into == "" {
		opts.into = opts.user
	}
	if info, err := os.Stat(opts.into); err == nil && !info.IsDir() {
		a.errorf(codeFailed, "Unable to create or access the specified directory '%s'.", opts.into)
		return 1
	}
	if !opts.dryRun {
		if err := os.MkdirAll(opts.into, 0o755); err != nil {
			a.errorf(codeFailed, "Unable to create or access the specified directory '%s'.", opts.into)
			return 1
		}
	}

	listArgs = githubcli.RepoListArgs(opts.user, opts.visibility, strconv.Itoa(opts.limit))
	reposOut, err := listGitHubRepositories(a, ghEnv, listArgs)
	if err != nil {
		a.errorBlock("could not list repositories", err.Error())
		return 1
	}
	names := []string{}
	for _, line := range splitLines(reposOut) {
		if name, _, _ := strings.Cut(line, "\t"); name != "" {
			names = append(names, name)
		}
	}
	if opts.dryRun {
		for _, name := range names {
			target := repo{display: path.Base(name), dir: filepath.Join(opts.into, path.Base(name))}
			if isDir(target.dir) {
				reportUnchanged(a, 1)
				continue
			}
			reportPlanned(a, repoChange{repo: target, detail: "would clone " + name + " into " + target.dir})
		}
		renderDryRun(a, nothingChanged)
		return finishReport(a, "cloned", "already present")
	}
	results := parallelItemsWithWorkersProgress(a.ctx, names, cloneWorkerLimit, newProgress(a, "Cloning repositories", len(names)), func(name string) (string, string) {
		return name, name
	}, func(name string) cloneResult {
		return cloneRepository(a, ghEnv, name, opts.into)
	})
	if interrupted(a) {
		return 1
	}
	for _, result := range results {
		switch {
		case result.err != nil:
			reportFailed(a, result.repo, "clone failed", essentialRemoteOutput(outputOrError(result.output, result.err)))
		case result.present:
			reportUnchanged(a, 1)
		default:
			directory, _ := filepath.Abs(result.repo.dir)
			reportChanged(a, repoChange{repo: result.repo}, "cloned into "+directory)
		}
	}
	return finishReport(a, "cloned", "already present")
}

func listGitHubRepositories(a *app, ghEnv, args []string) (string, error) {
	progress := newActivity(a, "Listing GitHub repositories")
	defer progress.done()
	return stdoutGitHubWithRetry(a, "", ghEnv, args...)
}

type cloneResult struct {
	repo    repo
	output  string
	present bool
	err     error
}

var errGitHubCredentialStorageUnavailable = errors.New("GitHub credential storage unavailable")

func cloneRepository(a *app, ghEnv []string, fullName, into string) cloneResult {
	repoName := path.Base(fullName)
	target := filepath.Join(into, repoName)
	result := cloneResult{repo: repo{display: repoName, dir: target}}
	if isDir(target) {
		result.present = true
		return result
	}
	ownedTarget := !fileExists(target)
	for attempt := 1; attempt <= remoteRetryAttempts; attempt++ {
		result.output, result.err = a.gh.CaptureEnv(a.ctx, "", ghEnv, "repo", "clone", fullName, target)
		if result.err == nil || a.ctx.Err() != nil || !isTransientRemoteFailure(result.output, result.err) || attempt == remoteRetryAttempts {
			return result
		}
		if ownedTarget {
			if cleanupErr := os.RemoveAll(target); cleanupErr != nil {
				result.output, result.err = outputOrError(result.output, result.err), cleanupErr
				return result
			}
		}
		if !waitRemoteRetry(a.ctx, attempt) {
			result.err = a.ctx.Err()
			return result
		}
	}
	return result
}

func githubAuthEnv(a *app) ([]string, credentials.Source, bool, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, credentials.SourceMissing, false, err
	}
	resolved := credentials.ResolveGitHubToken(a.creds, cfg.GitHub.Host)
	if resolved.Err != nil {
		return nil, resolved.Source, false, errGitHubCredentialStorageUnavailable
	}
	if resolved.Value == "" {
		return nil, resolved.Source, false, nil
	}
	return githubcli.Env(resolved.Value, cfg.GitHub.Host), resolved.Source, true, nil
}

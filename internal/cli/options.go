package cli

import (
	"os"

	"github.com/kaufmann-dev/git-wrangler/internal/repos"
	"github.com/spf13/cobra"
)

type targetOptions struct {
	repos []string
}

type jsonOptions struct {
	enabled bool
}

type fetchOptions struct {
	noFetch bool
}

type confirmationOptions struct {
	yes    bool
	dryRun bool
}

// listsTargets reports whether to name the repositories first: the user is
// asked about them, or only wants to see them.
func (opts confirmationOptions) listsTargets() bool {
	return !opts.yes || opts.dryRun
}

type aiRequestOptions struct {
	rpm         int
	concurrency int
	timeout     int
	body        bool
}

type doctorOptions struct {
	json jsonOptions
}

type versionOptions struct {
	json jsonOptions
}

type configShowOptions struct {
	json jsonOptions
}

type configSetOptions struct {
	key      string
	value    string
	hasValue bool
}

type configUnsetOptions struct {
	key string
}

func targetOptionsFromCommand(cmd *cobra.Command) targetOptions {
	return targetOptions{repos: stringArrayFlagValues(cmd, "repo")}
}

func (opts targetOptions) repositories(a *app) ([]repo, error) {
	return resolveRepositoryTargets(a, opts.repos)
}

// historyRepositories targets each history once for commands that rewrite it:
// linked worktrees share their refs, so rewriting them side by side would
// corrupt the result. The main worktree is preferred.
func (opts targetOptions) historyRepositories(a *app) ([]repo, error) {
	targets, err := opts.repositories(a)
	if err != nil {
		return nil, err
	}
	chosen := map[string]int{}
	for i, target := range targets {
		shared := repos.SharedGitDir(target.gitDir)
		info, err := os.Lstat(target.gitDir)
		if _, seen := chosen[shared]; !seen || (err == nil && info.IsDir()) {
			chosen[shared] = i
		}
	}
	unique := make([]repo, 0, len(chosen))
	for i, target := range targets {
		if chosen[repos.SharedGitDir(target.gitDir)] == i {
			unique = append(unique, target)
		}
	}
	return unique, nil
}

func jsonOptionsFromCommand(cmd *cobra.Command) jsonOptions {
	return jsonOptions{enabled: boolFlagValue(cmd, "json")}
}

func fetchOptionsFromCommand(cmd *cobra.Command) fetchOptions {
	return fetchOptions{noFetch: boolFlagValue(cmd, "no-fetch")}
}

func confirmationOptionsFromCommand(cmd *cobra.Command) confirmationOptions {
	return confirmationOptions{yes: boolFlagValue(cmd, "yes"), dryRun: boolFlagValue(cmd, "dry-run")}
}

func aiRequestOptionsFromCommand(cmd *cobra.Command) aiRequestOptions {
	return aiRequestOptions{
		rpm:         intFlagValue(cmd, "rpm"),
		concurrency: intFlagValue(cmd, "concurrency"),
		timeout:     intFlagValue(cmd, "timeout"),
		body:        boolFlagValue(cmd, "body"),
	}
}

func rewriteSelectionFromCommand(cmd *cobra.Command) (rewriteSelection, error) {
	return parseRewriteSelection(stringFlagValue(cmd, "rewrite-after"), stringFlagValue(cmd, "rewrite-before"), stringArrayFlagValues(cmd, "author"))
}

func doctorOptionsFromCommand(cmd *cobra.Command) doctorOptions {
	return doctorOptions{json: jsonOptionsFromCommand(cmd)}
}

func versionOptionsFromCommand(cmd *cobra.Command) versionOptions {
	return versionOptions{json: jsonOptionsFromCommand(cmd)}
}

func configShowOptionsFromCommand(cmd *cobra.Command) configShowOptions {
	return configShowOptions{json: jsonOptionsFromCommand(cmd)}
}

func configSetOptionsFromCommand(_ *cobra.Command, args []string) configSetOptions {
	opts := configSetOptions{}
	if len(args) > 0 {
		opts.key = args[0]
	}
	if len(args) > 1 {
		opts.value = args[1]
		opts.hasValue = true
	}
	return opts
}

func configUnsetOptionsFromCommand(args []string) configUnsetOptions {
	opts := configUnsetOptions{}
	if len(args) > 0 {
		opts.key = args[0]
	}
	return opts
}

func stringFlagValue(cmd *cobra.Command, name string) string {
	if cmd == nil || cmd.Flags().Lookup(name) == nil {
		return ""
	}
	value, _ := cmd.Flags().GetString(name)
	return value
}

func stringArrayFlagValues(cmd *cobra.Command, name string) []string {
	if cmd == nil || cmd.Flags().Lookup(name) == nil {
		return nil
	}
	values, _ := cmd.Flags().GetStringArray(name)
	return values
}

func boolFlagValue(cmd *cobra.Command, name string) bool {
	if cmd == nil || cmd.Flags().Lookup(name) == nil {
		return false
	}
	value, _ := cmd.Flags().GetBool(name)
	return value
}

func intFlagValue(cmd *cobra.Command, name string) int {
	if cmd == nil || cmd.Flags().Lookup(name) == nil {
		return 0
	}
	value, _ := cmd.Flags().GetInt(name)
	return value
}

func flagChanged(cmd *cobra.Command, name string) bool {
	return cmd != nil && cmd.Flags().Lookup(name) != nil && cmd.Flags().Changed(name)
}

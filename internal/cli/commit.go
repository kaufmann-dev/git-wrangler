package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/kaufmann-dev/git-wrangler/internal/ai"
	"github.com/kaufmann-dev/git-wrangler/internal/trailers"
	"github.com/spf13/cobra"
)

type commitAIChange struct {
	repo  repo
	input ai.GenerationInput
}

type commitOptions struct {
	target       targetOptions
	confirmation confirmationOptions
	ai           aiRequestOptions
	coauthors    []trailers.Identity
	messages     string
}

func commitOptionsFromCommand(a *app, cmd *cobra.Command) (commitOptions, bool) {
	opts := commitOptions{
		target:       targetOptionsFromCommand(cmd),
		confirmation: confirmationOptionsFromCommand(cmd),
		ai:           aiRequestOptionsFromCommand(cmd),
	}
	coauthors, err := trailers.ValidateIdentities(stringArrayFlagValues(cmd, "coauthor"))
	if err != nil {
		a.plainErrorf("%s.", err.Error())
		return commitOptions{}, false
	}
	opts.coauthors = coauthors
	var ok bool
	if opts.messages, ok = messageFileFromCommand(a, cmd); !ok {
		return commitOptions{}, false
	}
	for _, check := range []error{
		validatePositiveIntFlag("rpm", opts.ai.rpm),
		validatePositiveIntFlag("concurrency", opts.ai.concurrency),
		validateMaxIntFlag("concurrency", opts.ai.concurrency, 64),
		validatePositiveIntFlag("timeout", opts.ai.timeout),
	} {
		if check != nil {
			a.plainErrorf("%s", check.Error())
			return commitOptions{}, false
		}
	}
	return opts, true
}

func runCommit(a *app, cmd *cobra.Command, args []string) int {
	opts, ok := commitOptionsFromCommand(a, cmd)
	if !ok {
		return 1
	}
	if opts.messages != "" {
		return runCommitSuppliedMessages(a, opts)
	}
	settings, ok := loadAISettings(a)
	if !ok {
		return 1
	}
	if !opts.confirmation.dryRun && !preflightAI(a, settings, time.Duration(opts.ai.timeout)*time.Second) {
		return 1
	}
	if !requireGit(a, "commit") {
		return 1
	}
	repos, code := selectRepositories(a, opts.target.repositories)
	if len(repos) == 0 {
		return code
	}

	changes := collectCommitChanges(a, repos)
	if a.ctx.Err() != nil {
		return 1
	}
	planned := changesOf(changes, func(change commitAIChange) repoChange {
		return repoChange{repo: change.repo, detail: "commit all changes", commits: 1}
	})
	if a.report.count(rowFailed) > 0 {
		for _, change := range planned {
			reportSkipped(a, change.repo, "not committed, because other repositories failed")
		}
		return finishReport(a, "committed", "unchanged")
	}
	if len(changes) == 0 {
		return finishReport(a, "committed", "unchanged")
	}

	bodyLines := []string{
		"Content: file paths, stats, and redacted staged diff snippets",
		"Secrets: API keys are not sent in commit context",
	}
	if opts.ai.body {
		bodyLines = append(bodyLines, "Messages: subject and body")
	}
	if len(opts.coauthors) > 0 {
		bodyLines = append(bodyLines, "Coauthors: appended locally; identities are not sent")
	}
	renderNotice(a, "Data Send Notice", []keyValueRow{
		{key: "Endpoint", value: settings.Config.AI.BaseURL},
		{key: "Model", value: settings.Config.AI.Model},
		{key: "Repositories", value: fmt.Sprintf("%d", len(changes))},
		{key: "Context", value: "automatic, bounded request packing"},
		{key: "API batches", value: fmt.Sprintf("%d", ai.RequestBatchCount(inputsFromChanges(changes), 4))},
	}, bodyLines)
	if opts.confirmation.listsTargets() {
		fmt.Fprintln(a.stderr)
		renderTargets(a, planned)
	}
	if !confirmChanges(a, opts.confirmation, "Send this data to the configured API endpoint?", "stopped before sending any data", planned) {
		return finishReport(a, "committed", "unchanged")
	}

	inputs := make([]ai.GenerationInput, 0, len(changes))
	for _, change := range changes {
		inputs = append(inputs, change.input)
	}
	apiProgress := (*progress)(nil)
	messages, generationFailures := ai.GenerateMessages(a.ctx, inputs, ai.Config{
		BaseURL:     settings.Config.AI.BaseURL,
		Model:       settings.Config.AI.Model,
		APIKey:      settings.APIKey,
		Headers:     settings.Headers,
		BatchSize:   4,
		RPM:         opts.ai.rpm,
		Concurrency: opts.ai.concurrency,
		Timeout:     time.Duration(opts.ai.timeout) * time.Second,
		Body:        opts.ai.body,
		Git:         a.git,
		Progress: func(event ai.ProgressEvent) {
			if event.Phase != "Sending API requests" {
				return
			}
			updateAIRequestProgress(a, &apiProgress, event)
		},
	}, a.stderr)
	apiProgress.done()
	if len(generationFailures) > 0 {
		if allGenerationFailuresAre(generationFailures, ai.ErrAPICancelled.Error()) {
			renderStatusLine(a, a.stdout, statusSkip, "stopped while sending API requests", "no commit was created")
			a.report.stop(codeCancelled, "stopped while sending API requests; no commit was created")
			return 1
		}
		for _, change := range changes {
			index := slices.IndexFunc(generationFailures, func(failure ai.GenerationFailure) bool { return failure.ID == change.input.ID })
			if index >= 0 {
				reportFailed(a, change.repo, generationFailures[index].Reason, "")
			} else {
				reportSkipped(a, change.repo, "not committed, because other messages could not be generated")
			}
		}
		return finishReport(a, "committed", "unchanged")
	}

	commitArgs := map[string][]string{}
	for i, change := range changes {
		message := messages[change.input.ID]
		commitArgs[change.repo.dir] = commitMessageArgs(message, opts.ai.body, opts.coauthors)
		planned[i].detail = message.Subject
		planned[i].messages = []messageChange{{To: ai.FormatMessage(message)}}
	}
	return createCommits(a, planned, func(change repoChange) []string { return commitArgs[change.repo.dir] })
}

// createCommits commits all changes in each repository.
func createCommits(a *app, planned []repoChange, commitArgs func(repoChange) []string) int {
	type commitResult struct {
		problem string
		output  string
		err     error
	}
	results := parallelItemsWithWorkersProgress(a.ctx, planned, gitMutationWorkerCount(len(planned)), newProgress(a, "Creating commits", len(planned)), func(change repoChange) (string, string) {
		return change.repo.display, change.repo.display
	}, func(change repoChange) commitResult {
		if out, err := a.git.Capture(a.ctx, change.repo.dir, nil, "add", "-A"); err != nil {
			return commitResult{problem: "could not stage changes", output: out, err: err}
		}
		out, err := a.git.Capture(a.ctx, change.repo.dir, nil, commitArgs(change)...)
		return commitResult{problem: "could not commit changes", output: out, err: err}
	})
	if interrupted(a) {
		return 1
	}
	for i, result := range results {
		if result.err != nil {
			reportFailed(a, planned[i].repo, result.problem, outputOrError(result.output, result.err))
			continue
		}
		reportChanged(a, planned[i], planned[i].detail)
	}
	return finishReport(a, "committed", "unchanged")
}

func commitMessageArgs(message ai.Message, includeBody bool, coauthors []trailers.Identity) []string {
	args := []string{"commit", "-m", message.Subject}
	if includeBody {
		args = append(args, "-m", message.Body)
	}
	if len(coauthors) > 0 {
		lines := make([]string, 0, len(coauthors))
		for _, identity := range coauthors {
			lines = append(lines, trailers.CoauthorLine(identity))
		}
		args = append(args, "-m", strings.Join(lines, "\n"))
	}
	return args
}

func allGenerationFailuresAre(failures []ai.GenerationFailure, reason string) bool {
	if len(failures) == 0 {
		return false
	}
	for _, failure := range failures {
		if failure.Reason != reason {
			return false
		}
	}
	return true
}

func inputsFromChanges(changes []commitAIChange) []ai.GenerationInput {
	inputs := make([]ai.GenerationInput, 0, len(changes))
	for _, change := range changes {
		inputs = append(inputs, change.input)
	}
	return inputs
}

func collectCommitChanges(a *app, repos []repo) []commitAIChange {
	type commitAICollectResult struct {
		change    commitAIChange
		repo      repo
		err       error
		problem   string
		unchanged bool
	}
	results := parallelGitMutationsProgress(a.ctx, repos, newProgress(a, "Preparing AI commits", len(repos)), func(r repo) commitAICollectResult {
		contextText, problem, err := describeUncommitted(a, r, func(env []string) (string, error) {
			return ai.BuildStagedContextWithEnv(a.ctx, a.git, r.dir, r.display, env)
		})
		if err != nil {
			return commitAICollectResult{repo: r, err: err, problem: problem}
		}
		if contextText == "" {
			return commitAICollectResult{repo: r, unchanged: true}
		}
		return commitAICollectResult{
			repo: r,
			change: commitAIChange{
				repo: r,
				input: ai.GenerationInput{
					RepoDir:  r.dir,
					RepoName: r.display,
					Ref:      "staged",
					Context:  contextText,
				},
			},
		}
	})
	if interrupted(a) {
		return nil
	}
	changes := []commitAIChange{}
	for _, result := range results {
		switch {
		case result.err != nil:
			reportFailed(a, result.repo, result.problem, result.err.Error())
		case result.unchanged:
			reportUnchanged(a, 1)
		default:
			result.change.input.ID = fmt.Sprintf("c%06d", len(changes)+1)
			changes = append(changes, result.change)
		}
	}
	return changes
}

// describeUncommitted stages all changes in a temporary index and describes
// them. The text is empty without changes. The real index stays as it is.
func describeUncommitted(a *app, r repo, describe func(env []string) (string, error)) (text, problem string, err error) {
	const stageProblem = "could not stage changes"
	tempDir, err := os.MkdirTemp("", "git-wrangler-commit-index-*")
	if err != nil {
		return "", stageProblem, err
	}
	defer os.RemoveAll(tempDir)
	env := []string{"GIT_INDEX_FILE=" + filepath.Join(tempDir, "index")}
	if _, err := a.git.Capture(a.ctx, r.dir, nil, "rev-parse", "--verify", "--quiet", "HEAD"); err == nil {
		if out, err := a.git.Capture(a.ctx, r.dir, env, "read-tree", "HEAD"); err != nil {
			return "", stageProblem, errors.New(outputOrError(out, err))
		}
	}
	if out, err := a.git.Capture(a.ctx, r.dir, env, "add", "-A"); err != nil {
		return "", stageProblem, errors.New(outputOrError(out, err))
	}
	if _, err := a.git.Capture(a.ctx, r.dir, env, "diff", "--cached", "--quiet"); err == nil {
		return "", "", nil
	}
	text, err = describe(env)
	return text, "could not prepare commit context", err
}

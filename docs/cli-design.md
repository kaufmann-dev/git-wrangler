# CLI Design

## North Star

Git Wrangler is a fleet console for many repositories, used by people and by the AI agents that work for them. Both can do the same things: every command works by hand, and every command that is not a dialog also works without a terminal.

People get human output by default. It should feel calm, dense, and predictable when a user runs one command across a large workspace. Do not make it machine-readable, and do not add pagers or global verbosity flags. Agents and scripts get the same results through `--json`.

Keep Cobra-generated `help` and `completion`. Keep the root landing banner.

## Command Rhythm

Use this rhythm for human commands:

1. Validate flags, dependencies, config, and credentials.
2. Discover targets.
3. Refresh `origin` with transient `Fetching repositories` progress when a command relies on remote-tracking refs.
4. Show transient progress on stderr for long-running scan phases.
5. Print durable previews or results on stdout after progress is closed.
6. Print destructive warnings and prompts on stderr when needed.
7. Mutate with transient progress on stderr.
8. Print concise final summaries on stdout.

Progress is never durable output. Tables, previews, summaries, and repo blocks must be printed only after active progress has been closed.

## Streams

Stdout is for durable command results: tables, repo blocks, summaries, normal status lines, JSON documents, and non-secret setup/config recaps.

Stderr is for progress, prompts, warnings, errors, and captured subprocess failure output.

JSON mode writes exactly one JSON document to stdout, also for errors, and nothing to stderr. See [JSON](#json).

An error names the repository, says in plain words what happened, and gives the next step, on one line if possible: `ERROR api: you and origin both have new commits; run git-wrangler pull --rebase --repo api`.

Call a repository by its folder name. If a command works on several with the same name, put as many parent folders before it as it takes to tell them apart: `projects/homebrew-tap` and `kaufmann-dev/homebrew-tap`. JSON keeps the plain folder name in `name`, because `path` is unique, and so do AI requests, because parent folders can be private.

Never pass on what Git or `git-filter-repo` prints without looking at it. Their messages address somebody who works in one repository by hand, and their advice can do harm: after a history rewrite, "use git pull" merges the old commits back. Translate known failures in `explainRemoteFailure`. For unknown ones, keep the real error message, and drop hints, progress, and Python tracebacks. If the subprocess printed nothing, show the underlying error text.

## Visual Language

Use sentence-case human text and stable labels. Prefer `Repository`, `State`, `Tracking`, `Changed`, `Skipped`, `Failed`, `OK`, `WARN`, `ERROR`, `SKIP`, and `INFO`.

Usage errors — invalid or missing flag values and invalid flag combinations — print plain `Error: ...` lines so they match Cobra parse errors. Runtime and environment errors — missing tools, failed repositories, failed subprocesses — use the `ERROR` status vocabulary or per-repository error blocks.

Color supports meaning but never carries meaning alone:

- Green: successful mutation or healthy check.
- Yellow: skip, dirty state, warning, or user-declined no-op.
- Red: error, failed check, behind state, or destructive warning.
- Cyan: informational values such as ahead counts, auth source, current branch, or active target.
- Dim: secondary or absent values such as `no remote`, `<unset>`, `not configured`, unchanged counts, or zero counts, using the ANSI dim attribute so terminals fade their own foreground color.
- Bold blue: repository names in multi-line repo blocks when it improves scanning.

Semantic colors use basic ANSI codes so terminal themes control the exact values. Custom truecolor palettes exist only for data visualization (activity calendar cells, log type colors) and adapt to the detected terminal background (OSC 11 query, then `COLORFGBG`, defaulting to dark). Only commands that use such a palette may query the terminal, because the answer costs a round trip.

Symbols are optional and TTY-only through `internal/ui`. Plain output must remain readable as text.

Do not use decorative boxes, emojis, gradients in command output, or heavy separators. Keep output grep-readable.

## Progress

Use `newProgress` for long-running bulk phases. Prefer one progress surface per phase, such as `Checking status`, `Pulling repositories`, `Sending API requests`, or `Applying AI rewrites`.

Show something at once: repository discovery and single GitHub calls use `newActivity`, which needs no known total, and every progress line is drawn when it is created. With one target, the line names it without a bar.

Redraw only when work starts or ends, not on a timer.

Remote-aware reporting and history rewrite planning commands use `Fetching repositories` progress for their automatic `git fetch --prune origin` refresh in human output. JSON mode has no progress, including no fetch progress.

Interactive progress is transient: closing it erases the line, so only results stay on screen. Non-TTY progress is line-oriented and throttled, and silent for a single target. JSON mode has no progress.

Call `finishProgressBeforeOutput` or rely on worker helpers that close progress before printing durable output. Code that prints on its own while a progress line may be open must write through `progressClosingWriter`. Do not print tables, previews, summaries, repo blocks, warnings, prompts, or error blocks while progress is active.

## Per-Repository Results

Report what changed, not what did not:

- Changed: one `OK <repository>: <what changed>` line per repository on stdout, such as `OK api: pushed 3 commits to main`.
- Nothing to do: no line, only a count in the summary, named `up to date`, `unchanged`, `clean`, or `already present`.
- `SKIP`: only when the user may want to act, such as a detached HEAD or an existing `LICENSE`, or when they declined.
- Failed: an error block on stderr.

## Tables

Use tables only for comparable dense data: `status`, reset previews, confirmation targets, and `doctor` checks.

Tables must use ANSI-aware width calculation. Do not hard-code separator lines in command files. Avoid heavy borders unless the project explicitly chooses them.

Long repository names may be truncated with `...` when a command needs compact scan output.

## Repo Blocks

Use repo blocks for multi-line actionable detail: `review`, `fix-gitignore`, `untrack`, `remove-secrets`, and generated rewrite previews.

Separate repo blocks with exactly one blank line. Do not print clean/no-change repositories one by one unless the command is explicitly a detailed report like `info`.

## Warnings And Prompts

Destructive warnings use one style through `renderWarning`. They go to stderr and describe the irreversible action concretely.

Setup prompts, guided prompts, secret prompts, and final confirmations use the shared prompt session. Prompting is available only when both stdin and stderr are TTYs. Real TTY input supports cursor-aware line editing for visible and hidden values, keeps hidden values unrendered, and retains no cross-prompt history. Tests inject prompt eligibility and streams through that session.

`Ctrl+C` and interactive EOF/`Ctrl+D` cancel the active prompt immediately without waiting for Enter. Cancellation stops later prompts and command work, restores terminal state after any TTY input, prints `SKIP stopped: operation cancelled` exactly once, and exits nonzero. It is distinct from an empty required value, declined confirmation, invalid guided answer, or missing secret.

Missing required values prompt by default when prompting is available and fail otherwise. `--yes` and `-y` skip confirmations only; they must not fill required values such as names, branches, config values, API keys, or secrets.

Guided commands use command-local `--guided` to prompt for every command-specific behavior option, including targeting and fetch behavior. They never prompt for or summarize meta flags such as `--help`, `--version`, `--guided`, `--yes`, `--dry-run`, or `--json`. Guided answers are applied through Cobra flag setters, and the selected configuration is summarized on stderr before normal validation and execution. `--guided` requires prompting availability and cannot be combined with `--json`.

Never ask for a confirmation without naming the affected repositories on stdout first. Commands without a preview of their own use `renderTargets`, and only when a prompt follows; with `--yes`, the `OK` lines name them.

Multi-repository commands ask at most one confirmation for the candidate set. A confirmation reached without prompting availability fails nonzero and tells the user to pass `--yes` or `--dry-run`.

## Dry Runs

Every command with `--yes`, and `clone`, has `--dry-run`. It runs the same checks and shows the same preview as the real run, prints one `SKIP dry run: nothing was changed` line, and counts the repositories as `planned`. It wins over `--yes`. It may refresh `origin`, like the real run, but never changes a worktree, index, branch, commit, remote, or rewrite baseline, and never sends data to an AI endpoint. Find problems such as uncommitted changes while scanning, so that a dry run already reports them.

## JSON

- Every command has `--json`, except the dialogs `init` and `config set`, and `config unset`, `config file`, `completion`, and `help`.
- Report results only through the helpers in `report.go`. They print for people and fill the document for `--json`, so both always tell the same story.
- One row per repository that was changed, planned, skipped, or failed. Repositories with nothing to do are only counted, which keeps documents small for a large workspace.
- A row says what a reviewer needs to know: a `detail`, and `commits`, `files`, or `messages` where they apply.
- A problem in one repository is a row with an `error`. A problem that stops the whole command is the top-level `error` with a `code`.
- JSON mode never asks. Without `--yes` or `--dry-run`, a command that needs a confirmation returns `confirmation_required` together with the planned rows.
- Print one array element per line. Large documents stay readable line by line without the size of full indentation.

A declined confirmation before mutation is a successful skip/no-op. Print one `SKIP` line saying that nothing was changed and count the candidates as skipped in the summary; do not treat it as a failure.

## Summaries

Every bulk human command ends with exactly one `Summary:` line on stdout, including failures from earlier phases such as scanning. Use a consistent count order per command. Color numeric/state values, not punctuation, and dim zero counts so that `0 failed` never looks like a failure. Leave out `skipped` when it is 0, and also `no remote` except in `status`; always show the other counts. A dry run shows `planned` in place of the first count.

Count orders:

- `status`: clean, dirty, behind, no remote, failed.
- `activity`: commits, repositories, failed.
- `pull`: updated, up to date, no remote, skipped, failed.
- `fetch`: updated, up to date, no remote, failed.
- `push`: pushed, up to date, no remote, skipped, failed.
- `clone`: cloned, already present, failed.
- `log`: commits, repositories, failed.
- `commit`: committed, unchanged, skipped, failed.
- `fix-gitignore`: updated, unchanged, skipped, failed.
- `license`: created, overwritten, skipped, failed; `license remove`: removed, unchanged, skipped, failed.
- `rename-branch`: renamed, unchanged, skipped, failed.
- `reset`: reset, up to date, no remote, skipped, failed.
- `review`: with changes, clean, comparison unavailable, failed.
- `untrack`: updated, unchanged, skipped, failed.
- `remove-secrets`: rewritten, clean, skipped, failed.
- `rewrite-authors`, `rewrite-dates`, `rewrite-hours`: rewritten, unchanged, skipped, failed.
- `rewrite-coauthors`, `rewrite-commits`: commit messages rewritten, repositories updated, unchanged, skipped, failed.
- `rollback-rewrites`: rolled back, unchanged, skipped, failed.
- `rename-repo`: renamed, description updated, skipped, failed.

## Per-Command Output Contract

### `status`

Refresh `origin` first unless `--no-fetch` is set, then show progress while checking repositories. Print one dense table with `Repository`, `State`, and `Tracking`, followed by the standard summary. Every repository keeps a row, with problems first: failed, then dirty, ahead, behind, or not comparable with origin, then clean and up to date, alphabetical within each group. Rows with fetch or inspection failures should show `ERROR` where possible, with details on stderr. JSON mode keeps discovery order, keeps fetch failures in repository rows, and keeps stderr empty.

### `activity`

Show `Scanning activity` progress without fetching. After progress closes, print fallback warnings and per-repository error blocks, then one aggregated calendar and a `commits`, `repositories`, `failed` summary. Keep years newest first, weeks Sunday-first, and include month and weekday labels. Plain output uses `.`, `1`, `2`, `3`, and `4`; TTY output uses GitHub-style green cells with dark- and light-background variants. Show the effective maximum in year headings or the shared global-scale heading.

### `log`

Show `Scanning log` progress without fetching. After progress closes, print fallback warnings and per-repository error blocks, then a dense date-descending table. Multi-repository output includes `Date`, `Repository`, `Hash`, `Type`, `Scope`, and `Subject`; single-repository output omits `Repository`. `--summary` prints a colored `commits`, `repository`, `failed`, `breaking` summary line followed by `Types` and `Top scopes` bar-chart sections before the table; bars share the table's type colors, sort by count descending with `other` last, and fall back to `#` in plain output. Use `other` for non-conventional subjects, `-` for missing scope, and inline `!` on breaking Conventional Commits.

### `pull`, `fetch`, and `push`

Show one progress line, then `OK` lines such as `pulled 3 commits`, `2 refs updated`, `pushed 3 commits to main`, `pushed new branch main`, or `force-pushed main`. Repositories that are up to date or have no `origin` are only counted. Skip a repository that needs a decision but has no problem: no branch is checked out, its branch is not on origin, or there is nothing to push because it is only behind. Print failures as error blocks. End with a summary.

Detect changes from Git state, not from its wording: `pull` compares HEAD before and after, and `push` reads `--porcelain` flags.

`push --force-unsafe` lists its repositories, asks once, and remains sequential.

When `push --force` is rejected because `origin` has commits the branch never contained, replace Git's advice to pull, which would merge the old history back after a rewrite.

### `clone`

Show GitHub auth source once when auth is used. When secure credential storage is unavailable, hide backend errors and direct authenticated cloning to `GIT_WRANGLER_GITHUB_TOKEN`; public cloning continues without auth. Clone up to eight repositories at once, and report them in listing order. Empty repository listings are successful no-ops with a zero summary. Print an `OK` line per clone, count directories that already exist, and print failures.

### `commit`

With `--messages`, check the file, list each repository with its new subject, prompt once, and commit. Send nothing and need no AI settings. Otherwise:

Prepare AI commit context with progress. Before network calls, print a data-send notice containing endpoint, model, repository count, automatic bounded context, computed API batch count, content description, and secret handling. When `--coauthor` is present, state that coauthor identities are appended locally and never sent to the endpoint. List the repositories, then prompt on stderr. Show API progress with inline retry/detail text, then commit creation progress. Print the subject of each new commit, failures, and the summary.

### `fix-gitignore`

Scan first with embedded `github/gitignore` templates selected from detected languages, project markers, and global editor/OS/tool templates. Print candidate repo blocks only for proposed additions that match existing paths and are not already ignored. Prompt once, apply `.gitignore` edits, then print results and the summary. Do not stage files or create commits.

### `license`

Require an explicit license type in noninteractive add/replace runs and prompt for it in interactive/guided runs. Copyright-bearing templates require a holder name and use `--year`; holder-free templates ignore `--name`. Print created and replaced files, skips for existing files, and failures. `--overwrite` lists the repositories with existing files and prompts once; declining keeps those files but still creates missing ones.

`license remove` targets only the root `LICENSE` entry. It counts missing files as unchanged, rejects directories and unsupported filesystem entries, and lists, warns, and prompts once for all removal candidates unless `--yes` is set. A declined removal counts every candidate as skipped.

### `rename-branch`

Progress while checking. Count repositories without the source branch as unchanged, with one `SKIP` line if none has it, because that is probably a typo. Print skips for existing target branches, print failures, preview candidates in a table, warn and prompt once, then apply with progress and summarize.

### `reset`

Preparation progress completes before any preview. Print a reset table with repository, branch, ahead, behind, and dirty state for candidates. Print one destructive warning and one prompt. Apply with progress and summarize. Detached HEAD and a missing remote counterpart are skips; repositories that are up to date are only counted.

### `review`

`review` shows Staged (HEAD to index), Unstaged (index to working tree), Untracked (non-ignored new files), and Unpushed sections. Each lists individual files, change types, and added/removed line counts, with section totals. File rows use a git-style diffstat: a change-type word colored by type, an aligned path, `|`, the changed-line count, and a green `+`/red `-` bar scaled like `git diff --stat` to the terminal width (40 columns when stdout is not a terminal). Binary files show `Bin`; unavailable conflict counts show `unavailable`. Files may appear in multiple sections; section counts must not be added together.

`review`, `status`, and `info` compare the current branch with `origin/<current branch>`, regardless of configured upstream. Unpushed counts use commit reachability; file changes are the net diff from the merge base to HEAD. If histories have no common ancestor, review compares the origin and HEAD trees directly and labels that comparison. Metadata-only rewrites can show unpushed commits with no net file changes.

An unpublished branch shows all HEAD commits and its full committed snapshot, labeled as a new branch on origin. An unborn repository has zero unpushed commits. Detached HEAD keeps local results available and reports branch comparison unavailable without failing solely for detachment.

Origin is fetched first unless `--no-fetch` is set. Fetch failures retain available local review sections, mark Unpushed unavailable, and exit nonzero. JSON has `staged`, `unstaged`, `untracked`, and `unpushed` file arrays, comparison metadata and nullable counts. `unpushed: []` means no net file changes; `unpushed: null` means unavailable. Actual errors remain per-repository errors with empty stderr in JSON mode.

### `untrack`

Scan first. Print candidate blocks only for repositories with tracked ignored files. Count missing `.gitignore` and no-match repositories as unchanged. Prompt once, apply index removals with progress, and summarize. Do not create commits.

### `remove-secrets`

Validate configured extra path globs before dependency checks, fetches, scans, previews, prompts, or mutation. Refresh `origin` first unless `--no-fetch` is set. Fetch failures stop before scan, preview, prompt, or mutation. `--no-fetch` prints a warning before scanning. Scan history with progress. Always show matched files for affected repositories because this is safety-critical, and distinguish configured matches when present. Count clean repositories. Warn and prompt once. Apply with progress and summarize.

### `rewrite-authors`

Refresh `origin` first unless `--no-fetch` is set. Fetch failures stop before the destructive notice, prompt, or mutation. `--no-fetch` prints a warning before continuing. `--author`, `--rewrite-after`, and `--rewrite-before` filter by current author email and date before preview and baseline capture. Print a concise destructive notice with repository count, new identity, and commit filter, then list the repositories with their commit counts. Warn and prompt once. Apply with progress. Print results, origin-restore warnings, and failures, and summarize.

### `rewrite-commits`

With `--messages`, check the whole file before fetching or reading more than necessary, name every bad line, and show samples of the new messages before the destructive warning and prompt. Send nothing and need no AI settings. Otherwise:

Validate AI settings, refresh `origin` unless `--no-fetch` is set, apply optional current-author-date bounds, then use phases for repository scanning, commit scanning, API requests, generated preview, destructive warning/prompt, and applying rewrites. Fetch failures stop before scanning or AI requests. `--no-fetch` prints a warning before scanning and before the normal AI data-send confirmation path. Out-of-range commits must not be included in AI context or API requests. Preserve the original final Git trailer block, including folding, order, and unrelated trailer keys, when merging each generated subject/body. `--remove-coauthors` removes only case-insensitive `Co-authored-by` entries from commits that otherwise receive a generated message. Retry details must stay inline or in clean progress logs, never interleaved with durable output. The data-send notice lists each repository with its number of commits. Keep the generated plan preview, and list the repositories with their commit counts before the rewrite prompt.

### `rewrite-coauthors`

Refresh `origin` first unless `--no-fetch` is set. Fetch failures stop before scanning, preview, prompt, or mutation. Scan commits reachable from local branches, and apply optional current-author-date bounds. `add` excludes merges, Git-generated revert/reapply subjects, and autosquash markers; `replace` and `remove` rewrite every matching commit, including merges. `remove --trailer KEY` also drops non-coauthor trailers by case-insensitive key. Show one aggregate preview with repositories, affected messages, date filter, operation selectors, and, for `add`, skipped generated commits, then list the repositories with their commit counts. Warn and prompt once. Apply local-branch-only rewrites with up to four workers, preserve unrelated trailers verbatim, restore `origin`, and summarize.

### `rewrite-dates`

Refresh `origin` first unless `--no-fetch` is set. Fetch failures stop before scanning, planning, preview, prompt, or mutation. `--no-fetch` prints a warning before scanning. Preparation progress completes before durable output. `--author`, `--rewrite-after`, and `--rewrite-before` filter by current author email and date, and omitted target bounds are inferred from selected current author dates. Rewrite preview starts with a global date-plan header containing repository count, selected commit count, target range, planning timezone, active days, rest days, forced-active days, final post-topology median/p90/maximum commits per active day, filters, frequency, spread, time window or day-of-week schedule, and seed source. Do not show fixed-threshold workload concepts such as `5+/day`. Candidate repo blocks show selected commits, planned range, timezone, compact current-to-new samples, and tag/signature warnings when detected. Warn and prompt once. Apply with progress and summarize.

### `rewrite-hours`

Refresh `origin` first unless `--no-fetch` is set. Fetch failures stop before scanning, planning, preview, prompt, or mutation. `--no-fetch` prints a warning before scanning. Preparation progress completes before durable output. `--author`, `--rewrite-after`, and `--rewrite-before` filter by current author email and date before day-of-week schedule filtering. Preview starts with an hour-plan header containing repository count, selected commit count, time window or day-of-week schedule, and planning timezone. Candidate repo blocks show only commits scheduled for rewriting, planned range, timezone, compact current-to-new samples, and tag/signature warnings when detected. Repositories with only unscheduled commits are counted as unchanged. Warn and prompt once when at least one repository has scheduled rewrites. Apply with progress and summarize.

### `rollback-rewrites`

Do not fetch and do not require `git-filter-repo`. Preparation progress completes before durable output. Count repositories with no shared baseline as unchanged. Rollback preview starts with repositories, baselined commits, unbaselined commits on affected branches, affected branches, and branches replaying commits. Repo blocks list affected local branch refs and whether they restore directly or restore plus replay. Warn that rollback is local-only and remote propagation requires `git-wrangler push --force`. Prompt once. Apply with progress and summarize.

### `info`

Refresh `origin` first unless `--no-fetch` is set. Keep the detailed multi-line report. Use aligned key/value rows. Separate repositories with exactly one blank line. Add a summary only for multi-repo runs with failures. JSON mode keeps fetch failures in repository rows and keeps stderr empty.

### `doctor`

Print `Git Wrangler Doctor`, a runtime key/value section, a dependency check table, and a config/auth check table. Use `ERROR` only for critical failures that make doctor exit nonzero. Warnings should not imply the CLI is broken.

### `init`

Require prompting availability before doing work. Keep prompts explicit. Use `GitHub` and `AI` sections. GitHub device authentication prints its one-time code, verification URL, and browser-launch prompt to stderr. Browser launch is best-effort; on failure, print one concise manual-open warning and continue waiting.

While waiting for GitHub authorization, stderr uses one transient `Waiting for GitHub authorization: <duration> remaining` line updated once per second. Clear or finish the waiting line before subsequent success, warning, or error output.

When the keyring is unavailable, skip GitHub OAuth and AI API-key prompts, continue collecting non-secret configuration, and explain that secure credential storage is unavailable, secret setup was skipped, and environment variables must be used instead. Do not expose backend keyring errors. End with `OK Setup complete` and a short non-secret recap with `env`, `keyring`, or `missing` sources.

### `config`

`config show` uses non-secret key/value sections. Secret values are never printed. `config set` and `config unset` use standard `OK Updated <key>` and `OK Unset <key>` lines. `config file remove-secrets show` validates before printing the configured paths, creating the file seeded with the built-in defaults if it does not exist yet, and `config file remove-secrets edit` seeds a missing file with the built-in defaults and validates after the editor exits. Errors should say whether a key is unknown, a value is missing, plaintext secrets are not accepted, or a file-backed config is invalid.

### `rename-repo`

With `--name`, rename the one `--repo` without prompts and print one result line. Otherwise, require prompting availability before doing work. When secure credential storage is unavailable, hide backend errors and direct users to `GIT_WRANGLER_GITHUB_TOKEN`. Keep sequential interaction. Show auth source once. Use a repo header and concise prompts for each repository. Print active interaction skips/failures inline. End with a summary.

### `root`, `help`, `completion`, and `version`

Keep the root landing banner. Keep Cobra-generated `help` and `completion`. Every command that does something shows one to three examples in its `--help`. `help agents` is a Cobra help topic with the guide for AI agents; the landing page points to it. Keep the guide short, because agents read all of it before they start. `version` stays compact; `version --json` remains unchanged.

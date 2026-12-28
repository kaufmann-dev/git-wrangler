# Testing

Git Wrangler tests should stay fast, isolated, and focused on command behavior rather than the user's real repositories.

## Test Taxonomy

Use unit tests for pure helpers:

- `internal/repos` exact resolution and discovery.
- CLI targeting helpers.
- Injected TTY eligibility plus cursor editing, buffered multi-prompt input, hidden input, required, guided, summary, and confirmation helper behavior.
- Immediate context and EOF cancellation for normal, guided, required-value, confirmation, secret, and GitHub browser-opening prompts.
- Cancellation restoring terminal state for visible and secret input, suppressing later prompts and summaries, preventing mutation, and rendering one cancellation status.
- JSON writer and JSON-mode suppression.
- Worker-count helpers and ordered result collection.

Use fake-runner command tests for subprocess orchestration:

- Exact and repeated `--repo` targeting per command family.
- Automatic `git fetch --prune origin` orchestration for remote-aware commands.
- Decline-as-skip confirmations.
- Non-TTY confirmations failing with guidance to pass `--yes` or `--dry-run`.
- No multi-repository command asks one confirmation per repository.
- `--yes` and `-y` skipping confirmations without filling required values.
- Exact command exposure for `--guided` and `-y`.
- Representative guided setup flows and `--guided --json` rejection.
- stdout/stderr separation.
- Ordered output under concurrency.
- durable output printed only after progress closes.
- Exit code 1 when any per-repo operation fails.

Use temp-repository tests for real Git behavior only when fake runners would hide the risk. Destructive tests must operate only in `t.TempDir()`.

## Fake Runners

Prefer fake executables or `internal/run` fakes when validating command orchestration. Fake runners should assert the exact command shape that matters and return clear errors for unexpected commands.

Remote-aware command fakes should account for the default `git fetch --prune origin` phase before inspection or history rewrite planning. Use `--no-fetch` in tests that are explicitly about local-only behavior or that need to isolate unrelated command contracts.

Do not depend on global machine state unless the test is specifically about dependency detection.

## JSON Assertions

`runJSONForTest` runs a command with `--json` and checks what holds for every document. `TestJSONDryRunConfirmationAndResult` runs each changing command against real Git as a dry run, without a confirmation, and with `--yes`; add a row for every new one. `TestEveryNoninteractiveCommandHasJSON` fails when a command lacks `--json`, or has `--yes` without `--dry-run`.

Each JSON command should have focused coverage that verifies:

- stdout is one valid JSON document, also for unknown flags.
- a dry run leaves refs, index, worktree, remote, and baseline as they were, and AI commands send no request.
- stdout contains no ANSI escape codes or progress text.
- stderr is empty for normal JSON execution.
- default auto-fetch success is silent.
- fetch failures for `status`, `info`, and `review` appear as per-repository errors with empty stderr; review retains available local file sections.
- review covers shared origin-branch comparisons, detached HEAD, unborn and unpublished branches, rewritten roots, per-file statistics, and index preservation.
- per-repo failures appear in `repositories[]` and return exit code 1.
- fatal command errors include `error.code` and `error.message`.
- `config show --json` never exposes stored secret values.

## Concurrency Ordering

Concurrency tests should prove overlap when worker caps matter. Prove that `OK`, `SKIP`, and error output still follows repository order after collection.

## Human Output Assertions

Human output tests should verify:

- progress stays on stderr and never appears inside stdout tables or repo blocks.
- durable tables, previews, summaries, and repo blocks print after progress closes.
- every changed repository gets one `OK` line that says what changed.
- repositories with nothing to do are only counted, never printed one by one.
- actionable skips and failures identify the repository.
- each run prints exactly one summary, which includes failures from the scan phase.
- the affected repositories are named before a confirmation prompt, and not repeated with `--yes`.
- color-disabled output remains readable with state text such as `OK`, `WARN`, `ERROR`, and `SKIP`.
- destructive commands warn and prompt exactly once for the candidate set.

## Local Checks

Fast local checks:

```bash
scripts/test
scripts/check
```

`scripts/test` runs `go test ./...`.

`scripts/check` runs:

- `git diff --check`
- `go test ./...`
- `go vet ./...`
- optional `goreleaser check` when GoReleaser is installed and new enough

## CI Checks

GitHub CI owns broader verification. It installs `git-filter-repo`, because tests that rewrite real history are skipped without it. Such tests must call `requireGitFilterRepoForTest`.

- `go test ./...`
- `go test -race ./...`
- `go vet ./...`
- `staticcheck ./...`
- `unparam ./...`
- `govulncheck ./...`
- `goreleaser release --snapshot --clean`
- release archive, completion, Homebrew cask, and Scoop manifest smoke checks
- `git diff --check`

## Documented Commands

`agents_test.go` parses every example and every `git-wrangler` line in the agent guide, the skill, and the README against the real commands and flags. Start such lines with `git-wrangler`, or put them in backticks, so that the test finds them.

## Command-Change Checklist

When changing a command, check:

- Does `--repo` use exact targeting if the command supports it?
- Does a declined confirmation skip successfully before mutation?
- Does a non-TTY confirmation fail with guidance to pass `--yes` or `--dry-run`?
- Does `--dry-run` show everything the real run would do, including repositories that would fail?
- Does a multi-repository command ask at most one confirmation for the whole candidate set?
- Do `--yes` and `-y` skip only confirmations?
- If the command supports `--guided`, does it prompt for every command-specific behavior option and exclude meta flags?
- If the command relies on remote-tracking refs, does it refresh `origin` by default and honor `--no-fetch`?
- For history rewrites, does fetch failure stop before scan, AI requests, prompts, and mutation?
- Are stdout and stderr still separated by purpose?
- Does `--json` tell everything that the human output tells?
- Do per-repo failures return nonzero without stopping ordered reporting?
- Does every new command have an example, and does `help agents` still describe the right steps?
- Do README, AGENTS, `docs/commands.md`, and `docs/cli-design.md` need updates?

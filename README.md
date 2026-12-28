# Git Wrangler

![Git Wrangler Logo](docs/logo.png)

[![CI](https://github.com/kaufmann-dev/git-wrangler/actions/workflows/ci.yml/badge.svg)](https://github.com/kaufmann-dev/git-wrangler/actions/workflows/ci.yml)
[![Release](https://github.com/kaufmann-dev/git-wrangler/actions/workflows/release.yml/badge.svg)](https://github.com/kaufmann-dev/git-wrangler/actions/workflows/release.yml)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)
[![Documentation](https://img.shields.io/badge/docs-online-blue)](https://wrangler.kaufmann.dev/docs/introduction)
[![GitHub Releases](https://img.shields.io/badge/releases-GitHub-blue)](https://github.com/kaufmann-dev/git-wrangler/releases)

[Installation](#installation) · [Quick Start](#quick-start) · [Commands](#commands) ·
[AI Agents](#ai-agents) · [AI Commits](#ai-commits) · [Safety](#safety) · [Development](#development)

Run Git commands across all your repositories at once. Git Wrangler finds every repository below the
current directory and works on them in parallel.

- **Many repositories:** status, pull, push, commit, and more with one command
- **AI agents:** tell Claude Code, Codex, or another agent what you want, and it uses Git Wrangler
- **AI commits:** Conventional Commit messages from your diffs
- **History rewrites:** authors, dates, messages, and secrets, with confirmation
- **GitHub:** clone and rename repositories through `gh`
- **Single binary:** macOS, Linux, and Windows

## Installation

```bash
# macOS & Linux
brew install kaufmann-dev/tap/git-wrangler

# Windows
scoop bucket add kaufmann-dev https://github.com/kaufmann-dev/scoop-bucket.git
scoop install kaufmann-dev/git-wrangler
```

| Action    | Homebrew                                                          | Scoop                                                               |
| --------- | ----------------------------------------------------------------- | ------------------------------------------------------------------- |
| Update    | `brew update`, then `brew upgrade git-wrangler`                   | `scoop update`, then `scoop update git-wrangler`                    |
| Uninstall | `brew uninstall git-wrangler`, then `brew untap kaufmann-dev/tap` | `scoop uninstall git-wrangler`, then `scoop bucket rm kaufmann-dev` |

Or download a binary from [GitHub Releases](https://github.com/kaufmann-dev/git-wrangler/releases),
add it to your `PATH`, and install the dependencies and shell completions yourself.

| Tool              | Required for                                                                                                                         |
| ----------------- | ------------------------------------------------------------------------------------------------------------------------------------ |
| `git`             | All repository operations (required).                                                                                                |
| `gh`              | GitHub operations: `clone`, `rename-repo`.                                                                                           |
| `git-filter-repo` | History rewrites: `remove-secrets`, `rewrite-authors`, `rewrite-coauthors`, `rewrite-commits`, `rewrite-dates`, and `rewrite-hours`. |

Shell completions for manual installs:

```bash
# Bash
git-wrangler completion bash > /etc/bash_completion.d/git-wrangler

# Zsh
git-wrangler completion zsh > "${fpath[1]}/_git-wrangler"

# Fish
git-wrangler completion fish > ~/.config/fish/completions/git-wrangler.fish

# PowerShell
git-wrangler completion powershell > git-wrangler.ps1
```

## Quick Start

```bash
# 1. Set up GitHub auth and AI credentials
git-wrangler init

# 2. Verify your setup
git-wrangler doctor

# 3. Check state across all repos in the current directory
git-wrangler status

# 4. See the full command list
git-wrangler help
```

| Option        | What it does                                       |
| ------------- | -------------------------------------------------- |
| `--repo PATH` | Work on exactly this repository; repeatable        |
| `--guided`    | Ask for the command's options before it runs       |
| `--no-fetch`  | Do not refresh `origin` first, for example offline |
| `--json`      | One JSON document instead of text                  |
| `--dry-run`   | Show what would change without changing it         |
| `--yes`, `-y` | Skip confirmations                                 |

Without a keyring, set the credentials as environment variables instead:

| Variable                    | Used for                                         |
| --------------------------- | ------------------------------------------------ |
| `GIT_WRANGLER_GITHUB_TOKEN` | GitHub; an existing `GH_TOKEN` is ignored        |
| `GIT_WRANGLER_AI_API_KEY`   | AI commands                                      |
| `OPENAI_API_KEY`            | AI commands with OpenAI, if the above is not set |

## Commands

### Remote Operations

| Command                                                         | What it does                                             |
| --------------------------------------------------------------- | -------------------------------------------------------- |
| [`clone`](https://wrangler.kaufmann.dev/docs/clone)             | Clone multiple GitHub repositories for a user or org.    |
| [`fetch`](https://wrangler.kaufmann.dev/docs/fetch)             | Fetch origin updates. Use `--prune` to prune stale refs. |
| [`pull`](https://wrangler.kaufmann.dev/docs/pull)               | Pull latest changes for every discovered repository.     |
| [`push`](https://wrangler.kaufmann.dev/docs/push)               | Push local commits to origin. `--force` after a rewrite. |
| [`rename-repo`](https://wrangler.kaufmann.dev/docs/rename-repo) | Rename GitHub repositories through `gh`.                 |

### Local Operations

| Command                                                             | What it does                                                |
| ------------------------------------------------------------------- | ----------------------------------------------------------- |
| [`commit`](https://wrangler.kaufmann.dev/docs/commit)               | Commit in every changed repo, with AI messages or your own. |
| [`fix-gitignore`](https://wrangler.kaufmann.dev/docs/fix-gitignore) | Add missing common generated-file patterns to `.gitignore`. |
| [`license`](https://wrangler.kaufmann.dev/docs/license)             | Add, replace, or remove standard license files.             |
| [`rename-branch`](https://wrangler.kaufmann.dev/docs/rename-branch) | Rename a branch across repositories.                        |
| [`reset`](https://wrangler.kaufmann.dev/docs/reset)                 | Reset current branches to their origin counterparts.        |
| [`review`](https://wrangler.kaufmann.dev/docs/review)               | Review uncommitted and unpushed files with line counts.     |
| [`untrack`](https://wrangler.kaufmann.dev/docs/untrack)             | Stop tracking files already covered by `.gitignore`.        |

### History Rewriting

| Command                                                                     | What it does                                                      |
| --------------------------------------------------------------------------- | ----------------------------------------------------------------- |
| [`remove-secrets`](https://wrangler.kaufmann.dev/docs/remove-secrets)       | Purge sensitive files from Git history.                           |
| [`rewrite-authors`](https://wrangler.kaufmann.dev/docs/rewrite-authors)     | Rewrite author and committer identity.                            |
| [`rewrite-coauthors`](https://wrangler.kaufmann.dev/docs/rewrite-coauthors) | Add, replace, or remove coauthor trailers in history.             |
| [`rewrite-commits`](https://wrangler.kaufmann.dev/docs/rewrite-commits)     | Rewrite commit messages, with AI messages or your own.            |
| [`rewrite-dates`](https://wrangler.kaufmann.dev/docs/rewrite-dates)         | Redistribute commit dates, optionally inside one time window.     |
| [`rewrite-hours`](https://wrangler.kaufmann.dev/docs/rewrite-hours)         | Move commit times into a uniform daily time window.               |
| [`rollback-rewrites`](https://wrangler.kaufmann.dev/docs/rollback-rewrites) | Roll back Git Wrangler history rewrites from the shared baseline. |

### Utility

| Command                                                       | What it does                                        |
| ------------------------------------------------------------- | --------------------------------------------------- |
| [`activity`](https://wrangler.kaufmann.dev/docs/activity)     | Show an aggregated commit activity calendar.        |
| [`config`](https://wrangler.kaufmann.dev/docs/config)         | Show and edit Git Wrangler configuration.           |
| [`doctor`](https://wrangler.kaufmann.dev/docs/doctor)         | Check runtime dependencies and local configuration. |
| [`info`](https://wrangler.kaufmann.dev/docs/info)             | Show detailed repository information.               |
| [`init`](https://wrangler.kaufmann.dev/docs/init)             | Set up GitHub and AI credentials.                   |
| [`log`](https://wrangler.kaufmann.dev/docs/log)               | Show compact Conventional Commit-aware history.     |
| [`status`](https://wrangler.kaufmann.dev/docs/status)         | Show clean, dirty, ahead, behind, and remote state. |
| [`version`](https://wrangler.kaufmann.dev/docs/version)       | Print version metadata.                             |
| [`completion`](https://wrangler.kaufmann.dev/docs/completion) | Generate shell completion scripts.                  |
| [`help`](https://wrangler.kaufmann.dev/docs/help)             | Show help for Git Wrangler or a specific command.   |

## AI Agents

Start your agent, for example Claude Code or Codex, in the folder with your repositories and tell it
to use Git Wrangler:

- "Use git-wrangler to find all commits in my repositories that do not follow conventions and rewrite
  them."
- "Use git-wrangler to remove all coauthors from my commits."

The agent previews the change, applies it, force-pushes the rewritten repositories, and reports the
result. It writes commit messages itself, so you need no API key. `git-wrangler help agents` shows
the guide it follows.

Optional: with the skill, the agent knows about Git Wrangler by itself, so you can leave out "use
git-wrangler". Use `--agent codex` for Codex:

```bash
gh skill install kaufmann-dev/git-wrangler git-wrangler --agent claude-code --scope user
```

To limit the agent, say so in your request, for example "only show me what would change". A
permission rule is stricter. This one in `~/.claude/settings.json` makes Claude Code ask before every
push:

```json
{
  "permissions": {
    "ask": ["Bash(git-wrangler push *)", "Bash(git push *)", "Bash(git -C * push *)"]
  }
}
```

## AI Commits

Without an agent, `commit` and `rewrite-commits` write messages with any OpenAI-compatible API. With
`--messages FILE`, they take yours instead:

```bash
git-wrangler config set ai.base-url https://api.openai.com/v1
git-wrangler config set ai.model <model>
git-wrangler config set ai.api-key                        # asks for the key

# Optional gateway headers
git-wrangler config set ai.headers.X-Project-ID <value>
git-wrangler config set ai.headers.api-key                # asks for the value
```

| Topic       | Details                                                                            |
| ----------- | ---------------------------------------------------------------------------------- |
| Sent        | File paths, stats, a change summary, and redacted diff snippets                    |
| Never sent  | Old commit messages and coauthors                                                  |
| Coauthors   | Add with `commit --coauthor "Name <email>"`; `rewrite-commits` keeps existing ones |
| Large diffs | Use `--body` for a reason, and a stronger model if messages are too generic        |

Edit coauthors in existing history, without AI:

```bash
git-wrangler rewrite-coauthors add --coauthor "Jane Doe <jane@example.com>"
git-wrangler rewrite-coauthors replace --email old@example.com --coauthor "Jane Doe <jane@example.com>"
git-wrangler rewrite-coauthors remove --email former@example.com
git-wrangler rewrite-coauthors remove --trailer Claude-Session
```

## Safety

| Topic            | What happens                                                                                        |
| ---------------- | --------------------------------------------------------------------------------------------------- |
| Confirmation     | Destructive commands ask first; without a terminal they fail unless you pass `--yes` or `--dry-run` |
| Secrets          | Sensitive files and common secret patterns are redacted before anything goes to the AI              |
| Commits          | Files are staged only after valid AI messages are available                                         |
| Preview          | `--dry-run` shows what would change and changes nothing                                             |
| Force push       | `push --force` never deletes remote commits you have not seen; `--force-unsafe` does                |
| Failures         | One failing repository does not stop the others; the run still exits with an error                  |
| Undo             | `rollback-rewrites` undoes all history rewrites and keeps commits made in between                   |
| `remove-secrets` | Cannot be rolled back and clears the rollback data of earlier rewrites                              |

## Development

Install a local build and run the checks:

```bash
scripts/install-dev
scripts/test
scripts/check
```

Put `~/.local/bin` before Homebrew on your `PATH`. Architecture and conventions are in
[AGENTS.md](AGENTS.md).

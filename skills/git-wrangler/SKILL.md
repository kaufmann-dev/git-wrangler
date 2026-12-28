---
name: git-wrangler
license: MIT
description: Work on many local Git repositories at once with the git-wrangler CLI. Use when the user asks to check, pull, commit, or push several repositories, to find or rewrite commit messages that do not follow conventions, or to remove or change coauthors, authors, or dates in Git history, in one repository or all of them.
---

# Git Wrangler

Run this first, then follow the guide it prints. It matches the installed version:

```bash
git-wrangler help agents
```

If the command does not exist or does not know the topic `agents`, Git Wrangler is missing or too old. Tell the user to install or update it from https://github.com/kaufmann-dev/git-wrangler and stop. Do not replace it with your own scripts, because it protects history rewrites with a backup and checks.

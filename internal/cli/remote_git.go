package cli

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/kaufmann-dev/git-wrangler/internal/git"
)

// Git writes its messages for somebody who works in one repository by hand. Its
// advice can be wrong here: after a history rewrite, "use git pull" would merge
// the old commits back. explainRemoteFailure therefore says in one line what
// happened and which step helps. Messages it does not know are shown as they are.
// CaptureRemote makes Git speak English, so its messages can be compared.

type remoteOutcome int

const (
	remoteFailed    remoteOutcome = iota
	remoteSkipped                 // nothing went wrong, but somebody may want to act
	remoteUnchanged               // nothing to do
	remoteMissing                 // the repository has no origin
)

type remoteFailure struct {
	outcome remoteOutcome
	problem string
	output  string
}

const (
	gitNoTracking = "There is no tracking information for the current branch"
	detachedHead  = "no branch is checked out (detached HEAD)"
)

var (
	missingUpstreamRe = regexp.MustCompile(`merge with the ref 'refs/heads/([^']+)'`)
	unknownRemoteRe   = regexp.MustCompile(`repository '[^']+' (not found|does not exist)|'[^']+' does not appear to be a git repository|Repository not found`)
)

func explainRemoteFailure(a *app, r repo, operation, output string, err error) remoteFailure {
	if message, ok := remoteTimeoutMessage(err); ok {
		return remoteFailure{problem: message, output: essentialRemoteOutput(output)}
	}
	text := outputOrError(output, err)
	says := func(messages ...string) bool {
		return slices.ContainsFunc(messages, func(message string) bool { return strings.Contains(text, message) })
	}
	failed := func(format string, args ...any) remoteFailure {
		return remoteFailure{problem: fmt.Sprintf(format, args...)}
	}
	skipped := func(reason string) remoteFailure {
		return remoteFailure{outcome: remoteSkipped, problem: reason}
	}
	withoutOrigin := func() bool { return originURL(a, r.dir) == "" }
	detached := says("You are not currently on a branch", "The destination you provided is not a full refname")
	noBranchOnOrigin := operation == "pull" && says("no such ref was fetched", "couldn't find remote ref")
	nothingToPush := says("src refspec HEAD does not match any")

	switch {
	case says("'origin' does not appear to be a git repository"),
		(nothingToPush || detached || says(gitNoTracking)) && withoutOrigin():
		return remoteFailure{outcome: remoteMissing}
	case nothingToPush, noBranchOnOrigin && headCommit(a, r.dir) == "":
		return remoteFailure{outcome: remoteUnchanged}
	case detached:
		return skipped(detachedHead)
	case noBranchOnOrigin:
		branch := currentBranch(a, r.dir)
		if match := missingUpstreamRe.FindStringSubmatch(text); match != nil {
			branch = match[1]
		}
		return skipped(notOnOrigin(branch))
	case says("(remote ref updated since checkout)", "(stale info)", "(fetch first)"):
		return explainDivergence(a, r, operation, true)
	case says("(non-fast-forward)", "Need to specify how to reconcile divergent branches", "Not possible to fast-forward"):
		return explainDivergence(a, r, operation, false)
	case says("[remote rejected]"):
		return refusedPush(text)
	case says("CONFLICT (", "could not apply"):
		undo := "rebase"
		if a.git.VerifyRef(a.ctx, r.dir, "MERGE_HEAD") {
			undo = "merge"
		}
		conflicts, _ := a.git.Stdout(a.ctx, r.dir, nil, "diff", "--name-only", "--diff-filter=U")
		return failed("your commits and those on origin conflict in %s; resolve this, or undo the pull with git -C %s %s --abort", fileList(splitLines(conflicts), "the same files"), shellWord(r.dir), undo)
	case says("because you have unmerged files", "You have not concluded your merge", "unresolved conflict"):
		return failed("an earlier merge or rebase is not finished; finish or abort it first")
	case says("untracked working tree files would be overwritten"):
		return failed("untracked files are in the way, because origin has them too: %s; move or commit them first", fileList(tabbedLines(text), "see git status"))
	case says("would be overwritten by merge", "cannot pull with rebase"):
		changes := "uncommitted changes"
		if names := tabbedLines(text); len(names) > 0 {
			changes += " to " + fileList(names, "")
		}
		return failed("%s are in the way; commit or stash them first", changes)
	}

	address, host := remoteAddress(originURL(a, r.dir))
	switch {
	case host != "" && says("Could not resolve host", "Failed to connect to", "Connection refused", "Connection timed out", "Network is unreachable"):
		return failed("could not reach %s; check your connection", host)
	case host != "" && says("Host key verification failed") && !says("IDENTIFICATION HAS CHANGED"):
		return failed("SSH does not know %s yet; connect once with ssh to confirm its key", host)
	case host != "" && says("Permission denied (publickey"):
		return failed("could not sign in to %s; check your SSH key", host)
	case host == "github.com" && says("could not read Username", "could not read Password", "Authentication failed"):
		return failed("could not sign in to open %s; check that it exists, then run gh auth login and gh auth setup-git", address)
	case host != "" && says("could not read Username", "could not read Password", "Authentication failed"):
		return failed("could not sign in to open %s; check your Git credentials", address)
	case address != "" && unknownRemoteRe.MatchString(text):
		return failed("origin was not found at %s; check the address and your access", address)
	}
	return remoteFailure{problem: "git " + operation + " failed", output: essentialRemoteOutput(text)}
}

// explainDivergence tells apart why a branch and origin do not fit together.
// unknownCommits says that Git found commits on origin that are not fetched yet
// or that this branch never contained.
func explainDivergence(a *app, r repo, operation string, unknownCommits bool) remoteFailure {
	target := " --repo " + shellWord(r.dir)
	origin := inspectOrigin(a, r.dir)
	unknownCommits = unknownCommits || origin.neverHere > 0

	switch {
	case origin.rewritten() && unknownCommits:
		return remoteFailure{
			problem: "origin has commits that this branch never contained; a force push would delete them",
			output: "To keep them, run git-wrangler rollback-rewrites" + target + ", then git-wrangler pull" + target + ", and rewrite again.\n" +
				"To delete them, run git-wrangler push --force-unsafe" + target + ".",
		}
	case origin.rewritten() && operation == "pull":
		return remoteFailure{problem: "this branch was rewritten after its last push, and a pull would bring the old commits back; run git-wrangler push --force" + target + " to replace them on origin, or git-wrangler reset" + target + " to return to them"}
	case origin.rewritten():
		return remoteFailure{problem: "this branch was rewritten after its last push; run git-wrangler push --force" + target + " to replace the version on origin"}
	case operation == "pull":
		return remoteFailure{problem: "you and origin both have new commits; run git-wrangler pull --rebase" + target}
	}
	if _, err := a.git.Capture(a.ctx, r.dir, nil, "merge-base", "--is-ancestor", "HEAD", origin.tip); err == nil {
		return remoteFailure{outcome: remoteSkipped, problem: "nothing to push, but origin has new commits; run git-wrangler pull" + target}
	}
	return remoteFailure{problem: "origin has new commits; run git-wrangler pull --rebase" + target + " first"}
}

// originState describes the last fetched state of the current branch on origin.
type originState struct {
	branch    string
	tip       string
	onlyThere int // commits that the branch does not contain
	neverHere int // those among them that the branch never contained
}

// rewritten reports whether only origin still has commits that the branch once had.
func (state originState) rewritten() bool {
	return state.neverHere < state.onlyThere
}

func inspectOrigin(a *app, dir string) originState {
	const maxStates = 500 // keeps the argument list below every system's limit
	state := originState{branch: currentBranch(a, dir)}
	tip, err := a.git.Stdout(a.ctx, dir, nil, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+state.branch)
	if err != nil {
		return state
	}
	state.tip = strings.TrimSpace(tip)
	missing := "HEAD.." + state.tip
	state.onlyThere = rangeCommitCount(a, dir, missing)
	state.neverHere = state.onlyThere
	ref := "refs/heads/" + state.branch
	reflog, err := a.git.Stdout(a.ctx, dir, nil, "reflog", "show", fmt.Sprintf("--max-count=%d", maxStates), "--format=%H", ref)
	if err != nil || state.onlyThere == 0 {
		return state
	}
	earlier := splitLines(reflog)
	// Git deletes old log entries. The oldest one left still knows the state
	// before it, which is the only trace of the time before a rewrite.
	if oldest, err := a.git.Stdout(a.ctx, dir, nil, "rev-parse", "--verify", "--quiet", fmt.Sprintf("%s@{%d}", ref, len(earlier))); err == nil {
		earlier = append(earlier, strings.TrimSpace(oldest))
	}
	args := append([]string{"rev-list", "--count", "--ignore-missing", missing, "--not"}, earlier...)
	if out, err := a.git.Stdout(a.ctx, dir, nil, args...); err == nil {
		if count, err := strconv.Atoi(strings.TrimSpace(out)); err == nil {
			state.neverHere = count
		}
	}
	return state
}

// refusedPush shows what the server says about a push it does not accept.
func refusedPush(text string) remoteFailure {
	reasons := []string{}
	for _, line := range splitLines(text) {
		if message, ok := strings.CutPrefix(line, "remote:"); ok && strings.TrimSpace(message) != "" {
			reasons = append(reasons, strings.TrimPrefix(strings.TrimSpace(message), "error: "))
		}
	}
	if len(reasons) == 0 {
		if _, reason, ok := strings.Cut(text, "[remote rejected] ("); ok {
			reason, _, _ = strings.Cut(reason, ")\n")
			reasons = append(reasons, reason)
		}
	}
	return remoteFailure{problem: "origin refused the push", output: strings.Join(reasons, "\n")}
}

func notOnOrigin(branch string) string {
	return "branch '" + branch + "' is not on origin"
}

func reportRemoteGitFailure(a *app, r repo, operation, output string, err error) {
	reportRemoteFailure(a, r, explainRemoteFailure(a, r, operation, output, err))
}

func reportRemoteFailure(a *app, r repo, failure remoteFailure) {
	switch failure.outcome {
	case remoteMissing:
		a.report.noRemote++
	case remoteUnchanged:
		reportUnchanged(a, 1)
	case remoteSkipped:
		reportSkipped(a, r, failure.problem)
	default:
		reportFailed(a, r, failure.problem, failure.output)
	}
}

func remoteTimeoutMessage(err error) (string, bool) {
	var timeout git.RemoteTimeoutError
	if errors.As(err, &timeout) {
		return timeout.Error(), true
	}
	return "", false
}

// essentialRemoteOutput drops progress and the machine-readable parts of
// git push --porcelain. It never drops everything.
func essentialRemoteOutput(output string) string {
	output = plainGitOutput(output)
	lines := []string{}
	for _, line := range splitLines(output) {
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == "", trimmed == "Done",
			strings.HasPrefix(trimmed, "error: failed to push some refs to "),
			strings.HasPrefix(trimmed, "From "), strings.HasPrefix(trimmed, "To "), strings.HasPrefix(trimmed, "Updating "),
			strings.Contains(trimmed, " -> ") && !strings.Contains(trimmed, "rejected]"):
			continue
		}
		lines = append(lines, strings.TrimRight(strings.ReplaceAll(line, "\t", " "), " "))
	}
	if len(lines) == 0 {
		return strings.TrimSpace(output)
	}
	return strings.Join(lines, "\n")
}

// remoteAddress splits a remote URL into a printable address without credentials
// and its host. A path has no host.
func remoteAddress(remote string) (string, string) {
	if parsed, err := url.Parse(remote); err == nil && parsed.Host != "" {
		parsed.User = nil
		return parsed.String(), parsed.Hostname()
	}
	if host, _, ok := strings.Cut(remote, ":"); ok && !strings.ContainsAny(host, `/\`) && len(host) > 1 {
		if _, name, ok := strings.Cut(host, "@"); ok {
			host = name
		}
		return remote, host
	}
	return remote, ""
}

func currentBranch(a *app, dir string) string {
	out, err := a.git.Stdout(a.ctx, dir, nil, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// tabbedLines returns the file names that Git lists indented by a tab.
func tabbedLines(text string) []string {
	names := []string{}
	for _, line := range splitLines(text) {
		if name, ok := strings.CutPrefix(line, "\t"); ok {
			names = append(names, name)
		}
	}
	return names
}

// fileList names up to three files, or uses unnamed if Git did not name any.
func fileList(names []string, unnamed string) string {
	const shown = 3
	if len(names) == 0 {
		return unnamed
	}
	if len(names) > shown {
		return fmt.Sprintf("%s, and %d more", strings.Join(names[:shown], ", "), len(names)-shown)
	}
	return strings.Join(names, ", ")
}

var plainShellWordRe = regexp.MustCompile(`^[\w@%+=:,./-]+$`)

// shellWord quotes a path for a command that the user can copy.
func shellWord(word string) string {
	if plainShellWordRe.MatchString(word) {
		return word
	}
	return "'" + strings.ReplaceAll(word, "'", `'\''`) + "'"
}

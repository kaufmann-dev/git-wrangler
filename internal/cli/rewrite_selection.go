package cli

import (
	"fmt"
	"strings"

	"github.com/kaufmann-dev/git-wrangler/internal/trailers"
)

// rewriteSelection limits a history rewrite to commits with matching current
// author dates and author emails.
type rewriteSelection struct {
	afterDate  string
	beforeDate string
	hasAfter   bool
	after      int64
	hasBefore  bool
	before     int64
	authors    []string
}

type rewriteSelectionScan struct {
	repo     repo
	err      error
	errLabel string
	branches []dateBranchRef
	commits  []rewriteDateCommit
	selected []int
}

func parseRewriteSelection(afterDate, beforeDate string, authors []string) (rewriteSelection, error) {
	selection := rewriteSelection{afterDate: afterDate, beforeDate: beforeDate, authors: authors}
	if selection.afterDate != "" {
		if !validDate(selection.afterDate) {
			return rewriteSelection{}, fmt.Errorf("--rewrite-after must be in YYYY-MM-DD format.")
		}
		selection.hasAfter = true
		selection.after = parseDateStart(selection.afterDate)
	}
	if selection.beforeDate != "" {
		if !validDate(selection.beforeDate) {
			return rewriteSelection{}, fmt.Errorf("--rewrite-before must be in YYYY-MM-DD format.")
		}
		selection.hasBefore = true
		selection.before = parseDateStart(selection.beforeDate)
	}
	if selection.hasAfter && selection.hasBefore && selection.after >= selection.before {
		return rewriteSelection{}, fmt.Errorf("--rewrite-after must be before --rewrite-before.")
	}
	if err := validateAuthorEmails(authors); err != nil {
		return rewriteSelection{}, err
	}
	return selection, nil
}

func validateAuthorEmails(authors []string) error {
	for _, author := range authors {
		if err := trailers.ValidateEmail(author); err != nil {
			return fmt.Errorf("--author must be an email address, not %q.", author)
		}
	}
	return nil
}

// matchesAuthor reports whether email is one of authors, ignoring case. An empty
// list matches everyone.
func matchesAuthor(authors []string, email string) bool {
	for _, author := range authors {
		if strings.EqualFold(author, email) {
			return true
		}
	}
	return len(authors) == 0
}

func (selection rewriteSelection) enabled() bool {
	return selection.hasAfter || selection.hasBefore || len(selection.authors) > 0
}

func (selection rewriteSelection) selects(authorEpoch int64, authorEmail string) bool {
	if selection.hasAfter && authorEpoch < selection.after {
		return false
	}
	if selection.hasBefore && authorEpoch >= selection.before {
		return false
	}
	return matchesAuthor(selection.authors, authorEmail)
}

func (selection rewriteSelection) description() string {
	parts := []string{}
	if len(selection.authors) > 0 {
		parts = append(parts, "by "+strings.Join(selection.authors, " or "))
	}
	if selection.afterDate != "" {
		parts = append(parts, "on or after "+selection.afterDate)
	}
	if selection.beforeDate != "" {
		parts = append(parts, "before "+selection.beforeDate)
	}
	if len(parts) == 0 {
		return "all local branch commits"
	}
	return strings.Join(parts, ", ")
}

func selectedCommitIndexes(commits []rewriteDateCommit, selection rewriteSelection) []int {
	selected := []int{}
	for i, commit := range commits {
		if selection.selects(commit.authorEpoch, commit.authorEmail) {
			selected = append(selected, i)
		}
	}
	return selected
}

func selectedCommitHashes(commits []rewriteDateCommit, selected []int) []string {
	hashes := make([]string, 0, len(selected))
	for _, index := range selected {
		if index >= 0 && index < len(commits) {
			hashes = append(hashes, commits[index].hash)
		}
	}
	return hashes
}

func selectedCommitHashSet(commits []rewriteDateCommit, selected []int) map[string]bool {
	hashes := map[string]bool{}
	for _, hash := range selectedCommitHashes(commits, selected) {
		hashes[hash] = true
	}
	return hashes
}

func scanRewriteSelection(a *app, r repo, selection rewriteSelection) rewriteSelectionScan {
	if !a.git.HasHead(a.ctx, r.dir) {
		return rewriteSelectionScan{repo: r}
	}
	branches, err := localBranchRefs(a, r.dir)
	if err != nil {
		return rewriteSelectionScan{repo: r, err: err, errLabel: "could not list local branches"}
	}
	if len(branches) == 0 {
		return rewriteSelectionScan{repo: r}
	}
	commits, err := collectRewriteDateCommits(a, r.dir, branchRefNames(branches))
	if err != nil {
		return rewriteSelectionScan{repo: r, err: err, errLabel: "could not read commit metadata"}
	}
	if len(commits) == 0 {
		return rewriteSelectionScan{repo: r}
	}
	selected := selectedCommitIndexes(commits, selection)
	if len(selected) > 0 {
		if err := a.git.RequireNoTrackedChanges(a.ctx, r.dir); err != nil {
			return rewriteSelectionScan{repo: r, err: err, errLabel: cannotRewrite}
		}
	}
	return rewriteSelectionScan{repo: r, branches: branches, commits: commits, selected: selected}
}

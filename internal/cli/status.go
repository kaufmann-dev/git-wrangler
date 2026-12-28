package cli

import (
	"fmt"
	gitclient "github.com/kaufmann-dev/git-wrangler/internal/git"
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

type statusOptions struct {
	target targetOptions
	json   jsonOptions
	fetch  fetchOptions
}

func statusOptionsFromCommand(cmd *cobra.Command) statusOptions {
	return statusOptions{
		target: targetOptionsFromCommand(cmd),
		json:   jsonOptionsFromCommand(cmd),
		fetch:  fetchOptionsFromCommand(cmd),
	}
}

func runStatus(a *app, cmd *cobra.Command, args []string) int {
	opts := statusOptionsFromCommand(cmd)
	if opts.json.enabled {
		return runStatusJSON(a, opts)
	}
	if !requireGit(a, "status") {
		return 1
	}
	repos, code := selectRepositories(a, opts.target.repositories)
	if len(repos) == 0 {
		return code
	}
	fetchFailures := map[string]originRefreshResult{}
	if !opts.fetch.noFetch {
		fetchFailures = refreshFailuresByDir(a, refreshOrigin(a, repos))
		if interrupted(a) {
			return 1
		}
	}

	totalClean := 0
	totalDirty := 0
	totalBehind := 0
	totalNoRemote := 0
	totalFailed := 0
	status := 0
	var failedRows, attentionRows, cleanRows [][]string

	type statusResult struct {
		repo    repo
		row     statusTableRow
		problem string
		err     error
	}
	results := parallelReposProgress(a.ctx, repos, newProgress(a, "Checking status", len(repos)), func(r repo) statusResult {
		if failure, ok := fetchFailures[r.dir]; ok {
			return statusResult{repo: r, err: fmt.Errorf("%s", fetchFailureMessage(a, failure))}
		}
		row, err := statusRow(a, r)
		return statusResult{repo: r, row: row, problem: "could not inspect status", err: err}
	})
	if interrupted(a) {
		return 1
	}
	for _, result := range results {
		if result.err != nil {
			renderErrorBlock(a, joinNonEmpty(": ", result.repo.display, result.problem), result.err.Error())
			failedRows = append(failedRows, []string{result.repo.display, a.ui.Red + "ERROR" + a.ui.Reset, "failed"})
			status = 1
			totalFailed++
			continue
		}
		row := result.row
		cells := []string{row.name, row.state, row.tracking}
		if row.upToDate {
			cleanRows = append(cleanRows, cells)
		} else {
			attentionRows = append(attentionRows, cells)
		}
		if row.dirty == 0 {
			totalClean++
		}
		totalDirty += row.dirty
		totalBehind += row.behind
		totalNoRemote += row.noRemote
	}

	renderTable(a, []tableColumn{{header: "Repository", max: 30}, {header: "State"}, {header: "Tracking"}}, slices.Concat(failedRows, attentionRows, cleanRows))
	fmt.Fprintln(a.stdout)
	renderSummary(a,
		summaryCount{label: "clean", value: totalClean, color: a.ui.Green},
		summaryCount{label: "dirty", value: totalDirty, color: a.ui.Yellow},
		summaryCount{label: "behind", value: totalBehind, color: a.ui.Red},
		summaryCount{label: "no remote", value: totalNoRemote, color: a.ui.Muted},
		summaryCount{label: "failed", value: totalFailed, color: a.ui.Red},
	)
	return status
}

func runStatusJSON(a *app, opts statusOptions) int {
	if _, err := a.runner.LookPath("git"); err != nil {
		return failJSON(a, codeMissingDependency, "'git' is required for status. Install it and make sure it is on PATH.", map[string]int{"repositories": 0, "failed": 1})
	}
	repos, err := opts.target.repositories(a)
	if err != nil {
		return failJSON(a, codeOf(err), err.Error(), map[string]int{"repositories": 0, "failed": 1})
	}
	fetchFailures := map[string]originRefreshResult{}
	if !opts.fetch.noFetch {
		fetchFailures = refreshFailuresByDir(a, refreshOrigin(a, repos))
		if a.ctx.Err() != nil {
			return failJSON(a, codeCancelled, "operation cancelled", map[string]int{"repositories": len(repos), "failed": len(repos)})
		}
	}
	type statusJSONRepo struct {
		Name       string               `json:"name"`
		Path       string               `json:"path"`
		State      string               `json:"state"`
		Tracking   string               `json:"tracking"`
		Ahead      *int                 `json:"ahead"`
		Behind     *int                 `json:"behind"`
		Comparison gitclient.Comparison `json:"comparison"`
		Error      *jsonError           `json:"error,omitempty"`
	}
	rows := []statusJSONRepo{}
	summary := map[string]int{"repositories": len(repos), "clean": 0, "dirty": 0, "behind": 0, "noRemote": 0, "failed": 0}
	for _, r := range repos {
		row := statusJSONRepo{Name: r.display, Path: r.dir, State: "error", Tracking: "failed"}
		if failure, ok := fetchFailures[r.dir]; ok {
			row.Error = &jsonError{Message: fetchFailureMessage(a, failure)}
			summary["failed"]++
			rows = append(rows, row)
			continue
		}
		detail, err := statusDetails(a, r)
		row.Comparison = detail.comparison
		row.Ahead = detail.comparison.Ahead
		row.Behind = detail.comparison.Behind
		if err != nil {
			row.Error = &jsonError{Message: err.Error()}
			summary["failed"]++
			rows = append(rows, row)
			continue
		}
		row.State = "clean"
		row.Tracking = "up to date"
		if detail.dirty {
			row.State = "dirty"
			summary["dirty"]++
		} else {
			summary["clean"]++
		}
		switch {
		case !detail.hasUpstream:
			row.Tracking = originComparisonLabel(detail.comparison)
			if detail.noRemote {
				summary["noRemote"]++
			}
		case detail.ahead > 0 && detail.behind > 0:
			row.Tracking = "ahead and behind"
			summary["behind"]++
		case detail.ahead > 0:
			row.Tracking = "ahead"
		case detail.behind > 0:
			row.Tracking = "behind"
			summary["behind"]++
		}
		rows = append(rows, row)
	}
	code := 0
	if summary["failed"] > 0 {
		code = 1
	}
	_ = writeJSON(a, map[string]any{
		"ok":           code == 0,
		"summary":      summary,
		"repositories": rows,
	})
	return code
}

type statusTableRow struct {
	name     string
	state    string
	tracking string
	dirty    int
	behind   int
	noRemote int
	upToDate bool
}

type statusDetail struct {
	comparison  gitclient.Comparison
	dirty       bool
	hasUpstream bool
	noRemote    bool
	ahead       int
	behind      int
}

func statusDetails(a *app, r repo) (statusDetail, error) {
	out, err := a.git.StatusPorcelainBranch(a.ctx, r.dir)
	if err != nil {
		return statusDetail{}, err
	}
	detail := statusDetail{}
	for _, line := range splitLines(out) {
		if line != "" && !strings.HasPrefix(line, "#") {
			detail.dirty = true
		}
	}
	comparison, err := a.git.CompareOrigin(a.ctx, r.dir)
	if err != nil {
		return detail, err
	}
	detail.comparison = comparison
	detail.hasUpstream = comparison.State == "compared"
	switch comparison.State {
	case "no remote":
		detail.noRemote = true
	case "unborn", "detached":
		detail.noRemote = originURL(a, r.dir) == ""
	}
	if comparison.Ahead != nil {
		detail.ahead = *comparison.Ahead
	}
	if comparison.Behind != nil {
		detail.behind = *comparison.Behind
	}

	return detail, nil
}

func statusRow(a *app, r repo) (statusTableRow, error) {
	detail, err := statusDetails(a, r)
	if err != nil {
		return statusTableRow{}, err
	}

	name := r.display
	if len(name) > 30 {
		name = truncate(name, 30)
	}
	state := a.ui.Green + "clean" + a.ui.Reset
	dirty := 0
	if detail.dirty {
		state = a.ui.Yellow + "dirty" + a.ui.Reset
		dirty = 1
	}

	tracking := "up to date"
	behind := 0
	noRemote := 0
	if !detail.hasUpstream {
		tracking = originComparisonLabel(detail.comparison)
		if detail.noRemote {
			noRemote = 1
			if detail.comparison.State != "no remote" {
				tracking += ", no remote"
			}
		}
		tracking = a.ui.Muted + tracking + a.ui.Reset
	} else if detail.ahead > 0 && detail.behind > 0 {
		tracking = fmt.Sprintf("%sahead %d%s, %sbehind %d%s", a.ui.Cyan, detail.ahead, a.ui.Reset, a.ui.Red, detail.behind, a.ui.Reset)
		behind = 1
	} else if detail.ahead > 0 {
		tracking = fmt.Sprintf("%sahead %d%s", a.ui.Cyan, detail.ahead, a.ui.Reset)
	} else if detail.behind > 0 {
		tracking = fmt.Sprintf("%sbehind %d%s", a.ui.Red, detail.behind, a.ui.Reset)
		behind = 1
	}

	if detail.hasUpstream {
		tracking += " (" + reviewPath(detail.comparison.Target) + ")"
	}
	return statusTableRow{name: name, state: state, tracking: tracking, dirty: dirty, behind: behind, noRemote: noRemote, upToDate: dirty == 0 && detail.hasUpstream && detail.ahead == 0 && detail.behind == 0}, nil
}

func originComparisonLabel(c gitclient.Comparison) string {
	switch c.State {
	case "detached":
		return "detached HEAD; comparison unavailable"
	case "unpublished":
		return "new branch on origin"
	case "unborn":
		return "no commits"
	default:
		return c.State
	}
}

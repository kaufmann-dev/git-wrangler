package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/kaufmann-dev/git-wrangler/internal/conventional"
	"github.com/kaufmann-dev/git-wrangler/internal/ui"
	"github.com/spf13/cobra"
)

type logOptions struct {
	target    targetOptions
	limit     int
	since     string
	until     string
	sinceUnix int64
	untilUnix int64
	hasSince  bool
	hasUntil  bool
	types     map[string]struct{}
	scopes    map[string]struct{}
	summary   bool
}

type logEntry struct {
	repo       repo
	hash       string
	date       time.Time
	rawSubject string
	parsed     conventional.Commit
}

type logResult struct {
	repo            repo
	entries         []logEntry
	defaultFallback bool
	err             error
}

func runLog(a *app, cmd *cobra.Command, args []string) int {
	opts, ok := logOptionsFromCommand(a, cmd)
	if !ok {
		return 1
	}
	if !requireGit(a, "log") {
		return 1
	}
	repos, err := opts.target.repositories()
	if err != nil {
		a.error(err.Error())
		return 1
	}
	if len(repos) == 0 {
		return noRepos(a)
	}
	return runLogForRepos(a, repos, opts)
}

func runLogForRepos(a *app, repos []repo, opts logOptions) int {
	results := parallelReposProgress(a.ctx, repos, newProgress(a, "Scanning log", len(repos)), func(r repo) logResult {
		return collectLog(a, r, opts)
	})
	if interrupted(a) {
		return 1
	}

	entries := []logEntry{}
	failed := 0
	for _, result := range results {
		if result.defaultFallback {
			renderWarning(a, fmt.Sprintf("%s: origin/HEAD unavailable; using current HEAD", result.repo.display))
		}
		if result.err != nil {
			renderErrorBlock(a, fmt.Sprintf("%s: could not scan log", result.repo.display), result.err.Error())
			failed++
			continue
		}
		entries = append(entries, result.entries...)
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if !entries[i].date.Equal(entries[j].date) {
			return entries[i].date.After(entries[j].date)
		}
		if entries[i].repo.display != entries[j].repo.display {
			return entries[i].repo.display < entries[j].repo.display
		}
		return entries[i].hash < entries[j].hash
	})
	if opts.limit > 0 && len(entries) > opts.limit {
		entries = entries[:opts.limit]
	}

	if opts.summary {
		renderLogSummary(a, entries, len(repos), failed)
	}
	if len(entries) == 0 {
		fmt.Fprintln(a.stdout, "No commits found.")
	} else {
		renderLogTable(a, entries, len(repos) > 1)
	}
	if failed > 0 {
		return 1
	}
	return 0
}

func logOptionsFromCommand(a *app, cmd *cobra.Command) (logOptions, bool) {
	limit := intFlagValue(cmd, "limit")
	if err := validateNonNegativeIntFlag("limit", limit); err != nil {
		a.plainErrorf("%s", err.Error())
		return logOptions{}, false
	}
	opts := logOptions{
		target: targetOptionsFromCommand(cmd),
		limit:  limit,
		since:  stringFlagValue(cmd, "since"),
		until:  stringFlagValue(cmd, "until"),
	}
	if err := validateDateFlag("since", opts.since); err != nil {
		a.plainErrorf("%s", err.Error())
		return logOptions{}, false
	}
	if err := validateDateFlag("until", opts.until); err != nil {
		a.plainErrorf("%s", err.Error())
		return logOptions{}, false
	}
	if opts.since != "" {
		opts.hasSince = true
		opts.sinceUnix = parseDateStart(opts.since)
	}
	if opts.until != "" {
		opts.hasUntil = true
		opts.untilUnix = parseDateEnd(opts.until)
	}
	if opts.hasSince && opts.hasUntil && opts.sinceUnix > opts.untilUnix {
		a.plainErrorf("--since must be on or before --until.")
		return logOptions{}, false
	}
	opts.types = map[string]struct{}{}
	for _, typ := range stringArrayFlagValues(cmd, "type") {
		if typ != "other" && !conventional.IsAllowedType(typ) {
			a.plainErrorf("--type must be a standard Conventional Commit type or other.")
			return logOptions{}, false
		}
		opts.types[typ] = struct{}{}
	}
	opts.scopes = map[string]struct{}{}
	for _, scope := range stringArrayFlagValues(cmd, "scope") {
		opts.scopes[scope] = struct{}{}
	}
	opts.summary = boolFlagValue(cmd, "summary")
	return opts, true
}

func collectLog(a *app, r repo, opts logOptions) logResult {
	result := logResult{repo: r}
	ref, fallback := defaultHistoryRef(a, r)
	result.defaultFallback = fallback
	logArgs := []string{"log", "-z", "--format=%H%x00%aI%x00%s", ref}
	result.err = a.git.StreamStdout(a.ctx, r.dir, nil, func(output io.Reader) error {
		entries, err := parseLogOutput(output, r, opts)
		result.entries = entries
		return err
	}, logArgs...)
	if result.err != nil && isUnbornRepository(a, r.dir) {
		result.err = nil
		result.defaultFallback = false
	}
	if result.err != nil {
		result.entries = nil
	}
	return result
}

// defaultHistoryRef resolves the default branch through origin/HEAD and reports
// whether it fell back to HEAD because origin/HEAD is missing or stale.
func defaultHistoryRef(a *app, r repo) (string, bool) {
	originHead, err := a.git.Stdout(a.ctx, r.dir, nil, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD")
	branch, ok := strings.CutPrefix(strings.TrimSpace(originHead), "origin/")
	if err == nil && ok {
		if ref := existingBranchRef(a, r.dir, branch); ref != "" {
			return ref, false
		}
	}
	return "HEAD", true
}

func existingBranchRef(a *app, dir, branch string) string {
	for _, ref := range []string{"refs/heads/" + branch, "refs/remotes/origin/" + branch} {
		if a.git.VerifyRef(a.ctx, dir, ref) {
			return ref
		}
	}
	return ""
}

func isUnbornRepository(a *app, dir string) bool {
	_, err := a.git.Stdout(a.ctx, dir, nil, "symbolic-ref", "--quiet", "HEAD")
	return err == nil && !a.git.HasHead(a.ctx, dir)
}

func parseLogOutput(output io.Reader, r repo, opts logOptions) ([]logEntry, error) {
	reader := bufio.NewReader(output)
	entries := []logEntry{}
	for {
		hash, err := readNULField(reader)
		if errors.Is(err, io.EOF) && hash == "" {
			return entries, nil
		}
		if err != nil {
			return nil, err
		}
		dateText, err := readNULField(reader)
		if err != nil {
			return nil, err
		}
		subject, err := readNULField(reader)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		date, parseErr := time.Parse(time.RFC3339, dateText)
		if parseErr != nil {
			return nil, fmt.Errorf("invalid author date for %s: %w", hash, parseErr)
		}
		parsed := conventional.Parse(subject)
		entry := logEntry{repo: r, hash: hash, date: date, rawSubject: subject, parsed: parsed}
		if logEntryMatches(entry, opts) {
			entries = append(entries, entry)
		}
		if errors.Is(err, io.EOF) {
			return entries, nil
		}
	}
}

func logEntryMatches(entry logEntry, opts logOptions) bool {
	epoch := entry.date.Unix()
	if opts.hasSince && epoch < opts.sinceUnix {
		return false
	}
	if opts.hasUntil && epoch > opts.untilUnix {
		return false
	}
	if len(opts.types) > 0 {
		if _, ok := opts.types[entry.parsed.Type]; !ok {
			return false
		}
	}
	if len(opts.scopes) > 0 {
		if !entry.parsed.Conventional {
			return false
		}
		if _, ok := opts.scopes[entry.parsed.Scope]; !ok {
			return false
		}
	}
	return true
}

type namedCount struct {
	name  string
	count int
}

func renderLogSummary(a *app, entries []logEntry, repos, failed int) {
	typeCounts := map[string]int{}
	scopeCounts := map[string]int{}
	breaking := 0
	for _, entry := range entries {
		typeCounts[entry.parsed.Type]++
		if entry.parsed.Scope != "" {
			scopeCounts[entry.parsed.Scope]++
		}
		if entry.parsed.Breaking {
			breaking++
		}
	}
	breakingColor := a.ui.Muted
	if breaking > 0 {
		breakingColor = a.ui.Red
	}
	separator := ", "
	if ui.UnicodeEnabled(a.stdout) {
		separator = " · "
	}
	parts := []string{
		fmt.Sprintf("%s%d%s %s", a.ui.Green, len(entries), a.ui.Reset, plural(len(entries), "commit", "commits")),
		fmt.Sprintf("%s%d%s %s", a.ui.Cyan, repos, a.ui.Reset, plural(repos, "repository", "repositories")),
		fmt.Sprintf("%s%d%s failed", a.ui.Red, failed, a.ui.Reset),
		fmt.Sprintf("%s%d%s breaking", breakingColor, breaking, a.ui.Reset),
	}
	fmt.Fprintf(a.stdout, "Summary: %s\n", strings.Join(parts, separator))
	if types := orderedNamedCounts(typeCounts, 0); len(types) > 0 {
		fmt.Fprintln(a.stdout)
		renderCountBars(a, "Types", types, func(name string) string { return logTypeColor(a, name) })
	}
	if scopes := orderedNamedCounts(scopeCounts, 5); len(scopes) > 0 {
		fmt.Fprintln(a.stdout)
		renderCountBars(a, "Top scopes", scopes, func(string) string { return "" })
	}
	fmt.Fprintln(a.stdout)
}

func plural(count int, singular, pluralForm string) string {
	if count == 1 {
		return singular
	}
	return pluralForm
}

func orderedNamedCounts(counts map[string]int, limit int) []namedCount {
	rows := []namedCount{}
	for name, count := range counts {
		if count == 0 {
			continue
		}
		rows = append(rows, namedCount{name: name, count: count})
	}
	sort.Slice(rows, func(i, j int) bool {
		if (rows[i].name == "other") != (rows[j].name == "other") {
			return rows[j].name == "other"
		}
		if rows[i].count != rows[j].count {
			return rows[i].count > rows[j].count
		}
		return rows[i].name < rows[j].name
	})
	if limit > 0 && len(rows) > limit {
		rows = rows[:limit]
	}
	return rows
}

func renderCountBars(a *app, title string, rows []namedCount, colorFor func(string) string) {
	const maxBarWidth = 30
	barChar := "#"
	if ui.UnicodeEnabled(a.stdout) {
		barChar = "█"
	}
	labelWidth := 0
	countWidth := 0
	maxCount := 0
	for _, row := range rows {
		if len(row.name) > labelWidth {
			labelWidth = len(row.name)
		}
		if width := len(fmt.Sprintf("%d", row.count)); width > countWidth {
			countWidth = width
		}
		if row.count > maxCount {
			maxCount = row.count
		}
	}
	fmt.Fprintf(a.stdout, "%s%s%s\n", a.ui.Bold, title, a.ui.Reset)
	for _, row := range rows {
		barWidth := row.count * maxBarWidth / maxCount
		if barWidth < 1 {
			barWidth = 1
		}
		color := colorFor(row.name)
		fmt.Fprintf(a.stdout, "  %s%-*s%s  %s%*d%s  %s%s%s\n",
			color, labelWidth, row.name, a.ui.Reset,
			a.ui.Bold, countWidth, row.count, a.ui.Reset,
			color, strings.Repeat(barChar, barWidth), a.ui.Reset)
	}
}

func renderLogTable(a *app, entries []logEntry, multiRepo bool) {
	columns := []tableColumn{
		{header: "Date"},
		{header: "Hash"},
		{header: "Type"},
		{header: "Scope"},
		{header: "Subject", max: 80},
	}
	if multiRepo {
		columns = []tableColumn{
			{header: "Date"},
			{header: "Repository"},
			{header: "Hash"},
			{header: "Type"},
			{header: "Scope"},
			{header: "Subject", max: 80},
		}
	}
	rows := make([][]string, 0, len(entries))
	for _, entry := range entries {
		row := []string{
			entry.date.In(time.Local).Format("2006-01-02"),
			prefix(entry.hash),
			logTypeCell(a, entry.parsed),
			logScopeCell(entry.parsed),
			logSubjectCell(entry),
		}
		if multiRepo {
			row = []string{
				entry.date.In(time.Local).Format("2006-01-02"),
				entry.repo.display,
				prefix(entry.hash),
				logTypeCell(a, entry.parsed),
				logScopeCell(entry.parsed),
				logSubjectCell(entry),
			}
		}
		rows = append(rows, row)
	}
	renderTable(a, columns, rows)
}

func logTypeCell(a *app, commit conventional.Commit) string {
	label := commit.Type
	if commit.Breaking {
		label += "!"
	}
	return logTypeColor(a, commit.Type) + label + a.ui.Reset
}

var logTypePalettes = map[string][2]string{
	"feat":     {logRGB(63, 185, 80), logRGB(26, 127, 55)},
	"perf":     {logRGB(126, 231, 135), logRGB(17, 99, 41)},
	"fix":      {logRGB(248, 81, 73), logRGB(207, 34, 46)},
	"revert":   {logRGB(255, 148, 146), logRGB(130, 7, 30)},
	"docs":     {logRGB(88, 166, 255), logRGB(9, 105, 218)},
	"test":     {logRGB(210, 168, 255), logRGB(130, 80, 223)},
	"build":    {logRGB(227, 179, 65), logRGB(154, 103, 0)},
	"ci":       {logRGB(57, 197, 207), logRGB(27, 124, 131)},
	"style":    {logRGB(219, 97, 162), logRGB(191, 57, 137)},
	"refactor": {logRGB(240, 136, 62), logRGB(188, 76, 0)},
	"chore":    {logRGB(184, 187, 38), logRGB(92, 110, 0)},
}

func logTypeColor(a *app, typ string) string {
	if a.ui.Reset == "" {
		return ""
	}
	palette, ok := logTypePalettes[typ]
	if !ok {
		return ""
	}
	if darkBackground(a.stdout) {
		return palette[0]
	}
	return palette[1]
}

func logRGB(r, g, b int) string {
	return fmt.Sprintf("\033[38;2;%d;%d;%dm", r, g, b)
}

func logScopeCell(commit conventional.Commit) string {
	if commit.Scope == "" {
		return "-"
	}
	return commit.Scope
}

func logSubjectCell(entry logEntry) string {
	if entry.parsed.Conventional {
		return entry.parsed.Subject
	}
	return firstLine(entry.rawSubject)
}

package cli

import (
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/kaufmann-dev/git-wrangler/internal/ui"
)

type summaryCount struct {
	label    string
	value    int
	color    string
	hideZero bool
}

func changedCount(a *app, label string, value int) summaryCount {
	return summaryCount{label: label, value: value, color: a.ui.Green}
}

type keyValueRow struct {
	key   string
	value string
}

type tableColumn struct {
	header string
	max    int
}

// repositoryColumnWidth leaves room for the parent folders of equal names.
const repositoryColumnWidth = 50

// darkBackground is a variable so tests can choose the palette.
var darkBackground = ui.DarkBackground

type statusState string

const (
	statusOK    statusState = "OK"
	statusWarn  statusState = "WARN"
	statusError statusState = "ERROR"
	statusSkip  statusState = "SKIP"
	statusInfo  statusState = "INFO"
)

func renderSummary(a *app, counts ...summaryCount) {
	parts := make([]string, 0, len(counts))
	for _, count := range counts {
		if count.value == 0 && count.hideZero {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s%d%s %s", countColor(a, count.value, count.color), count.value, a.ui.Reset, count.label))
	}
	fmt.Fprintf(a.stdout, "Summary: %s\n", strings.Join(parts, ", "))
}

// countColor dims zeros, so that "0 failed" does not look like a failure.
func countColor(a *app, value int, color string) string {
	if value == 0 {
		return a.ui.Muted
	}
	return color
}

func countOf(count int, singular, pluralForm string) string {
	return fmt.Sprintf("%d %s", count, plural(count, singular, pluralForm))
}

func repositoryCount(count int) string {
	return countOf(count, "repository", "repositories")
}

// renderTargets names the repositories a following confirmation is about.
func renderTargets(a *app, changes []repoChange) {
	columns := []tableColumn{{header: "Repository"}}
	if len(changes) > 0 && changes[0].commits > 0 {
		columns = append(columns, tableColumn{header: "Commits"})
	}
	cells := make([][]string, 0, len(changes))
	for _, change := range changes {
		cells = append(cells, []string{change.repo.display, fmt.Sprintf("%d", change.commits)})
	}
	renderTable(a, columns, cells)
	fmt.Fprintln(a.stdout)
}

func renderStatusLine(a *app, stream io.Writer, state statusState, subject, detail string) {
	theme := a.ui
	if stream == a.stderr {
		theme = ui.New(a.stderr)
	}
	color, symbol := statusStyle(theme, state)
	label := string(state)
	if ui.UnicodeEnabled(stream) && symbol != "" && symbol != label {
		label = symbol + " " + label
	}
	message := subject
	if detail != "" {
		if message != "" {
			message += ": "
		}
		message += detail
	}
	if message == "" {
		fmt.Fprintf(stream, "%s%s%s\n", color, label, theme.Reset)
		return
	}
	fmt.Fprintf(stream, "%s%s%s %s\n", color, label, theme.Reset, message)
}

func statusStyle(theme ui.Theme, state statusState) (string, string) {
	switch state {
	case statusOK:
		return theme.Green, theme.OKSymbol
	case statusWarn:
		return theme.Yellow, theme.WarnSymbol
	case statusError:
		return theme.Red, theme.ErrSymbol
	case statusSkip:
		return theme.Yellow, theme.SkipSymbol
	default:
		return theme.Cyan, theme.InfoSymbol
	}
}

// renderErrorBlock adds a single line of details to the subject and prints more
// lines below it.
func renderErrorBlock(a *app, subject, output string) {
	output = strings.TrimRight(output, "\n")
	if !strings.Contains(output, "\n") {
		renderStatusLine(a, a.stderr, statusError, subject, strings.TrimSpace(output))
		return
	}
	renderStatusLine(a, a.stderr, statusError, subject, "")
	for _, line := range strings.Split(output, "\n") {
		fmt.Fprintf(a.stderr, "  %s\n", line)
	}
	fmt.Fprintln(a.stderr)
}

var gitLockRe = regexp.MustCompile(`Unable to create '([^']+\.lock)': File exists`)

// plainGitOutput replaces two long explanations of Git by one line and removes
// its hints, which suggest Git commands for a single repository.
func plainGitOutput(output string) string {
	if match := gitLockRe.FindStringSubmatch(output); match != nil {
		return "another Git process is working in this repository; if none is running, delete " + match[1]
	}
	if strings.Contains(output, "Please tell me who you are") {
		return "Git does not know your name and email; set them with git config --global user.name and user.email"
	}
	lines := strings.Split(output, "\n")
	kept := slices.DeleteFunc(slices.Clone(lines), func(line string) bool { return strings.HasPrefix(line, "hint:") })
	if strings.TrimSpace(strings.Join(kept, "")) == "" {
		return output
	}
	return strings.Join(kept, "\n")
}

// essentialRewriteOutput drops the progress of git-filter-repo and the Python
// traceback it prints after the real error. It never drops everything.
func essentialRewriteOutput(output string) string {
	lines := []string{}
	exception := ""
	inTraceback := false
	for _, line := range strings.FieldsFunc(output, func(r rune) bool { return r == '\n' || r == '\r' }) {
		switch {
		case strings.HasPrefix(line, "Traceback (most recent call last)"):
			inTraceback = true
		case inTraceback && !strings.HasPrefix(line, " "):
			inTraceback = false
			exception = line
		case inTraceback, strings.TrimSpace(line) == "", strings.HasPrefix(line, "Parsed "), strings.HasPrefix(line, "HEAD is now at "), strings.HasSuffix(line, "see above."):
		default:
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 && exception != "" {
		return exception
	}
	if len(lines) == 0 {
		return output
	}
	return strings.Join(lines, "\n")
}

func outputOrError(output string, err error) string {
	if strings.TrimSpace(output) != "" || err == nil {
		return output
	}
	return err.Error()
}

func renderWarning(a *app, message string) {
	renderStatusLine(a, a.stderr, statusWarn, message, "")
	a.report.warnings = append(a.report.warnings, message)
}

func renderNotice(a *app, title string, rows []keyValueRow, bodyLines []string) {
	fmt.Fprintln(a.stderr, title)
	renderKeyValuesTo(a.stderr, rows)
	for _, line := range bodyLines {
		fmt.Fprintln(a.stderr, line)
	}
}

func renderRepoHeader(a *app, name string) {
	fmt.Fprintf(a.stdout, "%sRepository:%s %s%s%s\n", a.ui.Muted, a.ui.Reset, a.ui.RepoColor, name, a.ui.Reset)
}

func renderKeyValues(a *app, rows []keyValueRow) {
	renderKeyValuesTo(a.stdout, rows)
}

func renderKeyValuesTo(w io.Writer, rows []keyValueRow) {
	width := 0
	for _, row := range rows {
		if len(row.key) > width {
			width = len(row.key)
		}
	}
	for _, row := range rows {
		fmt.Fprintf(w, "%-*s  %s\n", width, row.key, row.value)
	}
}

func renderTable(a *app, columns []tableColumn, rows [][]string) {
	widths := make([]int, len(columns))
	for i, col := range columns {
		widths[i] = visibleWidth(col.header)
	}
	for _, row := range rows {
		for i := range columns {
			if i >= len(row) {
				continue
			}
			cell := row[i]
			width := visibleWidth(cell)
			if columns[i].max > 0 && width > columns[i].max {
				width = columns[i].max
			}
			if width > widths[i] {
				widths[i] = width
			}
		}
	}
	writeTableRow(a.stdout, columns, widths, nil)
	for _, row := range rows {
		writeTableRow(a.stdout, columns, widths, row)
	}
}

func writeTableRow(w io.Writer, columns []tableColumn, widths []int, row []string) {
	for i, col := range columns {
		cell := col.header
		if row != nil && i < len(row) {
			cell = row[i]
			if col.max > 0 {
				cell = truncateToVisibleWidth(cell, col.max, "\033[0m")
			}
		}
		if i > 0 {
			fmt.Fprint(w, "  ")
		}
		fmt.Fprint(w, cell)
		padding := widths[i] - visibleWidth(cell)
		if padding > 0 {
			fmt.Fprint(w, strings.Repeat(" ", padding))
		}
	}
	fmt.Fprintln(w)
}

func finishProgressBeforeOutput(progress *progress) {
	progress.done()
}

// terminalWidth returns the column count of w when it is a terminal, or 0.
func terminalWidth(w io.Writer) int {
	file, ok := w.(*os.File)
	if !ok || !ui.IsTerminal(file) {
		return 0
	}
	width, _, err := termGetSize(int(file.Fd()))
	if err != nil || width <= 0 {
		return 0
	}
	return width
}

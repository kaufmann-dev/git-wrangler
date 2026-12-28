package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
)

type rowStatus string

const (
	rowChanged rowStatus = "changed"
	rowPlanned rowStatus = "planned"
	rowSkipped rowStatus = "skipped"
	rowFailed  rowStatus = "failed"
)

type errorCode string

const (
	codeInvalidUsage         errorCode = "invalid_usage"
	codeConfirmationRequired errorCode = "confirmation_required"
	codeMissingDependency    errorCode = "missing_dependency"
	codeMissingCredentials   errorCode = "missing_credentials"
	codeCancelled            errorCode = "cancelled"
	codeFailed               errorCode = "failed"
)

// jsonError describes a failure. Only errors that stop the whole command have a
// code.
type jsonError struct {
	Code    errorCode `json:"code,omitempty"`
	Message string    `json:"message"`
}

// repoChange is what a command does, or would do, to one repository.
type repoChange struct {
	repo     repo
	detail   string
	commits  int
	files    []string
	messages []messageChange
}

type messageChange struct {
	Commit string `json:"commit,omitempty"`
	From   string `json:"from,omitempty"`
	To     string `json:"to"`
}

type reportRow struct {
	Name     string          `json:"name"`
	Path     string          `json:"path"`
	Status   rowStatus       `json:"status"`
	Detail   string          `json:"detail,omitempty"`
	Commits  int             `json:"commits,omitempty"`
	Files    []string        `json:"files,omitempty"`
	Messages []messageChange `json:"messages,omitempty"`
	Error    *jsonError      `json:"error,omitempty"`
}

// report collects the result of a command for its summary and for --json.
// Repositories without a row had nothing to do and are only counted.
type report struct {
	rows      []reportRow
	unchanged int
	noRemote  int // repositories without origin, which cannot fetch, pull, push, or reset
	warnings  []string
	fatal     *jsonError
	dryRun    *bool
	summary   map[string]int
	extra     map[string]any
	written   bool
}

// set records the status of one repository. A second result for the same
// repository extends its row, and a failure outweighs a success.
func (rep *report) set(change repoChange, status rowStatus, detail, problem string) {
	index := slices.IndexFunc(rep.rows, func(row reportRow) bool { return row.Path == change.repo.dir })
	if index < 0 {
		rep.rows = append(rep.rows, reportRow{Name: change.repo.folder(), Path: change.repo.dir, Status: status})
		index = len(rep.rows) - 1
	}
	row := &rep.rows[index]
	if row.Status != rowFailed {
		row.Status = status
	}
	if detail != "" {
		row.Detail = joinNonEmpty("; ", row.Detail, detail)
	}
	if problem != "" {
		if row.Error == nil {
			row.Error = &jsonError{}
		}
		row.Error.Message = joinNonEmpty("; ", row.Error.Message, problem)
	}
	if status != rowFailed {
		row.Commits, row.Files, row.Messages = change.commits, change.files, change.messages
	}
}

func (rep *report) count(status rowStatus) int {
	count := 0
	for _, row := range rep.rows {
		if row.Status == status {
			count++
		}
	}
	return count
}

// stop records the error that ends the command. The first one is the cause.
func (rep *report) stop(code errorCode, message string) {
	if rep.fatal == nil {
		rep.fatal = &jsonError{Code: code, Message: message}
	}
}

// reportChanged reports one repository that the command changed.
func reportChanged(a *app, change repoChange, detail string) {
	renderStatusLine(a, a.stdout, statusOK, change.repo.display, detail)
	a.report.set(change, rowChanged, detail, "")
}

// reportPlanned reports what a dry run would do to one repository.
func reportPlanned(a *app, change repoChange) {
	renderStatusLine(a, a.stdout, statusInfo, change.repo.display, change.detail)
	a.report.set(change, rowPlanned, change.detail, "")
}

func reportSkipped(a *app, r repo, reason string) {
	renderStatusLine(a, a.stdout, statusSkip, r.display, reason)
	a.report.set(repoChange{repo: r}, rowSkipped, reason, "")
}

func reportFailed(a *app, r repo, problem, output string) {
	output = plainGitOutput(output)
	renderErrorBlock(a, joinNonEmpty(": ", r.display, problem), output)
	a.report.set(repoChange{repo: r}, rowFailed, "", joinNonEmpty(": ", problem, strings.TrimSpace(output)))
}

// cannotRewrite is the problem of repositories with uncommitted changes. Scans
// find it early, so that a preview lists only what the rewrite would change.
const cannotRewrite = "cannot be rewritten"

// reportRewriteFailure reports whether a history rewrite failed or left origin
// unset.
func reportRewriteFailure(a *app, r repo, problem, output string, err, restoreErr error) bool {
	if err != nil {
		reportFailed(a, r, problem, essentialRewriteOutput(outputOrError(output, err)))
	}
	if restoreErr != nil {
		reportFailed(a, r, "origin could not be restored after the rewrite", restoreErr.Error())
	}
	return err != nil || restoreErr != nil
}

// reportUnchanged counts repositories that had nothing to do.
func reportUnchanged(a *app, count int) {
	a.report.unchanged += count
}

// reportNothing explains why a command found nothing to work on.
func reportNothing(a *app, message string) {
	renderStatusLine(a, a.stdout, statusSkip, message, "")
	a.report.warnings = append(a.report.warnings, message)
}

// finishReport prints the summary and returns the exit code.
func finishReport(a *app, changedLabel, unchangedLabel string) int {
	return finishReportCounts(a, unchangedLabel, changedCount(a, changedLabel, a.report.count(rowChanged)))
}

// finishReportCounts is finishReport for commands that count changes in their
// own way.
func finishReportCounts(a *app, unchangedLabel string, changed ...summaryCount) int {
	failed := a.report.count(rowFailed)
	if a.promptFailed || a.report.fatal != nil || a.ctx.Err() != nil {
		failed = max(failed, 1)
	}
	if !a.promptFailed && a.ctx.Err() == nil {
		planned := a.report.count(rowPlanned)
		counts := []summaryCount{}
		if planned > 0 {
			counts = append(counts, summaryCount{label: "planned", value: planned, color: a.ui.Cyan})
		} else {
			counts = append(counts, changed...)
		}
		if unchangedLabel != "" {
			counts = append(counts, summaryCount{label: unchangedLabel, value: a.report.unchanged, color: a.ui.Muted})
		}
		counts = append(counts, summaryCount{label: "no remote", value: a.report.noRemote, color: a.ui.Muted, hideZero: true})
		skipped := summaryCount{label: "skipped", value: a.report.count(rowSkipped), color: a.ui.Yellow, hideZero: true}
		renderSummary(a, append(counts, skipped, summaryCount{label: "failed", value: a.report.count(rowFailed), color: a.ui.Red})...)
	}
	return failureCode(failed)
}

// confirmChanges asks once whether to apply all changes. When it returns false,
// the command is over and only has to finish its report. outcome tells people
// what a declined confirmation or a dry run means.
func confirmChanges(a *app, opts confirmationOptions, question, outcome string, changes []repoChange) bool {
	status := rowPlanned
	switch confirmOrSkip(a, opts, question) {
	case confirmationAccepted:
		return true
	case confirmationCancelled:
		return false
	case confirmationDryRun:
		renderDryRun(a, outcome)
	case confirmationDeclined:
		renderStatusLine(a, a.stdout, statusSkip, "declined", outcome)
		status = rowSkipped
	}
	for _, change := range changes {
		a.report.set(change, status, change.detail, "")
	}
	return false
}

// nothingChanged is the usual outcome of a declined confirmation or a dry run.
const nothingChanged = "nothing was changed"

func renderDryRun(a *app, outcome string) {
	renderStatusLine(a, a.stdout, statusSkip, "dry run", outcome)
}

func changesOf[T any](items []T, change func(T) repoChange) []repoChange {
	changes := make([]repoChange, 0, len(items))
	for _, item := range items {
		changes = append(changes, change(item))
	}
	return changes
}

func joinNonEmpty(separator string, parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(part string) bool { return part == "" }), separator)
}

// startJSON sends everything meant for people to nowhere, so that the document
// written at the end is the only output. JSON mode never asks questions.
func (a *app) startJSON() {
	a.json = true
	a.document = a.stdout
	a.stdout, a.stderr = io.Discard, io.Discard
	a.prompts.interactive = func() bool { return false }
}

// writeReport prints the collected results unless the command wrote its own
// document.
func (a *app) writeReport(code int) int {
	if a.report.written {
		return code
	}
	rep := a.report
	payload := map[string]any{"ok": code == 0, "summary": map[string]int{
		"changed":   rep.count(rowChanged),
		"planned":   rep.count(rowPlanned),
		"unchanged": rep.unchanged,
		"noRemote":  rep.noRemote,
		"skipped":   rep.count(rowSkipped),
		"failed":    rep.count(rowFailed),
	}}
	if rep.summary != nil {
		payload["summary"] = rep.summary
	}
	if rep.dryRun != nil {
		payload["dryRun"] = *rep.dryRun
	}
	if rep.fatal != nil {
		payload["error"] = rep.fatal
	}
	payload["repositories"] = append([]reportRow{}, rep.rows...)
	payload["warnings"] = append([]string{}, rep.warnings...)
	for key, value := range rep.extra {
		payload[key] = value
	}
	return max(code, writeJSON(a, payload))
}

// writeJSON prints the only document of this command.
func writeJSON(a *app, payload map[string]any) int {
	a.report.written = true
	if err := encodeDocument(a.document, payload); err != nil {
		return 1
	}
	return 0
}

// failJSON writes the document of a command that could not do its work.
func failJSON(a *app, code errorCode, message string, summary map[string]int) int {
	writeJSON(a, map[string]any{"ok": false, "error": jsonError{Code: code, Message: message}, "summary": summary})
	return 1
}

// encodeDocument writes one line per field and per array element. Large results
// stay readable line by line without the size of full indentation.
func encodeDocument(w io.Writer, payload map[string]any) error {
	keys := slices.Sorted(maps.Keys(payload))
	first := []string{"summary", "error", "dryRun", "ok"}
	slices.SortStableFunc(keys, func(left, right string) int {
		return slices.Index(first, right) - slices.Index(first, left)
	})
	fields := []string{}
	for _, key := range keys {
		value := payload[key]
		text, err := encodeJSON(value)
		if err != nil {
			return err
		}
		var elements []json.RawMessage
		if text[0] == '[' && json.Unmarshal(text, &elements) == nil && len(elements) > 0 {
			lines := make([]string, 0, len(elements))
			for _, element := range elements {
				lines = append(lines, "    "+string(element))
			}
			text = []byte("[\n" + strings.Join(lines, ",\n") + "\n  ]")
		}
		fields = append(fields, fmt.Sprintf("  %q: %s", key, text))
	}
	_, err := fmt.Fprintf(w, "{\n%s\n}\n", strings.Join(fields, ",\n"))
	return err
}

func encodeJSON(value any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSpace(buf.Bytes()), nil
}

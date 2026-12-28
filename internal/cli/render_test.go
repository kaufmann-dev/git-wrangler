package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestRenderSummaryPlain(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	var stdout, stderr bytes.Buffer
	a := newApp(context.Background(), nil, strings.NewReader(""), &stdout, &stderr)

	renderSummary(a,
		summaryCount{label: "updated", value: 2},
		summaryCount{label: "skipped", value: 3},
		summaryCount{label: "failed", value: 1},
	)

	if got, want := stdout.String(), "Summary: 2 updated, 3 skipped, 1 failed\n"; got != want {
		t.Fatalf("summary = %q, want %q", got, want)
	}
}

func TestRenderStatusLinePlainIncludesStateText(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	var stdout, stderr bytes.Buffer
	a := newApp(context.Background(), nil, strings.NewReader(""), &stdout, &stderr)

	renderStatusLine(a, a.stdout, statusSkip, "repo-a", "already up to date")
	renderStatusLine(a, a.stderr, statusError, "repo-b", "git pull failed")

	if got, want := stdout.String(), "SKIP repo-a: already up to date\n"; got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
	if got, want := stderr.String(), "ERROR repo-b: git pull failed\n"; got != want {
		t.Fatalf("stderr = %q, want %q", got, want)
	}
}

func TestRenderTableUsesVisibleANSIWidth(t *testing.T) {
	t.Setenv("CLICOLOR_FORCE", "1")
	var stdout, stderr bytes.Buffer
	a := newApp(context.Background(), nil, strings.NewReader(""), &stdout, &stderr)

	renderTable(a, []tableColumn{
		{header: "Repository"},
		{header: "State"},
		{header: "Tracking"},
	}, [][]string{
		{"short", a.ui.Green + "clean" + a.ui.Reset, "up to date"},
		{"long-name", a.ui.Yellow + "dirty" + a.ui.Reset, a.ui.Red + "behind 2" + a.ui.Reset},
	})

	plain := stripColor(stdout.String())
	if !strings.Contains(plain, "short       clean  up to date") {
		t.Fatalf("table did not align ANSI cells:\n%s", plain)
	}
	if strings.Contains(plain, "|") {
		t.Fatalf("table should not use hard separators:\n%s", plain)
	}
}

func TestErrorDetailsArePlain(t *testing.T) {
	const traceback = "Traceback (most recent call last):\n  File \"git-filter-repo\", line 1, in <module>\n    main()\nBrokenPipeError: [Errno 32] Broken pipe\n"
	for name, tc := range map[string]struct{ output, want string }{
		"failed rewrite":   {"Parsed 2 commits\rfatal: Permission denied\n" + traceback, "fatal: Permission denied"},
		"only a traceback": {traceback, "BrokenPipeError: [Errno 32] Broken pipe"},
		"only progress":    {"Parsed 2 commits", "Parsed 2 commits"},
		"locked repository": {"Parsed 2 commits\nerror: cannot lock ref 'refs/heads/main': Unable to create '/work/api/.git/refs/heads/main.lock': File exists.\n\nAnother git process seems to be running in this repository, e.g.\nan editor opened by 'git commit'.",
			"another Git process is working in this repository; if none is running, delete /work/api/.git/refs/heads/main.lock"},
		"no identity": {"Author identity unknown\n\n*** Please tell me who you are.\n\nRun\n\n  git config --global user.email \"you@example.com\"",
			"Git does not know your name and email; set them with git config --global user.name and user.email"},
		"hints": {"hint: Try this.\nerror: broken\nhint: Or that.", "error: broken"},
	} {
		if got := plainGitOutput(essentialRewriteOutput(tc.output)); got != tc.want {
			t.Errorf("%s: got %q, want %q", name, got, tc.want)
		}
	}
}

func TestRenderErrorBlockKeepsOneLineOfDetailsWithTheProblem(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	var stderr bytes.Buffer
	a := newApp(context.Background(), nil, strings.NewReader(""), &bytes.Buffer{}, &stderr)
	renderErrorBlock(a, "api: git fetch failed", "offline\n")
	renderErrorBlock(a, "web: git fetch failed", "first\nsecond\n")
	if got, want := stderr.String(), "ERROR api: git fetch failed: offline\nERROR web: git fetch failed\n  first\n  second\n\n"; got != want {
		t.Fatalf("stderr = %q, want %q", got, want)
	}
}

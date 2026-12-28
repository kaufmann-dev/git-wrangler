package cli

import (
	"bytes"
	"context"
	"io"
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestAgentGuideIsAHelpTopic(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := ExecuteWithRunner(context.Background(), nil, []string{"help", "agents"}, strings.NewReader(""), &stdout, &stderr); err != nil || stderr.Len() > 0 {
		t.Fatalf("help agents: %v\n%s", err, stderr.String())
	}
	if strings.TrimSpace(stdout.String()) != strings.TrimSpace(agentGuide) {
		t.Fatalf("help agents does not print only the guide:\n%s", stdout.String())
	}
	stdout.Reset()
	if err := ExecuteWithRunner(context.Background(), nil, []string{"--help"}, strings.NewReader(""), &stdout, &stderr); err != nil || !strings.Contains(stdout.String(), "git-wrangler agents") {
		t.Fatalf("the topic is missing in --help: %v\n%s", err, stdout.String())
	}
}

func TestEveryCommandHasExamplesThatParse(t *testing.T) {
	var check func(commandSpec)
	check = func(spec commandSpec) {
		if spec.helpOnly == (len(spec.examples) > 0) {
			t.Errorf("%s: help only = %v with %d examples", spec.use, spec.helpOnly, len(spec.examples))
		}
		for _, example := range spec.examples {
			if name := parseCommandLineForTest(t, "git-wrangler "+example); name != commandUseName(spec.use) {
				t.Errorf("example %q runs %s, not %s", example, name, spec.use)
			}
		}
		for _, child := range spec.children {
			check(child)
		}
	}
	for _, spec := range commandSpecs() {
		check(spec)
	}
}

func TestDocumentedCommandLinesParse(t *testing.T) {
	inline := regexp.MustCompile("`(git-wrangler [^`]+)`")
	for _, path := range []string{"agents.md", "../../skills/git-wrangler/SKILL.md", "../../README.md"} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		found := 0
		for _, line := range strings.Split(string(data), "\n") {
			lines := []string{}
			if strings.HasPrefix(line, "git-wrangler ") {
				lines = append(lines, line)
			}
			for _, match := range inline.FindAllStringSubmatch(line, -1) {
				lines = append(lines, match[1])
			}
			for _, line := range lines {
				if !strings.Contains(line, "COMMAND") {
					parseCommandLineForTest(t, line)
					found++
				}
			}
		}
		if found == 0 {
			t.Errorf("%s has no command lines", path)
		}
	}
}

// parseCommandLineForTest checks a documented command line against the real
// commands, flags, and arguments, and returns the command name.
func parseCommandLineForTest(t *testing.T, line string) string {
	t.Helper()
	words := []string{}
	for _, word := range regexp.MustCompile(`"[^"]*"|\S+`).FindAllString(line, -1) {
		if strings.HasPrefix(word, "#") || strings.HasPrefix(word, ">") || word == "|" || word == "&&" {
			break
		}
		words = append(words, strings.Trim(word, `"`))
	}
	root := newRootCommand(newApp(context.Background(), fakeRunner{}, strings.NewReader(""), io.Discard, io.Discard))
	root.InitDefaultCompletionCmd()
	if len(words) > 1 && words[1] == "help" {
		if cmd, _, err := root.Find(words[2:]); err != nil || (len(words) > 2 && cmd == root) {
			t.Errorf("%q: unknown help topic", line)
		}
		return "help"
	}
	cmd, args, err := root.Find(words[1:])
	if err == nil && cmd == root && len(words) > 1 && !strings.HasPrefix(words[1], "-") {
		t.Errorf("%q: unknown command", line)
	}
	if err == nil {
		err = cmd.ParseFlags(args)
	}
	if err == nil && cmd != root {
		err = cmd.ValidateArgs(cmd.Flags().Args())
	}
	if err != nil {
		t.Errorf("%q: %v", line, err)
	}
	return cmd.Name()
}

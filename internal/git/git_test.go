package git

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/kaufmann-dev/git-wrangler/internal/run"
)

type fakeRunner struct {
	run      run.CommandFunc
	lookPath func(string) (string, error)
	pipe     func(context.Context, string, []string, run.Command, run.Command, func(io.Reader) error) error
}

func (f fakeRunner) Run(ctx context.Context, dir string, env []string, name string, args ...string) (string, string, error) {
	if f.run == nil {
		return "", "", errors.New("unexpected command")
	}
	return f.run(ctx, dir, env, name, args...)
}

func (f fakeRunner) LookPath(name string) (string, error) {
	if f.lookPath == nil {
		return "", exec.ErrNotFound
	}
	return f.lookPath(name)
}

func (f fakeRunner) Pipe(ctx context.Context, dir string, env []string, left run.Command, right run.Command, consume func(io.Reader) error) error {
	if f.pipe == nil {
		return errors.New("unexpected pipe")
	}
	return f.pipe(ctx, dir, env, left, right, consume)
}

func TestFilterRepoCommandPrefersStandaloneExecutable(t *testing.T) {
	t.Parallel()
	client := New(fakeRunner{
		lookPath: func(name string) (string, error) {
			if name == "git-filter-repo" {
				return "/usr/bin/git-filter-repo", nil
			}
			return "", exec.ErrNotFound
		},
	})
	cmd, ok := client.FilterRepoCommand(context.Background())
	if !ok {
		t.Fatal("expected standalone git-filter-repo")
	}
	if len(cmd) != 1 || cmd[0] != "/usr/bin/git-filter-repo" {
		t.Fatalf("cmd = %#v", cmd)
	}
}

func TestFilterRepoCommandUsesGitFallback(t *testing.T) {
	t.Parallel()
	client := New(fakeRunner{run: func(ctx context.Context, dir string, env []string, name string, args ...string) (string, string, error) {
		if name == "git" && len(args) == 2 && args[0] == "filter-repo" && args[1] == "--version" {
			return "git-filter-repo 2.0", "", nil
		}
		return "", "", errors.New("unexpected command")
	}})
	cmd, ok := client.FilterRepoCommand(context.Background())
	if !ok {
		t.Fatal("expected git filter-repo fallback")
	}
	if len(cmd) != 2 || cmd[0] != "git" || cmd[1] != "filter-repo" {
		t.Fatalf("cmd = %#v", cmd)
	}
}

func TestFilterRepoCommandRequiresSuccessfulFallback(t *testing.T) {
	t.Parallel()
	client := New(fakeRunner{run: func(ctx context.Context, dir string, env []string, name string, args ...string) (string, string, error) {
		if name == "git" && len(args) == 2 && args[0] == "filter-repo" && args[1] == "--version" {
			return "git-filter-repo 2.0", "", errors.New("failed")
		}
		return "", "", errors.New("unexpected command")
	}})
	if cmd, ok := client.FilterRepoCommand(context.Background()); ok {
		t.Fatalf("expected no fallback command, got %#v", cmd)
	}
}

func TestCaptureRemoteUsesRemoteTimeout(t *testing.T) {
	t.Parallel()
	client := New(fakeRunner{run: func(ctx context.Context, dir string, env []string, name string, args ...string) (string, string, error) {
		if name != "git" || len(args) != 1 || args[0] != "fetch" {
			return "", "", errors.New("unexpected command")
		}
		deadline, ok := ctx.Deadline()
		if !ok {
			t.Fatal("remote command did not receive a deadline")
		}
		remaining := time.Until(deadline)
		if remaining <= 25*time.Second || remaining > RemoteTimeout {
			t.Fatalf("remote deadline remaining = %s, want close to %s", remaining, RemoteTimeout)
		}
		return "fetched\n", "", nil
	}})

	out, err := client.CaptureRemote(context.Background(), "", nil, "fetch")
	if err != nil {
		t.Fatal(err)
	}
	if out != "fetched\n" {
		t.Fatalf("out = %q", out)
	}
}

func TestPythonBytesLiteral(t *testing.T) {
	t.Parallel()
	got := PythonBytesLiteral("emoji 😀 café 'quote' \\slash\n")
	want := `b'emoji \xf0\x9f\x98\x80 caf\xc3\xa9 \'quote\' \\slash\n'`
	if got != want {
		t.Fatalf("literal = %q, want %q", got, want)
	}
}

func TestCaptureRemoteFailsAtOnceWhenCredentialsAreMissing(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_ASKPASS", "")
	t.Setenv("SSH_ASKPASS", "")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()

	out, err := New(nil).CaptureRemote(context.Background(), t.TempDir(), nil, "ls-remote", server.URL+"/repo.git")
	if err == nil || !strings.Contains(out, "terminal prompts disabled") {
		t.Fatalf("out = %q, err = %v; want a missing-credentials failure", out, err)
	}
}

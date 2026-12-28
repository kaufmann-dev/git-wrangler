package repos

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestDiscoverFindsReposDeterministically(t *testing.T) {
	root := t.TempDir()
	for _, rel := range []string{"b/.git", "a/.git", "nested/c/.git"} {
		if err := writeFakeGitDirForTest(filepath.Join(root, rel)); err != nil {
			t.Fatal(err)
		}
	}
	repositories, err := Discover(context.Background(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(repositories))
	for _, repo := range repositories {
		got = append(got, filepath.Base(repo.Dir))
	}
	want := "a,b,c"
	if strings.Join(got, ",") != want {
		t.Fatalf("repos = %v, want %s", got, want)
	}
}

func TestDiscoverSkipsEmptyNestedGitDirectory(t *testing.T) {
	root := t.TempDir()
	if err := writeFakeGitDirForTest(filepath.Join(root, "repo", ".git")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "repo", ".data", "files", ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	repositories, err := Discover(context.Background(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(repositories) != 1 || filepath.Base(repositories[0].Dir) != "repo" {
		t.Fatalf("repos = %#v, want only repo", repositories)
	}
}

func TestResolveExactRejectsEmptyGitDirectory(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "files")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveExact(repo); err == nil || !strings.Contains(err.Error(), "is not a Git repository") {
		t.Fatalf("err = %v, want not a Git repository", err)
	}
}

func TestDisplayNameForCurrentDirectory(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	if err := writeFakeGitDirForTest(".git"); err != nil {
		t.Fatal(err)
	}
	repositories, err := Discover(context.Background(), ".", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(repositories) != 1 {
		t.Fatalf("got %d repos", len(repositories))
	}
	if repositories[0].Display != filepath.Base(root) {
		t.Fatalf("display = %q, want %q", repositories[0].Display, filepath.Base(root))
	}
}

func TestDiscoverFindsLinkedWorktreeGitFile(t *testing.T) {
	temp := t.TempDir()
	mainDir := filepath.Join(temp, "main")
	root := filepath.Join(temp, "worktrees_root")
	commonGitDir := filepath.Join(mainDir, ".git", "worktrees", "linked")
	worktree := filepath.Join(root, "linked")
	if err := os.MkdirAll(commonGitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worktree, ".git"), []byte("gitdir: ../../main/.git/worktrees/linked\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	repositories, err := Discover(context.Background(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(repositories) != 1 {
		t.Fatalf("got %d repos", len(repositories))
	}
	if repositories[0].Dir != worktree {
		t.Fatalf("dir = %q, want %q", repositories[0].Dir, worktree)
	}
	if repositories[0].GitDir != filepath.Join(worktree, ".git") {
		t.Fatalf("gitDir = %q", repositories[0].GitDir)
	}
}

// writeFakeSubmoduleForTest creates a submodule checkout at super/rel whose
// .git file points into the superproject's .git/modules store.
func writeFakeSubmoduleForTest(t *testing.T, super string, rel string) string {
	t.Helper()
	checkout := filepath.Join(super, rel)
	moduleGitDir := filepath.Join(super, ".git", "modules", rel)
	if err := writeFakeGitDirForTest(moduleGitDir); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(checkout, 0o755); err != nil {
		t.Fatal(err)
	}
	pointer, err := filepath.Rel(checkout, moduleGitDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checkout, ".git"), []byte("gitdir: "+filepath.ToSlash(pointer)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return checkout
}

func TestDiscoverSkipsSubmoduleGitFiles(t *testing.T) {
	root := t.TempDir()
	super := filepath.Join(root, "super")
	if err := writeFakeGitDirForTest(filepath.Join(super, ".git")); err != nil {
		t.Fatal(err)
	}
	writeFakeSubmoduleForTest(t, super, filepath.Join("vendor", "lib"))
	// Git stores nested submodules below the parent module's own modules dir.
	nested := filepath.Join(super, "vendor", "lib", "inner")
	nestedGitDir := filepath.Join(super, ".git", "modules", "vendor", "lib", "modules", "inner")
	if err := writeFakeGitDirForTest(nestedGitDir); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, ".git"), []byte("gitdir: ../../../.git/modules/vendor/lib/modules/inner\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	repositories, err := Discover(context.Background(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(repositories) != 1 || repositories[0].Dir != super {
		t.Fatalf("repos = %#v, want only %s", repositories, super)
	}
}

func TestResolveExactAcceptsSubmoduleGitFile(t *testing.T) {
	super := filepath.Join(t.TempDir(), "super")
	if err := writeFakeGitDirForTest(filepath.Join(super, ".git")); err != nil {
		t.Fatal(err)
	}
	checkout := writeFakeSubmoduleForTest(t, super, filepath.Join("vendor", "lib"))
	got, err := ResolveExact(checkout)
	if err != nil {
		t.Fatal(err)
	}
	if got.Dir != checkout {
		t.Fatalf("dir = %q, want %q", got.Dir, checkout)
	}
}

func TestResolveExactFindsGitDirectory(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	if err := writeFakeGitDirForTest(filepath.Join(repo, ".git")); err != nil {
		t.Fatal(err)
	}
	got, err := ResolveExact(repo)
	if err != nil {
		t.Fatal(err)
	}
	if got.Dir != repo {
		t.Fatalf("dir = %q, want %q", got.Dir, repo)
	}
	if got.GitDir != filepath.Join(repo, ".git") {
		t.Fatalf("gitDir = %q", got.GitDir)
	}
}

func TestResolveExactFindsLinkedWorktreeGitFile(t *testing.T) {
	root := t.TempDir()
	worktree := filepath.Join(root, "linked")
	commonGitDir := filepath.Join(root, "main", ".git", "worktrees", "linked")
	if err := os.MkdirAll(commonGitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worktree, ".git"), []byte("gitdir: ../main/.git/worktrees/linked\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := ResolveExact(worktree)
	if err != nil {
		t.Fatal(err)
	}
	if got.Dir != worktree {
		t.Fatalf("dir = %q, want %q", got.Dir, worktree)
	}
}

func TestResolveExactRejectsNonRepository(t *testing.T) {
	root := t.TempDir()
	if _, err := ResolveExact(root); err == nil {
		t.Fatal("expected non-repository error")
	}
}

func TestResolveExactRejectsBareRepository(t *testing.T) {
	root := t.TempDir()
	for _, rel := range []string{"objects", "refs"} {
		if err := writeFakeGitDirForTest(filepath.Join(root, rel)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := ResolveExact(root)
	if err == nil || !strings.Contains(err.Error(), "bare Git repository") {
		t.Fatalf("expected bare repository error, got %v", err)
	}
}

func TestReposPackageHasNoSubprocessDependency(t *testing.T) {
	data, err := os.ReadFile("repos.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "os/exec") || strings.Contains(string(data), "exec.") {
		t.Fatal("repos package must not execute subprocesses")
	}
}

// writeFakeGitDirForTest creates the minimal metadata repository discovery
// requires: a HEAD file plus objects and refs directories.
func writeFakeGitDirForTest(gitDir string) error {
	for _, dir := range []string{"objects", "refs"} {
		if err := os.MkdirAll(filepath.Join(gitDir, dir), 0o755); err != nil {
			return err
		}
	}
	return os.WriteFile(filepath.Join(gitDir, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644)
}

func TestDiscoverContinuesBesideAndBelowGitFiles(t *testing.T) {
	root := t.TempDir()
	super := filepath.Join(root, "super")
	if err := writeFakeGitDirForTest(filepath.Join(super, ".git")); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(root, "linked")
	linkedGitDir := filepath.Join(super, ".git", "worktrees", "linked")
	linkedModule := filepath.Join(linkedGitDir, "modules", "lib")
	for path, target := range map[string]string{linked: linkedGitDir, filepath.Join(linked, "lib"): linkedModule} {
		if err := writeFakeGitDirForTest(target); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, ".git"), []byte("gitdir: "+target+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	nested := filepath.Join(linked, "nested")
	if err := writeFakeGitDirForTest(filepath.Join(nested, ".git")); err != nil {
		t.Fatal(err)
	}
	repositories, err := Discover(context.Background(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	dirs := []string{}
	for _, repository := range repositories {
		dirs = append(dirs, repository.Dir)
	}
	if want := []string{linked, nested, super}; !slices.Equal(dirs, want) {
		t.Fatalf("dirs = %q, want %q", dirs, want)
	}
}

func TestDiscoverSkipsNodeModulesButKeepsNestedRepositories(t *testing.T) {
	root := t.TempDir()
	for _, rel := range []string{"app/.git", "app/packages/lib/.git", "app/node_modules/dep/.git"} {
		if err := writeFakeGitDirForTest(filepath.Join(root, rel)); err != nil {
			t.Fatal(err)
		}
	}
	counts := []int{}
	repositories, err := Discover(context.Background(), root, func(count int) { counts = append(counts, count) })
	if err != nil {
		t.Fatal(err)
	}
	dirs := []string{}
	for _, repository := range repositories {
		dirs = append(dirs, repository.Dir)
	}
	if want := []string{filepath.Join(root, "app"), filepath.Join(root, "app", "packages", "lib")}; !slices.Equal(dirs, want) {
		t.Fatalf("dirs = %q, want %q", dirs, want)
	}
	if !slices.Equal(counts, []int{1, 2}) {
		t.Fatalf("reported counts = %v, want [1 2]", counts)
	}

	inside, err := Discover(context.Background(), filepath.Join(root, "app", "node_modules"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(inside) != 1 {
		t.Fatalf("starting inside node_modules found %d repos, want 1", len(inside))
	}
}

func TestDiscoverStopsWhenCancelled(t *testing.T) {
	root := t.TempDir()
	for _, rel := range []string{"a/.git", "b/.git"} {
		if err := writeFakeGitDirForTest(filepath.Join(root, rel)); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	found := 0
	_, err := Discover(ctx, root, func(count int) {
		found = count
		cancel()
	})
	if !errors.Is(err, context.Canceled) || found != 1 {
		t.Fatalf("err = %v after %d repos, want cancellation after the first", err, found)
	}
}

func TestDiscoverSkipsUnreadableDirectories(t *testing.T) {
	root := t.TempDir()
	repoDir := filepath.Join(root, "repo")
	if err := writeFakeGitDirForTest(filepath.Join(repoDir, ".git")); err != nil {
		t.Fatal(err)
	}
	locked := filepath.Join(root, "locked")
	if err := os.Mkdir(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	repositories, err := Discover(context.Background(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(repositories) != 1 || repositories[0].Dir != repoDir {
		t.Fatalf("repos = %#v, want only %s", repositories, repoDir)
	}
}

func TestDiscoverContinuesWhenFoldersDisappear(t *testing.T) {
	root := t.TempDir()
	for _, rel := range []string{"a/.git", "c/.git"} {
		if err := writeFakeGitDirForTest(filepath.Join(root, rel)); err != nil {
			t.Fatal(err)
		}
	}
	vanishing := filepath.Join(root, "b")
	if err := os.Mkdir(vanishing, 0o755); err != nil {
		t.Fatal(err)
	}
	repositories, err := Discover(context.Background(), root, func(count int) {
		if count == 1 {
			if err := os.Remove(vanishing); err != nil {
				t.Error(err)
			}
		}
	})
	if err != nil || len(repositories) != 2 {
		t.Fatalf("repos = %#v, err = %v, want a and c", repositories, err)
	}
}

func TestDiscoverNeverReadsKernelFolders(t *testing.T) {
	for dir, want := range map[string]bool{"/proc": true, "/sys": true, "/proc/1": false, "/work/proc": false, "/work/sys": false} {
		if got := isKernelDir(dir); got != want {
			t.Errorf("isKernelDir(%q) = %v, want %v", dir, got, want)
		}
	}
	root := t.TempDir()
	t.Chdir(root)
	if err := writeFakeGitDirForTest(filepath.Join(root, "proc", ".git")); err != nil {
		t.Fatal(err)
	}
	repositories, err := Discover(context.Background(), ".", nil)
	if err != nil || len(repositories) != 1 {
		t.Fatalf("repos = %#v, err = %v, want the project named proc", repositories, err)
	}
}

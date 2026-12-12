package state

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/extsoft/elegant-git/internal/git"
)

func TestInProgressOperations(t *testing.T) {
	t.Run("none", func(t *testing.T) {
		dir := repoWithCommit(t, "f", "base\n")
		useReal(t, dir)
		if got := InProgressOperation(); got != "" || IsThereActiveRebase() {
			t.Fatalf("op %q rebase %v", got, IsThereActiveRebase())
		}
		if _, ok := ActiveRebase(); ok {
			t.Fatal("active rebase")
		}
		if IsBareRepository() {
			t.Fatal("bare")
		}
	})

	t.Run("not a repository", func(t *testing.T) {
		dir := t.TempDir()
		useReal(t, dir)
		if got := InProgressOperation(); got != "" || IsThereActiveRebase() {
			t.Fatalf("op %q rebase %v", got, IsThereActiveRebase())
		}
		if _, ok := ActiveRebase(); ok {
			t.Fatal("active rebase")
		}
	})

	t.Run("merge", func(t *testing.T) {
		dir := conflictRepo(t)
		if out, err := gitOut(dir, "merge", "side"); err == nil {
			t.Fatalf("merge succeeded\n%s", out)
		}
		useReal(t, dir)
		if got := InProgressOperation(); got != "merge" || IsThereActiveRebase() {
			t.Fatalf("op %q rebase %v", got, IsThereActiveRebase())
		}
		if _, ok := ActiveRebase(); ok {
			t.Fatal("active rebase during merge")
		}
		path, err := git.Output("rev-parse", "--git-path", "BISECT_LOG")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(strings.TrimSpace(path), []byte("git bisect start\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := InProgressOperation(); got != "merge" {
			t.Fatalf("merge lost to bisect: %q", got)
		}
	})

	t.Run("cherry-pick", func(t *testing.T) {
		dir := conflictRepo(t)
		if out, err := gitOut(dir, "cherry-pick", "side"); err == nil {
			t.Fatalf("cherry-pick succeeded\n%s", out)
		}
		useReal(t, dir)
		if got := InProgressOperation(); got != "cherry-pick" {
			t.Fatalf("op %q", got)
		}
	})

	t.Run("revert", func(t *testing.T) {
		dir := repoWithCommit(t, "f", "one\n")
		writeRepoFile(t, dir, "f", "two\n")
		gitAt(t, dir, "commit", "-q", "-am", "two")
		writeRepoFile(t, dir, "f", "three\n")
		gitAt(t, dir, "commit", "-q", "-am", "three")
		if out, err := gitOut(dir, "revert", "--no-edit", "HEAD~1"); err == nil {
			t.Fatalf("revert succeeded\n%s", out)
		}
		useReal(t, dir)
		if got := InProgressOperation(); got != "revert" {
			t.Fatalf("op %q", got)
		}
	})

	t.Run("rebase-merge", func(t *testing.T) {
		dir := conflictRepo(t)
		if out, err := gitOut(dir, "-c", "rebase.backend=merge", "rebase", "side"); err == nil {
			t.Fatalf("rebase succeeded\n%s", out)
		}
		useReal(t, dir)
		assertActiveRebase(t, dir)
	})

	t.Run("rebase-apply", func(t *testing.T) {
		dir := conflictRepo(t)
		if out, err := gitOut(dir, "-c", "rebase.backend=apply", "rebase", "side"); err == nil {
			t.Fatalf("rebase succeeded\n%s", out)
		}
		useReal(t, dir)
		assertActiveRebase(t, dir)
		path, err := git.Output("rev-parse", "--git-path", "rebase-apply")
		if err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(strings.TrimSpace(path))
		if err != nil || !info.IsDir() {
			t.Fatalf("rebase-apply %q err %v", strings.TrimSpace(path), err)
		}
	})

	t.Run("bisect", func(t *testing.T) {
		dir := repoWithCommit(t, "f", "a\n")
		writeRepoFile(t, dir, "f", "b\n")
		gitAt(t, dir, "commit", "-q", "-am", "b")
		writeRepoFile(t, dir, "f", "c\n")
		gitAt(t, dir, "commit", "-q", "-am", "c")
		gitAt(t, dir, "bisect", "start", "HEAD", "HEAD~2")
		useReal(t, dir)
		if got := InProgressOperation(); got != "bisect" || IsThereActiveRebase() {
			t.Fatalf("op %q rebase %v", got, IsThereActiveRebase())
		}
	})
}

func assertActiveRebase(t *testing.T, dir string) {
	t.Helper()
	if got := InProgressOperation(); got != "rebase" || !IsThereActiveRebase() {
		t.Fatalf("op %q rebase %v", got, IsThereActiveRebase())
	}
	marker, ok := ActiveRebase()
	if !ok || marker.Head == "" || marker.Onto == "" || marker.Orig == "" {
		t.Fatalf("marker %+v ok %v", marker, ok)
	}
	if !strings.HasPrefix(marker.Head, "refs/heads/") {
		t.Fatalf("head %q", marker.Head)
	}
	if RebasingBranch() == "" {
		t.Fatal("empty rebasing branch")
	}
	_ = dir
}

func useReal(t *testing.T, dir string) {
	t.Helper()
	t.Setenv("GIT_CEILING_DIRECTORIES", dir)
	t.Chdir(dir)
	git.Use(git.RealRunner{})
	t.Cleanup(func() { git.Use(git.RealRunner{}) })
}

func conflictRepo(t *testing.T) string {
	t.Helper()
	dir := repoWithCommit(t, "f", "base\n")
	gitAt(t, dir, "checkout", "-q", "-b", "side")
	writeRepoFile(t, dir, "f", "side\n")
	gitAt(t, dir, "commit", "-q", "-am", "side")
	gitAt(t, dir, "checkout", "-q", "main")
	writeRepoFile(t, dir, "f", "main\n")
	gitAt(t, dir, "commit", "-q", "-am", "main")
	return dir
}

func repoWithCommit(t *testing.T, name, body string) string {
	t.Helper()
	dir := t.TempDir()
	gitAt(t, dir, "init", "-q", "-b", "main")
	writeRepoFile(t, dir, name, body)
	gitAt(t, dir, "add", name)
	gitAt(t, dir, "commit", "-q", "-m", "base")
	return dir
}

func writeRepoFile(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func gitAt(t *testing.T, dir string, args ...string) {
	t.Helper()
	out, err := gitOut(dir, args...)
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

func gitOut(dir string, args ...string) (string, error) {
	cmd := exec.Command(git.Executable(), args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

package work

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/extsoft/elegant-git/internal/prompt"
)

func TestDirtyChoiceRefusesUnsupportedOutsideCwd(t *testing.T) {
	t.Run("skip-worktree", func(t *testing.T) {
		root := refuseSkipWorktree(t, false)
		sub := refuseSkipWorktree(t, true)
		if root != sub {
			t.Fatalf("root refusal:\n%s\nsubdirectory refusal:\n%s", root, sub)
		}
		if !strings.Contains(root, "backup preparation does not support skip-worktree path other/skip.txt") {
			t.Fatalf("out=%q", root)
		}
	})
	t.Run("dirty submodule", func(t *testing.T) {
		root := refuseDirtySubmodule(t, false)
		sub := refuseDirtySubmodule(t, true)
		if root != sub {
			t.Fatalf("root refusal:\n%s\nsubdirectory refusal:\n%s", root, sub)
		}
		if !strings.Contains(root, "backup preparation does not support a dirty submodule") {
			t.Fatalf("out=%q", root)
		}
	})
}

func refuseSkipWorktree(t *testing.T, fromSubdir bool) string {
	t.Helper()
	r := newGitRepo(t)
	if err := os.MkdirAll(filepath.Join(r.dir, "sub", "d"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(r.dir, "other"), 0o755); err != nil {
		t.Fatal(err)
	}
	r.write("sub/d/keep.txt", "keep\n")
	r.write("other/skip.txt", "original\n")
	r.git("add", "sub/d/keep.txt", "other/skip.txt")
	r.git("commit", "-q", "-m", "layout")
	r.branch("feature", "main")
	r.write("other/skip.txt", "feature\n")
	r.git("add", "other/skip.txt")
	r.git("commit", "-q", "-m", "feature skip")
	r.checkout("main")
	r.git("update-index", "--skip-worktree", "other/skip.txt")
	r.write("sub/d/keep.txt", "dirty\n")
	return refuseDirtySwitch(t, r, fromSubdir, func() {
		if got := string(mustRead(t, filepath.Join(r.dir, "other", "skip.txt"))); got != "original\n" {
			t.Fatalf("skip file %q", got)
		}
		if got := string(mustRead(t, filepath.Join(r.dir, "sub", "d", "keep.txt"))); got != "dirty\n" {
			t.Fatalf("dirty file %q", got)
		}
	})
}

func refuseDirtySubmodule(t *testing.T, fromSubdir bool) string {
	t.Helper()
	r := newGitRepo(t)
	if err := os.MkdirAll(filepath.Join(r.dir, "sub", "d"), 0o755); err != nil {
		t.Fatal(err)
	}
	r.write("sub/d/keep.txt", "keep\n")
	r.git("add", "sub/d/keep.txt")
	r.git("commit", "-q", "-m", "layout")
	sub := newGitRepo(t)
	r.git("-c", "protocol.file.allow=always", "submodule", "add", "-q", sub.dir, "vendor")
	r.git("commit", "-q", "-m", "add vendor")
	r.branch("feature", "main")
	r.checkout("main")
	vendor := filepath.Join(r.dir, "vendor")
	r.git("-C", vendor, "config", "user.email", "t@example.com")
	r.git("-C", vendor, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(vendor, "f"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.git("-C", vendor, "add", "f")
	r.git("-C", vendor, "commit", "-q", "-m", "changed")
	return refuseDirtySwitch(t, r, fromSubdir, func() {
		if got := string(mustRead(t, filepath.Join(vendor, "f"))); got != "changed\n" {
			t.Fatalf("submodule file %q", got)
		}
	})
}

func refuseDirtySwitch(t *testing.T, r *gitRepo, fromSubdir bool, check func()) string {
	t.Helper()
	r.enter()
	if fromSubdir {
		if err := os.Chdir(filepath.Join(r.dir, "sub", "d")); err != nil {
			t.Fatal(err)
		}
	}
	buf := captureText(t)
	err := runSwitchOpt(prompt.NewNonInteractive(), "stash", "", "feature")
	assertWorkflow(t, err)
	check()
	if head := r.git("rev-parse", "--abbrev-ref", "HEAD"); head != "main" {
		t.Fatalf("head %s", head)
	}
	if stash := r.git("stash", "list"); stash != "" {
		t.Fatalf("stash %q", stash)
	}
	return strings.TrimSpace(buf.String())
}

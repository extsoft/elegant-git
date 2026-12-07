package work

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/extsoft/elegant-git/internal/git"
)

func TestCollidingPathsFiltersTrackedAndMissing(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "third_party", "p"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "third_party", "p", "CHANGELOG.md"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "from-target.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "tracked.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	m := git.NewMemoryRunner()
	m.Outputs["rev-parse --show-toplevel"] = root
	if err := os.WriteFile(filepath.Join(root, "café.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	m.Outputs["-C "+root+" log -z --format= --name-only --diff-filter=A --no-renames --no-merges base..HEAD"] = "third_party/p/CHANGELOG.md\x00tracked.txt\x00missing.txt\x00café.txt\x00"
	m.Outputs["-C "+root+" diff -z --name-only --diff-filter=A --no-renames HEAD main"] = "from-target.txt\x00"
	m.Outputs["-C "+root+" ls-files -z"] = "tracked.txt\x00"
	git.Use(m)
	t.Cleanup(func() { git.Use(git.RealRunner{}) })

	got, err := collidingPaths("base", "main")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"café.txt", "from-target.txt", "third_party/p/CHANGELOG.md"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestMoveAsideRollsBackWhenALaterRenameFails(t *testing.T) {
	root := t.TempDir()
	gitDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sub", "b.txt"), []byte("b"), 0o644); err != nil {
		t.Fatal(err)
	}
	aside := filepath.Join(gitDir, "elegant-git", "aside")
	if err := os.MkdirAll(filepath.Dir(filepath.Join(aside, "sub")), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(aside, "sub"), []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}

	m := git.NewMemoryRunner()
	m.Outputs["rev-parse --show-toplevel"] = root
	m.Outputs["rev-parse --git-dir"] = gitDir
	git.Use(m)
	t.Cleanup(func() { git.Use(git.RealRunner{}) })

	err := moveAside([]string{"a.txt", "sub/b.txt"})
	if err == nil {
		t.Fatal("expected rename to fail")
	}
	if _, statErr := os.Stat(filepath.Join(root, "a.txt")); statErr != nil {
		t.Fatalf("a.txt was not restored: %v", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(aside, "a.txt")); !os.IsNotExist(statErr) {
		t.Fatal("a.txt stayed aside")
	}
}

func TestMoveAsideRefusesExistingAsideCopy(t *testing.T) {
	root := t.TempDir()
	gitDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("live-a"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "b.txt"), []byte("live-b"), 0o644); err != nil {
		t.Fatal(err)
	}
	aside := filepath.Join(gitDir, "elegant-git", "aside")
	if err := os.MkdirAll(aside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(aside, "b.txt"), []byte("kept"), 0o644); err != nil {
		t.Fatal(err)
	}

	m := git.NewMemoryRunner()
	m.Outputs["rev-parse --show-toplevel"] = root
	m.Outputs["rev-parse --git-dir"] = gitDir
	git.Use(m)
	t.Cleanup(func() { git.Use(git.RealRunner{}) })

	err := moveAside([]string{"a.txt", "b.txt"})
	if err == nil || !strings.Contains(err.Error(), "already exists") || !strings.Contains(err.Error(), "Recovery is required") {
		t.Fatalf("err=%v", err)
	}
	if got, readErr := os.ReadFile(filepath.Join(root, "a.txt")); readErr != nil || string(got) != "live-a" {
		t.Fatalf("a.txt %q err=%v", got, readErr)
	}
	if _, statErr := os.Stat(filepath.Join(aside, "a.txt")); !os.IsNotExist(statErr) {
		t.Fatalf("a.txt was left aside: %v", statErr)
	}
	if got, readErr := os.ReadFile(filepath.Join(aside, "b.txt")); readErr != nil || string(got) != "kept" {
		t.Fatalf("aside b.txt %q err=%v", got, readErr)
	}
	if got, readErr := os.ReadFile(filepath.Join(root, "b.txt")); readErr != nil || string(got) != "live-b" {
		t.Fatalf("worktree b.txt %q err=%v", got, readErr)
	}
}

func TestRestoreAsideKeepsOccupiedDestination(t *testing.T) {
	root := t.TempDir()
	gitDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sub", "b.txt"), []byte("live\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	aside := filepath.Join(gitDir, "elegant-git", "aside", "sub")
	if err := os.MkdirAll(aside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(aside, "b.txt"), []byte("backup\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	m := git.NewMemoryRunner()
	m.Outputs["rev-parse --show-toplevel"] = root
	m.Outputs["rev-parse --git-dir"] = gitDir
	git.Use(m)
	t.Cleanup(func() { git.Use(git.RealRunner{}) })

	err := restoreAside()
	if err == nil || !strings.Contains(err.Error(), "Compare that copy") || !strings.Contains(err.Error(), filepath.Join("aside", "sub", "b.txt")) {
		t.Fatalf("err=%v", err)
	}
	live, readErr := os.ReadFile(filepath.Join(root, "sub", "b.txt"))
	if readErr != nil || string(live) != "live\n" {
		t.Fatalf("destination %q err=%v", live, readErr)
	}
	kept, readErr := os.ReadFile(filepath.Join(aside, "b.txt"))
	if readErr != nil || string(kept) != "backup\n" {
		t.Fatalf("aside %q err=%v", kept, readErr)
	}
}

func TestRestoreAsideDropsIdenticalOccupiedCopy(t *testing.T) {
	root := t.TempDir()
	gitDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sub", "b.txt"), []byte("same\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	aside := filepath.Join(gitDir, "elegant-git", "aside", "sub")
	if err := os.MkdirAll(aside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(aside, "b.txt"), []byte("same\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	m := git.NewMemoryRunner()
	m.Outputs["rev-parse --show-toplevel"] = root
	m.Outputs["rev-parse --git-dir"] = gitDir
	git.Use(m)
	t.Cleanup(func() { git.Use(git.RealRunner{}) })

	buf := captureText(t)
	if err := restoreAside(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "Dropped 1 aside copies already in the worktree or history.") {
		t.Fatalf("out=%q", buf.String())
	}
	if _, err := os.Stat(filepath.Join(aside, "b.txt")); !os.IsNotExist(err) {
		t.Fatalf("aside copy remained: %v", err)
	}
	if _, err := os.Stat(filepath.Join(gitDir, "elegant-git", "aside")); !os.IsNotExist(err) {
		t.Fatalf("aside directory remained: %v", err)
	}
	live, err := os.ReadFile(filepath.Join(root, "sub", "b.txt"))
	if err != nil || string(live) != "same\n" {
		t.Fatalf("destination %q err=%v", live, err)
	}
}

func TestRestoreAsideDropsCommittedHistoryCopy(t *testing.T) {
	root := t.TempDir()
	gitDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "kept"), []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	aside := filepath.Join(gitDir, "elegant-git", "aside")
	if err := os.MkdirAll(aside, 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(aside, "kept")
	if err := os.WriteFile(src, []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	resolvedGitDir, err := filepath.EvalSymlinks(gitDir)
	if err != nil {
		t.Fatal(err)
	}
	resolvedSrc := filepath.Join(resolvedGitDir, "elegant-git", "aside", "kept")

	m := git.NewMemoryRunner()
	m.Outputs["rev-parse --show-toplevel"] = root
	m.Outputs["rev-parse --git-dir"] = gitDir
	m.Outputs["-C "+root+" hash-object --path=kept "+resolvedSrc] = "blob-old\n"
	m.Outputs["-C "+root+" log -1 --find-object=blob-old HEAD -- :(top,literal)kept"] = "abc123\n"
	git.Use(m)
	t.Cleanup(func() { git.Use(git.RealRunner{}) })

	buf := captureText(t)
	if err := restoreAside(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "Dropped 1 aside copies already in the worktree or history.") {
		t.Fatalf("out=%q", buf.String())
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatalf("aside copy remained: %v", err)
	}
}

func TestRestoreAsideRemovesEmptyFoldersAfterDrop(t *testing.T) {
	root := t.TempDir()
	gitDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "nested", "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "kept.txt"), []byte("live\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	aside := filepath.Join(gitDir, "elegant-git", "aside")
	nested := filepath.Join(aside, "nested")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(aside, "kept.txt"), []byte("other\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	m := git.NewMemoryRunner()
	m.Outputs["rev-parse --show-toplevel"] = root
	m.Outputs["rev-parse --git-dir"] = gitDir
	git.Use(m)
	t.Cleanup(func() { git.Use(git.RealRunner{}) })

	err := restoreAside()
	if err == nil || !strings.Contains(err.Error(), filepath.Join("aside", "kept.txt")) {
		t.Fatalf("err=%v", err)
	}
	if _, statErr := os.Stat(filepath.Join(nested, "a.txt")); !os.IsNotExist(statErr) {
		t.Fatalf("dropped copy remained: %v", statErr)
	}
	if _, statErr := os.Stat(nested); !os.IsNotExist(statErr) {
		t.Fatalf("empty nested dir remained: %v", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(aside, "kept.txt")); statErr != nil {
		t.Fatalf("kept copy missing: %v", statErr)
	}
}

func TestRestoreAsideRefusesWhenParentIsFile(t *testing.T) {
	root := t.TempDir()
	gitDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a"), []byte("file\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	aside := filepath.Join(gitDir, "elegant-git", "aside", "a")
	if err := os.MkdirAll(aside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(aside, "b"), []byte("backup\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	m := git.NewMemoryRunner()
	m.Outputs["rev-parse --show-toplevel"] = root
	m.Outputs["rev-parse --git-dir"] = gitDir
	git.Use(m)
	t.Cleanup(func() { git.Use(git.RealRunner{}) })

	err := restoreAside()
	if err == nil || !strings.Contains(err.Error(), "not a directory") || !strings.Contains(err.Error(), "Recovery is required") {
		t.Fatalf("err=%v", err)
	}
	if strings.Contains(err.Error(), "not a directory:") {
		t.Fatalf("raw lstat error leaked: %v", err)
	}
	kept, readErr := os.ReadFile(filepath.Join(aside, "b"))
	if readErr != nil || string(kept) != "backup\n" {
		t.Fatalf("aside %q err=%v", kept, readErr)
	}
}

func TestRestoreAsideLeavesEarlierFilesWhenALaterDestinationExists(t *testing.T) {
	root := t.TempDir()
	gitDir := t.TempDir()
	aside := filepath.Join(gitDir, "elegant-git", "aside")
	if err := os.MkdirAll(aside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(aside, "a.txt"), []byte("aside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(aside, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(aside, "sub", "b.txt"), []byte("aside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sub", "b.txt"), []byte("live\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	m := git.NewMemoryRunner()
	m.Outputs["rev-parse --show-toplevel"] = root
	m.Outputs["rev-parse --git-dir"] = gitDir
	git.Use(m)
	t.Cleanup(func() { git.Use(git.RealRunner{}) })

	if err := restoreAside(); err == nil {
		t.Fatal("expected occupied destination to be refused")
	}
	if _, err := os.Stat(filepath.Join(root, "a.txt")); !os.IsNotExist(err) {
		t.Fatalf("a.txt was restored despite a later collision: %v", err)
	}
	if _, err := os.Stat(filepath.Join(aside, "a.txt")); err != nil {
		t.Fatalf("a.txt left the aside: %v", err)
	}
}

func TestRestoreAsideRefusesSymlinkedDestinationParent(t *testing.T) {
	root := t.TempDir()
	gitDir := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "collision")); err != nil {
		t.Fatal(err)
	}
	asideDir := filepath.Join(gitDir, "elegant-git", "aside", "collision")
	if err := os.MkdirAll(asideDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(asideDir, "payload"), []byte("backup\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	m := git.NewMemoryRunner()
	m.Outputs["rev-parse --show-toplevel"] = root
	m.Outputs["rev-parse --git-dir"] = gitDir
	git.Use(m)
	t.Cleanup(func() { git.Use(git.RealRunner{}) })

	err := restoreAside()
	if err == nil || !strings.Contains(err.Error(), "symlink") || !strings.Contains(err.Error(), "Recovery is required") {
		t.Fatalf("err=%v", err)
	}
	kept, readErr := os.ReadFile(filepath.Join(asideDir, "payload"))
	if readErr != nil || string(kept) != "backup\n" {
		t.Fatalf("aside %q err=%v", kept, readErr)
	}
	if _, statErr := os.Stat(filepath.Join(outside, "payload")); !os.IsNotExist(statErr) {
		t.Fatalf("backup left the worktree: %v", statErr)
	}
}

func TestRestoreAsideRefusesPathTraversal(t *testing.T) {
	root := t.TempDir()
	err := checkAsideDestination(root, filepath.Join(root, ".git", "elegant-git", "aside"), "../payload")
	if err == nil || !strings.Contains(err.Error(), "leaves the worktree") {
		t.Fatalf("err=%v", err)
	}
}

func TestRestoreAsideRestoresIntoRealDirectory(t *testing.T) {
	root := t.TempDir()
	gitDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "collision"), 0o755); err != nil {
		t.Fatal(err)
	}
	asideDir := filepath.Join(gitDir, "elegant-git", "aside", "collision")
	if err := os.MkdirAll(asideDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(asideDir, "payload"), []byte("backup\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	m := git.NewMemoryRunner()
	m.Outputs["rev-parse --show-toplevel"] = root
	m.Outputs["rev-parse --git-dir"] = gitDir
	git.Use(m)
	t.Cleanup(func() { git.Use(git.RealRunner{}) })

	if err := restoreAside(); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(root, "collision", "payload"))
	if err != nil || string(got) != "backup\n" {
		t.Fatalf("restored %q err=%v", got, err)
	}
	if _, err := os.Stat(filepath.Join(asideDir, "payload")); !os.IsNotExist(err) {
		t.Fatalf("aside copy remained: %v", err)
	}
}

func TestRestoreAsideRollsBackWhenADirectoryIsNotWritable(t *testing.T) {
	root := t.TempDir()
	gitDir := t.TempDir()
	blocked := filepath.Join(root, "blocked")
	if err := os.MkdirAll(blocked, 0o755); err != nil {
		t.Fatal(err)
	}
	asideA := filepath.Join(gitDir, "elegant-git", "aside", "a")
	asideB := filepath.Join(gitDir, "elegant-git", "aside", "blocked")
	if err := os.MkdirAll(asideA, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(asideB, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(asideA, "payload"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(asideB, "payload"), []byte("b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(blocked, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(blocked, 0o755) })

	m := git.NewMemoryRunner()
	m.Outputs["rev-parse --show-toplevel"] = root
	m.Outputs["rev-parse --git-dir"] = gitDir
	git.Use(m)
	t.Cleanup(func() { git.Use(git.RealRunner{}) })

	if err := restoreAside(); err == nil {
		t.Fatal("expected restore to stop")
	}
	if _, err := os.Stat(filepath.Join(root, "a", "payload")); !os.IsNotExist(err) {
		t.Fatalf("partial restore left a/payload: %v", err)
	}
	keptA, err := os.ReadFile(filepath.Join(asideA, "payload"))
	if err != nil || string(keptA) != "a\n" {
		t.Fatalf("a aside %q err=%v", keptA, err)
	}
	keptB, err := os.ReadFile(filepath.Join(asideB, "payload"))
	if err != nil || string(keptB) != "b\n" {
		t.Fatalf("b aside %q err=%v", keptB, err)
	}
}

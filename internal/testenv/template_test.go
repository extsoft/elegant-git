package testenv

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestTemplateRewiresRemoteAndKeepsCopiesIndependent(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is unavailable")
	}
	var builds atomic.Int32
	build := func(dir string) error {
		builds.Add(1)
		work := filepath.Join(dir, "work")
		origin := filepath.Join(dir, "origin.git")
		if err := os.MkdirAll(work, 0o755); err != nil {
			return err
		}
		if err := runGit(work, "init", "-q", "-b", "main"); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(work, "f"), []byte("base\n"), 0o644); err != nil {
			return err
		}
		if err := runGit(work, "add", "f"); err != nil {
			return err
		}
		if err := runGit(work, "commit", "-q", "-m", "base"); err != nil {
			return err
		}
		if err := runGit(dir, "init", "--bare", "-q", "-b", "main", origin); err != nil {
			return err
		}
		if err := runGit(work, "remote", "add", "origin", origin); err != nil {
			return err
		}
		return runGit(work, "push", "-q", "-u", "origin", "HEAD:main")
	}

	first := Template(t, "remote-pair", build)
	second := Template(t, "remote-pair", build)
	if builds.Load() != 1 {
		t.Fatalf("builds=%d", builds.Load())
	}
	if first == second {
		t.Fatal("copies share a directory")
	}
	assertRewired(t, first)
	assertRewired(t, second)
	if err := os.WriteFile(filepath.Join(first, "work", "f"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(second, "work", "f"))
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "base\n" {
		t.Fatalf("second copy changed: %q", body)
	}
	templateFile := filepath.Join(preparedRoot, "templates", "remote-pair", "work", "f")
	original, err := os.ReadFile(templateFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(original) != "base\n" {
		t.Fatalf("template changed: %q", original)
	}
}

func TestTemplateCleanStatusAfterCopy(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is unavailable")
	}
	dir := Template(t, "clean-repo", func(dir string) error {
		if err := runGit(dir, "init", "-q", "-b", "main"); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "f"), []byte("base\n"), 0o644); err != nil {
			return err
		}
		if err := runGit(dir, "add", "f"); err != nil {
			return err
		}
		return runGit(dir, "commit", "-q", "-m", "base")
	})
	out := gitOut(t, dir, "status", "--porcelain")
	if out != "" {
		t.Fatalf("status %q", out)
	}
	if strings.Contains(gitOut(t, dir, "rev-parse", "--show-toplevel"), preparedRoot) {
		t.Fatal("copy still points at the template root")
	}
}

func TestRequireMergeTreeRunsOnce(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is unavailable")
	}
	RequireMergeTree(t)
	RequireMergeTree(t)
}

func assertRewired(t *testing.T, root string) {
	t.Helper()
	work := filepath.Join(root, "work")
	origin := filepath.Join(root, "origin.git")
	got := gitOut(t, work, "remote", "get-url", "origin")
	if !samePath(t, got, origin) {
		t.Fatalf("origin %q want %q", got, origin)
	}
	if strings.Contains(got, filepath.Join(preparedRoot, "templates")) {
		t.Fatalf("remote still points at the template: %s", got)
	}
	text := readRepoText(t, work)
	if strings.Contains(text, filepath.Join(preparedRoot, "templates")) {
		t.Fatalf("copy keeps a template path:\n%s", text)
	}
	status := gitOut(t, work, "status", "--porcelain")
	if status != "" {
		t.Fatalf("status %q", status)
	}
}

func readRepoText(t *testing.T, work string) string {
	t.Helper()
	cfg, err := os.ReadFile(filepath.Join(work, ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	return string(cfg)
}

func samePath(t *testing.T, a, b string) bool {
	t.Helper()
	ar, aerr := filepath.EvalSymlinks(a)
	br, berr := filepath.EvalSymlinks(b)
	if aerr != nil || berr != nil {
		return a == b
	}
	return ar == br
}

func runGit(dir string, args ...string) error {
	cmd := Command(dir, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("git %s: %w\n%s", strings.Join(args, " "), err, out)
	}
	return nil
}

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := Command(dir, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

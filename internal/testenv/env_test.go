package testenv

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestMain(m *testing.M) {
	Main(m)
}

func TestCheckOutsideRepoPassesHere(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is unavailable")
	}
	if err := checkOutsideRepo(); err != nil {
		t.Fatal(err)
	}
}

func TestCheckOutsideRepoDetectsRepository(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is unavailable")
	}
	dir := t.TempDir()
	cmd := exec.Command("git", "init", "-q", "-b", "main", dir)
	Isolate(cmd)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("init: %v\n%s", err, out)
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(wd) })
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	if err := checkOutsideRepo(); err == nil {
		t.Fatal("expected rev-parse to see the temporary repository")
	}
}

func TestScrubDropsRepoKeys(t *testing.T) {
	got := Scrub([]string{"PATH=/bin", "GIT_DIR=/repo/.git", "GIT_PREFIX=docs/", "HOME=/tmp/home"})
	if strings.Join(got, "\n") != "PATH=/bin\nHOME=/tmp/home" {
		t.Fatalf("got %q", got)
	}
}

func TestEnvironOverrideReplacesKey(t *testing.T) {
	t.Setenv("ELEGANT_GIT_STATE_FILE", "from-process")
	got := Environ("ELEGANT_GIT_STATE_FILE=from-caller", "EG_EXTRA=1")
	state := 0
	extra := 0
	for _, entry := range got {
		switch entry {
		case "ELEGANT_GIT_STATE_FILE=from-process":
			t.Fatal("process value survived")
		case "ELEGANT_GIT_STATE_FILE=from-caller":
			state++
		case "EG_EXTRA=1":
			extra++
		}
		if strings.HasPrefix(entry, "GIT_DIR=") {
			t.Fatalf("repo key kept: %s", entry)
		}
	}
	if state != 1 || extra != 1 {
		t.Fatalf("state=%d extra=%d", state, extra)
	}
}

func TestRepoIgnoresInheritedGitDir(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is unavailable")
	}
	t.Setenv("GIT_DIR", t.TempDir())
	r := Repo(t)
	if got := r.Git("rev-parse", "--is-inside-work-tree"); got != "true" {
		t.Fatalf("got %q", got)
	}
	if gitDir := r.Git("rev-parse", "--absolute-git-dir"); !strings.Contains(gitDir, r.Dir) {
		t.Fatalf("git dir %s not under %s", gitDir, r.Dir)
	}
}

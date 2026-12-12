package git

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestRepoFactArgsMatchComponents(t *testing.T) {
	flat := []string{"rev-parse"}
	for _, component := range repoFactComponents {
		if len(component) == 0 || component[0] != "rev-parse" {
			t.Fatalf("component %v", component)
		}
		flat = append(flat, component[1:]...)
	}
	if !slices.Equal(flat, repoFactArgs) {
		t.Fatalf("args %v components %v", repoFactArgs, flat)
	}
	if repoFactArgs[len(repoFactArgs)-1] != "--show-toplevel" {
		t.Fatalf("show-toplevel must be last, args %v", repoFactArgs)
	}
}

func TestLayoutChangingCommands(t *testing.T) {
	for _, args := range [][]string{
		{"init"},
		{"init", "--bare"},
		{"clone", "a", "b"},
		{"-C", "dir", "init"},
		{"--bare", "init"},
		{"worktree", "add", "wt"},
		{"worktree", "remove", "wt"},
		{"-C", "dir", "worktree", "add", "-q", "wt"},
	} {
		if !layoutChanging(args) {
			t.Fatalf("expected layout change: %v", args)
		}
	}
	for _, args := range [][]string{
		{"status"},
		{"rev-parse", "--git-dir"},
		{"worktree", "list"},
		{"worktree", "lock", "wt"},
		{"commit", "-m", "x"},
	} {
		if layoutChanging(args) {
			t.Fatalf("not a layout change: %v", args)
		}
	}
}

func TestMemoryRunnerAnswersBatchedRevParse(t *testing.T) {
	m := NewMemoryRunner()
	m.Outputs["rev-parse --show-toplevel"] = "/repo"
	m.Outputs["rev-parse --git-dir"] = "/repo/.git"
	m.Outputs["rev-parse --git-common-dir"] = "/repo/.git"
	m.Outputs["rev-parse --is-bare-repository"] = "false"
	m.Outputs["rev-parse --git-path BISECT_LOG"] = "/repo/.git/BISECT_LOG"
	out, err := m.Output(repoFactArgs...)
	if err != nil {
		t.Fatal(err)
	}
	lines := splitFactLines(out)
	if len(lines) != len(repoFactComponents) {
		t.Fatalf("lines %q", lines)
	}
	if lines[0] != "/repo/.git" || lines[1] != "/repo/.git" || lines[2] != "false" || lines[8] != "/repo/.git/BISECT_LOG" || lines[9] != "/repo" {
		t.Fatalf("lines %q", lines)
	}
	if len(m.Calls) != 1 || !slices.Equal(m.Calls[0].Args, repoFactArgs) {
		t.Fatalf("calls %+v", m.Calls)
	}

	m.FailOn["rev-parse --show-toplevel"] = exec.ErrNotFound
	out, err = m.composeRepoFacts()
	if err == nil || len(splitFactLines(out)) != len(repoFactComponents)-1 {
		t.Fatalf("out %q err %v", out, err)
	}
}

func TestMinimumGitBatchesRevParse(t *testing.T) {
	Use(RealRunner{})
	t.Cleanup(func() { Use(RealRunner{}) })
	if MinVersion != "2.40.0" {
		t.Fatalf("MinVersion=%s, want 2.40.0", MinVersion)
	}
	if err := Check(); err != nil {
		t.Fatal(err)
	}
	repo := committedRepo(t)
	useReal(t, repo)
	stdout, stderr, err := outputSplit(repoFactArgs...)
	if err != nil || strings.TrimSpace(stderr) != "" {
		t.Fatalf("err=%v stderr=%q stdout=%q", err, stderr, stdout)
	}
	lines := splitFactLines(stdout)
	if len(lines) != len(repoFactComponents) {
		t.Fatalf("lines %q", lines)
	}
	for i, component := range repoFactComponents {
		got, gerr := combinedRev(component...)
		if gerr != nil || got != trimFact(lines[i]) {
			t.Fatalf("%v batch %q separate %q err %v", component, lines[i], got, gerr)
		}
	}
	top, terr := ShowToplevel()
	bare, berr := BareRepository()
	dir, derr := GitDir()
	common, cerr := GitCommonDir()
	if terr != nil || berr != nil || derr != nil || cerr != nil {
		t.Fatalf("top %v bare %v dir %v common %v", terr, berr, derr, cerr)
	}
	if top != trimFact(lines[9]) || strings.TrimSpace(bare) != "false" || dir != trimFact(lines[0]) || common != trimFact(lines[1]) {
		t.Fatalf("cached top %q bare %q dir %q common %q lines %q", top, bare, dir, common, lines)
	}
	again, err := ShowToplevel()
	if err != nil || again != top {
		t.Fatalf("again %q %v", again, err)
	}

	sub := filepath.Join(repo, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	// The ceiling is the parent of the repository. A ceiling at the repository
	// itself stops the walk before .git is found from a subdirectory.
	ceiling, err := filepath.EvalSymlinks(filepath.Dir(repo))
	if err != nil {
		t.Fatal(err)
	}
	subReal, err := filepath.EvalSymlinks(sub)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CEILING_DIRECTORIES", ceiling)
	t.Chdir(subReal)
	Use(RealRunner{})
	subDir, err := GitDir()
	sep, serr := combinedRev("rev-parse", "--git-dir")
	if err != nil || serr != nil || subDir != sep {
		t.Fatalf("subdir git dir %q (%v) separate %q (%v)", subDir, err, sep, serr)
	}
	subTop, err := ShowToplevel()
	sepTop, serr := combinedRev("rev-parse", "--show-toplevel")
	if err != nil || serr != nil || subTop != sepTop || subTop != top {
		t.Fatalf("subdir top %q (%v) separate %q (%v) parent %q", subTop, err, sepTop, serr, top)
	}
}

func TestBareRepoFactsKeepOtherQueries(t *testing.T) {
	Use(RealRunner{})
	t.Cleanup(func() { Use(RealRunner{}) })
	dir := t.TempDir()
	gitAt(t, dir, "init", "--bare", "-q", dir)
	useReal(t, dir)
	stdout, stderr, err := outputSplit(repoFactArgs...)
	lines := splitFactLines(stdout)
	if err == nil || len(lines) != len(repoFactComponents)-1 || !strings.Contains(stderr, "work tree") {
		t.Fatalf("err=%v stderr=%q lines=%q", err, stderr, lines)
	}
	top, terr := ShowToplevel()
	sep, serr := combinedRev("rev-parse", "--show-toplevel")
	if terr == nil || serr == nil || top != sep || !strings.Contains(top, "work tree") {
		t.Fatalf("top %q err %v separate %q err %v", top, terr, sep, serr)
	}
	bare, berr := BareRepository()
	gitDir, derr := GitDir()
	common, cerr := GitCommonDir()
	if berr != nil || derr != nil || cerr != nil || strings.TrimSpace(bare) != "true" || strings.TrimSpace(gitDir) == "" || strings.TrimSpace(common) == "" {
		t.Fatalf("bare %q %v dir %q %v common %q %v", bare, berr, gitDir, derr, common, cerr)
	}
	sepBare, serr := combinedRev("rev-parse", "--is-bare-repository")
	sepDir, derr2 := combinedRev("rev-parse", "--git-dir")
	if serr != nil || derr2 != nil || strings.TrimSpace(bare) != sepBare || gitDir != sepDir {
		t.Fatalf("bare %q/%q dir %q/%q", bare, sepBare, gitDir, sepDir)
	}
	path, perr, ok := CachedGitPath("MERGE_HEAD")
	sepPath, serr := combinedRev("rev-parse", "--git-path", "MERGE_HEAD")
	if !ok || perr != nil || serr != nil || path != sepPath {
		t.Fatalf("path %q %v ok %v separate %q %v", path, perr, ok, sepPath, serr)
	}
}

func TestRepoFactsFollowCheckout(t *testing.T) {
	Use(RealRunner{})
	t.Cleanup(func() { Use(RealRunner{}) })
	a := committedRepo(t)
	b := committedRepo(t)
	useReal(t, a)
	topA, err := ShowToplevel()
	if err != nil {
		t.Fatal(err)
	}
	useReal(t, b)
	topB, err := ShowToplevel()
	if err != nil || topB == topA {
		t.Fatalf("b %q a %q err %v", topB, topA, err)
	}
	useReal(t, a)
	again, err := ShowToplevel()
	if err != nil || again != topA {
		t.Fatalf("back %q want %q err %v", again, topA, err)
	}

	mem := NewMemoryRunner()
	mem.Outputs["rev-parse --show-toplevel"] = "/from-memory"
	Use(mem)
	got, err := ShowToplevel()
	if err != nil || got != "/from-memory" {
		t.Fatalf("memory %q %v", got, err)
	}
	Use(RealRunner{})
	useReal(t, a)
	got, err = ShowToplevel()
	if err != nil || got != topA {
		t.Fatalf("after Use %q want %q err %v", got, topA, err)
	}
}

func TestRepoFactsInvalidateOnInitAndClone(t *testing.T) {
	Use(RealRunner{})
	t.Cleanup(func() { Use(RealRunner{}) })

	fresh := t.TempDir()
	useReal(t, fresh)
	if _, err := ShowToplevel(); err == nil {
		t.Fatal("empty directory was a repository")
	}
	if out, err := Output("init", "-q", "-b", "main"); err != nil {
		t.Fatalf("init: %v\n%s", err, out)
	}
	top, err := ShowToplevel()
	sep, serr := combinedRev("rev-parse", "--show-toplevel")
	if err != nil || serr != nil || top != sep {
		t.Fatalf("after init top %q %v separate %q %v", top, err, sep, serr)
	}

	src := committedRepo(t)
	dest := t.TempDir()
	useReal(t, dest)
	if _, err := ShowToplevel(); err == nil {
		t.Fatal("clone destination was a repository")
	}
	if out, err := Output("clone", "-q", src, "."); err != nil {
		t.Fatalf("clone: %v\n%s", err, out)
	}
	top, err = ShowToplevel()
	sep, serr = combinedRev("rev-parse", "--show-toplevel")
	if err != nil || serr != nil || top != sep {
		t.Fatalf("after clone top %q %v separate %q %v", top, err, sep, serr)
	}
}

func TestRepoFactsInvalidateOnWorktreeRemove(t *testing.T) {
	Use(RealRunner{})
	t.Cleanup(func() { Use(RealRunner{}) })
	repo := committedRepo(t)
	wt := filepath.Join(t.TempDir(), "wt")
	useReal(t, repo)
	if out, err := Output("worktree", "add", "-q", wt, "HEAD"); err != nil {
		t.Fatalf("add: %v\n%s", err, out)
	}
	useReal(t, wt)
	linked, err := GitDir()
	if err != nil || !strings.Contains(filepath.ToSlash(linked), "/worktrees/") {
		t.Fatalf("linked git dir %q err %v", linked, err)
	}
	if !filepath.IsAbs(linked) {
		linked, err = filepath.Abs(linked)
		if err != nil {
			t.Fatal(err)
		}
	}
	neutral := t.TempDir()
	useReal(t, neutral)
	t.Setenv("GIT_DIR", linked)
	t.Setenv("GIT_WORK_TREE", wt)
	if _, err := GitDir(); err != nil {
		t.Fatal(err)
	}
	os.Unsetenv("GIT_DIR")
	os.Unsetenv("GIT_WORK_TREE")
	t.Setenv("GIT_CEILING_DIRECTORIES", repo)
	t.Chdir(repo)
	if out, err := Output("worktree", "remove", "--force", wt); err != nil {
		t.Fatalf("remove: %v\n%s", err, out)
	}
	if err := os.Setenv("GIT_DIR", linked); err != nil {
		t.Fatal(err)
	}
	if err := os.Setenv("GIT_WORK_TREE", wt); err != nil {
		t.Fatal(err)
	}
	t.Chdir(neutral)
	if _, err := GitDir(); err == nil {
		t.Fatal("removed worktree still returned a git dir")
	}
}

func useReal(t *testing.T, dir string) {
	t.Helper()
	t.Setenv("GIT_CEILING_DIRECTORIES", dir)
	t.Chdir(dir)
	Use(RealRunner{})
}

func combinedRev(args ...string) (string, error) {
	out, err := outputWithEnv(nil, args...)
	return trimFact(out), err
}

func committedRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	gitAt(t, dir, "init", "-q", "-b", "main")
	path := filepath.Join(dir, "f")
	if err := os.WriteFile(path, []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitAt(t, dir, "add", "f")
	gitAt(t, dir, "commit", "-q", "-m", "a")
	return dir
}

func gitAt(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command(Executable(), args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

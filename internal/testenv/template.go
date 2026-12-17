package testenv

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
)

// preparedRoot is the hermetic temp root from Prepare. Templates are built once
// under it and copied per test.
var preparedRoot string

type templateBuilt struct {
	once sync.Once
	dir  string
	err  error
}

var templateCache sync.Map // name -> *templateBuilt

// Template returns a private copy of the named tree. build runs once per process
// and fills an empty directory. The copy includes .git. Absolute paths that
// pointed inside the original tree are rewritten so a bare remote in the
// template points at the copy, not at the shared original.
func Template(t *testing.T, name string, build func(dir string) error) string {
	t.Helper()
	src, err := ensureTemplate(name, build)
	if err != nil {
		t.Fatalf("testenv template %s: %v", name, err)
	}
	dst := t.TempDir()
	if err := CopyTree(src, dst); err != nil {
		t.Fatalf("testenv template %s: %v", name, err)
	}
	if err := refreshCopiedRepos(dst); err != nil {
		t.Fatalf("testenv template %s: %v", name, err)
	}
	return dst
}

// CopyTree copies src into dst, which must already exist and should be empty.
// Modes, modification times, and symlinks are preserved, including .git.
// Absolute paths inside the tree that pointed at src are rewritten to dst.
func CopyTree(src, dst string) error {
	srcAbs, err := filepath.Abs(src)
	if err != nil {
		return err
	}
	dstAbs, err := filepath.Abs(dst)
	if err != nil {
		return err
	}
	if srcAbs == dstAbs {
		return fmt.Errorf("copy tree %s onto itself", srcAbs)
	}
	info, err := os.Stat(dstAbs)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("copy destination %s is not a directory", dstAbs)
	}
	if err := copyTree(srcAbs, dstAbs); err != nil {
		return err
	}
	return rewriteTreePaths(dstAbs, pathNeedles(srcAbs))
}

func ensureTemplate(name string, build func(dir string) error) (string, error) {
	if err := validTemplateName(name); err != nil {
		return "", err
	}
	if build == nil {
		return "", fmt.Errorf("template %s has no build function", name)
	}
	v, _ := templateCache.LoadOrStore(name, &templateBuilt{})
	built := v.(*templateBuilt)
	built.once.Do(func() {
		if preparedRoot == "" {
			built.err = errors.New("Template requires Prepare")
			return
		}
		dir := filepath.Join(preparedRoot, "templates", name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			built.err = err
			return
		}
		built.dir = dir
		built.err = build(dir)
	})
	if built.err != nil {
		return "", built.err
	}
	return built.dir, nil
}

func validTemplateName(name string) error {
	if name == "" || name == "." || name == ".." || strings.Contains(name, "/") || strings.Contains(name, `\`) {
		return fmt.Errorf("template name %q", name)
	}
	return nil
}

func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := dst
		if rel != "." {
			target = filepath.Join(dst, rel)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		case d.IsDir():
			if rel == "." {
				return nil
			}
			return os.MkdirAll(target, info.Mode().Perm())
		default:
			return copyFile(path, target, info)
		}
	})
}

func copyFile(src, dst string, info fs.FileInfo) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if err := os.Chmod(dst, info.Mode().Perm()); err != nil {
		return err
	}
	return os.Chtimes(dst, info.ModTime(), info.ModTime())
}

func pathNeedles(src string) []string {
	needles := []string{src}
	if real, err := filepath.EvalSymlinks(src); err == nil && real != src {
		needles = append(needles, real)
	}
	sort.Slice(needles, func(i, j int) bool { return len(needles[i]) > len(needles[j]) })
	return needles
}

func rewriteTreePaths(root string, needles []string) error {
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if name == "objects" || name == "pack" {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			next := replaceAbsPaths(link, root, needles)
			if next == link {
				return nil
			}
			if err := os.Remove(path); err != nil {
				return err
			}
			return os.Symlink(next, path)
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.ContainsRune(string(body), '\x00') {
			return nil
		}
		text := string(body)
		next := replaceAbsPaths(text, root, needles)
		if next == text {
			return nil
		}
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(next), info.Mode().Perm()); err != nil {
			return err
		}
		return os.Chmod(path, info.Mode().Perm())
	})
}

func replaceAbsPaths(s, dst string, needles []string) string {
	for _, old := range needles {
		s = replacePath(s, old, dst)
	}
	return s
}

func replacePath(s, old, new string) string {
	if old == "" || old == new || !strings.Contains(s, old) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for {
		i := strings.Index(s, old)
		if i < 0 {
			b.WriteString(s)
			return b.String()
		}
		end := i + len(old)
		if end < len(s) && !pathBoundary(s[end]) {
			b.WriteString(s[:end])
			s = s[end:]
			continue
		}
		b.WriteString(s[:i])
		b.WriteString(new)
		s = s[end:]
	}
}

func pathBoundary(c byte) bool {
	switch c {
	case '/', '\\', '"', '\'', ' ', '\n', '\t', '\r', ':':
		return true
	default:
		return false
	}
}

// refreshCopiedRepos rewrites index stat info so a copied repository is not
// dirty solely because the copy has new inodes. A content change still exits
// as a content change. Bare repositories and repos without an index are left
// alone.
func refreshCopiedRepos(root string) error {
	if err := refreshRepo(root); err != nil {
		return err
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() || entry.Name() == ".git" {
			continue
		}
		if err := refreshRepo(filepath.Join(root, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}

func refreshRepo(dir string) error {
	gitPath := filepath.Join(dir, ".git")
	st, err := os.Lstat(gitPath)
	if err != nil {
		return nil
	}
	gitDir := gitPath
	if !st.IsDir() {
		body, err := os.ReadFile(gitPath)
		if err != nil {
			return err
		}
		line := strings.TrimSpace(strings.TrimPrefix(string(body), "gitdir:"))
		if !filepath.IsAbs(line) {
			line = filepath.Join(dir, line)
		}
		gitDir = line
	}
	cfg, err := os.ReadFile(filepath.Join(gitDir, "config"))
	if err != nil {
		return err
	}
	if strings.Contains(string(cfg), "bare = true") {
		return nil
	}
	if _, err := os.Stat(filepath.Join(gitDir, "index")); err != nil {
		return nil
	}
	cmd := Command(dir, "update-index", "-q", "--refresh")
	err = cmd.Run()
	if err == nil {
		return nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return nil
	}
	return fmt.Errorf("git update-index --refresh in %s: %w", dir, err)
}

var (
	mergeTreeOnce sync.Once
	mergeTreeErr  error
)

// RequireMergeTree fails the test when this process's git lacks
// merge-tree --write-tree and --merge-base. The probe runs once per process.
func RequireMergeTree(t *testing.T) {
	t.Helper()
	mergeTreeOnce.Do(func() {
		out, _ := exec.Command("git", "merge-tree", "-h").CombinedOutput()
		help := string(out)
		if !strings.Contains(help, "--write-tree") || !strings.Contains(help, "merge-base") {
			mergeTreeErr = fmt.Errorf("required Git 2.40 interface merge-tree --write-tree --merge-base is missing")
		}
	})
	if mergeTreeErr != nil {
		t.Fatal(mergeTreeErr)
	}
}

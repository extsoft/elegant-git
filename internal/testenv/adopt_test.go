package testenv_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPackagesAdoptTestenv(t *testing.T) {
	root, err := moduleRoot()
	if err != nil {
		t.Fatal(err)
	}
	missing, err := missingTestenv(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(missing) != 0 {
		t.Fatalf("packages without testenv.Main or testenv.Run:\n%s", strings.Join(missing, "\n"))
	}
}

func TestMissingTestenvReportsAPackageWithoutTheCall(t *testing.T) {
	root := t.TempDir()
	mainCall := "testenv." + "Main(m)"
	runCall := "testenv." + "Run(m)"
	writeTestFile(t, root, "internal/ok/ok_test.go", "package ok\n\nfunc TestMain(m *testing.M) {\n\t"+mainCall+"\n}\n")
	writeTestFile(t, root, "internal/nope/nope_test.go", "package nope\n\nfunc TestNope(t *testing.T) {}\n")
	writeTestFile(t, root, "internal/ext/ext_test.go", "package ok_test\n\nfunc TestExt(t *testing.T) {}\n")
	writeTestFile(t, root, "internal/ext/main_test.go", "package ok\n\nfunc TestMain(m *testing.M) {\n\t"+mainCall+"\n}\n")
	writeTestFile(t, root, "cmd/eg/main_test.go", "package main\n\nfunc TestMain(m *testing.M) {\n\t"+runCall+"\n}\n")
	missing, err := missingTestenv(root)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(missing, "\n") != "internal/nope (nope)" {
		t.Fatalf("missing %q", missing)
	}
}

func TestMentionWithoutCallDoesNotAdopt(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, root, "internal/nope/nope_test.go", `package nope

// testenv.Main(m) in a comment does not count.
func TestMain(m *testing.M) {
	_ = "testenv.Run(m)"
	m.Run()
}
`)
	missing, err := missingTestenv(root)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(missing, "\n") != "internal/nope (nope)" {
		t.Fatalf("missing %q", missing)
	}
}

func TestOnlySlowPackagesShard(t *testing.T) {
	root, err := moduleRoot()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		"internal/cli/work/main_test.go": true,
		"internal/cli/repo/main_test.go": true,
		"internal/pipe/main_test.go":     true,
	}
	found := map[string]bool{}
	err = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			if info.Name() == ".git" || info.Name() == "dist" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if strings.HasPrefix(rel, "internal/testenv/") {
			return nil
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(body), "testenv.Shards(") {
			found[rel] = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != len(want) {
		t.Fatalf("sharded files %v, want %v", found, want)
	}
	for rel := range want {
		if !found[rel] {
			t.Errorf("%s does not enable sharding", rel)
		}
		body, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(body), "testenv.Shards(8)") {
			t.Errorf("%s does not use 8 shards", rel)
		}
	}
}

func TestModuleRootRejectsTrimpath(t *testing.T) {
	_, err := moduleRootFrom("scan_test.go")
	if !errors.Is(err, errTrimpath) {
		t.Fatal(err)
	}
}

func writeTestFile(t *testing.T, root, rel, body string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func moduleRoot() (string, error) {
	file, ok := callerFile()
	if !ok {
		return "", errNoModule
	}
	return moduleRootFrom(file)
}

func moduleRootFrom(file string) (string, error) {
	if !filepath.IsAbs(file) {
		return "", errTrimpath
	}
	dir := filepath.Dir(file)
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errNoModule
		}
		dir = parent
	}
}

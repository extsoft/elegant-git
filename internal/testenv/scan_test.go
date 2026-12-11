package testenv_test

import (
	"bufio"
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

var (
	errNoModule = fmt.Errorf("testenv: go.mod not found")
	errTrimpath = fmt.Errorf("testenv: module root is unavailable because the test binary was built with -trimpath")
)

func callerFile() (string, bool) {
	_, file, _, ok := runtime.Caller(1)
	return file, ok
}

func missingTestenv(root string) ([]string, error) {
	var missing []string
	for _, tree := range []string{"cmd", "internal"} {
		base := filepath.Join(root, tree)
		info, err := os.Stat(base)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		if !info.IsDir() {
			continue
		}
		err = filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() {
				return nil
			}
			pkgs, err := testPackages(path)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			names := make([]string, 0, len(pkgs))
			for name := range pkgs {
				names = append(names, name)
			}
			sort.Strings(names)
			for _, name := range names {
				if adoptsTestenv(name, pkgs[name]) {
					continue
				}
				if baseName, ok := strings.CutSuffix(name, "_test"); ok {
					if files, ok := pkgs[baseName]; ok && adoptsTestenv(baseName, files) {
						continue
					}
				}
				missing = append(missing, rel+" ("+name+")")
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	sort.Strings(missing)
	return missing, nil
}

func testPackages(dir string) (map[string][][]byte, error) {
	matches, err := filepath.Glob(filepath.Join(dir, "*_test.go"))
	if err != nil {
		return nil, err
	}
	pkgs := map[string][][]byte{}
	for _, path := range matches {
		body, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		name, err := packageName(body)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		pkgs[name] = append(pkgs[name], body)
	}
	return pkgs, nil
}

func packageName(body []byte) (string, error) {
	f, err := parser.ParseFile(token.NewFileSet(), "pkg_test.go", body, parser.PackageClauseOnly)
	if err == nil && f.Name != nil && f.Name.Name != "" {
		return f.Name.Name, nil
	}
	sc := bufio.NewScanner(bytes.NewReader(body))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "//") {
			continue
		}
		rest, ok := strings.CutPrefix(line, "package ")
		if !ok {
			return "", fmt.Errorf("package clause not found")
		}
		name, _, _ := strings.Cut(rest, " ")
		if name == "" {
			return "", fmt.Errorf("empty package name")
		}
		return name, nil
	}
	if scanErr := sc.Err(); scanErr != nil {
		return "", scanErr
	}
	return "", fmt.Errorf("package clause not found")
}

func adoptsTestenv(pkg string, files [][]byte) bool {
	for _, body := range files {
		if testMainCallsTestenv(pkg, body) {
			return true
		}
	}
	return false
}

func testMainCallsTestenv(pkg string, body []byte) bool {
	f, err := parser.ParseFile(token.NewFileSet(), "scan_test.go", body, 0)
	if err != nil {
		return false
	}
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name == nil || fn.Name.Name != "TestMain" || fn.Body == nil || !isTestingM(fn) {
			continue
		}
		if callsEntry(pkg, fn.Body) {
			return true
		}
	}
	return false
}

func isTestingM(fn *ast.FuncDecl) bool {
	if fn.Type.Params == nil || len(fn.Type.Params.List) != 1 {
		return false
	}
	field := fn.Type.Params.List[0]
	star, ok := field.Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := star.X.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == "testing" && sel.Sel.Name == "M"
}

func callsEntry(pkg string, body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if isEntryCall(pkg, call.Fun) {
			found = true
			return false
		}
		return true
	})
	return found
}

func isEntryCall(pkg string, fun ast.Expr) bool {
	switch e := fun.(type) {
	case *ast.SelectorExpr:
		id, ok := e.X.(*ast.Ident)
		if !ok || id.Name != "testenv" {
			return false
		}
		return e.Sel.Name == "Main" || e.Sel.Name == "Run"
	case *ast.Ident:
		return pkg == "testenv" && (e.Name == "Main" || e.Name == "Run")
	default:
		return false
	}
}

// Command benchtool is the sandboxed benchmark helper.
// Linked as git, it logs the call and execs the real binary.
// Subcommands now and analyze time runs and print the report.
// It lives under .config so the go tool does not treat it as a package.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func main() {
	if filepath.Base(os.Args[0]) == "git" {
		cmdTrace()
		return
	}
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "now":
		fmt.Println(time.Now().UnixNano())
	case "analyze":
		os.Exit(cmdAnalyze(os.Args[2:]))
	case "weights":
		os.Exit(cmdWeights(os.Args[2:]))
	default:
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `Usage:
  benchtool now
  benchtool analyze [flags]
  benchtool weights --json FILE --out FILE
When argv0 is git, logs the call and execs EG_GIT_REAL.
`)
}

func cmdTrace() {
	real := os.Getenv("EG_GIT_REAL")
	if real == "" {
		fmt.Fprintln(os.Stderr, "bench: EG_GIT_REAL is unset")
		os.Exit(127)
	}
	if logPath := os.Getenv("EG_GIT_TRACE_LOG"); logPath != "" {
		appendCall(logPath)
	}
	argv := append([]string{real}, os.Args[1:]...)
	if err := syscall.Exec(real, argv, os.Environ()); err != nil {
		fmt.Fprintf(os.Stderr, "bench: exec git: %v\n", err)
		os.Exit(127)
	}
}

func appendCall(logPath string) {
	cwd, err := os.Getwd()
	if err != nil {
		cwd = ""
	}
	gitDir := os.Getenv("GIT_DIR")
	workTree := os.Getenv("GIT_WORK_TREE")
	// -C and --git-dir aim git at a directory other than the process cwd.
	cwd, gitDir, workTree = effectiveGit(cwd, gitDir, workTree, os.Args[1:])
	args := strings.Join(os.Args[1:], " ")
	args = strings.NewReplacer("\n", " ", "\t", " ").Replace(args)
	line := strings.Join([]string{
		time.Now().UTC().Format(time.RFC3339Nano),
		cwd,
		gitDir,
		workTree,
		args,
	}, "\t") + "\n"
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bench: git trace log: %v\n", err)
		return
	}
	defer f.Close()
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
	defer func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }()
	if _, err := io.WriteString(f, line); err != nil {
		fmt.Fprintf(os.Stderr, "bench: git trace log: %v\n", err)
	}
}

// effectiveGit applies git's global -C, --git-dir, and --work-tree before the subcommand.
func effectiveGit(cwd, gitDir, workTree string, argv []string) (string, string, string) {
	var dirs []string
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		switch {
		case a == "--":
			i = len(argv)
		case a == "-C" && i+1 < len(argv):
			dirs = append(dirs, argv[i+1])
			i++
		case strings.HasPrefix(a, "-C") && len(a) > 2:
			dirs = append(dirs, a[2:])
		case a == "--git-dir" && i+1 < len(argv):
			gitDir = argv[i+1]
			i++
		case strings.HasPrefix(a, "--git-dir="):
			gitDir = strings.TrimPrefix(a, "--git-dir=")
		case a == "--work-tree" && i+1 < len(argv):
			workTree = argv[i+1]
			i++
		case strings.HasPrefix(a, "--work-tree="):
			workTree = strings.TrimPrefix(a, "--work-tree=")
		case a == "-c" && i+1 < len(argv):
			i++
		case strings.HasPrefix(a, "-c"):
		case strings.HasPrefix(a, "-"):
		default:
			i = len(argv)
		}
	}
	for _, dir := range dirs {
		cwd = resolveFrom(cwd, dir)
	}
	if gitDir != "" && !filepath.IsAbs(gitDir) {
		gitDir = resolveFrom(cwd, gitDir)
	}
	if workTree != "" && !filepath.IsAbs(workTree) {
		workTree = resolveFrom(cwd, workTree)
	}
	return cwd, gitDir, workTree
}

func resolveFrom(base, path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	if base == "" {
		return path
	}
	return filepath.Join(base, path)
}

type testEvent struct {
	Time    time.Time
	Action  string
	Package string
	Test    string
	Elapsed float64
	Output  string
}

type span struct {
	pkg   string
	name  string
	start time.Time
	end   time.Time
}

type pkgSpan struct {
	pkg       string
	start     time.Time
	end       time.Time
	firstTest time.Time
}

type runSpec struct {
	index int
	start time.Time
	end   time.Time
	rc    int
	json  string
	err   string
	wall  float64
}

type runReport struct {
	spec      runSpec
	gitCalls  int
	leakCalls int
	leaks     map[string]int
	packages  []namedElapsed
	slowest   []namedElapsed
	fails     []string
	failText  []string
	skips     int
	topLevel  int
}

type namedElapsed struct {
	name    string
	elapsed float64
	action  string
}

func cmdAnalyze(args []string) int {
	fs := flag.NewFlagSet("analyze", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	module := fs.String("module", "", "module path")
	repo := fs.String("repo", "", "sandbox repository")
	logPath := fs.String("log", "", "git call log")
	target := fs.Float64("target", 30, "target median seconds")
	enforce := fs.Bool("enforce", false, "fail when the median misses the target")
	loadFile := fs.String("load-file", "", "load average text")
	repoBefore := fs.String("repo-before", "", "repo snapshot before")
	repoAfter := fs.String("repo-after", "", "repo snapshot after")
	homeBefore := fs.String("home-before", "", "home snapshot before")
	homeAfter := fs.String("home-after", "", "home snapshot after")
	originBefore := fs.String("origin-before", "", "launch repository snapshot before")
	originAfter := fs.String("origin-after", "", "launch repository snapshot after")
	tempRemoved := fs.String("temp-removed", "", "temp entries the run left behind and the bench removed")
	noTrace := fs.Bool("no-trace", false, "timing run without the git tracer")
	var runArgs []string
	fs.Func("run", "index,startNano,endNano,rc,json,err", func(s string) error {
		runArgs = append(runArgs, s)
		return nil
	})
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *module == "" || *repo == "" || *logPath == "" || len(runArgs) == 0 {
		fmt.Fprintln(os.Stderr, "bench: analyze needs --module, --repo, --log, and --run")
		return 2
	}
	if math.IsNaN(*target) || *target < 0 {
		fmt.Fprintln(os.Stderr, "bench: target must be a non-negative number")
		return 2
	}
	repoPath := physical(*repo)
	runs, err := parseRuns(runArgs)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bench: %v\n", err)
		return 2
	}
	calls, err := readCalls(*logPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bench: %v\n", err)
		return 1
	}
	reports := make([]runReport, 0, len(runs))
	for _, spec := range runs {
		report, err := analyzeRun(*module, repoPath, spec, calls)
		if err != nil {
			fmt.Fprintf(os.Stderr, "bench: %v\n", err)
			return 1
		}
		reports = append(reports, report)
	}
	sort.Slice(reports, func(i, j int) bool { return reports[i].spec.index < reports[j].spec.index })
	repoSame, repoDiff, err := compareSnap(*repoBefore, *repoAfter)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bench: repo snapshot: %v\n", err)
		return 1
	}
	homeSame, homeDiff, err := compareSnap(*homeBefore, *homeAfter)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bench: home snapshot: %v\n", err)
		return 1
	}
	originSame, originDiff, err := compareSnap(*originBefore, *originAfter)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bench: origin snapshot: %v\n", err)
		return 1
	}
	removed, err := readLines(*tempRemoved)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bench: temp dir: %v\n", err)
		return 1
	}
	return printReport(reports, calls, repoPath, *target, *enforce, *loadFile, repoSame, repoDiff, homeSame, homeDiff, originSame, originDiff, removed, *noTrace)
}

func readLines(path string) ([]string, error) {
	if path == "" {
		return nil, fmt.Errorf("missing temp cleanup list")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	text := strings.TrimSpace(string(b))
	if text == "" {
		return nil, nil
	}
	return strings.Split(text, "\n"), nil
}

func parseRuns(args []string) ([]runSpec, error) {
	out := make([]runSpec, 0, len(args))
	for _, arg := range args {
		parts := strings.SplitN(arg, ",", 6)
		if len(parts) != 6 {
			return nil, fmt.Errorf("bad --run %q", arg)
		}
		index, err := strconv.Atoi(parts[0])
		if err != nil {
			return nil, fmt.Errorf("bad run index %q", parts[0])
		}
		start, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("bad run start %q", parts[1])
		}
		end, err := strconv.ParseInt(parts[2], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("bad run end %q", parts[2])
		}
		rc, err := strconv.Atoi(parts[3])
		if err != nil {
			return nil, fmt.Errorf("bad run rc %q", parts[3])
		}
		out = append(out, runSpec{
			index: index,
			start: time.Unix(0, start),
			end:   time.Unix(0, end),
			rc:    rc,
			json:  parts[4],
			err:   parts[5],
			wall:  float64(end-start) / 1e9,
		})
	}
	return out, nil
}

type gitCall struct {
	at       time.Time
	cwd      string
	gitDir   string
	workTree string
	args     string
}

func readCalls(path string) ([]gitCall, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	var calls []gitCall
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		parts := strings.SplitN(sc.Text(), "\t", 5)
		if len(parts) < 5 {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, parts[0])
		if err != nil {
			continue
		}
		calls = append(calls, gitCall{
			at:       at,
			cwd:      parts[1],
			gitDir:   parts[2],
			workTree: parts[3],
			args:     parts[4],
		})
	}
	return calls, sc.Err()
}

func analyzeRun(module, repo string, spec runSpec, calls []gitCall) (runReport, error) {
	events, err := readEvents(spec.json)
	if err != nil {
		return runReport{}, err
	}
	spans, pkgs := spansFrom(events)
	report := runReport{spec: spec, leaks: map[string]int{}}
	output := map[string]*strings.Builder{}
	for _, ev := range events {
		if ev.Action != "output" && ev.Action != "build-output" {
			continue
		}
		key := ev.Package + "\x00" + ev.Test
		buf := output[key]
		if buf == nil {
			buf = &strings.Builder{}
			output[key] = buf
		}
		buf.WriteString(ev.Output)
	}
	for _, ev := range events {
		if ev.Action != "fail" && ev.Action != "build-fail" {
			continue
		}
		if ev.Action == "fail" && ev.Test == "" {
			continue
		}
		label := shortPkg(module, ev.Package)
		if ev.Test != "" {
			label += " " + ev.Test
		} else {
			label += " build"
		}
		report.failText = append(report.failText, label+"\n"+tailText(outputText(output, ev.Package, ev.Test), 30))
	}
	for _, ev := range events {
		if ev.Test == "" || (ev.Action != "pass" && ev.Action != "fail" && ev.Action != "skip") {
			continue
		}
		if strings.Contains(ev.Test, "/") {
			if ev.Action == "fail" {
				report.fails = append(report.fails, shortPkg(module, ev.Package)+" "+ev.Test)
			}
			continue
		}
		report.topLevel++
		if ev.Action == "skip" {
			report.skips++
		}
		if ev.Action == "fail" {
			report.fails = append(report.fails, shortPkg(module, ev.Package)+" "+ev.Test)
		}
		report.slowest = append(report.slowest, namedElapsed{
			name:    shortPkg(module, ev.Package) + " " + ev.Test,
			elapsed: ev.Elapsed,
			action:  ev.Action,
		})
	}
	pkgElapsed := map[string]namedElapsed{}
	for _, ev := range events {
		if ev.Test == "" && (ev.Action == "pass" || ev.Action == "fail" || ev.Action == "skip") {
			pkgElapsed[ev.Package] = namedElapsed{
				name:    shortPkg(module, ev.Package),
				elapsed: ev.Elapsed,
				action:  ev.Action,
			}
		}
	}
	for _, item := range pkgElapsed {
		report.packages = append(report.packages, item)
	}
	sort.Slice(report.packages, func(i, j int) bool {
		return report.packages[i].elapsed > report.packages[j].elapsed
	})
	sort.Slice(report.slowest, func(i, j int) bool {
		return report.slowest[i].elapsed > report.slowest[j].elapsed
	})
	for _, call := range calls {
		if call.at.Before(spec.start) || call.at.After(spec.end) {
			continue
		}
		report.gitCalls++
		if !leak(call, repo) {
			continue
		}
		report.leakCalls++
		label := attribute(module, repo, call, spans, pkgs)
		report.leaks[label]++
	}
	return report, nil
}

func outputText(output map[string]*strings.Builder, pkg, test string) string {
	buf := output[pkg+"\x00"+test]
	if buf == nil && test != "" {
		buf = output[pkg+"\x00"]
	}
	if buf == nil {
		return ""
	}
	return buf.String()
}

func tailText(text string, n int) string {
	text = strings.TrimRight(text, "\n")
	if text == "" {
		return ""
	}
	lines := strings.Split(text, "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

func readEvents(path string) ([]testEvent, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var events []testEvent
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var ev testEvent
		if err := json.Unmarshal(line, &ev); err != nil {
			continue
		}
		events = append(events, ev)
	}
	return events, sc.Err()
}

func spansFrom(events []testEvent) ([]span, []pkgSpan) {
	open := map[string]time.Time{}
	var spans []span
	pkgStart := map[string]time.Time{}
	pkgFirst := map[string]time.Time{}
	pkgEnd := map[string]time.Time{}
	for _, ev := range events {
		switch ev.Action {
		case "start":
			if ev.Test == "" {
				pkgStart[ev.Package] = ev.Time
			}
		case "run":
			if ev.Test != "" {
				open[ev.Package+"\x00"+ev.Test] = ev.Time
				if _, ok := pkgFirst[ev.Package]; !ok {
					pkgFirst[ev.Package] = ev.Time
				}
			}
		case "pass", "fail", "skip":
			if ev.Test == "" {
				pkgEnd[ev.Package] = ev.Time
				continue
			}
			key := ev.Package + "\x00" + ev.Test
			start, ok := open[key]
			if !ok {
				start = ev.Time
			}
			delete(open, key)
			spans = append(spans, span{pkg: ev.Package, name: ev.Test, start: start, end: ev.Time})
		}
	}
	var pkgs []pkgSpan
	seen := map[string]bool{}
	for pkg, start := range pkgStart {
		seen[pkg] = true
		end := pkgEnd[pkg]
		if end.IsZero() {
			end = start
		}
		pkgs = append(pkgs, pkgSpan{pkg: pkg, start: start, end: end, firstTest: pkgFirst[pkg]})
	}
	for pkg, end := range pkgEnd {
		if seen[pkg] {
			continue
		}
		pkgs = append(pkgs, pkgSpan{pkg: pkg, start: end, end: end, firstTest: pkgFirst[pkg]})
	}
	return spans, pkgs
}

func leak(call gitCall, repo string) bool {
	cwd := physical(call.cwd)
	if !inside(cwd, repo) {
		return false
	}
	if call.gitDir == "" {
		return true
	}
	dir := call.gitDir
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(cwd, dir)
	}
	return inside(physical(dir), repo)
}

func attribute(module, repo string, call gitCall, spans []span, pkgs []pkgSpan) string {
	cwd := physical(call.cwd)
	rel, ok := relUnder(cwd, repo)
	if !ok {
		return "unknown"
	}
	bestLen := -1
	var best span
	for _, sp := range spans {
		if pkgDir(module, sp.pkg) != rel {
			continue
		}
		if call.at.Before(sp.start) || call.at.After(sp.end) {
			continue
		}
		if len(sp.name) > bestLen {
			best = sp
			bestLen = len(sp.name)
		}
	}
	if bestLen >= 0 {
		name := best.name
		if i := strings.IndexByte(name, '/'); i >= 0 {
			name = name[:i]
		}
		return shortPkg(module, best.pkg) + " " + name
	}
	if rel != "." {
		for _, pkg := range pkgs {
			if pkgDir(module, pkg.pkg) != rel {
				continue
			}
			if call.at.Before(pkg.start) || call.at.After(pkg.end) {
				continue
			}
			return shortPkg(module, pkg.pkg) + " TestMain"
		}
		return rel
	}
	var during []string
	for _, pkg := range pkgs {
		if !inTestMain(call.at, pkg) {
			continue
		}
		during = append(during, shortPkg(module, pkg.pkg))
	}
	if len(during) == 1 {
		return during[0] + " TestMain"
	}
	return "module-root"
}

func inTestMain(at time.Time, pkg pkgSpan) bool {
	if at.Before(pkg.start) || at.After(pkg.end) {
		return false
	}
	if pkg.firstTest.IsZero() {
		return true
	}
	return !at.After(pkg.firstTest)
}

func pkgDir(module, pkg string) string {
	if pkg == module {
		return "."
	}
	prefix := module + "/"
	if strings.HasPrefix(pkg, prefix) {
		return strings.TrimPrefix(pkg, prefix)
	}
	return pkg
}

func shortPkg(module, pkg string) string {
	return pkgDir(module, pkg)
}

func physical(path string) string {
	if path == "" {
		return ""
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return filepath.Clean(abs)
	}
	return resolved
}

func inside(path, root string) bool {
	if path == "" || root == "" {
		return false
	}
	path = filepath.Clean(path)
	root = filepath.Clean(root)
	if path == root {
		return true
	}
	return strings.HasPrefix(path, root+string(os.PathSeparator))
}

func relUnder(path, root string) (string, bool) {
	if !inside(path, root) {
		return "", false
	}
	if path == root {
		return ".", true
	}
	return strings.TrimPrefix(path, root+string(os.PathSeparator)), true
}

func compareSnap(before, after string) (bool, string, error) {
	if before == "" || after == "" {
		return false, "", fmt.Errorf("missing snapshot path")
	}
	a, err := os.ReadFile(before)
	if err != nil {
		return false, "", err
	}
	b, err := os.ReadFile(after)
	if err != nil {
		return false, "", err
	}
	if bytes.Equal(a, b) {
		return true, "", nil
	}
	diff, err := exec.Command("diff", "-u", before, after).CombinedOutput()
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
			return false, "", err
		}
	}
	return false, capLines(string(diff), 200), nil
}

func capLines(text string, n int) string {
	lines := strings.Split(text, "\n")
	if len(lines) <= n {
		return text
	}
	return strings.Join(lines[:n], "\n") + fmt.Sprintf("\n… %d more lines\n", len(lines)-n)
}

func printReport(reports []runReport, calls []gitCall, repo string, target float64, enforce bool, loadFile string, repoSame bool, repoDiff string, homeSame bool, homeDiff string, originSame bool, originDiff string, tempRemoved []string, noTrace bool) int {
	var b strings.Builder
	if text, err := os.ReadFile(loadFile); err == nil {
		for _, line := range strings.Split(strings.TrimSpace(string(text)), "\n") {
			if line != "" {
				fmt.Fprintf(&b, "load: %s\n", line)
			}
		}
	} else {
		b.WriteString("load: unavailable\n")
	}
	walls := make([]float64, len(reports))
	testFailed := false
	for i, report := range reports {
		walls[i] = report.spec.wall
		if report.spec.rc != 0 || len(report.fails) > 0 {
			testFailed = true
		}
		fmt.Fprintf(&b, "run %d: rc=%d wall=%s git_calls=%d leaks=%d\n",
			report.spec.index, report.spec.rc, fmtSec(report.spec.wall), report.gitCalls, report.leakCalls)
	}
	med := median(walls)
	minW, maxW := walls[0], walls[0]
	for _, w := range walls {
		if w < minW {
			minW = w
		}
		if w > maxW {
			maxW = w
		}
	}
	fmt.Fprintf(&b, "wall: median=%s min=%s max=%s\n", fmtSec(med), fmtSec(minW), fmtSec(maxW))
	focus := reports[closest(reports, med)]
	fmt.Fprintf(&b, "median run %d: top-level tests=%d skips=%d fails=%d\n",
		focus.spec.index, focus.topLevel, focus.skips, len(focus.fails))
	b.WriteString("packages:\n")
	for _, pkg := range focus.packages {
		fmt.Fprintf(&b, "  %8s %s %s\n", fmtSec(pkg.elapsed), pkg.action, pkg.name)
	}
	b.WriteString("slowest tests:\n")
	limit := 20
	if len(focus.slowest) < limit {
		limit = len(focus.slowest)
	}
	for _, test := range focus.slowest[:limit] {
		fmt.Fprintf(&b, "  %8s %s %s\n", fmtSec(test.elapsed), test.action, test.name)
	}
	if len(focus.fails) > 0 {
		b.WriteString("failed tests:\n")
		for _, name := range focus.fails {
			fmt.Fprintf(&b, "  %s\n", name)
		}
	}
	if len(focus.failText) > 0 {
		b.WriteString("failure output:\n")
		for _, text := range focus.failText {
			fmt.Fprintf(&b, "%s\n", text)
		}
	}
	for _, report := range reports {
		if report.spec.rc == 0 {
			continue
		}
		tail := tailFile(report.spec.err, 40)
		if tail == "" {
			continue
		}
		fmt.Fprintf(&b, "run %d stderr:\n%s\n", report.spec.index, tail)
	}
	fmt.Fprintf(&b, "git calls (median run): %d\n", focus.gitCalls)
	leaks := unionLeaks(reports, focus.spec.index)
	fmt.Fprintf(&b, "leaks (median run): %d calls, %d names\n", focus.leakCalls, len(focus.leaks))
	if len(leaks) == 0 {
		b.WriteString("  none\n")
	}
	for _, item := range leaks {
		fmt.Fprintf(&b, "  %6d  %s\n", item.n, item.name)
	}
	outside := outsideLeaks(calls, reports, repo)
	if outside > 0 {
		fmt.Fprintf(&b, "leaks outside measured runs: %d\n", outside)
	}
	if repoSame {
		b.WriteString("repo snapshot: identical\n")
	} else {
		b.WriteString("repo snapshot: changed\n")
		b.WriteString(repoDiff)
		if !strings.HasSuffix(repoDiff, "\n") {
			b.WriteString("\n")
		}
	}
	if homeSame {
		b.WriteString("home snapshot: identical\n")
	} else {
		b.WriteString("home snapshot: changed\n")
		b.WriteString(homeDiff)
		if !strings.HasSuffix(homeDiff, "\n") {
			b.WriteString("\n")
		}
	}
	if originSame {
		b.WriteString("origin snapshot: identical\n")
	} else {
		b.WriteString("origin snapshot: changed\n")
		b.WriteString(originDiff)
		if !strings.HasSuffix(originDiff, "\n") {
			b.WriteString("\n")
		}
	}
	label := "entries"
	if len(tempRemoved) == 1 {
		label = "entry"
	}
	fmt.Fprintf(&b, "temp dir: removed %d %s the run left in TMPDIR\n", len(tempRemoved), label)
	shown := 20
	if len(tempRemoved) < shown {
		shown = len(tempRemoved)
	}
	for _, name := range tempRemoved[:shown] {
		fmt.Fprintf(&b, "  %s\n", name)
	}
	if noTrace {
		b.WriteString("trace: off (timing only; leaks were not collected)\n")
	}
	anyLeaks := outside > 0
	if noTrace {
		anyLeaks = false
	}
	for _, report := range reports {
		if report.leakCalls > 0 {
			anyLeaks = true
		}
	}
	hard := testFailed || anyLeaks || !repoSame || !homeSame || !originSame
	miss := med > target
	result := "PASS"
	switch {
	case hard || (miss && enforce):
		result = "FAIL"
	case miss:
		result = "REPORT"
	}
	if testFailed {
		b.WriteString("fail: tests\n")
	}
	if anyLeaks {
		b.WriteString("fail: leaks\n")
	}
	if !repoSame || !homeSame || !originSame {
		b.WriteString("fail: mutations\n")
	}
	if miss {
		if enforce {
			fmt.Fprintf(&b, "fail: median %s exceeds target %s\n", fmtSec(med), fmtTarget(target))
		} else {
			fmt.Fprintf(&b, "warn: median %s exceeds target %s (report-only)\n", fmtSec(med), fmtTarget(target))
		}
	}
	if noTrace {
		b.WriteString("traced baseline: this run did not trace git. Compare it with a traced run of the same packages.\n")
	} else {
		b.WriteString("traced baseline: this median includes the git tracer. It is not the untraced 174–212s band. The header of benchmark.bash records traced runs.\n")
	}
	fmt.Fprintf(&b, "bench: median=%s target=%s result=%s\n", fmtSec(med), fmtTarget(target), result)
	fmt.Print(b.String())
	if result == "FAIL" {
		return 1
	}
	return 0
}

type leakRow struct {
	name string
	n    int
}

func unionLeaks(reports []runReport, medianIndex int) []leakRow {
	inMedian := map[string]int{}
	for _, report := range reports {
		if report.spec.index != medianIndex {
			continue
		}
		for name, n := range report.leaks {
			inMedian[name] = n
		}
	}
	extra := map[string]int{}
	for _, report := range reports {
		if report.spec.index == medianIndex {
			continue
		}
		for name, n := range report.leaks {
			if _, ok := inMedian[name]; ok {
				continue
			}
			if n > extra[name] {
				extra[name] = n
			}
		}
	}
	rows := make([]leakRow, 0, len(inMedian)+len(extra))
	for name, n := range inMedian {
		rows = append(rows, leakRow{name: name, n: n})
	}
	for name, n := range extra {
		rows = append(rows, leakRow{name: name + " (other run)", n: n})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].n == rows[j].n {
			return rows[i].name < rows[j].name
		}
		return rows[i].n > rows[j].n
	})
	return rows
}

func outsideLeaks(calls []gitCall, reports []runReport, repo string) int {
	n := 0
	for _, call := range calls {
		insideRun := false
		for _, report := range reports {
			if !call.at.Before(report.spec.start) && !call.at.After(report.spec.end) {
				insideRun = true
				break
			}
		}
		if insideRun || !leak(call, repo) {
			continue
		}
		n++
	}
	return n
}

func closest(reports []runReport, med float64) int {
	best := 0
	bestD := math.Abs(reports[0].spec.wall - med)
	for i := 1; i < len(reports); i++ {
		d := math.Abs(reports[i].spec.wall - med)
		if d < bestD {
			best = i
			bestD = d
		}
	}
	return best
}

func median(values []float64) float64 {
	s := append([]float64(nil), values...)
	sort.Float64s(s)
	n := len(s)
	if n == 0 {
		return 0
	}
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

func fmtSec(v float64) string {
	return strconv.FormatFloat(v, 'f', 2, 64) + "s"
}

func fmtTarget(v float64) string {
	if v == math.Trunc(v) {
		return strconv.FormatInt(int64(v), 10) + "s"
	}
	return fmtSec(v)
}

func cmdWeights(args []string) int {
	fs := flag.NewFlagSet("weights", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	jsonPath := fs.String("json", "", "go test -json log")
	outPath := fs.String("out", "", "weights.json path")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *jsonPath == "" || *outPath == "" || fs.NArg() != 0 {
		usage()
		return 2
	}
	fresh, err := weightsFromJSON(*jsonPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bench: weights: %v\n", err)
		return 1
	}
	merged := map[string]map[string]float64{}
	if data, err := os.ReadFile(*outPath); err == nil {
		data = bytes.TrimSpace(data)
		if len(data) > 0 {
			if err := json.Unmarshal(data, &merged); err != nil {
				fmt.Fprintf(os.Stderr, "bench: weights: %s: %v\n", *outPath, err)
				return 1
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(os.Stderr, "bench: weights: %v\n", err)
		return 1
	}
	if merged == nil {
		merged = map[string]map[string]float64{}
	}
	for pkg, tests := range fresh {
		merged[pkg] = tests
	}
	encoded, err := json.MarshalIndent(merged, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "bench: weights: %v\n", err)
		return 1
	}
	encoded = append(encoded, '\n')
	if err := os.WriteFile(*outPath, encoded, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "bench: weights: %v\n", err)
		return 1
	}
	fmt.Fprintf(os.Stderr, "bench: wrote weights for %d packages to %s\n", len(fresh), *outPath)
	return 0
}

func weightsFromJSON(path string) (map[string]map[string]float64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := map[string]map[string]float64{}
	dec := json.NewDecoder(f)
	for {
		var ev testEvent
		if err := dec.Decode(&ev); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, err
		}
		if ev.Package == "" || ev.Test == "" || strings.Contains(ev.Test, "/") {
			continue
		}
		switch ev.Action {
		case "pass", "fail", "skip":
		default:
			continue
		}
		tests := out[ev.Package]
		if tests == nil {
			tests = map[string]float64{}
			out[ev.Package] = tests
		}
		elapsed := math.Round(ev.Elapsed*1e6) / 1e6
		if prev, ok := tests[ev.Test]; !ok || elapsed > prev {
			tests[ev.Test] = elapsed
		}
	}
	return out, nil
}

func tailFile(path string, n int) string {
	b, err := os.ReadFile(path)
	if err != nil || len(bytes.TrimSpace(b)) == 0 {
		return ""
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

package testenv

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestBalanceRoundRobinKeepsOrder(t *testing.T) {
	got := balance([]string{"C", "A", "B", "D"}, nil, 2)
	if text := bucketText(got); text != "C,B;A,D" {
		t.Fatalf("got %s", text)
	}
}

func TestBalanceWeightsSpreadSlowTests(t *testing.T) {
	weights := map[string]float64{"slow": 10, "a": 1, "b": 1}
	got := balance([]string{"a", "b", "slow"}, weights, 2)
	if text := bucketText(got); text != "slow;a,b" {
		t.Fatalf("got %s", text)
	}
}

func TestBalanceUnknownUsesAverage(t *testing.T) {
	weights := map[string]float64{"slow": 10, "a": 2}
	got := balance([]string{"slow", "a", "new"}, weights, 2)
	if text := bucketText(got); text != "slow;new,a" {
		t.Fatalf("got %s", text)
	}
}

func TestBalanceZeroWeightsRoundRobin(t *testing.T) {
	got := balance([]string{"A", "B", "C"}, map[string]float64{"A": 0, "B": 0}, 2)
	if text := bucketText(got); text != "A,C;B" {
		t.Fatalf("got %s", text)
	}
}

func TestRunPatternQuotesNames(t *testing.T) {
	got := runPattern([]string{"TestA", "Example_B"})
	if got != `^(TestA|Example_B)$` {
		t.Fatalf("got %s", got)
	}
}

func TestReplaceFlagKeepsOtherArgs(t *testing.T) {
	got := replaceFlag(
		[]string{"-test.v=test2json", "-test.run", "TestX", "-test.count=1", "--", "-run"},
		"run",
		"^(A)$",
	)
	want := []string{"-test.v=test2json", "-test.count=1", "-test.run=^(A)$", "--", "-run"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got %q", got)
	}
}

func TestFilterTestsKeepsTopLevel(t *testing.T) {
	got := filterTests("TestA\nBenchmarkB\n\nExampleC\n\x16TestD\nFuzzE\n")
	want := "TestA\nExampleC\nTestD"
	if strings.Join(got, "\n") != want {
		t.Fatalf("got %q", got)
	}
}

func TestShardingDecisions(t *testing.T) {
	cases := []struct {
		name      string
		preferred int
		args      []string
		env       map[string]string
		cpu       int
		n         int
		proceed   bool
		wantErr   string
	}{
		{name: "default", preferred: 8, cpu: 16, n: 8, proceed: true},
		{name: "cap at half the cpus", preferred: 8, cpu: 4, n: 2, proceed: true},
		{name: "two cpus stay in process", preferred: 8, cpu: 2, n: 1},
		{name: "one cpu stays in process", preferred: 8, cpu: 1, n: 1},
		{name: "opt out", preferred: 8, env: map[string]string{"EG_TEST_SHARDS": "1"}, cpu: 16, n: 1},
		{name: "override", preferred: 8, env: map[string]string{"EG_TEST_SHARDS": "4"}, cpu: 16, n: 4, proceed: true},
		{name: "override still capped", preferred: 8, env: map[string]string{"EG_TEST_SHARDS": "32"}, cpu: 16, n: 8, proceed: true},
		{name: "zero rejected", preferred: 8, env: map[string]string{"EG_TEST_SHARDS": "0"}, cpu: 16, wantErr: "positive integer"},
		{name: "word rejected", preferred: 8, env: map[string]string{"EG_TEST_SHARDS": "nope"}, cpu: 16, wantErr: "positive integer"},
		{name: "child does not shard", preferred: 8, env: map[string]string{shardChildEnv: "1"}, cpu: 16},
		{name: "focused run", preferred: 8, args: []string{"-test.run", "TestFoo"}, cpu: 16, n: 8},
		{name: "list", preferred: 8, args: []string{"-test.list=."}, cpu: 16, n: 8},
		{name: "bench", preferred: 8, args: []string{"-test.bench=."}, cpu: 16, n: 8},
		{name: "fuzz", preferred: 8, args: []string{"-test.fuzz=FuzzX"}, cpu: 16, n: 8},
		{name: "cover profile", preferred: 8, args: []string{"-test.coverprofile=c.out"}, cpu: 16, n: 8},
		{name: "go cover dir", preferred: 8, args: []string{"-test.gocoverdir=/tmp/c"}, cpu: 16, n: 8},
		{name: "cpu profile", preferred: 8, args: []string{"-test.cpuprofile=cpu.out"}, cpu: 16, n: 8},
		{name: "mem profile", preferred: 8, args: []string{"-test.memprofile=mem.out"}, cpu: 16, n: 8},
		{
			name: "full run keeps verbose and count", preferred: 8, cpu: 16, n: 8, proceed: true,
			args: []string{"-test.v=test2json", "-test.count=1", "-test.timeout=10m0s"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			getenv := func(key string) string { return tc.env[key] }
			n, proceed, err := sharding(tc.preferred, tc.args, getenv, tc.cpu)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if n != tc.n || proceed != tc.proceed {
				t.Fatalf("n=%d proceed=%v, want n=%d proceed=%v", n, proceed, tc.n, tc.proceed)
			}
		})
	}
}

func TestParseTimeoutAndLog(t *testing.T) {
	flags := parseTestFlags([]string{"-test.timeout=1m0s", "-test.testlogfile", "/tmp/log", "-test.v=test2json"})
	if !flags.timeoutSet || flags.timeout != time.Minute {
		t.Fatalf("timeout %+v", flags)
	}
	if flags.testLog != "/tmp/log" {
		t.Fatalf("log %q", flags.testLog)
	}
	if parentTimeout(flags) != time.Minute+shardTimeoutGrace {
		t.Fatalf("parent %s", parentTimeout(flags))
	}
	if parentTimeout(testFlags{}) != defaultParentTimeout+shardTimeoutGrace {
		t.Fatal(parentTimeout(testFlags{}))
	}
	if parentTimeout(testFlags{timeoutSet: true}) != 0 {
		t.Fatal("explicit zero timeout should not be killed by the parent")
	}
}

func TestParseWeights(t *testing.T) {
	got, err := parseWeights([]byte("{\n}\n"))
	if err != nil || len(got) != 0 {
		t.Fatalf("empty: %v %v", got, err)
	}
	got, err = parseWeights([]byte(`{"pkg":{"TestA":1.5}}`))
	if err != nil || got["pkg"]["TestA"] != 1.5 {
		t.Fatalf("sample: %v %v", got, err)
	}
	if _, err := parseWeights([]byte("[")); err == nil {
		t.Fatal("expected invalid json to fail")
	}
	loaded, err := loadWeights()
	if err != nil {
		t.Fatal(err)
	}
	if loaded == nil {
		t.Fatal("nil weights")
	}
}

func TestMergeTestLogsDropsExtraHeaders(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a")
	b := filepath.Join(dir, "b")
	if err := os.WriteFile(a, []byte("# test log\ngetenv PATH\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b, []byte("# test log\nopen /tmp/x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "out")
	if err := mergeTestLogs(dst, []string{a, b, filepath.Join(dir, "missing")}); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	want := "# test log\ngetenv PATH\nopen /tmp/x\n"
	if string(body) != want {
		t.Fatalf("got %q", body)
	}
}

func TestFirstFailureUsesShardOrder(t *testing.T) {
	if got := firstFailure([]int{0, 2, 1}); got != 2 {
		t.Fatal(got)
	}
	if got := firstFailure([]int{0, 0}); got != 0 {
		t.Fatal(got)
	}
}

func TestJoinOutputsKeepsShardOrder(t *testing.T) {
	stdout, stderr := joinOutputs([]shardResult{
		{stdout: []byte("one\n"), stderr: []byte("err1")},
		{stdout: []byte("two"), stderr: []byte("err2\n")},
	})
	if string(stdout) != "one\ntwo\n" || string(stderr) != "err1\nerr2\n" {
		t.Fatalf("stdout %q stderr %q", stdout, stderr)
	}
}

func TestPackagePath(t *testing.T) {
	if got := packagePath(); got != "github.com/extsoft/elegant-git/internal/testenv" {
		t.Fatalf("package path %q", got)
	}
}

func TestWaitCommandKillsAfterTimeout(t *testing.T) {
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("sleep is unavailable")
	}
	cmd := exec.Command(sleep, "30")
	start := time.Now()
	_, stderr, code := waitCommand(cmd, 300*time.Millisecond)
	if time.Since(start) > 5*time.Second {
		t.Fatal("timeout did not stop the process")
	}
	if code == 0 {
		t.Fatal("expected a non-zero exit")
	}
	if !strings.Contains(string(stderr), "exceeded") {
		t.Fatalf("stderr %q", stderr)
	}
}

func TestSelfShardKeepsTestJSON(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is unavailable")
	}
	pkg := filepath.Join(repoRoot(t), "internal/testenv/shardfix")
	bin := filepath.Join(t.TempDir(), "shardfix.test")
	build := exec.Command("go", "test", "-c", "-o", bin, "-count=1", "-buildvcs=false")
	build.Dir = pkg
	build.Env = fixtureEnv(pkg, nil)
	if stdout, stderr, code := runCmd(build); code != 0 {
		t.Fatalf("build failed: %s\n%s", stderr, stdout)
	}

	t.Run("test2json", func(t *testing.T) {
		probe := t.TempDir()
		cmd := exec.Command("go", "tool", "test2json", "-t", "-p", "github.com/extsoft/elegant-git/internal/testenv/shardfix",
			bin, "-test.count=1", "-test.timeout=60s", "-test.v=test2json")
		cmd.Env = fixtureEnv(probe, nil)
		stdout, stderr, code := runCmd(cmd)
		if code != 0 {
			t.Fatalf("exit %d\n%s\n%s", code, stderr, stdout)
		}
		events := parseJSONEvents(t, stdout)
		if got := packageActions(events); len(got) != 1 || got[0] != "pass" {
			t.Fatalf("package result %v\n%s", got, stdout)
		}
		for _, name := range []string{"TestShardA", "TestShardA/nested", "TestShardB", "TestShardC", "TestShardFail"} {
			if !hasEvent(events, "pass", name) {
				t.Fatalf("missing pass %s\n%s", name, stdout)
			}
		}
		assertShardCount(t, probePids(t, probe), true)
	})

	t.Run("json failure", func(t *testing.T) {
		probe := t.TempDir()
		cmd := exec.Command("go", "test", "-json", "-count=1", "-timeout", "60s", "-buildvcs=false")
		cmd.Dir = pkg
		cmd.Env = fixtureEnv(probe, []string{"EG_SHARD_FAIL=1"})
		stdout, stderr, code := runCmd(cmd)
		if code != 1 {
			t.Fatalf("exit %d\n%s\n%s", code, stderr, stdout)
		}
		events := parseJSONEvents(t, stdout)
		if got := packageActions(events); len(got) != 1 || got[0] != "fail" {
			t.Fatalf("package result %v\n%s", got, stdout)
		}
		if !hasEvent(events, "fail", "TestShardFail") {
			t.Fatalf("missing fail event\n%s", stdout)
		}
		if !strings.Contains(eventOutput(events), "shard-fail-marker") {
			t.Fatalf("missing failure output\n%s", stdout)
		}
		assertShardCount(t, probePids(t, probe), true)
	})

	t.Run("verbose", func(t *testing.T) {
		probe := t.TempDir()
		cmd := exec.Command(bin, "-test.count=1", "-test.timeout=60s", "-test.v")
		cmd.Env = fixtureEnv(probe, []string{"EG_SHARD_FAIL=1"})
		stdout, stderr, code := runCmd(cmd)
		text := string(stdout) + string(stderr)
		if code == 0 || !strings.Contains(text, "--- PASS:") || !strings.Contains(text, "--- FAIL:") || !strings.Contains(text, "shard-fail-marker") {
			t.Fatalf("exit %d\n%s", code, text)
		}
		assertShardCount(t, probePids(t, probe), true)
	})

	t.Run("run stays in process", func(t *testing.T) {
		probe := t.TempDir()
		cmd := exec.Command(bin, "-test.count=1", "-test.timeout=60s", "-test.v", "-test.run=^TestShardA$")
		cmd.Env = fixtureEnv(probe, nil)
		stdout, stderr, code := runCmd(cmd)
		text := string(stdout) + string(stderr)
		if code != 0 || !strings.Contains(text, "TestShardA/nested") || strings.Contains(text, "TestShardB") {
			t.Fatalf("exit %d\n%s", code, text)
		}
		pids := probePids(t, probe)
		if _, ok := pids["TestShardA"]; !ok || len(pids) != 1 {
			t.Fatalf("pids %#v", pids)
		}
		assertShardCount(t, pids, false)
	})

	t.Run("cover stays in process", func(t *testing.T) {
		probe := t.TempDir()
		cmd := exec.Command("go", "test", "-cover", "-count=1", "-timeout", "60s", "-buildvcs=false")
		cmd.Dir = pkg
		cmd.Env = fixtureEnv(probe, []string{"EG_SHARD_FAIL=1"})
		stdout, stderr, code := runCmd(cmd)
		text := string(stdout) + string(stderr)
		if code == 0 || !strings.Contains(text, "coverage:") || !strings.Contains(text, "shard-fail-marker") {
			t.Fatalf("exit %d\n%s", code, text)
		}
		assertShardCount(t, probePids(t, probe), false)
	})

	t.Run("serial opt out", func(t *testing.T) {
		probe := t.TempDir()
		cmd := exec.Command(bin, "-test.count=1", "-test.timeout=60s", "-test.v")
		cmd.Env = fixtureEnv(probe, []string{"EG_TEST_SHARDS=1", "EG_SHARD_FAIL=1"})
		stdout, stderr, code := runCmd(cmd)
		text := string(stdout) + string(stderr)
		if code == 0 || !strings.Contains(text, "shard-fail-marker") {
			t.Fatalf("exit %d\n%s", code, text)
		}
		assertShardCount(t, probePids(t, probe), false)
	})

	t.Run("bad shard count", func(t *testing.T) {
		cmd := exec.Command(bin, "-test.count=1", "-test.timeout=30s")
		cmd.Env = fixtureEnv(t.TempDir(), []string{"EG_TEST_SHARDS=nope"})
		_, stderr, code := runCmd(cmd)
		if code != 1 || !strings.Contains(string(stderr), "EG_TEST_SHARDS") {
			t.Fatalf("exit %d\n%s", code, stderr)
		}
	})
}

func bucketText(buckets [][]string) string {
	parts := make([]string, len(buckets))
	for i, bucket := range buckets {
		parts[i] = strings.Join(bucket, ",")
	}
	return strings.Join(parts, ";")
}

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok || !filepath.IsAbs(file) {
		t.Fatal("module root is unavailable")
	}
	dir := filepath.Dir(file)
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found")
		}
		dir = parent
	}
}

func fixtureEnv(probe string, extra []string) []string {
	base := []string{
		"EG_TEST_SHARD_PROBE=" + probe,
		shardChildEnv + "=",
		"EG_TEST_SHARDS=",
	}
	return mergeEnv(os.Environ(), append(base, extra...))
}

func runCmd(cmd *exec.Cmd) (stdout, stderr []byte, code int) {
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	return outBuf.Bytes(), errBuf.Bytes(), exitCode(err)
}

type jsonEvent struct {
	Action  string
	Package string
	Test    string
	Output  string
}

func parseJSONEvents(t *testing.T, out []byte) []jsonEvent {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(out))
	var events []jsonEvent
	for {
		var ev jsonEvent
		err := dec.Decode(&ev)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("invalid test2json: %v\n%s", err, out)
		}
		events = append(events, ev)
	}
	if len(events) == 0 {
		t.Fatalf("no test2json events\n%s", out)
	}
	return events
}

func packageActions(events []jsonEvent) []string {
	var actions []string
	for _, ev := range events {
		if ev.Test == "" && (ev.Action == "pass" || ev.Action == "fail" || ev.Action == "skip") {
			actions = append(actions, ev.Action)
		}
	}
	return actions
}

func hasEvent(events []jsonEvent, action, name string) bool {
	for _, ev := range events {
		if ev.Action == action && ev.Test == name {
			return true
		}
	}
	return false
}

func eventOutput(events []jsonEvent) string {
	var b strings.Builder
	for _, ev := range events {
		b.WriteString(ev.Output)
	}
	return b.String()
}

func probePids(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	pids := map[string]string{}
	for _, entry := range entries {
		body, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		pids[entry.Name()] = strings.TrimSpace(string(body))
	}
	return pids
}

func assertShardCount(t *testing.T, pids map[string]string, wantMany bool) {
	t.Helper()
	if len(pids) == 0 {
		t.Fatal("no probe files")
	}
	unique := map[string]bool{}
	for _, pid := range pids {
		unique[pid] = true
	}
	many := len(unique) > 1
	if shardLimit(runtime.NumCPU()) < 2 {
		wantMany = false
	}
	if many != wantMany {
		t.Fatalf("pids %#v, want many=%v", pids, wantMany)
	}
}

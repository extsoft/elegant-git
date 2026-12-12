package testenv

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "embed"
)

//go:embed weights.json
var weightsFile []byte

// shardChildEnv marks a re-exec so it does not shard again.
const shardChildEnv = "EG_TEST_SHARD_CHILD"

// shardTimeoutGrace lets a child print its own -test.timeout failure before the parent kills it.
const shardTimeoutGrace = 15 * time.Second

// defaultParentTimeout matches the go command's default test timeout.
const defaultParentTimeout = 10 * time.Minute

func maybeShard(preferred int) (code int, handled bool) {
	n, proceed, err := sharding(preferred, os.Args[1:], os.Getenv, runtime.NumCPU())
	if err != nil {
		fmt.Fprintf(os.Stderr, "testenv: %s\n", err)
		return 1, true
	}
	if !proceed {
		return 0, false
	}
	code, fallback, err := executeShards(n)
	if err != nil {
		fmt.Fprintf(os.Stderr, "testenv: %s\n", err)
		return 1, true
	}
	if fallback {
		return 0, false
	}
	return code, true
}

// sharding decides whether this process should re-exec the tests.
// n is the process count when proceed is true.
func sharding(preferred int, args []string, getenv func(string) string, numCPU int) (n int, proceed bool, err error) {
	if getenv(shardChildEnv) != "" {
		return 0, false, nil
	}
	raw := getenv("EG_TEST_SHARDS")
	if raw != "" {
		parsed, convErr := strconv.Atoi(raw)
		if convErr != nil || parsed < 1 {
			return 0, false, fmt.Errorf("EG_TEST_SHARDS must be a positive integer, got %q", raw)
		}
		if parsed == 1 {
			return 1, false, nil
		}
		n = parsed
	} else {
		n = preferred
	}
	if n < 1 {
		return 0, false, nil
	}
	if excludedTestFlags(parseTestFlags(args)) {
		return n, false, nil
	}
	limit := shardLimit(numCPU)
	if n > limit {
		n = limit
	}
	if n < 2 {
		return n, false, nil
	}
	return n, true, nil
}

func shardLimit(numCPU int) int {
	n := numCPU / 2
	if n < 1 {
		return 1
	}
	return n
}

type testFlags struct {
	present    map[string]bool
	timeout    time.Duration
	timeoutSet bool
	testLog    string
}

func parseTestFlags(args []string) testFlags {
	flags := testFlags{present: map[string]bool{}}
	for i := 0; i < len(args); i++ {
		if args[i] == "--" {
			break
		}
		name, value, hasValue, ok := testFlag(args[i])
		if !ok {
			continue
		}
		if !hasValue && i+1 < len(args) && args[i+1] != "--" && !strings.HasPrefix(args[i+1], "-") {
			i++
			value = args[i]
			hasValue = true
		}
		flags.present[name] = true
		switch name {
		case "timeout":
			flags.timeoutSet = true
			if hasValue {
				if d, err := time.ParseDuration(value); err == nil {
					flags.timeout = d
				}
			}
		case "testlogfile":
			if hasValue {
				flags.testLog = value
			}
		}
	}
	return flags
}

func testFlag(arg string) (name, value string, hasValue, ok bool) {
	if !strings.HasPrefix(arg, "-") {
		return "", "", false, false
	}
	body := strings.TrimLeft(arg, "-")
	if !strings.HasPrefix(body, "test.") {
		return "", "", false, false
	}
	body = strings.TrimPrefix(body, "test.")
	name, value, hasValue = strings.Cut(body, "=")
	if name == "" {
		return "", "", false, false
	}
	return name, value, hasValue, true
}

func excludedTestFlags(flags testFlags) bool {
	for _, name := range []string{
		"run", "list", "bench", "fuzz",
		"coverprofile", "gocoverdir",
		"cpuprofile", "memprofile",
	} {
		if flags.present[name] {
			return true
		}
	}
	return false
}

func parentTimeout(flags testFlags) time.Duration {
	if flags.timeoutSet {
		if flags.timeout <= 0 {
			return 0
		}
		return flags.timeout + shardTimeoutGrace
	}
	return defaultParentTimeout + shardTimeoutGrace
}

func executeShards(n int) (code int, fallback bool, err error) {
	flags := parseTestFlags(os.Args[1:])
	timeout := parentTimeout(flags)
	names, err := listTests(timeout)
	if err != nil {
		return 1, false, err
	}
	if len(names) < 2 {
		return 0, true, nil
	}
	weights, err := loadWeights()
	if err != nil {
		return 1, false, err
	}
	var groups [][]string
	for _, bucket := range balance(names, weights[packagePath()], n) {
		if len(bucket) > 0 {
			groups = append(groups, bucket)
		}
	}
	if len(groups) < 2 {
		return 0, true, nil
	}

	logs := make([]string, len(groups))
	if flags.testLog != "" {
		for i := range groups {
			f, createErr := os.CreateTemp("", "eg-testenv-shardlog-")
			if createErr != nil {
				for _, name := range logs {
					if name != "" {
						_ = os.Remove(name)
					}
				}
				return 1, false, createErr
			}
			logs[i] = f.Name()
			_ = f.Close()
		}
		defer func() {
			for _, name := range logs {
				if name != "" {
					_ = os.Remove(name)
				}
			}
		}()
	}

	results := make([]shardResult, len(groups))
	var wg sync.WaitGroup
	for i, group := range groups {
		wg.Add(1)
		go func(i int, group []string) {
			defer wg.Done()
			results[i] = runShard(group, logs[i], timeout)
		}(i, group)
	}
	wg.Wait()

	// Write whole children in shard order so a go test -json stream is not interleaved.
	stdout, stderr := joinOutputs(results)
	_, _ = os.Stdout.Write(stdout)
	_, _ = os.Stderr.Write(stderr)
	codes := make([]int, len(results))
	for i, result := range results {
		codes[i] = result.code
	}
	code = firstFailure(codes)
	if flags.testLog != "" {
		if err := mergeTestLogs(flags.testLog, logs); err != nil {
			fmt.Fprintf(os.Stderr, "testenv: %s\n", err)
			if code == 0 {
				code = 1
			}
		}
	}
	return code, false, nil
}

type shardResult struct {
	stdout []byte
	stderr []byte
	code   int
}

func listTests(timeout time.Duration) ([]string, error) {
	args := dropFlag(os.Args[1:], "run")
	args = replaceFlag(args, "list", "^(Test|Example)")
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = mergeEnv(os.Environ(), []string{shardChildEnv + "=1"})
	stdout, stderr, code := waitCommand(cmd, timeout)
	if code != 0 {
		msg := strings.TrimSpace(string(stderr))
		if msg == "" {
			msg = strings.TrimSpace(string(stdout))
		}
		if msg == "" {
			msg = "exit " + strconv.Itoa(code)
		}
		return nil, fmt.Errorf("list tests: %s", msg)
	}
	return filterTests(string(stdout)), nil
}

func runShard(names []string, logPath string, timeout time.Duration) shardResult {
	args := replaceFlag(os.Args[1:], "run", runPattern(names))
	if logPath != "" {
		args = replaceFlag(args, "testlogfile", logPath)
	}
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = mergeEnv(os.Environ(), []string{shardChildEnv + "=1"})
	stdout, stderr, code := waitCommand(cmd, timeout)
	return shardResult{stdout: stdout, stderr: stderr, code: code}
}

func waitCommand(cmd *exec.Cmd, timeout time.Duration) (stdout, stderr []byte, code int) {
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	if cmd.WaitDelay == 0 {
		cmd.WaitDelay = 5 * time.Second
	}
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(&errBuf, "testenv: %s\n", err)
		return nil, errBuf.Bytes(), 1
	}
	wait := make(chan error, 1)
	go func() { wait <- cmd.Wait() }()
	var err error
	if timeout > 0 {
		timer := time.NewTimer(timeout)
		select {
		case err = <-wait:
			timer.Stop()
		case <-timer.C:
			_ = cmd.Process.Kill()
			err = <-wait
			if errBuf.Len() > 0 && errBuf.Bytes()[errBuf.Len()-1] != '\n' {
				errBuf.WriteByte('\n')
			}
			fmt.Fprintf(&errBuf, "testenv: child exceeded %s\n", timeout)
		}
	} else {
		err = <-wait
	}
	return outBuf.Bytes(), errBuf.Bytes(), exitCode(err)
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if code := ee.ExitCode(); code > 0 {
			return code
		}
	}
	return 1
}

func firstFailure(codes []int) int {
	for _, code := range codes {
		if code != 0 {
			return code
		}
	}
	return 0
}

func joinOutputs(results []shardResult) (stdout, stderr []byte) {
	var out, err bytes.Buffer
	for _, result := range results {
		writeChunk(&out, result.stdout)
		writeChunk(&err, result.stderr)
	}
	return out.Bytes(), err.Bytes()
}

func writeChunk(dst *bytes.Buffer, chunk []byte) {
	if len(chunk) == 0 {
		return
	}
	dst.Write(chunk)
	if chunk[len(chunk)-1] != '\n' {
		dst.WriteByte('\n')
	}
}

func filterTests(out string) []string {
	var names []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(line, "\x16"))
		if strings.HasPrefix(line, "Test") || strings.HasPrefix(line, "Example") {
			names = append(names, line)
		}
	}
	return names
}

func runPattern(names []string) string {
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = regexp.QuoteMeta(name)
	}
	return "^(" + strings.Join(quoted, "|") + ")$"
}

func dropFlag(args []string, key string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		if args[i] == "--" {
			out = append(out, args[i:]...)
			break
		}
		name, _, hasValue, ok := testFlag(args[i])
		if !ok || name != key {
			out = append(out, args[i])
			continue
		}
		if !hasValue && i+1 < len(args) && args[i+1] != "--" && !strings.HasPrefix(args[i+1], "-") {
			i++
		}
	}
	return out
}

func replaceFlag(args []string, key, value string) []string {
	args = dropFlag(args, key)
	flag := "-test." + key + "=" + value
	for i, arg := range args {
		if arg == "--" {
			out := append([]string{}, args[:i]...)
			out = append(out, flag)
			return append(out, args[i:]...)
		}
	}
	return append(args, flag)
}

func balance(tests []string, weights map[string]float64, n int) [][]string {
	if n < 1 {
		n = 1
	}
	buckets := make([][]string, n)
	if len(tests) == 0 || !weighted(tests, weights) {
		if len(tests) == 0 {
			return buckets
		}
		for i, name := range tests {
			buckets[i%n] = append(buckets[i%n], name)
		}
		return buckets
	}
	type item struct {
		name string
		w    float64
	}
	items := make([]item, len(tests))
	var sum float64
	var known int
	for i, name := range tests {
		w := weights[name]
		if w > 0 {
			sum += w
			known++
		}
		items[i] = item{name: name, w: w}
	}
	fallback := 0.0
	if known > 0 {
		fallback = sum / float64(known)
	}
	for i := range items {
		if items[i].w <= 0 {
			items[i].w = fallback
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].w != items[j].w {
			return items[i].w > items[j].w
		}
		return items[i].name < items[j].name
	})
	load := make([]float64, n)
	for _, it := range items {
		b := 0
		for i := 1; i < n; i++ {
			if load[i] < load[b] {
				b = i
			}
		}
		load[b] += it.w
		buckets[b] = append(buckets[b], it.name)
	}
	return buckets
}

func weighted(tests []string, weights map[string]float64) bool {
	if len(weights) == 0 {
		return false
	}
	for _, name := range tests {
		if weights[name] > 0 {
			return true
		}
	}
	return false
}

func packagePath() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	return strings.TrimSuffix(info.Path, ".test")
}

func mergeTestLogs(dst string, srcs []string) error {
	var buf bytes.Buffer
	buf.WriteString("# test log\n")
	for _, src := range srcs {
		if src == "" {
			continue
		}
		data, err := os.ReadFile(src)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return err
		}
		data = bytes.TrimPrefix(data, []byte("# test log\n"))
		buf.Write(data)
		if len(data) > 0 && data[len(data)-1] != '\n' {
			buf.WriteByte('\n')
		}
	}
	return os.WriteFile(dst, buf.Bytes(), 0o644)
}

var (
	weightsOnce sync.Once
	weightsData map[string]map[string]float64
	weightsErr  error
)

func loadWeights() (map[string]map[string]float64, error) {
	weightsOnce.Do(func() {
		weightsData, weightsErr = parseWeights(weightsFile)
	})
	return weightsData, weightsErr
}

func parseWeights(data []byte) (map[string]map[string]float64, error) {
	data = bytes.TrimSpace(data)
	if len(data) == 0 {
		return map[string]map[string]float64{}, nil
	}
	var parsed map[string]map[string]float64
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil, fmt.Errorf("weights.json: %w", err)
	}
	if parsed == nil {
		parsed = map[string]map[string]float64{}
	}
	return parsed, nil
}

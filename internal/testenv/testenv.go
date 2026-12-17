// Package testenv isolates tests from the developer's repository, home, and git config.
//
// Every test package calls Main or Run from TestMain. That moves the process into a
// temporary directory, points HOME and git's global config at that tree, and clears the
// repository variables git exports into hooks. Shards runs one package's tests in
// several of those processes.
package testenv

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Option adjusts Run.
type Option func(*options)

type options struct {
	shardN int
}

// Shards runs this package's tests in several processes on a full run.
// n is the preferred process count. EG_TEST_SHARDS overrides it, and the result
// is capped at half the CPUs (at least one). EG_TEST_SHARDS=1 stays in this process.
// A focused run also stays here: -test.run, -test.list, -test.bench, -test.fuzz,
// -test.coverprofile, -test.gocoverdir (go test -cover), -test.cpuprofile, and
// -test.memprofile. Each child isolates itself.
func Shards(n int) Option {
	return func(o *options) {
		o.shardN = n
	}
}

// Main runs m inside the hermetic environment and exits with its status.
func Main(m *testing.M, opts ...Option) {
	os.Exit(Run(m, opts...))
}

// Run prepares the hermetic environment, runs m, and removes the temporary root.
// Shards may run the tests in child processes instead. Each child prepares its own root.
func Run(m *testing.M, opts ...Option) int {
	var cfg options
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	if cfg.shardN > 0 {
		if code, handled := maybeShard(cfg.shardN); handled {
			return code
		}
	}
	// Children inherit the marker that stopped them from sharding again.
	// Tests should not observe it.
	_ = os.Unsetenv(shardChildEnv)
	cleanup, err := Prepare()
	if err != nil {
		fmt.Fprintf(os.Stderr, "testenv: %s\n", err)
		return 1
	}
	defer cleanup()
	return m.Run()
}

// Prepare isolates the current process. cleanup removes the temporary root.
// The working directory is left outside the temporary root.
func Prepare() (cleanup func(), err error) {
	root, err := os.MkdirTemp("", "eg-testenv-")
	if err != nil {
		return nil, err
	}
	cleanup = func() {
		_ = os.Chdir(os.TempDir())
		_ = os.RemoveAll(root)
	}
	if err := configure(root); err != nil {
		cleanup()
		return nil, err
	}
	return cleanup, nil
}

func configure(root string) error {
	if strings.Contains(root, ":") {
		return fmt.Errorf("temp root %s contains ':' which GIT_CEILING_DIRECTORIES cannot encode", root)
	}
	home := filepath.Join(root, "home")
	xdg := filepath.Join(root, "xdg")
	hooks := filepath.Join(root, "hooks")
	work := filepath.Join(root, "work")
	for _, dir := range []string{home, xdg, hooks, work} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	cfg := filepath.Join(root, "gitconfig")
	body := fmt.Sprintf(`[user]
	name = Test
	email = test@example.com
[commit]
	gpgsign = false
[maintenance]
	auto = false
[gc]
	auto = 0
[core]
	hooksPath = %q
[init]
	defaultBranch = main
`, filepath.ToSlash(hooks))
	if err := os.WriteFile(cfg, []byte(body), 0o644); err != nil {
		return err
	}
	env := map[string]string{
		"HOME":                    home,
		"XDG_CONFIG_HOME":         xdg,
		"ELEGANT_GIT_STATE_FILE":  filepath.Join(root, "state.json"),
		"GIT_CONFIG_GLOBAL":       cfg,
		"GIT_CONFIG_NOSYSTEM":     "1",
		"GIT_TERMINAL_PROMPT":     "0",
		"GIT_EDITOR":              "true",
		"GIT_SEQUENCE_EDITOR":     "true",
		"GIT_OPTIONAL_LOCKS":      "0",
		"GIT_CEILING_DIRECTORIES": root,
	}
	for key, val := range env {
		if err := os.Setenv(key, val); err != nil {
			return err
		}
	}
	for _, key := range repoEnvKeys {
		if err := os.Unsetenv(key); err != nil {
			return err
		}
	}
	if err := os.Chdir(work); err != nil {
		return err
	}
	if err := checkOutsideRepo(); err != nil {
		return err
	}
	preparedRoot = root
	return nil
}

func checkOutsideRepo() error {
	cmd := exec.Command("git", "rev-parse", "--git-dir")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil
	}
	return fmt.Errorf("git rev-parse --git-dir succeeded (%s); tests are still inside a repository", strings.TrimSpace(string(out)))
}

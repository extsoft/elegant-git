package testenv

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// repoEnvKeys are the variables git uses to locate a repository. Hooks export them
// into the commands they run.
var repoEnvKeys = []string{
	"GIT_DIR",
	"GIT_WORK_TREE",
	"GIT_INDEX_FILE",
	"GIT_COMMON_DIR",
	"GIT_OBJECT_DIRECTORY",
	"GIT_ALTERNATE_OBJECT_DIRECTORIES",
	"GIT_PREFIX",
	"GIT_NAMESPACE",
}

// Scrub returns env without repository-locating variables. A nil env is the process environment.
func Scrub(env []string) []string {
	if env == nil {
		env = os.Environ()
	}
	out := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		if repoEnvKey(key) {
			continue
		}
		out = append(out, entry)
	}
	return out
}

func repoEnvKey(key string) bool {
	for _, name := range repoEnvKeys {
		if key == name {
			return true
		}
	}
	return false
}

// Environ returns the process environment with repository-locating variables removed.
// Each override replaces an earlier value of the same key.
func Environ(overrides ...string) []string {
	return mergeEnv(Scrub(nil), overrides)
}

func mergeEnv(base []string, overrides []string) []string {
	order := make([]string, 0, len(base)+len(overrides))
	vals := make(map[string]string, len(base)+len(overrides))
	add := func(entry string) {
		key, _, ok := strings.Cut(entry, "=")
		if !ok || key == "" {
			return
		}
		if _, seen := vals[key]; !seen {
			order = append(order, key)
		}
		vals[key] = entry
	}
	for _, entry := range base {
		add(entry)
	}
	for _, entry := range overrides {
		add(entry)
	}
	out := make([]string, 0, len(order))
	for _, key := range order {
		out = append(out, vals[key])
	}
	return out
}

// Isolate points cmd at a scrubbed environment so GIT_DIR cannot override cmd.Dir.
func Isolate(cmd *exec.Cmd) {
	if cmd.Env == nil {
		cmd.Env = Environ()
		return
	}
	cmd.Env = Scrub(cmd.Env)
}

// UnsetRepoEnv clears repository-locating variables until t finishes.
func UnsetRepoEnv(t *testing.T) {
	t.Helper()
	prev := map[string]string{}
	for _, key := range repoEnvKeys {
		val, ok := os.LookupEnv(key)
		if !ok {
			continue
		}
		prev[key] = val
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for key, val := range prev {
			_ = os.Setenv(key, val)
		}
	})
}

// Command returns a git command that runs in dir and cannot see repository-locating variables.
// It invokes the git on PATH so a benchmark tracer placed there records the call.
func Command(dir string, args ...string) *exec.Cmd {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	Isolate(cmd)
	return cmd
}

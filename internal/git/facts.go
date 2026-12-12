package git

import (
	"fmt"
	"os"
	"strings"
	"sync"
)

// repoFactComponents is one rev-parse query per line of repoFactArgs.
// --show-toplevel is last: in a bare repository it exits, and any query
// after it would not be printed. Git 2.40's git-rev-parse(1) already
// documents the batching ("Usually the output is made one line per flag
// and parameter"), which is older than MinVersion.
var repoFactComponents = [][]string{
	{"rev-parse", "--git-dir"},
	{"rev-parse", "--git-common-dir"},
	{"rev-parse", "--is-bare-repository"},
	{"rev-parse", "--git-path", "MERGE_HEAD"},
	{"rev-parse", "--git-path", "CHERRY_PICK_HEAD"},
	{"rev-parse", "--git-path", "REVERT_HEAD"},
	{"rev-parse", "--git-path", "rebase-merge"},
	{"rev-parse", "--git-path", "rebase-apply"},
	{"rev-parse", "--git-path", "BISECT_LOG"},
	{"rev-parse", "--show-toplevel"},
}

var repoFactArgs = []string{
	"rev-parse",
	"--git-dir",
	"--git-common-dir",
	"--is-bare-repository",
	"--git-path", "MERGE_HEAD",
	"--git-path", "CHERRY_PICK_HEAD",
	"--git-path", "REVERT_HEAD",
	"--git-path", "rebase-merge",
	"--git-path", "rebase-apply",
	"--git-path", "BISECT_LOG",
	"--show-toplevel",
}

var metadataNames = []string{
	"MERGE_HEAD",
	"CHERRY_PICK_HEAD",
	"REVERT_HEAD",
	"rebase-merge",
	"rebase-apply",
	"BISECT_LOG",
}

type queryField struct {
	out string
	err error
}

type repoFacts struct {
	gitDir, gitCommon, bare, top queryField
	paths                        map[string]queryField
}

type factKey struct {
	cwd, gitDir, workTree, runner string
}

type factEntry struct {
	epoch uint64
	facts repoFacts
}

var (
	factsMu    sync.Mutex
	factsEpoch uint64
	factsCache = map[factKey]factEntry{}
)

func invalidateRepoFacts() {
	factsMu.Lock()
	factsEpoch++
	factsCache = map[factKey]factEntry{}
	factsMu.Unlock()
}

func noteLayout(args []string) {
	if layoutChanging(args) {
		invalidateRepoFacts()
	}
}

func layoutChanging(args []string) bool {
	args = skipGitGlobal(args)
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "init", "clone":
		return true
	case "worktree":
		return len(args) > 1 && (args[1] == "add" || args[1] == "remove")
	default:
		return false
	}
}

func skipGitGlobal(args []string) []string {
	for len(args) > 0 {
		a := args[0]
		switch {
		case a == "-C" || a == "-c" || a == "--git-dir" || a == "--work-tree" || a == "--namespace" || a == "--super-prefix" || a == "--config-env":
			if len(args) < 2 {
				return nil
			}
			args = args[2:]
		case strings.HasPrefix(a, "--git-dir=") || strings.HasPrefix(a, "--work-tree=") || strings.HasPrefix(a, "--namespace=") || strings.HasPrefix(a, "--super-prefix=") || (strings.HasPrefix(a, "-C") && a != "-C"):
			args = args[1:]
		case a == "--bare" || a == "--no-pager" || a == "--paginate" || a == "--no-replace-objects" || a == "--literal-pathspecs" || a == "-p" || a == "-P" || a == "--no-optional-locks":
			args = args[1:]
		default:
			return args
		}
	}
	return args
}

func runnerIdentity() string {
	switch r := current.(type) {
	case RealRunner:
		return "real"
	case *MemoryRunner:
		return fmt.Sprintf("mem:%p", r)
	default:
		return fmt.Sprintf("other:%T", current)
	}
}

func factKeyNow() (factKey, bool) {
	cwd, err := os.Getwd()
	if err != nil {
		return factKey{}, false
	}
	return factKey{
		cwd:      cwd,
		gitDir:   os.Getenv("GIT_DIR"),
		workTree: os.Getenv("GIT_WORK_TREE"),
		runner:   runnerIdentity(),
	}, true
}

func cachedReal() repoFacts {
	key, keyOK := factKeyNow()
	factsMu.Lock()
	epoch := factsEpoch
	if keyOK {
		if ent, hit := factsCache[key]; hit && ent.epoch == epoch {
			factsMu.Unlock()
			return ent.facts
		}
	}
	factsMu.Unlock()

	loaded := loadReal()
	if !keyOK {
		return loaded
	}
	factsMu.Lock()
	if factsEpoch != epoch {
		factsMu.Unlock()
		return cachedReal()
	}
	factsCache[key] = factEntry{epoch: epoch, facts: loaded}
	factsMu.Unlock()
	return loaded
}

func loadReal() repoFacts {
	stdout, stderr, err := outputSplit(repoFactArgs...)
	lines := splitFactLines(stdout)
	switch {
	case err == nil && len(lines) == len(repoFactComponents):
		return fieldsToFacts(lineFields(lines))
	case err != nil && len(lines) == len(repoFactComponents)-1:
		fields := lineFields(lines)
		fields = append(fields, queryField{out: trimFact(stderr), err: err})
		return fieldsToFacts(fields)
	case err != nil && len(lines) == 0:
		return failedAll(trimFact(stderr), err)
	default:
		return loadRealSeparate()
	}
}

func loadRealSeparate() repoFacts {
	fields := make([]queryField, len(repoFactComponents))
	for i, args := range repoFactComponents {
		out, err := outputWithEnv(nil, args...)
		fields[i] = queryField{out: out, err: err}
	}
	return fieldsToFacts(fields)
}

func fieldsToFacts(fields []queryField) repoFacts {
	f := repoFacts{paths: make(map[string]queryField, len(metadataNames))}
	f.gitDir = fields[0]
	f.gitCommon = fields[1]
	f.bare = fields[2]
	for i, name := range metadataNames {
		f.paths[name] = fields[3+i]
	}
	f.top = fields[9]
	return f
}

func failedAll(msg string, err error) repoFacts {
	bad := queryField{out: msg, err: err}
	fields := make([]queryField, len(repoFactComponents))
	for i := range fields {
		fields[i] = bad
	}
	return fieldsToFacts(fields)
}

func lineFields(lines []string) []queryField {
	fields := make([]queryField, len(lines))
	for i, line := range lines {
		fields[i] = queryField{out: trimFact(line)}
	}
	return fields
}

func splitFactLines(s string) []string {
	s = strings.TrimRight(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func trimFact(s string) string {
	return strings.TrimRight(s, " \t\r\n")
}

// ShowToplevel is rev-parse --show-toplevel. On the real git binary the
// result comes from one batched, cached query.
func ShowToplevel() (string, error) {
	if _, ok := current.(RealRunner); ok {
		f := cachedReal()
		return f.top.out, f.top.err
	}
	return current.Output("rev-parse", "--show-toplevel")
}

// GitDir is rev-parse --git-dir.
func GitDir() (string, error) {
	if _, ok := current.(RealRunner); ok {
		f := cachedReal()
		return f.gitDir.out, f.gitDir.err
	}
	return current.Output("rev-parse", "--git-dir")
}

// GitCommonDir is rev-parse --git-common-dir.
func GitCommonDir() (string, error) {
	if _, ok := current.(RealRunner); ok {
		f := cachedReal()
		return f.gitCommon.out, f.gitCommon.err
	}
	return current.Output("rev-parse", "--git-common-dir")
}

// BareRepository is the output of rev-parse --is-bare-repository ("true" or "false").
func BareRepository() (string, error) {
	if _, ok := current.(RealRunner); ok {
		f := cachedReal()
		return f.bare.out, f.bare.err
	}
	return current.Output("rev-parse", "--is-bare-repository")
}

// CachedGitPath is rev-parse --git-path for a metadata name, served from the
// real-git fact cache. ok is false when the process runner is not real git,
// so callers keep issuing the individual command.
func CachedGitPath(name string) (path string, err error, ok bool) {
	if _, real := current.(RealRunner); !real {
		return "", nil, false
	}
	f := cachedReal()
	p, found := f.paths[name]
	if !found {
		return "", nil, false
	}
	if p.err != nil {
		return "", p.err, true
	}
	return strings.TrimSpace(p.out), nil, true
}

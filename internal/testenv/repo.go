package testenv

import (
	"strings"
	"testing"
)

// Repository is a temporary git repository. Its commands run in Dir with
// repository-locating variables removed, so an inherited GIT_DIR cannot redirect them.
type Repository struct {
	t   *testing.T
	Dir string
}

// Repo creates a temporary repository on the hermetic default branch.
func Repo(t *testing.T) *Repository {
	t.Helper()
	dir := t.TempDir()
	r := &Repository{t: t, Dir: dir}
	r.Git("init", "-q", "-b", "main")
	return r
}

// Git runs git in the repository and returns trimmed combined output.
func (r *Repository) Git(args ...string) string {
	r.t.Helper()
	cmd := Command(r.Dir, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

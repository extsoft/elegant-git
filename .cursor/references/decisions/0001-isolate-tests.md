# 0001 Isolate tests from the repository

Status: accepted
Date: 2026-12-07

## Context

Tests started in the package directory, inside the repository, and used the
developer's git config. A hook also exported `GIT_DIR` and the other variables
git uses to find a repository, so a test could read that repository. Copying a
safe setup into each package had already drifted.

## Options

1. Keep a hermetic setup in each package. Easy to start, and easy to forget.
   The copies had already diverged.
2. One shared test helper, required for every package that has tests. One
   place owns the rule, and a missing call fails the suite.
3. Isolate only the benchmark or CI. The measured run would be safe, and an
   editor or a hook would still run tests in the repository.

## Decision

Option 2. `internal/testenv` owns the temporary directory, temporary home,
hermetic git config, and the clearing of repository variables. Every test
package calls it from `TestMain`. A package that does not is failed by a check
in that package.

## Consequences

Each test package starts outside the repository. Home, global git config, and
these variables are set or cleared first: `GIT_DIR`, `GIT_WORK_TREE`,
`GIT_INDEX_FILE`, `GIT_COMMON_DIR`, `GIT_OBJECT_DIRECTORY`,
`GIT_ALTERNATE_OBJECT_DIRECTORIES`, `GIT_PREFIX`, and `GIT_NAMESPACE`. The git
config does not sign, run maintenance, or use hooks. Real git belongs in a
temporary directory. `testenv.Repo` builds one; helpers that already do that
stay. The benchmark fails when a git command still runs against the sandbox
copy.

Other inherited variables are left alone, including author and committer
names, `GIT_CONFIG_PARAMETERS`, `ELEGANT_GIT_REPO_STATE_FILE`,
`ELEGANT_GIT_CMD_STATE_FILE`, and `ELEGANT_GIT_DEPTH`.

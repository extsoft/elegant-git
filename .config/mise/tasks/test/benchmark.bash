#!/usr/bin/env bash
#MISE description="Benchmark tests in a sandbox (time, leaks, mutations)"
# Times the Go suite in a throwaway copy of the worktree.
#
# HOME is a temp directory holding tasks/test/gitconfig, not the user's
# ~/.gitconfig, so the run does not depend on who launches it. GOCACHE,
# GOMODCACHE, and GOPATH stay on the real paths. The temp repo and temp home
# are removed on exit. Nothing is written to the launch repo unless --save
# names a path.
#
# A git wrapper is first on PATH. It logs the process directory, GIT_DIR, and
# -C / --git-dir / --work-tree. A leak is a call aimed at the sandbox without a
# git dir outside that copy. --no-trace omits the wrapper so timings can be
# compared; leaks are not collected then. The tracer makes a full run slower
# than plain go test (about 5 ms per call on the 2026-12-08 machine).
#
# The report ends with:
#   bench: median=…s target=30s result=PASS|REPORT|FAIL
# PASS is within EG_TEST_TARGET_SECONDS (default 30), with tests passing and no
# leaks or snapshot changes. REPORT is over the target and exits 0 until
# --enforce. FAIL is a test failure, a leak, or a change to the sandbox, the
# temp home, or the launch repo (status, diff, diff --cached, refs, stash).
#
# go test passes -buildvcs=false so the toolchain does not read the sandbox
# while it links test binaries. New eg-gitconfig-*, eg-cli-test-*, and
# eg-testenv-* directories in TMPDIR are removed.
#
# --update-weights writes per-test times to internal/testenv/weights.json in
# the launch repository after the safety snapshots, so the write is not a
# mutation of the measured tree. A partial --packages run updates only the
# packages it measured.
# TMPDIR itself is not redirected.
#
# Recorded 2026-12-08 on this machine, while the bench still copied
# ~/.gitconfig: traced full suite 261.31 / 269.52 / 294.07 s, median 269.52 s.
# Untraced median 174.35 s (174.35 / 173.66 / 212.41). internal/cli/repo was
# 56.40 s traced (3414 calls) and 39.57 s with --no-trace.
set -o pipefail -o errexit -o nounset

usage() {
  cat <<'EOF'
Usage: mise run test:benchmark -- [options]

Options:
  --runs N          Measured runs (default 3)
  --packages LIST   Comma-separated go test packages (default ./...)
  --hook            Point GIT_DIR, GIT_WORK_TREE, and GIT_INDEX_FILE at the sandbox
  --no-trace        Time the tests without the git tracer (leaks are not collected)
  --enforce         Fail when the median exceeds EG_TEST_TARGET_SECONDS
  --save FILE       Also write the report to FILE
  --update-weights  Record per-test times in internal/testenv/weights.json
  -h, --help        Show this help
EOF
}

usage_err() {
  echo "bench: $*" >&2
  exit 2
}

runs=3
enforce=0
hook=0
no_trace=0
save=""
packages=""
update_weights=0

while [[ $# -gt 0 ]]; do
  case $1 in
  --runs)
    [[ $# -ge 2 ]] || usage_err "--runs needs a value"
    runs=$2
    shift 2
    ;;
  --runs=*)
    runs=${1#*=}
    shift
    ;;
  --packages)
    [[ $# -ge 2 ]] || usage_err "--packages needs a value"
    packages="${packages:+${packages},}$2"
    shift 2
    ;;
  --packages=*)
    packages="${packages:+${packages},}${1#*=}"
    shift
    ;;
  --hook)
    hook=1
    shift
    ;;
  --no-trace)
    no_trace=1
    shift
    ;;
  --enforce)
    enforce=1
    shift
    ;;
  --save)
    [[ $# -ge 2 ]] || usage_err "--save needs a path"
    save=$2
    shift 2
    ;;
  --save=*)
    save=${1#*=}
    shift
    ;;
  --update-weights)
    update_weights=1
    shift
    ;;
  -h | --help)
    usage
    exit 0
    ;;
  *)
    usage_err "unknown argument: $1"
    ;;
  esac
done

case ${runs} in
'' | *[!0-9]*) usage_err "--runs must be a positive integer" ;;
esac
if [[ ${runs} -lt 1 ]]; then
  usage_err "--runs must be >= 1"
fi

target=${EG_TEST_TARGET_SECONDS:-30}
case ${target} in
'' | *[!0-9.]*) usage_err "EG_TEST_TARGET_SECONDS must be a number" ;;
esac

invoke_pwd=${MISE_ORIGINAL_CWD:-$(pwd)}
root=$(git rev-parse --show-toplevel)
cd "${root}"

real_exec=$(git --exec-path)
real_git="${real_exec%/}/git"
if [[ ! -x ${real_git} ]]; then
  usage_err "real git not executable at ${real_git}"
fi

gocache=$(go env GOCACHE)
gomodcache=$(go env GOMODCACHE)
gopath=$(go env GOPATH)
module=$(awk '$1 == "module" { print $2; exit }' "${root}/go.mod")
if [[ -z ${module} ]]; then
  usage_err "module path not found in go.mod"
fi

script_dir=$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)

sandbox=""
# shellcheck disable=SC2317 # invoked by the EXIT trap
cleanup() {
  if [[ -n ${sandbox} && -d ${sandbox} ]]; then
    rm -rf "${sandbox}"
  fi
}
trap 'cleanup' EXIT

sandbox=$(mktemp -d "${TMPDIR:-/tmp}/eg-bench.XXXXXXXX")
repo="${sandbox}/repo"
home="${sandbox}/home"
mkdir -p "${repo}" "${home}" "${sandbox}/empty-hooks" "${sandbox}/bin"

echo "bench: copying worktree" >&2
while IFS= read -r -d '' file; do
  # Deleted tracked paths and gitlinks are not files we can copy.
  if [[ ! -e ${file} || -d ${file} ]]; then
    continue
  fi
  dest="${repo}/${file}"
  mkdir -p "$(dirname -- "${dest}")"
  cp -p -- "${file}" "${dest}"
done < <(git ls-files -co --exclude-standard -z)

git_isolated() {
  env \
    -u GIT_DIR \
    -u GIT_WORK_TREE \
    -u GIT_INDEX_FILE \
    -u GIT_PREFIX \
    -u GIT_COMMON_DIR \
    -u GIT_OBJECT_DIRECTORY \
    -u GIT_ALTERNATE_OBJECT_DIRECTORIES \
    -u GIT_NAMESPACE \
    -u GIT_CONFIG_GLOBAL \
    -u GIT_CONFIG_SYSTEM \
    -u GIT_CONFIG_COUNT \
    GIT_CONFIG_GLOBAL=/dev/null \
    GIT_CONFIG_NOSYSTEM=1 \
    GIT_OPTIONAL_LOCKS=0 \
    "${real_git}" "$@"
}

echo "bench: creating sandbox repository" >&2
git_isolated -C "${repo}" init -q
git_isolated -C "${repo}" symbolic-ref HEAD refs/heads/main
git_isolated -C "${repo}" \
  -c user.email=bench@example.com \
  -c user.name=bench \
  -c commit.gpgsign=false \
  -c core.hooksPath="${sandbox}/empty-hooks" \
  add -A
git_isolated -C "${repo}" \
  -c user.email=bench@example.com \
  -c user.name=bench \
  -c commit.gpgsign=false \
  -c core.hooksPath="${sandbox}/empty-hooks" \
  commit -q -m "bench snapshot"

cp -p -- "${script_dir}/gitconfig" "${home}/.gitconfig"

repo=$(cd -P "${repo}" && pwd)
home=$(cd -P "${home}" && pwd)

snapshot_repo() {
  local out=$1
  {
    echo "# files"
    (
      cd "${repo}"
      # Skip the index. git status refreshes its stat cache, so the file bytes
      # change even when the staged tree does not. status and diff cover it.
      find . -type f \
        ! -path './.git/objects/*' \
        ! -path './.git/index' \
        ! -path './.git/index.lock' \
        -print | LC_ALL=C sort | while IFS= read -r f; do
        cksum "${f}"
      done
    )
    echo "# status"
    git_isolated -C "${repo}" status --ignored --porcelain=v1 --untracked-files=all
    echo "# diff"
    git_isolated -C "${repo}" diff
    echo "# cached"
    git_isolated -C "${repo}" diff --cached
    echo "# refs"
    git_isolated -C "${repo}" show-ref --head || true
    echo "# stash"
    git_isolated -C "${repo}" stash list
    echo "# worktrees"
    git_isolated -C "${repo}" worktree list --porcelain
    echo "# config"
    git_isolated -C "${repo}" config --local --list || true
  } >"${out}"
}

snapshot_origin() {
  local out=$1
  {
    echo "# status"
    git_isolated -C "${root}" --no-optional-locks status --ignored --porcelain=v1 --untracked-files=all
    echo "# diff"
    git_isolated -C "${root}" --no-optional-locks diff
    echo "# cached"
    git_isolated -C "${root}" --no-optional-locks diff --cached
    echo "# refs"
    git_isolated -C "${root}" show-ref --head || true
    echo "# stash"
    git_isolated -C "${root}" stash list
  } >"${out}"
}

snapshot_home() {
  local out=$1
  (
    cd "${home}"
    find . -type f -print | LC_ALL=C sort | while IFS= read -r f; do
      case ${f} in
      ./Library/Application\ Support/go/telemetry | ./Library/Application\ Support/go/telemetry/*)
        continue
        ;;
      ./.config/go/telemetry | ./.config/go/telemetry/*)
        continue
        ;;
      ./Library/Caches | ./Library/Caches/*)
        continue
        ;;
      ./.cache | ./.cache/*)
        continue
        ;;
      */__pycache__ | */__pycache__/* | *.pyc)
        continue
        ;;
      esac
      cksum "${f}"
    done
  ) >"${out}"
}

echo "bench: snapshot before" >&2
snapshot_origin "${sandbox}/origin-before"
snapshot_repo "${sandbox}/repo-before"
snapshot_home "${sandbox}/home-before"

echo "bench: building git tracer" >&2
go build -buildvcs=false -o "${sandbox}/bin/benchtool" "${script_dir}/benchtool.go"
if [[ ${no_trace} -eq 0 ]]; then
  ln -s benchtool "${sandbox}/bin/git"
fi

tmp_root=${TMPDIR:-/tmp}
tmp_root=${tmp_root%/}
list_tmp() {
  find "${tmp_root}" -mindepth 1 -maxdepth 1 -print | LC_ALL=C sort
}
list_tmp >"${sandbox}/tmp-before"

pkg_args=()
if [[ -n ${packages} ]]; then
  rest="${packages},"
  while [[ ${rest} == *,* ]]; do
    part=${rest%%,*}
    rest=${rest#*,}
    if [[ -n ${part} ]]; then
      pkg_args+=("${part}")
    fi
  done
else
  pkg_args=(./...)
fi

read_load() {
  if [[ -r /proc/loadavg ]]; then
    awk '{ print $1, $2, $3 }' /proc/loadavg
    return
  fi
  sysctl -n vm.loadavg | tr -d '{}"' | awk '{$1=$1; print}'
}

export HOME="${home}"
export GOCACHE="${gocache}"
export GOMODCACHE="${gomodcache}"
export GOPATH="${gopath}"
export GOTOOLCHAIN=local
export EG_GIT_TRACE_LOG="${sandbox}/gitcalls.log"
export EG_GIT_REAL="${real_git}"
if [[ ${no_trace} -eq 0 ]]; then
  export PATH="${sandbox}/bin:${PATH}"
else
  echo "bench: tracing off" >&2
fi
hash -r

unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_PREFIX GIT_COMMON_DIR \
  GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_NAMESPACE \
  GIT_CONFIG_GLOBAL GIT_CONFIG_SYSTEM GIT_CONFIG_COUNT \
  ELEGANT_GIT_STATE_FILE ELEGANT_GIT_REPO_STATE_FILE

if [[ ${hook} -eq 1 ]]; then
  export GIT_DIR="${repo}/.git"
  export GIT_WORK_TREE="${repo}"
  export GIT_INDEX_FILE="${repo}/.git/index"
fi

cd "${repo}"

load_start=$(read_load || true)
echo "bench: warming up" >&2
go test -count=1 -buildvcs=false -run '^$' "${pkg_args[@]}"
: >"${sandbox}/gitcalls.log"

i=1
while [[ ${i} -le ${runs} ]]; do
  echo "bench: run ${i}/${runs}" >&2
  start=$("${sandbox}/bin/benchtool" now)
  set +e
  go test -count=1 -buildvcs=false -json "${pkg_args[@]}" >"${sandbox}/run-${i}.json" 2>"${sandbox}/run-${i}.err"
  rc=$?
  set -e
  end=$("${sandbox}/bin/benchtool" now)
  printf '%s\n' "${start},${end},${rc}" >"${sandbox}/run-${i}.meta"
  i=$((i + 1))
done

load_end=$(read_load || true)
printf 'start %s\nend %s\n' "${load_start}" "${load_end}" >"${sandbox}/load.txt"

list_tmp >"${sandbox}/tmp-after"
: >"${sandbox}/tmp-removed"
while IFS= read -r path; do
  [[ -n ${path} ]] || continue
  name=$(basename -- "${path}")
  case ${name} in
  eg-gitconfig-* | eg-cli-test-* | eg-testenv-*)
    rm -rf -- "${path}"
    printf '%s\n' "${name}" >>"${sandbox}/tmp-removed"
    ;;
  esac
done < <(comm -13 "${sandbox}/tmp-before" "${sandbox}/tmp-after")

echo "bench: snapshot after" >&2
snapshot_origin "${sandbox}/origin-after"
snapshot_repo "${sandbox}/repo-after"
snapshot_home "${sandbox}/home-after"

analyze=(
  "${sandbox}/bin/benchtool" analyze
  --module "${module}"
  --repo "${repo}"
  --log "${sandbox}/gitcalls.log"
  --target "${target}"
  --load-file "${sandbox}/load.txt"
  --repo-before "${sandbox}/repo-before"
  --repo-after "${sandbox}/repo-after"
  --home-before "${sandbox}/home-before"
  --home-after "${sandbox}/home-after"
  --origin-before "${sandbox}/origin-before"
  --origin-after "${sandbox}/origin-after"
  --temp-removed "${sandbox}/tmp-removed"
)
if [[ ${no_trace} -eq 1 ]]; then
  analyze+=(--no-trace)
fi
if [[ ${enforce} -eq 1 ]]; then
  analyze+=(--enforce)
fi

i=1
while [[ ${i} -le ${runs} ]]; do
  meta=$(cat "${sandbox}/run-${i}.meta")
  analyze+=(--run "${i},${meta},${sandbox}/run-${i}.json,${sandbox}/run-${i}.err")
  i=$((i + 1))
done

report="${sandbox}/report.txt"
set +e
"${analyze[@]}" >"${report}"
analyze_rc=$?
set -e
cat "${report}"

if [[ ${update_weights} -eq 1 ]]; then
  weight_json=""
  j=${runs}
  while [[ ${j} -ge 1 ]]; do
    meta=$(cat "${sandbox}/run-${j}.meta")
    rc=${meta##*,}
    if [[ ${rc} == 0 ]]; then
      weight_json="${sandbox}/run-${j}.json"
      break
    fi
    j=$((j - 1))
  done
  if [[ -z ${weight_json} ]]; then
    echo "bench: --update-weights found no passing run" >&2
    if [[ ${analyze_rc} -eq 0 ]]; then
      analyze_rc=1
    fi
  else
    set +e
    "${sandbox}/bin/benchtool" weights --json "${weight_json}" --out "${root}/internal/testenv/weights.json"
    wrc=$?
    set -e
    if [[ ${wrc} -ne 0 ]]; then
      echo "bench: --update-weights failed" >&2
      if [[ ${analyze_rc} -eq 0 ]]; then
        analyze_rc=${wrc}
      fi
    fi
  fi
fi

if [[ -n ${save} ]]; then
  if [[ ${save} != /* ]]; then
    save="${invoke_pwd}/${save}"
  fi
  mkdir -p -- "$(dirname -- "${save}")"
  cp -- "${report}" "${save}"
fi

exit "${analyze_rc}"

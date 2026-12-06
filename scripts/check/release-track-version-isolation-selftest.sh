#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
SCRIPT_PATH="${ROOT_DIR}/scripts/check/release-track-version.sh"

# Fixture setup must never use the repository/index exported by our own caller.
while IFS= read -r name; do
  unset "${name}"
done < <(git rev-parse --local-env-vars)
unset GIT_CONFIG

work_dir="$(mktemp -d)"
trap 'rm -rf "${work_dir}"' EXIT
mkdir -p "${work_dir}/home"
export HOME="${work_dir}/home"
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_SYSTEM=/dev/null GIT_CONFIG_GLOBAL=/dev/null
export GIT_AUTHOR_NAME="Caller Fixture" GIT_AUTHOR_EMAIL="caller@example.com"
export GIT_COMMITTER_NAME="Caller Fixture" GIT_COMMITTER_EMAIL="caller@example.com"

failures=0

snapshot_caller() (
  cd "$1"
  local destination="$2"
  mkdir -p "${destination}"
  git rev-parse HEAD > "${destination}/head"
  git for-each-ref --format='%(refname) %(objectname)' > "${destination}/refs"
  cp README.md "${destination}/README.md"
  cp "$(git rev-parse --git-path index)" "${destination}/index"
  cp "$(git rev-parse --git-path config)" "${destination}/config"
)

check_caller_is_unchanged() {
  local layout="$1"
  local case_dir="${work_dir}/${layout}"
  local caller_dir="${case_dir}/caller"
  mkdir -p "${case_dir}/hooks"

  case "${layout}" in
    ordinary)
      git init -q --template= "${caller_dir}"
      ;;
    separate-git-dir)
      git init -q --template= --separate-git-dir="${case_dir}/metadata" "${caller_dir}"
      ;;
    linked-worktree)
      git init -q --template= "${case_dir}/main"
      git -C "${case_dir}/main" commit -qm 'fixture: main' --allow-empty
      git -C "${case_dir}/main" worktree add -q -b caller "${caller_dir}"
      ;;
  esac

  git -C "${caller_dir}" config user.name 'Caller Fixture'
  git -C "${caller_dir}" config user.email 'caller@example.com'
  printf 'original caller README\n' > "${caller_dir}/README.md"
  git -C "${caller_dir}" add README.md
  git -C "${caller_dir}" commit -qm 'fixture: caller'
  git -C "${caller_dir}" tag caller-keep
  printf 'staged caller README\n' > "${caller_dir}/README.md"
  git -C "${caller_dir}" add README.md
  printf 'unstaged caller README\n' > "${caller_dir}/README.md"

  local git_dir common_dir index_file
  git_dir="$(git -C "${caller_dir}" rev-parse --absolute-git-dir)"
  common_dir="$(cd "${caller_dir}"; cd "$(git rev-parse --git-common-dir)"; pwd)"
  index_file="${git_dir}/index"
  if [[ "${layout}" == linked-worktree ]]; then
    index_file="${case_dir}/alternate-index"
    cp "${git_dir}/index" "${index_file}"
    printf 'alternate index only\n' > "${caller_dir}/alternate.txt"
    GIT_INDEX_FILE="${index_file}" git -C "${caller_dir}" add alternate.txt
  fi
  # Prime write-tree's cache before taking byte-for-byte index snapshots.
  GIT_INDEX_FILE="${index_file}" git -C "${caller_dir}" write-tree > /dev/null

  # A nested commit in the unfixed script may invoke this hook again. Keep that
  # isolated failure finite while exercising Git's real exported hook context.
  cat > "${case_dir}/hooks/pre-commit" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
[[ "${RELEASE_TRACK_HOOK_ACTIVE:-}" != 1 ]] || exit 0
export RELEASE_TRACK_HOOK_ACTIVE=1
expected_tree="$(git write-tree)"
bash "${RELEASE_TRACK_TEST_SCRIPT}"
[[ "$(git write-tree)" == "${expected_tree}" ]]
EOF
  chmod +x "${case_dir}/hooks/pre-commit"

  # GIT_CONFIG is not listed by --local-env-vars on every supported Git version.
  printf '[caller]\n\tkeep = untouched\n' > "${case_dir}/caller.config"
  cp "${case_dir}/caller.config" "${case_dir}/config.before"
  cp "${index_file}" "${case_dir}/index.before"
  snapshot_caller "${caller_dir}" "${case_dir}/before"

  local status=0
  GIT_DIR="${git_dir}" GIT_COMMON_DIR="${common_dir}" \
  GIT_WORK_TREE="${caller_dir}" GIT_INDEX_FILE="${index_file}" \
  GIT_CONFIG="${case_dir}/caller.config" RELEASE_TRACK_TEST_SCRIPT="${SCRIPT_PATH}" \
    git -C "${caller_dir}" -c core.hooksPath="${case_dir}/hooks" hook run pre-commit \
      > "${case_dir}/hook.log" 2>&1 || status=$?

  snapshot_caller "${caller_dir}" "${case_dir}/after"
  local file
  for file in head refs README.md index config; do
    if ! cmp -s "${case_dir}/before/${file}" "${case_dir}/after/${file}"; then
      echo "${layout}: caller ${file} changed" >&2
      failures=$((failures + 1))
    fi
  done
  if ! cmp -s "${case_dir}/index.before" "${index_file}"; then
    echo "${layout}: hook index changed" >&2
    failures=$((failures + 1))
  fi
  if ! cmp -s "${case_dir}/config.before" "${case_dir}/caller.config"; then
    echo "${layout}: GIT_CONFIG file changed" >&2
    failures=$((failures + 1))
  fi
  if [[ "${status}" != 0 ]]; then
    echo "${layout}: release-track selftest failed in hook (exit ${status})" >&2
    tail -n 8 "${case_dir}/hook.log" >&2
    failures=$((failures + 1))
  fi
}

check_caller_is_unchanged ordinary
check_caller_is_unchanged separate-git-dir
check_caller_is_unchanged linked-worktree

if [[ "${failures}" != 0 ]]; then
  exit 1
fi
echo 'release-track isolation selftest: passed'

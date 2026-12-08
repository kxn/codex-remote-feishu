#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
BIN_DIR="${ROOT_DIR}/bin"
BUILD_OUTPUT="${BIN_DIR}/codex-remote"
GO_BIN="${GO_BIN:-go}"
BASE_DIR=""
INSTANCE=""
UPGRADE_SLOT=""
ALLOW_DIRTY=0
SKIP_ADMIN_UI_BUILD=0
BASE_DIR_SET=0
REPO_TARGET_SCRIPT="${ROOT_DIR}/scripts/install/repo-install-target.sh"
RESTORE_SHIM_EMBED=0

restore_shim_embed() {
  if [[ "${RESTORE_SHIM_EMBED}" == "1" ]]; then
    git -C "${ROOT_DIR}" checkout -- internal/shim/embed/ 2>/dev/null || true
    git -C "${ROOT_DIR}" clean -fd -- internal/shim/embed/ >/dev/null 2>&1 || true
  fi
}
trap restore_shim_embed EXIT

usage() {
  cat <<'EOF'
usage: ./upgrade-local.sh [--instance <id>] [--base-dir <dir>] [--slot <slot>] [--allow-dirty] [--skip-admin-ui-build]

Pull the current branch to the latest upstream commit, rebuild ./bin/codex-remote,
stage it into the fixed local-upgrade artifact path, and trigger the built-in
local upgrade transaction against the installed daemon state.

options:
  --instance <id>        override the repo install target instance
  --base-dir <dir>       override the install base dir resolved for that instance
  --slot <slot>          optional explicit upgrade slot label
  --allow-dirty          skip the clean-worktree guard before git pull
  --skip-admin-ui-build  reuse existing web/dist embedded assets without rebuilding Admin UI
  -h, --help             show this help text
EOF
}

resolve_build_branch() {
  if [[ -n "${CODEX_REMOTE_BUILD_BRANCH:-}" ]]; then
    printf '%s\n' "${CODEX_REMOTE_BUILD_BRANCH}"
    return
  fi
  local branch=""
  if branch="$(git branch --show-current 2>/dev/null)" && [[ -n "${branch}" ]]; then
    printf '%s\n' "${branch}"
    return
  fi
  printf '%s\n' "dev"
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --instance)
      [[ $# -ge 2 ]] || { echo "missing value for --instance" >&2; exit 1; }
      INSTANCE="$2"
      shift 2
      ;;
    --base-dir)
      [[ $# -ge 2 ]] || { echo "missing value for --base-dir" >&2; exit 1; }
      BASE_DIR="$2"
      BASE_DIR_SET=1
      shift 2
      ;;
    --slot)
      [[ $# -ge 2 ]] || { echo "missing value for --slot" >&2; exit 1; }
      UPGRADE_SLOT="$2"
      shift 2
      ;;
    --allow-dirty)
      ALLOW_DIRTY=1
      shift
      ;;
    --skip-admin-ui-build)
      SKIP_ADMIN_UI_BUILD=1
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "unknown argument: $1" >&2
      usage >&2
      exit 1
      ;;
  esac
done

cd "${ROOT_DIR}"

if [[ "${ALLOW_DIRTY}" != "1" ]]; then
  if ! git diff --quiet --ignore-submodules -- || ! git diff --cached --quiet --ignore-submodules --; then
    echo "working tree has uncommitted changes; commit/stash them first or rerun with --allow-dirty" >&2
    exit 1
  fi
fi

printf '[1/5] git pull --ff-only\n'
git pull --ff-only

printf '[2/5] resolve repo install target\n'
resolver_args=()
if [[ -n "${INSTANCE}" ]]; then
  resolver_args+=("--instance" "${INSTANCE}")
fi
if [[ "${BASE_DIR_SET}" == "1" ]]; then
  resolver_args+=("--base-dir" "${BASE_DIR}")
fi
eval "$("${REPO_TARGET_SCRIPT}" --format shell "${resolver_args[@]}")"

printf 'target instance: %s\n' "${CODEX_REMOTE_TARGET_INSTANCE_ID}"
printf 'target state: %s\n' "${CODEX_REMOTE_TARGET_STATE_PATH}"
printf 'target log: %s\n' "${CODEX_REMOTE_TARGET_LOG_PATH}"
printf 'target admin: %s\n' "${CODEX_REMOTE_TARGET_ADMIN_URL}"

printf '[3/5] build %s\n' "${BUILD_OUTPUT}"
mkdir -p "${BIN_DIR}"
BUILD_BRANCH="$(resolve_build_branch)"
if [[ "${SKIP_ADMIN_UI_BUILD}" != "1" ]]; then
  bash "${ROOT_DIR}/scripts/web/build-admin-ui.sh"
fi
CLOUDFLARED_EMBED_ALLOW_DOWNLOAD=0 \
  bash "${ROOT_DIR}/scripts/externalaccess/prepare-cloudflared-embed.sh"
if git -C "${ROOT_DIR}" rev-parse --is-inside-work-tree >/dev/null 2>&1 && \
   [[ -z "$(git -C "${ROOT_DIR}" status --porcelain -- internal/shim/embed/)" ]]; then
  RESTORE_SHIM_EMBED=1
fi
bash "${ROOT_DIR}/scripts/shim/prepare-shim-embed.sh"
"${GO_BIN}" build -ldflags "-X main.branch=${BUILD_BRANCH}" -o "${BUILD_OUTPUT}" "${ROOT_DIR}/cmd/codex-remote"

if [[ ! -f "${CODEX_REMOTE_TARGET_STATE_PATH}" ]]; then
  echo "install state not found: ${CODEX_REMOTE_TARGET_STATE_PATH}" >&2
  echo "build ./bin/codex-remote and run './bin/codex-remote install -bootstrap-only -start-daemon' first, or pass --base-dir for the installed environment" >&2
  exit 1
fi

printf '[4/5] stage local artifact %s\n' "${CODEX_REMOTE_TARGET_LOCAL_UPGRADE_ARTIFACT_PATH}"
mkdir -p "$(dirname "${CODEX_REMOTE_TARGET_LOCAL_UPGRADE_ARTIFACT_PATH}")"
cp "${BUILD_OUTPUT}" "${CODEX_REMOTE_TARGET_LOCAL_UPGRADE_ARTIFACT_PATH}"
chmod +x "${CODEX_REMOTE_TARGET_LOCAL_UPGRADE_ARTIFACT_PATH}"

printf '[5/5] request built-in local upgrade transaction\n'
unset http_proxy https_proxy HTTP_PROXY HTTPS_PROXY ALL_PROXY all_proxy

cmd=("${BUILD_OUTPUT}" local-upgrade "-state-path" "${CODEX_REMOTE_TARGET_STATE_PATH}")
if [[ -n "${UPGRADE_SLOT}" ]]; then
  cmd+=("-slot" "${UPGRADE_SLOT}")
fi
CODEX_REMOTE_REPO_ROOT="${ROOT_DIR}" "${cmd[@]}"

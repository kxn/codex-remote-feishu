#!/usr/bin/env bash
set -euo pipefail

REPO="${CODEX_REMOTE_REPO:-kxn/codex-remote-feishu}"
VERSION="${CODEX_REMOTE_VERSION:-}"
BASE_URL="${CODEX_REMOTE_BASE_URL:-}"
INSTALL_ROOT="${CODEX_REMOTE_INSTALL_ROOT:-}"
RELEASES_API_URL="${CODEX_REMOTE_RELEASES_API_URL:-}"
SKIP_SETUP="${CODEX_REMOTE_SKIP_SETUP:-0}"
TRACK="production"
DOWNLOAD_ONLY=0

usage() {
  cat <<'EOF'
Usage: install-release.sh [options] [-- install-args...]

Downloads the latest compatible Codex Remote Feishu production release package,
extracts it locally, bootstraps the installed binary, starts the local
daemon, and prints the WebSetup URL.

Options:
  --version <version>    Install a specific version instead of track latest
  --track <name>         Install the latest release from production|beta|alpha
  --repo <owner/name>    GitHub repository to use
  --install-root <dir>   Directory used to store downloaded releases
  --download-only        Download and extract, but do not run codex-remote install
  -h, --help             Show this help

Environment overrides:
  CODEX_REMOTE_VERSION
  CODEX_REMOTE_REPO
  CODEX_REMOTE_BASE_URL
  CODEX_REMOTE_INSTALL_ROOT
  CODEX_REMOTE_SKIP_SETUP=1

Examples:
  curl -fsSL https://raw.githubusercontent.com/kxn/codex-remote-feishu/master/install-release.sh | bash
  curl -fsSL https://raw.githubusercontent.com/kxn/codex-remote-feishu/master/install-release.sh | bash -s -- --track beta
  curl -fsSL https://raw.githubusercontent.com/kxn/codex-remote-feishu/master/install-release.sh | bash -s -- --version v1.0.0
  curl -fsSL https://raw.githubusercontent.com/kxn/codex-remote-feishu/master/install-release.sh | bash -s -- -- --install-bin-dir /opt/codex-remote/bin
EOF
}

validate_track() {
  case "$1" in
    production|beta|alpha) ;;
    *)
      echo "Unsupported release track: $1. Use production, beta, or alpha." >&2
      exit 1
      ;;
  esac
}

install_args=()
while [[ $# -gt 0 ]]; do
  case "$1" in
    --version)
      VERSION="${2:-}"
      shift 2
      ;;
    --track)
      TRACK="${2:-}"
      shift 2
      ;;
    --repo)
      REPO="${2:-}"
      shift 2
      ;;
    --install-root)
      INSTALL_ROOT="${2:-}"
      shift 2
      ;;
    --download-only)
      DOWNLOAD_ONLY=1
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    --)
      shift
      install_args=("$@")
      break
      ;;
    *)
      install_args+=("$1")
      shift
      ;;
  esac
done

validate_track "${TRACK}"

detect_goos() {
  case "$(uname -s)" in
    Linux) echo "linux" ;;
    Darwin) echo "darwin" ;;
    *)
      echo "Unsupported operating system for curl installer: $(uname -s)" >&2
      echo "Use the packaged archive for your platform instead." >&2
      exit 1
      ;;
  esac
}

detect_goarch() {
  case "$(uname -m)" in
    x86_64|amd64) echo "amd64" ;;
    arm64|aarch64) echo "arm64" ;;
    *)
      echo "Unsupported architecture: $(uname -m)" >&2
      exit 1
      ;;
  esac
}

default_install_root() {
  local goos="$1"
  case "${goos}" in
    darwin)
      printf '%s\n' "${HOME}/Library/Application Support/codex-remote/releases"
      ;;
    *)
      printf '%s\n' "${XDG_DATA_HOME:-${HOME}/.local/share}/codex-remote/releases"
      ;;
  esac
}

curl_with_localhost_bypass() {
  local url="$1"
  shift || true

  local -a curl_args=(-fSL -S)
  case "${url}" in
    http://127.0.0.1:*|http://localhost:*|https://127.0.0.1:*|https://localhost:*)
      curl_args+=(--noproxy '*')
      ;;
  esac

  local gh_token="${GITHUB_TOKEN:-${GH_TOKEN:-}}"
  if [[ -n "${gh_token}" ]]; then
    case "${url}" in
      https://api.github.com/*|https://github.com/*)
        curl_args+=(-H "Authorization: Bearer ${gh_token}")
        ;;
    esac
  fi

  # Show progress bar in terminals, stay silent otherwise (piped install).
  if [[ -t 2 ]]; then
    curl_args+=(--progress-bar)
  else
    curl_args+=(--silent)
  fi

  curl "${curl_args[@]}" "$@" "${url}"
}

# download_file downloads a URL to a local path with progress reporting.
download_file() {
  local url="$1"
  local output="$2"

  printf '  Downloading...\n' >&2
  curl_with_localhost_bypass "${url}" -o "${output}"
  printf '  Download complete.\n' >&2
}

extract_release_string_field() {
  local release="$1"
  local field="$2"
  local raw

  raw="$(
    printf '%s' "${release}" |
      grep -o "\"${field}\":[[:space:]]*\"[^\"]*\"" |
      head -n1 ||
      true
  )"
  if [[ -z "${raw}" ]]; then
    return 1
  fi
  printf '%s\n' "${raw}" | sed -E "s/.*\"${field}\":[[:space:]]*\"([^\"]*)\".*/\1/"
}

extract_release_boolean_field() {
  local release="$1"
  local field="$2"
  local raw

  raw="$(
    printf '%s' "${release}" |
      grep -oE "\"${field}\":[[:space:]]*(true|false)" |
      head -n1 ||
      true
  )"
  if [[ -z "${raw}" ]]; then
    return 1
  fi
  printf '%s\n' "${raw}" | sed -E 's/.*:(true|false)/\1/'
}

resolve_latest_version_from_release_api() {
  local track="$1"
  local api_url="${RELEASES_API_URL:-https://api.github.com/repos/${REPO}/releases?per_page=100}"
  local tag_pattern=""
  local expected_prerelease=""
  local tag_name=""
  local draft=""
  local prerelease=""

  case "${track}" in
    production)
      tag_pattern='^v[0-9]+\.[0-9]+\.[0-9]+$'
      expected_prerelease="false"
      ;;
    beta|alpha)
      tag_pattern="^v[0-9]+\.[0-9]+\.[0-9]+-${track}\\.[0-9]+$"
      expected_prerelease="true"
      ;;
  esac

  while IFS= read -r release; do
    [[ -n "${release}" ]] || continue
    tag_name="$(extract_release_string_field "${release}" "tag_name" || true)"
    draft="$(extract_release_boolean_field "${release}" "draft" || true)"
    prerelease="$(extract_release_boolean_field "${release}" "prerelease" || true)"

    if [[ -z "${tag_name}" || -z "${draft}" || -z "${prerelease}" ]]; then
      continue
    fi
    if [[ "${draft}" != "false" || "${prerelease}" != "${expected_prerelease}" ]]; then
      continue
    fi
    if [[ "${tag_name}" =~ ${tag_pattern} ]]; then
      printf '%s\n' "${tag_name}"
      return 0
    fi
  done < <(
    curl_with_localhost_bypass "${api_url}" |
      tr -d '[:space:]' |
      sed -E 's/^\[[[:space:]]*//' |
      sed -E 's/[[:space:]]*\]$//' |
      sed -E 's/,[[:space:]]*\{"url":"(https:\/\/api\.github\.com\/repos\/[^"]+\/releases\/[0-9]+)"/\n{"url":"\1"/g'
  )

  echo "Failed to resolve latest ${track} release." >&2
  exit 1
}

resolve_latest_version() {
  local track="$1"

  if [[ "${track}" != "production" || -n "${RELEASES_API_URL}" ]]; then
    resolve_latest_version_from_release_api "${track}"
    return
  fi

  local latest_url
  latest_url="$(curl_with_localhost_bypass "https://github.com/${REPO}/releases/latest" -I -o /dev/null -w '%{url_effective}')"
  if [[ "${latest_url}" == */releases/tag/* ]]; then
    printf '%s\n' "${latest_url##*/}"
    return
  fi
  resolve_latest_version_from_release_api "${track}"
}

goos="$(detect_goos)"
goarch="$(detect_goarch)"
if [[ -z "${VERSION}" ]]; then
  VERSION="$(resolve_latest_version "${TRACK}")"
fi
if [[ ! "${VERSION}" =~ ^v[0-9] ]]; then
  VERSION="v${VERSION}"
fi
if [[ -z "${INSTALL_ROOT}" ]]; then
  INSTALL_ROOT="$(default_install_root "${goos}")"
fi
mkdir -p "${INSTALL_ROOT}"

asset_name="codex-remote-feishu_${VERSION#v}_${goos}_${goarch}.tar.gz"
if [[ -z "${BASE_URL}" ]]; then
  asset_url="https://github.com/${REPO}/releases/download/${VERSION}/${asset_name}"
  checksums_url="https://github.com/${REPO}/releases/download/${VERSION}/checksums.txt"
else
  asset_url="${BASE_URL%/}/${asset_name}"
  checksums_url="${BASE_URL%/}/checksums.txt"
fi

compute_sha256() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | awk '{print $1}'
  else
    echo "SHA-256 verification requires sha256sum or shasum." >&2
    return 1
  fi
}

verify_downloaded_checksum() {
  local archive_file="$1"
  local checksums_file="${tmp_dir}/checksums.txt"
  local -a curl_args=(-fsSL -S)
  case "${checksums_url}" in
    http://127.0.0.1:*|http://localhost:*|https://127.0.0.1:*|https://localhost:*)
      curl_args+=(--noproxy '*')
      ;;
  esac
  if ! curl "${curl_args[@]}" "${checksums_url}" -o "${checksums_file}" 2>/dev/null; then
    if [[ -z "${BASE_URL}" ]]; then
      echo "Failed to download ${checksums_url} for SHA-256 verification." >&2
      return 1
    fi
    echo "warning: checksums.txt unavailable at custom BASE_URL; skipping checksum verification." >&2
    return 0
  fi
  local expected_sha=""
  expected_sha="$(awk -v name="${asset_name}" '{f=$2; sub(/^\*/, "", f); sub(/^.*\//, "", f); if (f == name) { print tolower($1); exit }}' "${checksums_file}")"
  if ! [[ "${expected_sha}" =~ ^[[:xdigit:]]{64}$ ]]; then
    echo "checksums.txt does not contain a valid SHA-256 entry for ${asset_name}." >&2
    return 1
  fi
  local actual_sha=""
  actual_sha="$(compute_sha256 "${archive_file}" | tr '[:upper:]' '[:lower:]')"
  if [[ "${actual_sha}" != "${expected_sha}" ]]; then
    echo "SHA-256 mismatch for ${asset_name}: want ${expected_sha}, got ${actual_sha}" >&2
    return 1
  fi
  printf '  Checksum verified (sha256:%s).\n' "${actual_sha:0:12}" >&2
}

tmp_dir="$(mktemp -d)"
cleanup() {
  rm -rf "${tmp_dir}"
}
trap cleanup EXIT

archive_path="${tmp_dir}/${asset_name}"
printf 'Installing Codex Remote %s (%s/%s)...\n' "${VERSION}" "${goos}" "${goarch}" >&2
download_file "${asset_url}" "${archive_path}"
verify_downloaded_checksum "${archive_path}"
printf '  Extracting... ' >&2
tar -xzf "${archive_path}" -C "${tmp_dir}"
printf 'done.\n' >&2

package_dir="${tmp_dir}/codex-remote-feishu_${VERSION#v}_${goos}_${goarch}"
if [[ ! -d "${package_dir}" ]]; then
  echo "Downloaded archive did not contain the expected package directory." >&2
  exit 1
fi

target_dir="${INSTALL_ROOT}/${VERSION}"
rm -rf "${target_dir}"
mkdir -p "$(dirname "${target_dir}")"
mv "${package_dir}" "${target_dir}"
ln -sfn "${target_dir}" "${INSTALL_ROOT}/current"

echo "Downloaded ${VERSION} to ${target_dir}"
echo "Current release link: ${INSTALL_ROOT}/current"

if [[ "${DOWNLOAD_ONLY}" == "1" || "${SKIP_SETUP}" == "1" ]]; then
  exit 0
fi

binary_path="${target_dir}/codex-remote"
if [[ ! -x "${binary_path}" ]]; then
  echo "Downloaded package did not contain an executable codex-remote binary." >&2
  exit 1
fi

has_service_manager_flag=0
for arg in ${install_args[@]+"${install_args[@]}"}; do
  case "${arg}" in
    -service-manager|--service-manager|-service-manager=*|--service-manager=*)
      has_service_manager_flag=1
      break
      ;;
  esac
done

service_manager_args=()
if [[ "${has_service_manager_flag}" == "0" ]]; then
  passwd_home=""
  if command -v getent >/dev/null 2>&1; then
    passwd_home="$(getent passwd "$(id -u)" 2>/dev/null | cut -d: -f6 || true)"
  fi
  if [[ -n "${passwd_home}" && "${HOME:-}" != "${passwd_home}" ]]; then
    service_manager_args=(-service-manager detached)
  elif [[ "${goos}" == "linux" ]] && ! (command -v systemctl >/dev/null 2>&1 && systemctl --user show-environment >/dev/null 2>&1); then
    service_manager_args=(-service-manager detached)
  fi
fi

exec "${binary_path}" packaged-install \
  -binary "${binary_path}" \
  -install-source release \
  -current-track "${TRACK}" \
  -current-version "${VERSION}" \
  -versions-root "${INSTALL_ROOT}" \
  -current-slot "${VERSION}" \
  ${service_manager_args[@]+"${service_manager_args[@]}"} \
  ${install_args[@]+"${install_args[@]}"}

package nodehub

import (
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

func (s *Server) HandleBootstrapShell(w http.ResponseWriter, r *http.Request) {
	s.handleBootstrapScript(w, r, false)
}

func (s *Server) HandleBootstrapPS1(w http.ResponseWriter, r *http.Request) {
	s.handleBootstrapScript(w, r, true)
}

func (s *Server) handleBootstrapScript(w http.ResponseWriter, r *http.Request, windows bool) {
	if s == nil {
		writeNodeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "node_hub_unavailable"})
		return
	}
	token := extractRequestPairingToken(r)
	rec, ok := s.Onboarding().ValidateToken(token)
	if !ok {
		writeNodeJSON(w, http.StatusUnauthorized, map[string]any{
			"error":   "unauthorized",
			"message": "valid non-expired pairing token is required",
		})
		return
	}
	hintNodeID := xutil.FirstNonEmpty(rec.HintNodeID, r.URL.Query().Get("node_id"))
	displayName := xutil.FirstNonEmpty(rec.DisplayName, r.URL.Query().Get("name"))
	insecure := parseTruthyQuery(r.URL.Query().Get("insecure"))
	hubBaseURL := ResolveHubBaseURLForRequest(xutil.FirstNonEmpty(strings.TrimSpace(s.Settings().PublicBaseURL), s.BaseURL()), r.Host)

	var (
		script      string
		err         error
		contentType string
	)
	if windows {
		script, err = RenderBootstrapPS1(hubBaseURL, token, hintNodeID, displayName, insecure)
		contentType = "text/plain; charset=utf-8"
	} else {
		script, err = RenderBootstrapShell(hubBaseURL, token, hintNodeID, displayName, insecure)
		contentType = "text/x-shellscript; charset=utf-8"
	}
	if err != nil {
		writeNodeJSON(w, http.StatusBadRequest, map[string]any{
			"error":   "invalid_bootstrap_params",
			"message": err.Error(),
		})
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(script))
}

// ResolveHubBaseURLForRequest replaces unspecified bind hosts (0.0.0.0 / ::) with the
// request Host hostname so generated commands point at a reachable Hub endpoint.
func ResolveHubBaseURLForRequest(rawBaseURL, reqHost string) string {
	parsed, err := url.Parse(strings.TrimSpace(rawBaseURL))
	if err != nil {
		return strings.TrimRight(strings.TrimSpace(rawBaseURL), "/")
	}
	baseHost := strings.TrimSpace(parsed.Hostname())
	if ip := net.ParseIP(baseHost); ip != nil && ip.IsUnspecified() {
		hostOnly := strings.TrimSpace(reqHost)
		if h, _, splitErr := net.SplitHostPort(hostOnly); splitErr == nil {
			hostOnly = h
		} else {
			hostOnly = strings.Trim(hostOnly, "[]")
		}
		if hostOnly != "" {
			if reqIP := net.ParseIP(hostOnly); reqIP == nil || !reqIP.IsUnspecified() {
				if port := parsed.Port(); port != "" {
					parsed.Host = net.JoinHostPort(hostOnly, port)
				} else {
					parsed.Host = hostOnly
				}
				return strings.TrimRight(parsed.String(), "/")
			}
		}
	}
	return strings.TrimRight(parsed.String(), "/")
}

func RenderBootstrapShell(hubBaseURL, token, hintNodeID, displayName string, insecure bool) (string, error) {
	hubBaseURL = strings.TrimRight(strings.TrimSpace(hubBaseURL), "/")
	token = strings.TrimSpace(token)
	hintNodeID = strings.TrimSpace(hintNodeID)
	displayName = strings.TrimSpace(displayName)
	for _, v := range []string{hubBaseURL, token, hintNodeID, displayName} {
		if containsControlChars(v) {
			return "", fmt.Errorf("bootstrap parameter contains illegal control characters")
		}
	}
	if hubBaseURL == "" || token == "" {
		return "", fmt.Errorf("hubBaseURL and token are required")
	}
	insecureFlag := "0"
	if insecure {
		insecureFlag = "1"
	}
	return fmt.Sprintf(`#!/bin/sh
set -eu

HUB_URL=%s
TOKEN=%s
NODE_ID=%s
DISPLAY_NAME=%s
INSTALL_DIR=''
CONFIG_PATH=''
INSECURE=%s

while [ "$#" -gt 0 ]; do
  case "$1" in
    --hub) HUB_URL="${2:-}"; shift 2 ;;
    --token) TOKEN="${2:-}"; shift 2 ;;
    --node-id) NODE_ID="${2:-}"; shift 2 ;;
    --name) DISPLAY_NAME="${2:-}"; shift 2 ;;
    --install-dir) INSTALL_DIR="${2:-}"; shift 2 ;;
    --config) CONFIG_PATH="${2:-}"; shift 2 ;;
    --insecure) INSECURE='1'; shift ;;
    *) echo "Unknown argument: $1" >&2; exit 1 ;;
  esac
done

if [ -z "${HUB_URL}" ] || [ -z "${TOKEN}" ]; then
  echo "Error: hub URL and pairing token are required." >&2
  exit 1
fi

case "$(uname -s)" in
  Linux|linux) OS='linux' ;;
  Darwin|darwin) OS='darwin' ;;
  *) echo "Unsupported OS: $(uname -s)" >&2; exit 1 ;;
esac

case "$(uname -m)" in
  x86_64|amd64) ARCH='amd64' ;;
  arm64|aarch64) ARCH='arm64' ;;
  *) echo "Unsupported architecture: $(uname -m)" >&2; exit 1 ;;
esac

if ! command -v curl >/dev/null 2>&1; then
  echo "Error: curl is required to download codex-remote." >&2
  exit 1
fi

TMP_DIR="$(mktemp -d)"
trap 'rm -rf "${TMP_DIR}"' EXIT INT TERM
BIN_TMP="${TMP_DIR}/codex-remote"
HDR_TMP="${TMP_DIR}/headers.txt"
DL_URL="${HUB_URL%%/}/api/node/v1/binary/${OS}/${ARCH}?token=${TOKEN}"

if [ "${INSECURE}" = "1" ]; then
  curl -fsSL -k -D "${HDR_TMP}" -o "${BIN_TMP}" "${DL_URL}"
else
  curl -fsSL -D "${HDR_TMP}" -o "${BIN_TMP}" "${DL_URL}"
fi

EXPECTED_SHA256="$(awk -F: 'tolower($1)=="x-binary-sha256"{gsub(/^[ \t\r]+|[ \t\r]+$/, "", $2); print tolower($2)}' "${HDR_TMP}" | tail -n 1)"
if [ -z "${EXPECTED_SHA256}" ] || [ "${#EXPECTED_SHA256}" -ne 64 ]; then
  echo "Error: server response missing valid X-Binary-SHA256 header." >&2
  exit 1
fi

if command -v sha256sum >/dev/null 2>&1; then
  ACTUAL_SHA256="$(sha256sum "${BIN_TMP}" | awk '{print tolower($1)}')"
elif command -v shasum >/dev/null 2>&1; then
  ACTUAL_SHA256="$(shasum -a 256 "${BIN_TMP}" | awk '{print tolower($1)}')"
elif command -v openssl >/dev/null 2>&1; then
  ACTUAL_SHA256="$(openssl dgst -sha256 "${BIN_TMP}" | awk '{print tolower($NF)}')"
else
  echo "Error: sha256sum, shasum, or openssl is required for checksum verification." >&2
  exit 1
fi

if [ "${ACTUAL_SHA256}" != "${EXPECTED_SHA256}" ]; then
  echo "Error: SHA256 mismatch (expected ${EXPECTED_SHA256}, got ${ACTUAL_SHA256})." >&2
  exit 1
fi

chmod 0755 "${BIN_TMP}"
if [ -z "${INSTALL_DIR}" ]; then
  EXISTING_BIN="$(command -v codex-remote 2>/dev/null || true)"
  if [ -n "${EXISTING_BIN}" ]; then
    EXISTING_DIR="$(dirname "${EXISTING_BIN}")"
    if [ -d "${EXISTING_DIR}" ] && [ -w "${EXISTING_DIR}" ]; then
      INSTALL_DIR="${EXISTING_DIR}"
    fi
  fi
fi
if [ -z "${INSTALL_DIR}" ]; then
  if [ -d "/usr/local/bin" ] && [ -w "/usr/local/bin" ]; then
    INSTALL_DIR="/usr/local/bin"
  else
    INSTALL_DIR="${HOME}/.local/bin"
  fi
fi
mkdir -p "${INSTALL_DIR}"
TARGET_BIN="${INSTALL_DIR}/codex-remote"
STAGED_TARGET="${INSTALL_DIR}/.codex-remote.tmp.$$"
cp "${BIN_TMP}" "${STAGED_TARGET}"
chmod 0755 "${STAGED_TARGET}"
mv -f "${STAGED_TARGET}" "${TARGET_BIN}"

set -- node pair --hub "${HUB_URL}" --token "${TOKEN}"
if [ -n "${NODE_ID}" ]; then
  set -- "$@" --node-id "${NODE_ID}"
fi
if [ -n "${DISPLAY_NAME}" ]; then
  set -- "$@" --name "${DISPLAY_NAME}"
fi
if [ -n "${CONFIG_PATH}" ]; then
  set -- "$@" --config "${CONFIG_PATH}"
fi
if [ "${INSECURE}" = "1" ]; then
  set -- "$@" --insecure
fi
"${TARGET_BIN}" "$@"

set -- node install --binary "${TARGET_BIN}"
if [ -n "${CONFIG_PATH}" ]; then
  set -- "$@" --config "${CONFIG_PATH}"
fi
"${TARGET_BIN}" "$@"
echo "Edge node paired and service installed (${TARGET_BIN})."
`,
		shSingleQuote(hubBaseURL),
		shSingleQuote(token),
		shSingleQuote(hintNodeID),
		shSingleQuote(displayName),
		shSingleQuote(insecureFlag),
	), nil
}

func RenderBootstrapPS1(hubBaseURL, token, hintNodeID, displayName string, insecure bool) (string, error) {
	hubBaseURL = strings.TrimRight(strings.TrimSpace(hubBaseURL), "/")
	token = strings.TrimSpace(token)
	hintNodeID = strings.TrimSpace(hintNodeID)
	displayName = strings.TrimSpace(displayName)
	for _, v := range []string{hubBaseURL, token, hintNodeID, displayName} {
		if containsControlChars(v) {
			return "", fmt.Errorf("bootstrap parameter contains illegal control characters")
		}
	}
	if hubBaseURL == "" || token == "" {
		return "", fmt.Errorf("hubBaseURL and token are required")
	}
	insecureLiteral := "$false"
	if insecure {
		insecureLiteral = "$true"
	}
	return fmt.Sprintf(`$ErrorActionPreference = 'Stop'

$HubUrl = %s
$Token = %s
$NodeId = %s
$DisplayName = %s
$ConfigPath = ''
$InstallDir = ''
$Insecure = %s

if ([string]::IsNullOrWhiteSpace($HubUrl) -or [string]::IsNullOrWhiteSpace($Token)) {
  throw 'Hub URL and pairing token are required.'
}

$arch = ''
try {
  $arch = [string][System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture
} catch {
  $arch = ''
}
if ([string]::IsNullOrWhiteSpace($arch)) {
  $arch = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
}
switch ($arch.ToUpperInvariant()) {
  'X64'   { $normArch = 'amd64' }
  'AMD64' { $normArch = 'amd64' }
  'ARM64' { $normArch = 'arm64' }
  default { throw "Unsupported Windows architecture: $arch" }
}

if ([string]::IsNullOrWhiteSpace($InstallDir)) {
  $localAppData = $env:LOCALAPPDATA
  if ([string]::IsNullOrWhiteSpace($localAppData)) {
    $localAppData = Join-Path $HOME 'AppData\Local'
  }
  $InstallDir = Join-Path $localAppData 'codex-remote'
}
New-Item -ItemType Directory -Force -Path $InstallDir | Out-Null
$targetBin = Join-Path $InstallDir 'codex-remote.exe'

$tmpDir = Join-Path ([System.IO.Path]::GetTempPath()) ('codex-remote-bootstrap-' + [System.Guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Force -Path $tmpDir | Out-Null
$tmpBin = Join-Path $tmpDir 'codex-remote.exe'

try {
  $trimmedHub = $HubUrl.TrimEnd('/')
  $downloadUrl = "$trimmedHub/api/node/v1/binary/windows/$normArch?token=$([uri]::EscapeDataString($Token))"
  $iwrParams = @{
    Uri             = $downloadUrl
    OutFile         = $tmpBin
    PassThru        = $true
    UseBasicParsing = $true
  }
  if ($Insecure) {
    if ($PSVersionTable.PSVersion.Major -ge 6) {
      $iwrParams['SkipCertificateCheck'] = $true
    } else {
      [System.Net.ServicePointManager]::ServerCertificateValidationCallback = { $true }
    }
  }
  $resp = Invoke-WebRequest @iwrParams

  $expectedSha = ''
  foreach ($key in $resp.Headers.Keys) {
    if ([string]::Equals($key, 'X-Binary-SHA256', [System.StringComparison]::OrdinalIgnoreCase)) {
      $expectedSha = ([string]($resp.Headers[$key] | Select-Object -First 1)).Trim().ToLowerInvariant()
      break
    }
  }
  if ([string]::IsNullOrWhiteSpace($expectedSha) -or $expectedSha.Length -ne 64) {
    throw 'Server response missing valid X-Binary-SHA256 header.'
  }

  $actualSha = (Get-FileHash -LiteralPath $tmpBin -Algorithm SHA256).Hash.Trim().ToLowerInvariant()
  if ($actualSha -ne $expectedSha) {
    throw "SHA256 mismatch (expected $expectedSha, got $actualSha)."
  }

  if (Test-Path -LiteralPath $targetBin) {
    $oldBin = "$targetBin.old"
    if (Test-Path -LiteralPath $oldBin) {
      Remove-Item -LiteralPath $oldBin -Force -ErrorAction SilentlyContinue
    }
    Move-Item -LiteralPath $targetBin -Destination $oldBin -Force
  }
  Move-Item -LiteralPath $tmpBin -Destination $targetBin -Force

  $pairArgs = @('node', 'pair', '--hub', $trimmedHub, '--token', $Token)
  if (-not [string]::IsNullOrWhiteSpace($NodeId)) {
    $pairArgs += @('--node-id', $NodeId)
  }
  if (-not [string]::IsNullOrWhiteSpace($DisplayName)) {
    $pairArgs += @('--name', $DisplayName)
  }
  if (-not [string]::IsNullOrWhiteSpace($ConfigPath)) {
    $pairArgs += @('--config', $ConfigPath)
  }
  if ($Insecure) {
    $pairArgs += '--insecure'
  }
  & $targetBin @pairArgs
  if ($LASTEXITCODE -ne 0) {
    throw "codex-remote node pair failed with exit code $LASTEXITCODE"
  }

  $installArgs = @('node', 'install', '--binary', $targetBin)
  if (-not [string]::IsNullOrWhiteSpace($ConfigPath)) {
    $installArgs += @('--config', $ConfigPath)
  }
  & $targetBin @installArgs
  if ($LASTEXITCODE -ne 0) {
    throw "codex-remote node install failed with exit code $LASTEXITCODE"
  }
  Write-Host "Edge node paired and service installed ($targetBin)."
} finally {
  Remove-Item -LiteralPath $tmpDir -Recurse -Force -ErrorAction SilentlyContinue
}
`,
		psSingleQuoteLiteral(hubBaseURL),
		psSingleQuoteLiteral(token),
		psSingleQuoteLiteral(hintNodeID),
		psSingleQuoteLiteral(displayName),
		insecureLiteral,
	), nil
}

func extractRequestPairingToken(r *http.Request) string {
	if r == nil {
		return ""
	}
	if tok := strings.TrimSpace(r.URL.Query().Get("token")); tok != "" {
		return tok
	}
	return parseBearerToken(r.Header.Get(HeaderAuthorization))
}

func parseTruthyQuery(val string) bool {
	switch strings.ToLower(strings.TrimSpace(val)) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}

func containsControlChars(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func shSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func psSingleQuoteLiteral(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

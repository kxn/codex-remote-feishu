$ErrorActionPreference = "Stop"

$RootDir = Split-Path -Parent $MyInvocation.MyCommand.Path
$BinDir = Join-Path $RootDir "bin"
$GoBin = if ($env:GO_BIN) { $env:GO_BIN } else { "go" }
$WebAdminDir = Join-Path $RootDir "web\admin"

if (Test-Path -LiteralPath $WebAdminDir -PathType Container) {
  $npmCmd = Get-Command npm -ErrorAction SilentlyContinue
  if ($null -ne $npmCmd) {
    Push-Location $WebAdminDir
    try {
      & $npmCmd.Source run build
      if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
    } finally {
      Pop-Location
    }
  }
}

New-Item -ItemType Directory -Force -Path $BinDir | Out-Null

$Version = "dev"
$Commit = "unknown"
$gitCmd = Get-Command git -ErrorAction SilentlyContinue
if ($null -ne $gitCmd) {
  try {
    $gitCommit = (& $gitCmd.Source rev-parse --short=12 HEAD 2>$null | Out-String).Trim()
    if (-not [string]::IsNullOrWhiteSpace($gitCommit)) {
      $Commit = $gitCommit
      $Version = "local-$gitCommit"
    }
  } catch {}
}
$BuildTime = (Get-Date).ToUniversalTime().ToString("yyyy-MM-ddTHH:mm:ssZ")
$LdFlags = "-X github.com/kxn/codex-remote-feishu/internal/buildinfo.Version=$Version -X github.com/kxn/codex-remote-feishu/internal/buildinfo.Commit=$Commit -X github.com/kxn/codex-remote-feishu/internal/buildinfo.BuildTime=$BuildTime -X github.com/kxn/codex-remote-feishu/internal/buildinfo.BuildFlavor=local"

$outBin = Join-Path $BinDir "codex-remote.exe"
& $GoBin build -ldflags $LdFlags -o $outBin (Join-Path $RootDir "cmd/codex-remote")
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

$installArgs = @($args)
if ($installArgs.Count -eq 0) {
  $installArgs = @("-binary", $outBin, "-install-source", "repo")
  & $outBin packaged-install @installArgs
} else {
  & $outBin install @installArgs
}
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

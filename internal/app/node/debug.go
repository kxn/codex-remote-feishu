package node

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/exchange"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
)

var (
	ErrBackendBusy        = errors.New("ERR_BACKEND_BUSY")
	ErrUnsupportedBackend = errors.New("ERR_UNSUPPORTED_BACKEND")
)

var secretRedactRules = []*regexp.Regexp{
	regexp.MustCompile(`(?i)(Authorization:\s*Bearer\s+)[^\s"']+`),
	regexp.MustCompile(`(?i)(Bearer\s+)[A-Za-z0-9._\-]{8,}`),
	regexp.MustCompile(`\bsk-[A-Za-z0-9_\-]{8,}`),
	regexp.MustCompile(`(?i)((?:OPENAI|ANTHROPIC|DEEPSEEK|GEMINI|TEAMCTL|CODEX_REMOTE)_[A-Z0-9_]*(?:KEY|SECRET|TOKEN)\s*[:=]\s*)[^\s"']+`),
	regexp.MustCompile(`(?i)(X-Node-Secret\s*:\s*)[^\s"']+`),
	regexp.MustCompile(`(?i)("(?:nodeSecret|node_secret|apiKey|api_key|secretHash)"\s*:\s*")[^"]+(")`),
}

// RedactSecrets strips bearer tokens, API keys, and node secrets from log/diagnostic text.
func RedactSecrets(input string) string {
	out := input
	for idx, re := range secretRedactRules {
		switch idx {
		case 0, 1, 3, 4:
			out = re.ReplaceAllString(out, "${1}[REDACTED]")
		case 5:
			out = re.ReplaceAllString(out, "${1}[REDACTED]${2}")
		default:
			out = re.ReplaceAllString(out, "[REDACTED]")
		}
	}
	return out
}

// TailLogs reads recent redacted log lines from either a specific run log or node.log.
func TailLogs(cfg NodeConfig, req team.LogTailRequest) ([]string, error) {
	cfg = cfg.Normalized("")
	logPath := filepath.Join(cfg.StateDir, "logs", "node.log")
	if strings.TrimSpace(req.RunID) != "" {
		runPath := filepath.Join(cfg.StateDir, "logs", "run-"+sanitizeNodeToken(req.RunID, "run")+".log")
		if _, err := os.Stat(runPath); err == nil {
			logPath = runPath
		}
	}
	return TailDiagnosticFile(logPath, req)
}

func readTailBytes(path string, maxBytes int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	size := info.Size()
	if size == 0 {
		return nil, nil
	}
	offset := int64(0)
	if size > int64(maxBytes) {
		offset = size - int64(maxBytes)
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil, err
	}
	buf, err := io.ReadAll(io.LimitReader(f, int64(maxBytes)))
	if err != nil {
		return nil, err
	}
	if offset > 0 {
		// Drop partial first line after byte seek.
		if nl := strings.IndexByte(string(buf), '\n'); nl >= 0 && nl+1 < len(buf) {
			buf = buf[nl+1:]
		}
	}
	return buf, nil
}

// ExportRunBundle packages redacted node diagnostics, procs, config summary (without secrets),
// and logs into a zip archive and uploads it to Hub Exchange with `scope=debug_bundle` (72h TTL).
func ExportRunBundle(ctx context.Context, cfg NodeConfig, runMgr *RunManager, agentVersion, runID string) (*team.ExchangeUploadRef, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cfg = cfg.Normalized("")
	tmpZip, err := os.CreateTemp("", "codex-debug-bundle-*.zip")
	if err != nil {
		return nil, err
	}
	zipPath := tmpZip.Name()
	_ = tmpZip.Close()
	defer os.Remove(zipPath)

	if err := writeRedactedBundleZip(ctx, cfg, runMgr, agentVersion, runID, zipPath); err != nil {
		return nil, err
	}

	f, err := os.Open(zipPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	filename := "debug-bundle-" + sanitizeNodeToken(cfg.NodeID, "node") + ".zip"
	uploaded, err := UploadToExchange(ctx, cfg, ExchangePutHeaders{
		Filename: filename,
		MimeType: "application/zip",
		Scope:    "debug_bundle",
		TTLHours: 72,
	}, f)
	if err != nil {
		return nil, err
	}
	return &team.ExchangeUploadRef{
		ObjectID:  uploaded.ID,
		URI:       uploaded.URI,
		SHA256:    uploaded.SHA256,
		SizeBytes: uploaded.SizeBytes,
		Filename:  filename,
	}, nil
}

// ExportRunBundleWithLocalExchange exports an Edge-shaped snapshot to a local store.
// Hub callers supply their own registered process and log evidence instead.
func ExportRunBundleWithLocalExchange(ctx context.Context, cfg NodeConfig, agentVersion, runID string, store *exchange.LocalCASStore) (*team.ExchangeUploadRef, error) {
	cfg = cfg.Normalized("")
	return ExportDiagnosticBundleWithLocalExchange(ctx, cfg, collectNodeBundleSnapshot(ctx, cfg, nil, agentVersion, runID), store)
}

func collectNodeBundleSnapshot(ctx context.Context, cfg NodeConfig, runMgr *RunManager, agentVersion, runID string) DiagnosticBundleSnapshot {
	doctor := RunDoctor(ctx, cfg, agentVersion)
	procs := []team.ManagedProcInfo{}
	if runMgr != nil {
		procs = runMgr.ListProcs()
	}
	lines, _ := TailLogs(cfg, team.LogTailRequest{RunID: runID, MaxLines: 500, MaxBytes: 256 * 1024})
	return DiagnosticBundleSnapshot{
		Doctor: &doctor,
		Procs:  procs,
		Config: map[string]any{
			"node_id":            cfg.NodeID,
			"display_name":       cfg.DisplayName,
			"hub_base_url":       cfg.HubBaseURL,
			"state_dir":          cfg.StateDir,
			"workspace_root_dir": cfg.WorkspaceRootDir,
			"max_concurrent":     cfg.MaxConcurrentRuns,
		},
		Logs: lines,
	}
}

func writeRedactedBundleZip(ctx context.Context, cfg NodeConfig, runMgr *RunManager, agentVersion, runID, zipPath string) error {
	return WriteDiagnosticBundleZip(zipPath, collectNodeBundleSnapshot(ctx, cfg, runMgr, agentVersion, runID))
}

type HarnessUpgrader func(ctx context.Context, backend, targetVersion string) (string, error)

// UpgradeHarness safely upgrades a harness CLI on the Edge Node only when zero runs for that backend are active.
func UpgradeHarness(ctx context.Context, cfg NodeConfig, runMgr *RunManager, customFn HarnessUpgrader, req team.HarnessUpgradeRequest) (*team.HarnessUpgradeResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	backend := strings.ToLower(strings.TrimSpace(req.Backend))
	if backend == "" {
		return nil, fmt.Errorf("%w: backend is required", ErrUnsupportedBackend)
	}
	release, admissionErr := runMgr.beginBackendUpgrade(backend)
	if admissionErr != nil {
		return nil, admissionErr
	}
	defer release()

	var out string
	var err error
	if customFn != nil {
		out, err = customFn(ctx, backend, strings.TrimSpace(req.TargetVersion))
	} else {
		var pkg string
		ver := strings.TrimSpace(req.TargetVersion)
		if ver == "" {
			ver = "latest"
		}
		switch backend {
		case "codex":
			pkg = "@openai/codex@" + ver
		case "claude":
			pkg = "@anthropic-ai/claude-code@" + ver
		case "opencode":
			pkg = "opencode-ai@" + ver
		default:
			return nil, fmt.Errorf("%w: remote upgrade not supported for backend %q", ErrUnsupportedBackend, backend)
		}
		cmd := execlaunch.CommandContext(ctx, "npm", "install", "-g", pkg)
		raw, cErr := cmd.CombinedOutput()
		out = execlaunch.DecodeConsoleOutput(raw)
		err = cErr
	}
	redactedOut := RedactSecrets(strings.TrimSpace(out))
	if err != nil {
		return &team.HarnessUpgradeResult{
			Backend:  backend,
			Upgraded: false,
			Output:   redactedOut,
		}, err
	}
	caps := DiscoverCapabilities(ctx, cfg.NodeID, "")
	return &team.HarnessUpgradeResult{
		Backend:  backend,
		Upgraded: true,
		Output:   redactedOut,
		Backends: caps.Backends,
	}, nil
}

package node

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/install"
	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
)

// RunMain executes the `codex-remote node <subcommand>` entrypoint.
func RunMain(ctx context.Context, args []string, _ io.Reader, stdout, stderr io.Writer, version string) error {
	if len(args) == 0 {
		_, _ = io.WriteString(stdout, nodeUsageText())
		return nil
	}
	switch args[0] {
	case "help", "-h", "--help":
		_, _ = io.WriteString(stdout, nodeUsageText())
		return nil
	case "pair":
		return runPairCLI(ctx, args[1:], stdout, version)
	case "run":
		return runAgentCLI(ctx, args[1:], stdout, version)
	case "status":
		return runStatusCLI(ctx, args[1:], stdout)
	case "doctor":
		return runDoctorCLI(ctx, args[1:], stdout, version)
	case "install":
		return runInstallCLI(args[1:], stdout)
	case "uninstall":
		return runUninstallCLI(stdout)
	case "apply-upgrade":
		return runApplyUpgradeCLI(ctx, args[1:], stdout)
	default:
		_, _ = io.WriteString(stderr, nodeUsageText())
		return fmt.Errorf("unknown node subcommand %q", args[0])
	}
}

func runPairCLI(ctx context.Context, args []string, stdout io.Writer, version string) error {
	fs := flag.NewFlagSet("node pair", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	hub := fs.String("hub", "", "Hub base URL (e.g. http://100.64.0.10:9580)")
	token := fs.String("token", "", "One-time pairing token from Hub admin")
	nodeID := fs.String("node-id", "", "Node ID")
	displayName := fs.String("name", "", "Display name")
	cfgPath := fs.String("config", DefaultNodeConfigPath(), "Node config path")
	insecure := fs.Bool("insecure", false, "Skip TLS verification")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := Pair(ctx, PairOptions{
		HubBaseURL:            *hub,
		PairingToken:          *token,
		NodeID:                *nodeID,
		DisplayName:           *displayName,
		ConfigPath:            *cfgPath,
		TLSInsecureSkipVerify: *insecure,
		AgentVersion:          version,
	})
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stdout, "Paired node %q -> hub %s (config: %s)\n", cfg.NodeID, cfg.HubBaseURL, *cfgPath)
	return nil
}

func runAgentCLI(ctx context.Context, args []string, stdout io.Writer, version string) error {
	fs := flag.NewFlagSet("node run", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	cfgPath := fs.String("config", DefaultNodeConfigPath(), "Node config path")
	watchParent := fs.Bool("watch-parent", false, "Exit gracefully when parent process terminates")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := LoadNodeConfig(*cfgPath)
	if err != nil {
		return err
	}
	runCtx := ctx
	if *watchParent {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithCancel(ctx)
		defer cancel()
		watchParentProcessExit(runCtx, cancel)
	}
	_, _ = fmt.Fprintf(stdout, "Starting Edge Node %q connecting to %s\n", cfg.NodeID, cfg.HubBaseURL)
	err = NewAgent(cfg, version).Run(runCtx)
	if err == context.Canceled {
		return nil
	}
	return err
}

func runStatusCLI(ctx context.Context, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("node status", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	cfgPath := fs.String("config", DefaultNodeConfigPath(), "Node config path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := LoadNodeConfig(*cfgPath)
	if err != nil {
		return err
	}
	client := newHTTPClient(cfg.TLSInsecureSkipVerify, 5*time.Second)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(cfg.HubBaseURL, "/")+nodehub.HealthPath, nil)
	if err != nil {
		return err
	}
	req.Header.Set(nodehub.HeaderNodeID, cfg.NodeID)
	req.Header.Set(nodehub.HeaderAuthorization, "Bearer "+cfg.NodeSecret)
	resp, err := client.Do(req)
	if err != nil {
		_, _ = fmt.Fprintf(stdout, "node=%s hub=%s reachable=false err=%v\n", cfg.NodeID, cfg.HubBaseURL, err)
		return nil
	}
	defer resp.Body.Close()
	var body map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&body)
	_, _ = fmt.Fprintf(stdout, "node=%s hub=%s status=%d online=%v\n", cfg.NodeID, cfg.HubBaseURL, resp.StatusCode, body["online"])
	return nil
}

func runDoctorCLI(ctx context.Context, args []string, stdout io.Writer, version string) error {
	fs := flag.NewFlagSet("node doctor", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	cfgPath := fs.String("config", DefaultNodeConfigPath(), "Node config path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := LoadNodeConfig(*cfgPath)
	if err != nil {
		cfg = NodeConfig{NodeID: "unpaired", StateDir: DefaultNodeStateDir()}
	}
	rep := RunDoctor(ctx, cfg, version)
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(rep)
}

func runInstallCLI(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("node install", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	cfgPath := fs.String("config", DefaultNodeConfigPath(), "Node config path")
	binPath := fs.String("binary", "", "Executable binary path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	res, err := install.InstallNodeService(install.NodeServiceOptions{
		BinaryPath: *binPath,
		ConfigPath: *cfgPath,
	})
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stdout, "Installed node service %s via %s (%s)\n", res.TaskName, res.Manager, res.UnitPath)
	return nil
}

func runUninstallCLI(stdout io.Writer) error {
	if err := install.UninstallNodeService(install.NodeServiceOptions{}); err != nil {
		return err
	}
	_, _ = io.WriteString(stdout, "Uninstalled codex-remote-node service\n")
	return nil
}

func runApplyUpgradeCLI(ctx context.Context, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("node apply-upgrade", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	target := fs.String("target", "", "Target executable path to replace")
	backup := fs.String("backup", "", "Backup executable path")
	serviceManaged := fs.Bool("service-managed", false, "Whether the node agent runs under an OS service manager")
	pid := fs.Int("pid", 0, "Old agent PID to wait for before swapping")
	staged := fs.String("staged", "", "Staged binary path (defaults to current executable)")
	cfgPath := fs.String("config", "", "Node config path for detached re-exec when not service-managed")
	cleanupTask := fs.String("cleanup-task", "", "Transient Windows Scheduled Task name to delete after upgrade")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := ApplyUpgrade(ctx, ApplyUpgradeOptions{
		TargetPath:      *target,
		BackupPath:      *backup,
		ServiceManaged:  *serviceManaged,
		OldPID:          *pid,
		StagedPath:      *staged,
		ConfigPath:      *cfgPath,
		CleanupTaskName: *cleanupTask,
	}); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stdout, "Applied node upgrade to %s\n", *target)
	return nil
}

func nodeUsageText() string {
	return `Usage:
  codex-remote node pair --hub <url> --token <token> [--node-id <id>] [--name <label>] [--config <path>] [--insecure]
  codex-remote node run [--config <path>] [--watch-parent]
  codex-remote node status [--config <path>]
  codex-remote node doctor [--config <path>]
  codex-remote node install [--config <path>] [--binary <path>]
  codex-remote node uninstall
  codex-remote node apply-upgrade --target <path> [--backup <path>] [--service-managed] [--pid <pid>] [--staged <path>] [--config <path>] [--cleanup-task <task>]
`
}

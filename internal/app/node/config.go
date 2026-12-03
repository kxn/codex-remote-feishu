package node

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/atomicfile"
)

const (
	NodeConfigFileName       = "node-config.json"
	DefaultHeartbeatSec      = 15
	DefaultMaxConcurrentRuns = 4
)

type NodeConfig struct {
	NodeID                string `json:"nodeId"`
	DisplayName           string `json:"displayName,omitempty"`
	HubBaseURL            string `json:"hubBaseURL"`
	NodeSecret            string `json:"nodeSecret"`
	TLSInsecureSkipVerify bool   `json:"tlsInsecureSkipVerify,omitempty"`
	StateDir              string `json:"stateDir"`
	WorkspaceRootDir      string `json:"workspaceRootDir"`
	HeartbeatIntervalSec  int    `json:"heartbeatIntervalSec,omitempty"`
	MaxConcurrentRuns     int    `json:"maxConcurrentRuns,omitempty"`
}

// DefaultNodeStateDir returns a standalone directory isolated from Hub daemon state.
func DefaultNodeStateDir() string {
	if cfgDir, err := os.UserConfigDir(); err == nil && strings.TrimSpace(cfgDir) != "" {
		return filepath.Join(cfgDir, "codex-remote-node")
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		return filepath.Join(home, ".codex-remote-node")
	}
	return filepath.Join(".", ".codex-remote-node")
}

func DefaultNodeConfigPath() string {
	return filepath.Join(DefaultNodeStateDir(), NodeConfigFileName)
}

func (c NodeConfig) Normalized(configPath string) NodeConfig {
	c.NodeID = strings.TrimSpace(c.NodeID)
	c.DisplayName = strings.TrimSpace(c.DisplayName)
	c.HubBaseURL = strings.TrimRight(strings.TrimSpace(c.HubBaseURL), "/")
	c.NodeSecret = strings.TrimSpace(c.NodeSecret)
	c.StateDir = strings.TrimSpace(c.StateDir)
	if c.StateDir == "" {
		if strings.TrimSpace(configPath) != "" {
			c.StateDir = filepath.Dir(configPath)
		} else {
			c.StateDir = DefaultNodeStateDir()
		}
	}
	c.WorkspaceRootDir = strings.TrimSpace(c.WorkspaceRootDir)
	if c.WorkspaceRootDir == "" {
		c.WorkspaceRootDir = filepath.Join(c.StateDir, "workspaces")
	}
	if c.HeartbeatIntervalSec <= 0 {
		c.HeartbeatIntervalSec = DefaultHeartbeatSec
	}
	if c.MaxConcurrentRuns <= 0 {
		c.MaxConcurrentRuns = DefaultMaxConcurrentRuns
	}
	return c
}

func LoadNodeConfig(path string) (NodeConfig, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		path = DefaultNodeConfigPath()
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return NodeConfig{}, err
	}
	var cfg NodeConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return NodeConfig{}, fmt.Errorf("parse node config %s: %w", path, err)
	}
	return cfg.Normalized(path), nil
}

func SaveNodeConfig(path string, cfg NodeConfig) error {
	path = strings.TrimSpace(path)
	if path == "" {
		path = DefaultNodeConfigPath()
	}
	cfg = cfg.Normalized(path)
	if cfg.NodeID == "" || cfg.HubBaseURL == "" || cfg.NodeSecret == "" {
		return fmt.Errorf("nodeId, hubBaseURL, and nodeSecret are required")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.StateDir, 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return atomicfile.Write(path, raw, 0o600)
}

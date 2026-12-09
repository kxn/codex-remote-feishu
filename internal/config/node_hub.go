package config

import (
	"fmt"
	"net"
	"net/url"
	"strings"
)

const (
	defaultNodeHubListenHost               = "127.0.0.1"
	defaultNodeHubListenPort               = 9580
	defaultNodeHubExchangeDriver           = "local"
	defaultNodeHubExchangeQuotaBytes       = int64(10) << 30 // 10 GiB
	defaultNodeHubExchangeWarnPercent      = 80
	defaultNodeHubExchangeDefaultTTLHours  = 168 // 7 days
	defaultNodeHubExchangeUploadGraceSec   = 300 // 5 minutes
	defaultNodeHubGitRelayMaxSeedUploadLen = int64(256) << 20
)

var defaultNodeHubAllowedCIDRs = []string{
	"127.0.0.0/8",
	"::1/128",
	"10.0.0.0/8",
	"172.16.0.0/12",
	"192.168.0.0/16",
	"100.64.0.0/10",
}

// NodeHubSettings configures the dedicated LAN/Tailscale listener for remote Edge Nodes.
type NodeHubSettings struct {
	Enabled       bool                    `json:"enabled,omitempty"`
	BindHost      string                  `json:"bindHost,omitempty"`
	Port          int                     `json:"port,omitempty"`
	PublicBaseURL string                  `json:"publicBaseURL,omitempty"`
	TLS           NodeHubTLSSettings      `json:"tls,omitempty"`
	AllowedCIDRs  []string                `json:"allowedCIDRs,omitempty"`
	Exchange      NodeHubExchangeSettings `json:"exchange,omitempty"`
	GitRelay      NodeHubGitRelaySettings `json:"gitRelay,omitempty"`
}

// NodeHubTLSSettings configures optional TLS termination on nodeListener.
type NodeHubTLSSettings struct {
	Enabled  bool   `json:"enabled,omitempty"`
	CertFile string `json:"certFile,omitempty"`
	KeyFile  string `json:"keyFile,omitempty"`
}

// NodeHubExchangeSettings configures the pluggable Hub exchange storage engine.
type NodeHubExchangeSettings struct {
	Driver             string `json:"driver,omitempty"`
	RootDir            string `json:"rootDir,omitempty"`
	QuotaBytes         int64  `json:"quotaBytes,omitempty"`
	WarnPercent        int    `json:"warnPercent,omitempty"`
	DefaultTTLHours    int    `json:"defaultTTLHours,omitempty"`
	UploadGraceSeconds int    `json:"uploadGraceSeconds,omitempty"`
}

// NodeHubGitRelaySettings configures Hub-managed bare Git relay behavior.
type NodeHubGitRelaySettings struct {
	Enabled            *bool `json:"enabled,omitempty"`
	MaxSeedUploadBytes int64 `json:"maxSeedUploadBytes,omitempty"`
}

// DefaultNodeHubSettings returns safe, disabled-by-default NodeHub settings.
func DefaultNodeHubSettings() NodeHubSettings {
	gitRelayEnabled := true
	return NodeHubSettings{
		Enabled:      false,
		BindHost:     defaultNodeHubListenHost,
		Port:         defaultNodeHubListenPort,
		AllowedCIDRs: append([]string(nil), defaultNodeHubAllowedCIDRs...),
		Exchange: NodeHubExchangeSettings{
			Driver:             defaultNodeHubExchangeDriver,
			QuotaBytes:         defaultNodeHubExchangeQuotaBytes,
			WarnPercent:        defaultNodeHubExchangeWarnPercent,
			DefaultTTLHours:    defaultNodeHubExchangeDefaultTTLHours,
			UploadGraceSeconds: defaultNodeHubExchangeUploadGraceSec,
		},
		GitRelay: NodeHubGitRelaySettings{
			Enabled:            &gitRelayEnabled,
			MaxSeedUploadBytes: defaultNodeHubGitRelayMaxSeedUploadLen,
		},
	}
}

// GitRelayEnabled reports whether Hub Git Relay is enabled (defaults to true).
func (s NodeHubSettings) GitRelayEnabled() bool {
	return s.GitRelay.Enabled == nil || *s.GitRelay.Enabled
}

func (s NodeHubSettings) normalized() NodeHubSettings {
	defaults := DefaultNodeHubSettings()

	s.BindHost = strings.TrimSpace(s.BindHost)
	if s.BindHost == "" {
		s.BindHost = defaults.BindHost
	}
	if s.Port <= 0 {
		s.Port = defaults.Port
	}
	s.PublicBaseURL = strings.TrimRight(strings.TrimSpace(s.PublicBaseURL), "/")

	s.TLS.CertFile = strings.TrimSpace(s.TLS.CertFile)
	s.TLS.KeyFile = strings.TrimSpace(s.TLS.KeyFile)

	if len(s.AllowedCIDRs) == 0 {
		s.AllowedCIDRs = append([]string(nil), defaults.AllowedCIDRs...)
	} else {
		cleaned := make([]string, 0, len(s.AllowedCIDRs))
		for _, cidr := range s.AllowedCIDRs {
			if trimmed := strings.TrimSpace(cidr); trimmed != "" {
				cleaned = append(cleaned, trimmed)
			}
		}
		if len(cleaned) == 0 {
			s.AllowedCIDRs = append([]string(nil), defaults.AllowedCIDRs...)
		} else {
			s.AllowedCIDRs = cleaned
		}
	}

	s.Exchange.Driver = strings.ToLower(strings.TrimSpace(s.Exchange.Driver))
	if s.Exchange.Driver == "" {
		s.Exchange.Driver = defaults.Exchange.Driver
	}
	s.Exchange.RootDir = strings.TrimSpace(s.Exchange.RootDir)
	if s.Exchange.QuotaBytes <= 0 {
		s.Exchange.QuotaBytes = defaults.Exchange.QuotaBytes
	}
	if s.Exchange.WarnPercent <= 0 {
		s.Exchange.WarnPercent = defaults.Exchange.WarnPercent
	}
	if s.Exchange.DefaultTTLHours <= 0 {
		s.Exchange.DefaultTTLHours = defaults.Exchange.DefaultTTLHours
	}
	if s.Exchange.UploadGraceSeconds <= 0 {
		s.Exchange.UploadGraceSeconds = defaults.Exchange.UploadGraceSeconds
	}

	if s.GitRelay.Enabled == nil {
		enabled := true
		s.GitRelay.Enabled = &enabled
	}
	if s.GitRelay.MaxSeedUploadBytes <= 0 {
		s.GitRelay.MaxSeedUploadBytes = defaults.GitRelay.MaxSeedUploadBytes
	}
	return s
}

// ValidateNodeHubSettings validates NodeHub configuration invariants.
func ValidateNodeHubSettings(s NodeHubSettings) error {
	if s.Port < 0 || s.Port > 65535 {
		return fmt.Errorf("invalid nodeHub.port %d: must be in 1..65535", s.Port)
	}
	if rawURL := strings.TrimSpace(s.PublicBaseURL); rawURL != "" {
		parsed, err := url.Parse(rawURL)
		if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
			return fmt.Errorf("invalid nodeHub.publicBaseURL %q: must be an http:// or https:// URL", s.PublicBaseURL)
		}
	}
	if s.TLS.Enabled {
		if strings.TrimSpace(s.TLS.CertFile) == "" || strings.TrimSpace(s.TLS.KeyFile) == "" {
			return fmt.Errorf("nodeHub.tls requires both certFile and keyFile when enabled")
		}
	}
	for _, rawCIDR := range s.AllowedCIDRs {
		trimmed := strings.TrimSpace(rawCIDR)
		if trimmed == "" {
			continue
		}
		if _, _, err := net.ParseCIDR(trimmed); err != nil {
			return fmt.Errorf("invalid nodeHub.allowedCIDRs entry %q: %w", rawCIDR, err)
		}
	}
	driver := strings.ToLower(strings.TrimSpace(s.Exchange.Driver))
	if driver != "" && driver != defaultNodeHubExchangeDriver {
		return fmt.Errorf("unsupported nodeHub.exchange.driver %q: only %q is supported", s.Exchange.Driver, defaultNodeHubExchangeDriver)
	}
	if s.Exchange.WarnPercent < 0 || s.Exchange.WarnPercent > 100 {
		return fmt.Errorf("invalid nodeHub.exchange.warnPercent %d: must be in 1..100", s.Exchange.WarnPercent)
	}
	return nil
}

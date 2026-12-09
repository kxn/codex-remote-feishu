package daemon

import (
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/config"
)

type adminNodeHubTLSSettings struct {
	Enabled  bool   `json:"enabled"`
	CertFile string `json:"certFile,omitempty"`
	KeyFile  string `json:"keyFile,omitempty"`
}

type adminNodeHubConfigSettings struct {
	Enabled       bool                    `json:"enabled"`
	BindHost      string                  `json:"bindHost"`
	Port          int                     `json:"port"`
	ListenAddr    string                  `json:"listenAddr,omitempty"`
	PublicBaseURL string                  `json:"publicBaseURL,omitempty"`
	AllowedCIDRs  []string                `json:"allowedCIDRs"`
	TLS           adminNodeHubTLSSettings `json:"tls"`
}

type adminNodeHubConfigWriteRequest struct {
	Enabled       *bool                    `json:"enabled,omitempty"`
	BindHost      *string                  `json:"bindHost,omitempty"`
	Port          *int                     `json:"port,omitempty"`
	ListenAddr    *string                  `json:"listenAddr,omitempty"`
	PublicBaseURL *string                  `json:"publicBaseURL,omitempty"`
	AllowedCIDRs  []string                 `json:"allowedCIDRs,omitempty"`
	TLS           *adminNodeHubTLSSettings `json:"tls,omitempty"`
}

type adminNodeHubConfigResponse struct {
	Settings      adminNodeHubConfigSettings `json:"settings"`
	ListenAddr    string                     `json:"listenAddr,omitempty"`
	BaseURL       string                     `json:"baseURL,omitempty"`
	PublicBaseURL string                     `json:"publicBaseURL,omitempty"`
}

func (a *App) buildAdminNodeHubConfigResponse(cfg config.AppConfig) adminNodeHubConfigResponse {
	nhCfg := cfg.NodeHub
	defaults := config.DefaultNodeHubSettings()
	bindHost := strings.TrimSpace(nhCfg.BindHost)
	if bindHost == "" {
		bindHost = defaults.BindHost
	}
	port := nhCfg.Port
	if port <= 0 {
		port = defaults.Port
	}
	allowed := append([]string(nil), nhCfg.AllowedCIDRs...)
	if len(allowed) == 0 {
		allowed = append([]string(nil), defaults.AllowedCIDRs...)
	}
	publicBaseURL := strings.TrimRight(strings.TrimSpace(nhCfg.PublicBaseURL), "/")
	cfgListenAddr := net.JoinHostPort(bindHost, strconv.Itoa(port))

	resp := adminNodeHubConfigResponse{
		Settings: adminNodeHubConfigSettings{
			Enabled:       nhCfg.Enabled,
			BindHost:      bindHost,
			Port:          port,
			ListenAddr:    cfgListenAddr,
			PublicBaseURL: publicBaseURL,
			AllowedCIDRs:  allowed,
			TLS: adminNodeHubTLSSettings{
				Enabled:  nhCfg.TLS.Enabled,
				CertFile: strings.TrimSpace(nhCfg.TLS.CertFile),
				KeyFile:  strings.TrimSpace(nhCfg.TLS.KeyFile),
			},
		},
		PublicBaseURL: publicBaseURL,
	}
	if nh := a.activeNodeHub(); nh != nil {
		resp.ListenAddr = nh.Addr()
		resp.BaseURL = nh.BaseURL()
		if publicBaseURL != "" {
			resp.BaseURL = publicBaseURL
		}
		if strings.TrimSpace(resp.ListenAddr) != "" {
			resp.Settings.ListenAddr = resp.ListenAddr
		}
	}
	return resp
}

func parseNodeHubListenAddr(raw string) (string, int, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", 0, nil
	}
	host, portStr, err := net.SplitHostPort(trimmed)
	if err != nil {
		return "", 0, fmt.Errorf("listenAddr 格式无效（示例 0.0.0.0:9580）：%w", err)
	}
	port, convErr := strconv.Atoi(strings.TrimSpace(portStr))
	if convErr != nil || port < 0 || port > 65535 {
		return "", 0, fmt.Errorf("listenAddr 端口号无效：%s", portStr)
	}
	host = strings.TrimSpace(host)
	if host == "" {
		host = "0.0.0.0"
	}
	return host, port, nil
}

func (a *App) handleAdminNodeHubGet(w http.ResponseWriter, _ *http.Request) {
	loaded := a.loadAdminConfigOrDefault()
	writeJSON(w, http.StatusOK, a.buildAdminNodeHubConfigResponse(loaded.Config))
}

func (a *App) handleAdminNodeHubPut(w http.ResponseWriter, r *http.Request) {
	var req adminNodeHubConfigWriteRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "invalid_request",
			Message: "请求格式不正确。",
			Details: err.Error(),
		})
		return
	}

	a.adminConfigMu.Lock()
	loaded, err := a.loadAdminConfig()
	if err != nil {
		a.adminConfigMu.Unlock()
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "config_unavailable",
			Message: "读取配置失败。",
			Details: err.Error(),
		})
		return
	}

	next := loaded.Config.NodeHub
	if req.Enabled != nil {
		next.Enabled = *req.Enabled
	}
	if req.ListenAddr != nil && strings.TrimSpace(*req.ListenAddr) != "" {
		host, port, parseErr := parseNodeHubListenAddr(*req.ListenAddr)
		if parseErr != nil {
			a.adminConfigMu.Unlock()
			writeAPIError(w, http.StatusBadRequest, apiError{
				Code:    "invalid_node_hub_config",
				Message: "监听地址格式无效。",
				Details: parseErr.Error(),
			})
			return
		}
		if host != "" {
			next.BindHost = host
		}
		if port > 0 || (req.Port != nil && *req.Port == 0) {
			next.Port = port
		}
	}
	if req.BindHost != nil && strings.TrimSpace(*req.BindHost) != "" {
		next.BindHost = strings.TrimSpace(*req.BindHost)
	}
	if req.Port != nil {
		next.Port = *req.Port
	}
	if req.PublicBaseURL != nil {
		next.PublicBaseURL = strings.TrimRight(strings.TrimSpace(*req.PublicBaseURL), "/")
	}
	if req.AllowedCIDRs != nil {
		cleaned := make([]string, 0, len(req.AllowedCIDRs))
		for _, raw := range req.AllowedCIDRs {
			if trimmed := strings.TrimSpace(raw); trimmed != "" {
				cleaned = append(cleaned, trimmed)
			}
		}
		next.AllowedCIDRs = cleaned
	}
	if req.TLS != nil {
		next.TLS = config.NodeHubTLSSettings{
			Enabled:  req.TLS.Enabled,
			CertFile: strings.TrimSpace(req.TLS.CertFile),
			KeyFile:  strings.TrimSpace(req.TLS.KeyFile),
		}
	}
	if err := config.ValidateNodeHubSettings(next); err != nil {
		a.adminConfigMu.Unlock()
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "invalid_node_hub_config",
			Message: "多机节点中心配置无效。",
			Details: err.Error(),
		})
		return
	}
	loaded.Config.NodeHub = next
	if strings.TrimSpace(loaded.Path) != "" {
		if err := config.WriteAppConfig(loaded.Path, loaded.Config); err != nil {
			a.adminConfigMu.Unlock()
			writeAPIError(w, http.StatusInternalServerError, apiError{
				Code:    "config_write_failed",
				Message: "保存配置失败。",
				Details: err.Error(),
			})
			return
		}
	}
	a.adminConfigMu.Unlock()

	if err := a.ConfigureNodeHub(next); err != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "node_hub_apply_failed",
			Message: "热更新节点监听服务失败。",
			Details: err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, a.buildAdminNodeHubConfigResponse(loaded.Config))
}

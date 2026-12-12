package orchestrator

import (
	"fmt"
	"slices"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

// HubProviderCapabilities excludes credentials. The daemon resolves them only
// when dispatching, and validates that fresh snapshot against the same rules.
type HubProviderCapabilities struct {
	ID                string
	Protocol          string
	HasAPIKey         bool
	SupportedBackends []string
}

func (p HubProviderCapabilities) Validate(backend agentproto.Backend) (code, message string) {
	if backend == agentproto.BackendAntigravity {
		return "ERR_OAUTH_DISPATCH_FORBIDDEN", "Antigravity 仅支持节点本地账号（node_local），请先在管理页调整模型来源。"
	}
	if backend == agentproto.BackendCodexLive {
		return "ERR_OAUTH_DISPATCH_FORBIDDEN", "Codex Live 仅支持节点共享 Codex Daemon（node_local），禁止跨机下发凭据。"
	}
	if p.ID == "" || !p.HasAPIKey {
		return "ERR_OAUTH_DISPATCH_FORBIDDEN", "请在管理页选择已配置 API Key 的 Hub ModelProvider，禁止下发本机或 OAuth 凭据。"
	}
	if !slices.Contains(p.SupportedBackends, string(backend)) {
		return "provider_backend_incompatible", fmt.Sprintf("所选 ModelProvider（协议 %q）与后端 %s 不兼容，请在管理页选择兼容协议的 API Key Provider。", p.Protocol, backend)
	}
	return "", ""
}

// NodeModelSelection is a snapshot for one validation or menu render. Offline
// and maintenance-only nodes remain selectable so users can repair or upgrade.
type NodeModelSelection struct {
	node         NodeOptionInfo
	provider     *HubProviderCapabilities
	localProfile string
}

// ModelSelection retains only the selected credential source. A missing Hub
// provider must fail closed rather than falling back to a node-local account.
func (n NodeOptionInfo) ModelSelection(source, localProfile, providerID string, lookup func(string) HubProviderCapabilities) NodeModelSelection {
	selection := NodeModelSelection{node: n}
	if state.NormalizeBotRemoteModelSource(source) == state.BotRemoteModelHubDispatch {
		var provider HubProviderCapabilities
		if lookup != nil {
			provider = lookup(providerID)
		}
		selection.provider = &provider
	} else {
		selection.localProfile = strings.TrimSpace(localProfile)
	}
	return selection
}

func (s *Service) nodeModelSelection(surface *state.SurfaceConsoleRecord, node NodeOptionInfo) NodeModelSelection {
	record, ok := s.surfaceBotSettingsRecord(surface)
	if !ok || node.ID == "node:local" {
		return NodeModelSelection{node: node}
	}
	var lookup func(string) HubProviderCapabilities
	if s.nodeCatalog != nil {
		lookup = s.nodeCatalog.HubProvider
	}
	return node.ModelSelection(record.RemoteModelSource, record.RemoteLocalProfileName, record.RemoteHubProviderID, lookup)
}

func (n NodeOptionInfo) installedBackends() ([]agentproto.Backend, bool) {
	if len(n.Backends) == 0 && n.BackendsDetail == nil {
		return nil, false
	}
	var installed []agentproto.Backend
	for _, b := range orderedSupportedBackends() {
		if nodeOptionHasBackend(n, b) {
			installed = append(installed, b)
		}
	}
	return installed, true
}

func (m NodeModelSelection) Validate(backend agentproto.Backend) (code, message string) {
	if installed, known := m.node.installedBackends(); known && !slices.Contains(installed, backend) {
		label := xutil.FirstNonEmpty(strings.TrimSpace(m.node.DisplayName), m.node.ID)
		if len(installed) == 0 {
			return "node_backend_not_installed", fmt.Sprintf("执行节点 %s 当前未检测到任何已安装的 Agent CLI，请先安装并在管理端探测。", label)
		}
		return "node_backend_not_installed", fmt.Sprintf("执行节点 %s 未安装或不可用 %s。请用 /mode 查看可用后端。", label, backendDisplayLabel(backend))
	}
	if m.provider != nil {
		return m.provider.Validate(backend)
	}
	if backend != agentproto.BackendCodexLive && m.localProfile != "" && m.localProfile != "default" && m.node.LocalProfiles != nil && !m.node.LocalProfiles[string(backend)][m.localProfile] {
		return "node_profile_unavailable", fmt.Sprintf("节点 %s 的 %s 配置 %q 不可用，请在管理页选择该节点的可用配置。", m.node.ID, backendDisplayLabel(backend), m.localProfile)
	}
	return "", ""
}

// Keep the preferred backend when possible. Never change the credential source
// or silently clear a named profile to make a fallback work.
func (m NodeModelSelection) chooseBackend(preferred agentproto.Backend) (agentproto.Backend, string) {
	code, reason := m.Validate(preferred)
	if code == "" {
		return preferred, ""
	}
	installed, _ := m.node.installedBackends()
	for i, b := range installed {
		errCode, msg := m.Validate(b)
		if errCode == "" {
			return b, ""
		}
		if i == 0 && code == "node_backend_not_installed" {
			reason = msg
		}
	}
	return "", reason
}

package launcher

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/appserverargs"
)

type Role string

const (
	RoleHelp                 Role = "help"
	RoleVersion              Role = "version"
	RoleDaemon               Role = "daemon"
	RoleInstall              Role = "install"
	RolePackagedInstall      Role = "packaged_install"
	RolePackagedInstallProbe Role = "packaged_install_probe"
	RoleLocalUpgrade         Role = "local_upgrade"
	RoleService              Role = "service"
	RoleUpgradeHelper        Role = "upgrade_helper"
	RoleTeamctl              Role = "teamctl"
	RoleNode                 Role = "node"
	RoleWrapper              Role = "wrapper"
)

type Decision struct {
	Role Role
	Args []string
}

func Detect(args []string) (Decision, error) {
	return DetectWithArgv0("", args)
}

func DetectWithArgv0(argv0 string, args []string) (Decision, error) {
	if isTeamctlInvocationName(argv0) {
		return Decision{Role: RoleTeamctl, Args: args}, nil
	}
	if len(args) == 0 {
		return Decision{Role: RoleDaemon}, nil
	}

	switch args[0] {
	case "-h", "--help", "help":
		return Decision{Role: RoleHelp}, nil
	case "version", "--version":
		return Decision{Role: RoleVersion}, nil
	case "daemon":
		return Decision{Role: RoleDaemon, Args: args[1:]}, nil
	case "install":
		return Decision{Role: RoleInstall, Args: args[1:]}, nil
	case "packaged-install":
		return Decision{Role: RolePackagedInstall, Args: args[1:]}, nil
	case "packaged-install-probe":
		return Decision{Role: RolePackagedInstallProbe, Args: args[1:]}, nil
	case "local-upgrade":
		return Decision{Role: RoleLocalUpgrade, Args: args[1:]}, nil
	case "service":
		return Decision{Role: RoleService, Args: args[1:]}, nil
	case "upgrade-helper":
		return Decision{Role: RoleUpgradeHelper, Args: args[1:]}, nil
	case "teamctl":
		return Decision{Role: RoleTeamctl, Args: args[1:]}, nil
	case "node":
		return Decision{Role: RoleNode, Args: args[1:]}, nil
	case "wrapper":
		if len(args) < 2 {
			return Decision{}, usageError("wrapper requires app-server, claude-app-server, opencode-acp, antigravity-acp, or deepseek-acp arguments")
		}
		if _, ok := appserverargs.Find(args[1:]); !ok {
			return Decision{}, usageError("wrapper only supports app-server, claude-app-server, opencode-acp, antigravity-acp, or deepseek-acp mode")
		}
		return Decision{Role: RoleWrapper, Args: args[1:]}, nil
	case "app-server", "claude-app-server", "opencode-acp", "antigravity-acp", "deepseek-acp":
		return Decision{Role: RoleWrapper, Args: args}, nil
	default:
		if _, ok := appserverargs.Find(args); ok {
			return Decision{Role: RoleWrapper, Args: args}, nil
		}
		return Decision{}, usageError(fmt.Sprintf("unsupported command: %s", args[0]))
	}
}

func isTeamctlInvocationName(argv0 string) bool {
	trimmed := strings.TrimSpace(argv0)
	if trimmed == "" {
		return false
	}
	base := strings.ToLower(filepath.Base(strings.ReplaceAll(trimmed, "\\", "/")))
	return base == "teamctl" || base == "teamctl.exe"
}

type usageError string

func (e usageError) Error() string {
	return string(e)
}

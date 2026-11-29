package backendupgrade

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/codexupgrade"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

const maxUpgradeOutputTailBytes = 8192

func RunUpgrade(ctx context.Context, ins Inspection, targetVersion string, env []string, configuredBinary string) (RunResult, error) {
	result := RunResult{
		BeforeVersion: strings.TrimSpace(ins.CurrentVersion),
		BeforePath:    xutil.FirstNonEmpty(strings.TrimSpace(ins.RealBinary), strings.TrimSpace(ins.ResolvedBinary)),
	}
	if !ins.Upgradeable {
		return result, fmt.Errorf("%s", xutil.FirstNonEmpty(ins.Problem, "当前安装不支持在这里升级"))
	}
	if len(env) == 0 {
		env = os.Environ()
	}

	var tail string
	switch ins.Strategy {
	case StrategyNPMGlobal:
		target := xutil.FirstNonEmpty(strings.TrimSpace(targetVersion), strings.TrimSpace(ins.TargetVersion), "latest")
		out, err := codexupgrade.InstallGlobalOutput(ctx, target, codexupgrade.InstallOptions{
			NPMCommand:  ins.NPMCommand,
			PackageName: ins.PackageName,
			Env:         env,
		})
		result.OutputTail = truncateTail(out, maxUpgradeOutputTailBytes)
		if err != nil {
			return result, err
		}
	case StrategyCLISelfUpdate:
		args, err := selfUpdateArgs(ins.Backend)
		if err != nil {
			return result, err
		}
		binary := strings.TrimSpace(ins.ResolvedBinary)
		if binary == "" {
			return result, fmt.Errorf("%s 可执行路径为空", ins.DisplayName)
		}
		cmd := execlaunch.CommandContext(ctx, binary, args...)
		cmd.Stdin = nil
		cmd.Env = append([]string{}, env...)
		buf := &tailRingBuffer{max: maxUpgradeOutputTailBytes}
		cmd.Stdout = buf
		cmd.Stderr = buf
		runErr := cmd.Run()
		tail = strings.TrimSpace(strings.ReplaceAll(buf.String(), "\r\n", "\n"))
		result.OutputTail = tail
		if runErr != nil {
			if tail == "" {
				return result, fmt.Errorf("%s 升级命令失败: %w", ins.DisplayName, runErr)
			}
			return result, fmt.Errorf("%s 升级命令失败: %w: %s", ins.DisplayName, runErr, truncateTail(tail, 512))
		}
	default:
		return result, fmt.Errorf("不支持的升级方式: %s", ins.Strategy)
	}

	config.InvalidateUserShellEnvCache()
	refreshedEnv := config.SupplementDetachedPATH(env)
	post := Inspect(ctx, InspectOptions{
		Backend:          ins.Backend,
		ConfiguredBinary: xutil.FirstNonEmpty(strings.TrimSpace(configuredBinary), strings.TrimSpace(ins.ConfiguredBinary)),
		Env:              refreshedEnv,
		NPMCommand:       ins.NPMCommand,
	})
	if strings.TrimSpace(post.ResolvedBinary) == "" {
		return result, fmt.Errorf("%s 升级后无法解析新的可执行文件：%s", ins.DisplayName, xutil.FirstNonEmpty(post.Problem, "unknown error"))
	}
	if ins.Strategy == StrategyNPMGlobal {
		target := xutil.FirstNonEmpty(strings.TrimSpace(targetVersion), strings.TrimSpace(ins.TargetVersion))
		if target != "" && target != "latest" && strings.TrimSpace(post.CurrentVersion) != "" && strings.TrimSpace(post.CurrentVersion) != target {
			return result, fmt.Errorf("codex upgrade finished with version %s, want %s", post.CurrentVersion, target)
		}
	}

	result.AfterVersion = strings.TrimSpace(post.CurrentVersion)
	result.AfterPath = xutil.FirstNonEmpty(strings.TrimSpace(post.RealBinary), strings.TrimSpace(post.ResolvedBinary))
	result.Changed = (result.AfterVersion != "" && result.AfterVersion != result.BeforeVersion) ||
		(result.AfterPath != "" && result.AfterPath != result.BeforePath)
	return result, nil
}

func selfUpdateArgs(backend Backend) ([]string, error) {
	switch backend {
	case BackendCodex, BackendClaude, BackendAntigravity:
		return []string{"update"}, nil
	case BackendOpenCode:
		return []string{"upgrade"}, nil
	default:
		return nil, fmt.Errorf("unsupported self-update backend %s", backend)
	}
}

type tailRingBuffer struct {
	data []byte
	max  int
}

func (b *tailRingBuffer) Write(p []byte) (int, error) {
	if b.max <= 0 {
		return len(p), nil
	}
	if len(p) >= b.max {
		b.data = append([]byte(nil), p[len(p)-b.max:]...)
		return len(p), nil
	}
	b.data = append(b.data, p...)
	if len(b.data) > b.max {
		overflow := len(b.data) - b.max
		copy(b.data, b.data[overflow:])
		b.data = b.data[:b.max]
	}
	return len(p), nil
}

func (b *tailRingBuffer) String() string {
	return string(b.data)
}

func truncateTail(raw string, maxBytes int) string {
	trimmed := strings.TrimSpace(strings.ReplaceAll(raw, "\r\n", "\n"))
	if len(trimmed) <= maxBytes || maxBytes <= 0 {
		return trimmed
	}
	return trimmed[len(trimmed)-maxBytes:]
}

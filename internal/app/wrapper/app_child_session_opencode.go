package wrapper

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"strings"

	acpadapter "github.com/kxn/codex-remote-feishu/internal/adapter/acp"
	"github.com/kxn/codex-remote-feishu/internal/app/appserverargs"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/jsonrpcutil"
	"github.com/kxn/codex-remote-feishu/internal/debuglog"
	"github.com/kxn/codex-remote-feishu/internal/pathcanon"
)

func (a *App) launchOpenCodeChildSession(ctx context.Context, rawLogger *debuglog.RawLogger, reportProblem func(agentproto.ErrorInfo), translator *acpadapter.Translator) (*childSession, error) {
	if translator == nil {
		return nil, fmt.Errorf("opencode translator is nil")
	}
	childArgs, childEnv := a.buildOpenCodeChildLaunch()
	translator.SetMCPServers(a.openCodeFeishuMCPServers())
	openCodeBinary, err := a.resolveOpenCodeBinary(childEnv)
	if err != nil {
		return nil, err
	}
	return a.launchACPChildSession(ctx, "opencode", openCodeBinary, childArgs, childEnv, rawLogger, reportProblem, translator)
}

func (a *App) launchACPChildSession(
	ctx context.Context,
	label string,
	binaryPath string,
	childArgs []string,
	childEnv []string,
	rawLogger *debuglog.RawLogger,
	reportProblem func(agentproto.ErrorInfo),
	translator *acpadapter.Translator,
) (*childSession, error) {
	if translator == nil {
		return nil, fmt.Errorf("%s translator is nil", label)
	}
	return a.spawnBootstrappedChildSession(ctx, label+" child", binaryPath, childArgs, childEnv, func(childStdin io.WriteCloser, childStdout io.Reader) (io.Reader, error) {
		return a.bootstrapACPChild(label, translator, childStdin, childStdout, rawLogger, reportProblem)
	})
}

func (a *App) buildOpenCodeChildLaunch() ([]string, []string) {
	args := openCodeChildArgs(a.config.Args, a.config.WorkspaceRoot)
	env := config.SupplementDetachedPATH(config.RestoreChildProxyEnv(a.childBaseEnv(), a.config.ChildProxyEnv))
	return args, env
}

func openCodeChildArgs(wrapperArgs []string, workspaceRoot string) []string {
	var args []string
	if match, ok := appserverargs.Find(wrapperArgs); ok && match.Mode == appserverargs.ModeOpenCode {
		args = append([]string{}, wrapperArgs[match.Index+1:]...)
	}
	if len(args) == 0 {
		args = []string{"acp"}
	}
	if args[0] != "acp" {
		args = append([]string{"acp"}, args...)
	}
	if !hasOpenCodeCWDArg(args) {
		if cwd := pathcanon.Native(workspaceRoot); cwd != "" {
			args = append(args, "--cwd", cwd)
		}
	}
	return args
}

func hasOpenCodeCWDArg(args []string) bool {
	for i := 0; i < len(args); i++ {
		arg := strings.TrimSpace(args[i])
		if arg == "--cwd" {
			return true
		}
		if strings.HasPrefix(arg, "--cwd=") {
			return true
		}
	}
	return false
}

func (a *App) resolveOpenCodeBinary(env []string) (string, error) {
	return a.resolveACPBinary(
		env,
		"opencode",
		"opencode_acp",
		agentproto.ErrCodeOpenCodeBinaryNotFound,
		"wrapper 找不到 OpenCode 可执行文件。",
		func(cfg config.AppConfig) string { return cfg.OpenCode.BinaryPath },
		config.ResolveOpenCodeBinaryWithStaleFallback,
	)
}

func (a *App) resolveACPBinary(
	env []string,
	label string,
	operation string,
	errorCode string,
	notFoundMessage string,
	selectConfigured func(config.AppConfig) string,
	resolveFn func(env []string, configured string) (config.ResolvedBackendBinary, error),
) (string, error) {
	configured := ""
	if loaded, err := config.LoadAppConfigAtPath(a.config.ConfigPath); err == nil {
		configured = selectConfigured(loaded.Config)
	} else {
		a.debugf("%s config load skipped for binary resolution: path=%s err=%v", label, a.config.ConfigPath, err)
	}
	resolved, err := resolveFn(env, configured)
	if err != nil {
		return "", agentproto.ErrorInfoFromError(err, agentproto.ErrorInfo{
			Code:      errorCode,
			Layer:     "wrapper",
			Stage:     "launch",
			Operation: operation,
			Message:   notFoundMessage,
			Retryable: true,
		})
	}
	if resolved.FallbackWarning != "" {
		log.Printf("wrapper: %s", resolved.FallbackWarning)
	}
	a.recordResolvedBackendBinary(resolved)
	log.Printf("wrapper: launching backend=%s binary=%s realpath=%s source=%s", label, resolved.Path, resolved.RealPath, resolved.Source)
	return resolved.Path, nil
}

func (a *App) bootstrapOpenCodeACP(translator *acpadapter.Translator, childStdin io.Writer, childStdout io.Reader, rawLogger *debuglog.RawLogger, reportProblem func(agentproto.ErrorInfo)) (io.Reader, error) {
	return a.bootstrapACPChild("opencode", translator, childStdin, childStdout, rawLogger, reportProblem)
}

func (a *App) bootstrapACPChild(label string, translator *acpadapter.Translator, childStdin io.Writer, childStdout io.Reader, rawLogger *debuglog.RawLogger, reportProblem func(agentproto.ErrorInfo)) (io.Reader, error) {
	frame, err := translator.BuildInitializeFrame()
	if err != nil {
		return nil, err
	}
	requestID, err := frameRequestID(frame)
	if err != nil {
		return nil, err
	}
	if err := writeChildFrameForRuntime(childStdin, frame, a.runtime, a.debugf, rawLogger, reportProblem); err != nil {
		return nil, err
	}

	reader := bufio.NewReader(childStdout)
	var replay bytes.Buffer
	for {
		line, readErr := reader.ReadBytes('\n')
		if len(line) > 0 {
			logRawFrame(rawLogger, "codex.stdout", "in", line, "", "")
			a.debugf("%s bootstrap: stdout from child: %s", label, summarizeFrame(line))
			matched, err := matchACPBootstrapInitializeResponse(label, line, requestID)
			if err != nil {
				return nil, err
			}
			if matched {
				if _, err := translator.ObserveServer(line); err != nil {
					return nil, err
				}
				return io.MultiReader(bytes.NewReader(replay.Bytes()), reader), nil
			}
			replay.Write(line)
		}
		if readErr == nil {
			continue
		}
		if readErr == io.EOF {
			return nil, fmt.Errorf("%s bootstrap: initialize response %q not received before stdout closed", label, requestID)
		}
		return nil, readErr
	}
}

func frameRequestID(frame []byte) (string, error) {
	var message map[string]any
	if err := json.Unmarshal(frame, &message); err != nil {
		return "", err
	}
	id := strings.TrimSpace(lookupStringFromMap(message, "id"))
	if id == "" {
		return "", fmt.Errorf("frame missing string id")
	}
	return id, nil
}

func matchACPBootstrapInitializeResponse(label string, line []byte, requestID string) (bool, error) {
	var message map[string]any
	if err := json.Unmarshal(line, &message); err != nil {
		return false, nil
	}
	if lookupStringFromMap(message, "id") != requestID {
		return false, nil
	}
	if errMsg := strings.TrimSpace(jsonrpcutil.ExtractErrorMessage(message)); errMsg != "" {
		return true, fmt.Errorf("%s bootstrap initialize failed: %s", label, errMsg)
	}
	if _, ok := message["result"]; !ok {
		return true, fmt.Errorf("%s bootstrap initialize response missing result", label)
	}
	return true, nil
}

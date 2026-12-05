package node

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/atomicfile"
)

type nodeStandingDispatch struct{ root, hash string }

// A ledger belongs to one node, project, task and native session. Concurrent
// isolated task sessions never replace each other's standing-instruction hash.
func prepareNodeRunPrompt(cfg NodeConfig, req team.RunDispatchRequest, mat *MaterializedBackendEnv) (string, *nodeStandingDispatch, error) {
	prompt := req.Prompt
	if mat.StandingPromptPath == "" || mat.Backend == "codex" || mat.Backend == "claude" {
		return prompt, nil, nil
	}
	raw, err := os.ReadFile(mat.StandingPromptPath)
	if err != nil {
		return "", nil, fmt.Errorf("read standing prompt: %w", err)
	}
	standing := strings.TrimSpace(string(raw))
	if standing == "" {
		return prompt, nil, nil
	}
	sum := sha256.Sum256([]byte(standing))
	dispatch := &nodeStandingDispatch{root: filepath.Join(req.RoleHome, "standing-prompts", sanitizeNodeToken(cfg.NodeID, "node"), sanitizeNodeToken(req.ProjectID, "dm"), sanitizeNodeToken(team.ExecutionWorkspaceTaskID(req.TaskID, req.TaskIsolated), "member"), sanitizeNodeToken(mat.Backend, "backend")), hash: hex.EncodeToString(sum[:])}
	if req.SessionID == "" {
		if !strings.Contains(prompt, standing) {
			prompt = "<standing-instructions>\n" + standing + "\n</standing-instructions>\n\n" + prompt
		}
	} else {
		previous, _ := os.ReadFile(dispatch.path(req.SessionID))
		if strings.TrimSpace(string(previous)) != dispatch.hash && !strings.Contains(prompt, standing) {
			prompt = "<standing-instructions-update>\n" + standing + "\n</standing-instructions-update>\n\n" + prompt
		}
	}
	return prompt, dispatch, nil
}

func (d *nodeStandingDispatch) path(sessionID string) string {
	sum := sha256.Sum256([]byte(sessionID))
	return filepath.Join(d.root, hex.EncodeToString(sum[:])+".sha256")
}

// Only a successful real turn acknowledges the delivered instructions. Failed
// starts and provider errors leave the previous hash so retries refresh again.
// A ledger write failure only causes a harmless refresh on the following turn.
func (d *nodeStandingDispatch) commit(sessionID string) {
	if d == nil || strings.TrimSpace(sessionID) == "" {
		return
	}
	if err := os.MkdirAll(d.root, 0700); err != nil {
		return
	}
	_ = atomicfile.Write(d.path(sessionID), []byte(d.hash+"\n"), 0600)
}

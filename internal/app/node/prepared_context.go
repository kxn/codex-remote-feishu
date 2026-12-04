package node

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/atomicfile"
)

const preparedContextFile = ".prepared-context.json"
const preparedClaimFile = ".run-claim"

var preparedContextMu sync.Mutex

type preparedRunContext struct {
	NodeID             string `json:"nodeId"`
	ProjectID          string `json:"projectId"`
	RoleID             string `json:"roleId"`
	TaskID             string `json:"taskId"`
	PrepareID          string `json:"prepareId"`
	RunID              string `json:"runId,omitempty"`
	RuntimeDir         string `json:"runtimeDir"`
	RoleHome           string `json:"roleHome"`
	TeamHome           string `json:"teamHome"`
	StandingPromptPath string `json:"standingPromptPath,omitempty"`
	TokenFilePath      string `json:"tokenFilePath"`
}

func writePreparedRunContext(cfg NodeConfig, req team.PrepareRunRequest, prepareID string, result team.PrepareRunResult) error {
	metadata := preparedRunContext{NodeID: cfg.NodeID, ProjectID: req.ProjectID, RoleID: req.RoleID, TaskID: req.TaskID, PrepareID: prepareID, RunID: strings.TrimSpace(req.RunID), RuntimeDir: result.RuntimeDir, RoleHome: result.RoleHome, TeamHome: result.TeamHome, StandingPromptPath: result.StandingPromptPath, TokenFilePath: result.TokenFilePath}
	raw, err := json.Marshal(metadata)
	if err != nil {
		return err
	}
	return atomicfile.Write(filepath.Join(result.RuntimeDir, preparedContextFile), raw, 0600)
}

// Resolve old Hub DTOs through the returned token path. New fields can be
// ignored by an old Hub, but the prepared context remains owned by this node.
// Call after active-RunID deduplication, before admission/cleanup ownership.
func claimPreparedRunContext(cfg NodeConfig, req team.RunDispatchRequest) (team.RunDispatchRequest, error) {
	preparedContextMu.Lock()
	defer preparedContextMu.Unlock()
	dir := strings.TrimSpace(req.RuntimeDir)
	if dir == "" && strings.TrimSpace(req.TokenFilePath) != "" {
		dir = filepath.Dir(req.TokenFilePath)
	}
	if !isPreparedRunDirectory(cfg, dir) {
		return req, nil
	}
	metadata, exists, err := readPreparedRunContext(dir)
	if err != nil {
		return req, err
	}
	if !exists {
		return req, nil
	}
	if !preparedContextMatches(cfg, dir, metadata) || strings.TrimSpace(metadata.ProjectID) != strings.TrimSpace(req.ProjectID) || strings.TrimSpace(metadata.RoleID) != strings.TrimSpace(req.RoleID) || strings.TrimSpace(metadata.TaskID) != strings.TrimSpace(req.TaskID) || (req.RoleHome != "" && !samePreparedPath(metadata.RoleHome, req.RoleHome)) || (req.TokenFilePath != "" && !samePreparedPath(metadata.TokenFilePath, req.TokenFilePath)) {
		return req, fmt.Errorf("prepared run context owner does not match project, role, task or token path")
	}
	if metadata.RunID != "" && metadata.RunID != req.RunID {
		return req, fmt.Errorf("prepared run context belongs to another run")
	}
	claimPath := filepath.Join(dir, preparedClaimFile)
	claim, err := os.OpenFile(claimPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err == nil {
		_, err = claim.WriteString(req.RunID + "\n")
		closeErr := claim.Close()
		if err == nil {
			err = closeErr
		}
		if err != nil {
			_ = os.Remove(claimPath)
			return req, err
		}
	} else if os.IsExist(err) {
		owner, readErr := readPreparedClaim(dir)
		if readErr != nil {
			return req, readErr
		}
		if owner != req.RunID {
			return req, fmt.Errorf("prepared run context is claimed by another run")
		}
	} else {
		return req, err
	}
	if metadata.RunID == "" {
		metadata.RunID = req.RunID
		raw, err := json.Marshal(metadata)
		if err != nil {
			return req, err
		}
		if err := atomicfile.Write(filepath.Join(dir, preparedContextFile), raw, 0600); err != nil {
			return req, err
		}
	}
	req.RuntimeDir, req.StandingPromptPath, req.TeamHome = metadata.RuntimeDir, metadata.StandingPromptPath, metadata.TeamHome
	req.RoleHome, req.TokenFilePath = metadata.RoleHome, metadata.TokenFilePath
	return req, nil
}

func readPreparedRunContext(dir string) (preparedRunContext, bool, error) {
	path := filepath.Join(dir, preparedContextFile)
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return preparedRunContext{}, false, nil
	}
	if err != nil {
		return preparedRunContext{}, false, err
	}
	if !info.Mode().IsRegular() || info.Size() > 16*1024 {
		return preparedRunContext{}, false, fmt.Errorf("invalid prepared context metadata")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return preparedRunContext{}, false, err
	}
	var metadata preparedRunContext
	if err := json.Unmarshal(raw, &metadata); err != nil {
		return metadata, false, err
	}
	return metadata, true, nil
}

func readPreparedClaim(dir string) (string, error) {
	path := filepath.Join(dir, preparedClaimFile)
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() > 1024 {
		return "", fmt.Errorf("invalid prepared context claim")
	}
	raw, err := os.ReadFile(path)
	return strings.TrimSpace(string(raw)), err
}

func preparedContextMatches(cfg NodeConfig, dir string, metadata preparedRunContext) bool {
	expectedRole := filepath.Join(cfg.StateDir, "roles", sanitizeNodeToken(metadata.RoleID, "role"))
	return metadata.NodeID == cfg.NodeID && isPreparedRunDirectory(cfg, dir) && samePreparedPath(dir, metadata.RuntimeDir) && filepath.Base(filepath.Clean(dir)) == sanitizeNodeToken(metadata.PrepareID, "run") && samePreparedPath(metadata.RoleHome, expectedRole) && preparedPathWithinState(cfg.StateDir, metadata.TeamHome) && samePreparedPath(filepath.Dir(metadata.TokenFilePath), dir) && (metadata.StandingPromptPath == "" || samePreparedPath(metadata.StandingPromptPath, filepath.Join(dir, "standing-prompt.md")))
}

func isPreparedRunDirectory(cfg NodeConfig, dir string) bool {
	if strings.TrimSpace(cfg.StateDir) == "" || strings.TrimSpace(dir) == "" {
		return false
	}
	return samePreparedPath(filepath.Dir(filepath.Clean(dir)), filepath.Join(cfg.StateDir, "runs"))
}

func samePreparedPath(a, b string) bool {
	if strings.TrimSpace(a) == "" || strings.TrimSpace(b) == "" {
		return false
	}
	left, err := filepath.Abs(a)
	if err != nil {
		return false
	}
	right, err := filepath.Abs(b)
	if err != nil {
		return false
	}
	if resolved, err := filepath.EvalSymlinks(left); err == nil {
		left = resolved
	}
	if resolved, err := filepath.EvalSymlinks(right); err == nil {
		right = resolved
	}
	if os.PathListSeparator == ';' {
		return strings.EqualFold(filepath.Clean(left), filepath.Clean(right))
	}
	return filepath.Clean(left) == filepath.Clean(right)
}

func preparedContextOwnedByRun(cfg NodeConfig, dir, runID string) bool {
	preparedContextMu.Lock()
	defer preparedContextMu.Unlock()
	metadata, exists, err := readPreparedRunContext(dir)
	if err != nil || !exists || !preparedContextMatches(cfg, dir, metadata) || metadata.RunID != runID {
		return false
	}
	owner, err := readPreparedClaim(dir)
	return err == nil && owner == runID
}

func preparedPathWithinState(stateDir, path string) bool {
	root, err := filepath.Abs(stateDir)
	if err != nil {
		return false
	}
	target, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	if resolved, err := filepath.EvalSymlinks(target); err == nil {
		target = resolved
	}
	relative, err := filepath.Rel(root, target)
	return err == nil && relative != "." && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

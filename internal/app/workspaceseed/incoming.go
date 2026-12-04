package workspaceseed

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/atomicfile"
)

// Keep new source outside the active directory: it cannot overwrite role output
// and cannot be mistaken for another source file during a later seed publication.
func retainIncomingSeed(ctx context.Context, workDir, seedID, source string) (string, error) {
	sum := sha256.Sum256([]byte(seedID))
	incoming := workDir + ".incoming-" + hex.EncodeToString(sum[:6])
	if raw, err := os.ReadFile(filepath.Join(incoming, MarkerFilename)); err == nil && strings.TrimSpace(string(raw)) == seedID {
		return incoming, nil
	}
	if _, err := os.Lstat(incoming); err == nil {
		next, err := os.MkdirTemp(filepath.Dir(workDir), filepath.Base(workDir)+".incoming-*")
		if err != nil {
			return "", err
		}
		incoming = next
	} else if !os.IsNotExist(err) {
		return "", err
	}
	if err := cloneWorkspace(ctx, source, incoming); err != nil {
		return "", err
	}
	if err := atomicfile.Write(filepath.Join(incoming, MarkerFilename), []byte(seedID+"\n"), 0644); err != nil {
		return "", fmt.Errorf("record incoming seed: %w", err)
	}
	return incoming, nil
}

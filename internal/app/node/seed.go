package node

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/app/workspaceseed"
)

const MaxSeedUploadBytes int64 = 256 << 20

func shouldSkipSeedEntry(relPath string, d fs.DirEntry) bool {
	if relPath == "" || relPath == "." {
		return false
	}
	name := d.Name()
	if workspaceseed.IsMetadataFilename(name) || name == defaultWorkspaceMarker {
		return true
	}
	if d.IsDir() {
		switch name {
		case ".git", "node_modules", "target", ".venv", "__pycache__", ".team-attachments":
			return true
		}
		return false
	}
	if strings.HasSuffix(strings.ToLower(name), ".tmp") || workspaceseed.IsMetadataFilename(name) {
		return true
	}
	return false
}

// ArchiveDirTarGz packages srcDir into dstArchivePath excluding VCS/build artifacts and enforcing maxBytes.
func ArchiveDirTarGz(srcDir, dstArchivePath string, maxBytes int64) (int64, error) {
	if maxBytes <= 0 {
		maxBytes = MaxSeedUploadBytes
	}
	cleanSrc := filepath.Clean(strings.TrimSpace(srcDir))
	info, err := os.Stat(cleanSrc)
	if err != nil || !info.IsDir() {
		return 0, fmt.Errorf("seed source %q is not an accessible directory", srcDir)
	}
	if err := os.MkdirAll(filepath.Dir(dstArchivePath), 0o755); err != nil {
		return 0, err
	}
	f, err := os.Create(dstArchivePath)
	if err != nil {
		return 0, err
	}
	defer f.Close()

	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	var totalBytes int64

	walkErr := filepath.WalkDir(cleanSrc, func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			return wErr
		}
		rel, err := filepath.Rel(cleanSrc, p)
		if err != nil || rel == "." {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if shouldSkipSeedEntry(rel, d) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		if !fi.IsDir() && !fi.Mode().IsRegular() {
			return nil
		}
		totalBytes += fi.Size()
		if totalBytes > maxBytes {
			return fmt.Errorf("seed workspace exceeds max limit (%d bytes)", maxBytes)
		}
		hdr, err := tar.FileInfoHeader(fi, "")
		if err != nil {
			return err
		}
		hdr.Name = filepath.ToSlash(rel)
		if fi.IsDir() && !strings.HasSuffix(hdr.Name, "/") {
			hdr.Name += "/"
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if fi.IsDir() {
			return nil
		}
		srcFile, err := os.Open(p)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(tw, srcFile)
		_ = srcFile.Close()
		return copyErr
	})
	if walkErr != nil {
		_ = tw.Close()
		_ = gz.Close()
		return 0, walkErr
	}
	if err := tw.Close(); err != nil {
		_ = gz.Close()
		return 0, err
	}
	if err := gz.Close(); err != nil {
		return 0, err
	}
	stat, err := f.Stat()
	if err != nil {
		return totalBytes, nil
	}
	return stat.Size(), nil
}

// ExtractTarGzSafe unpacks archivePath into dstDir while preventing path traversal and symlink escapes.
func ExtractTarGzSafe(archivePath, dstDir string) error {
	return workspaceseed.ExtractTarGzSafe(archivePath, dstDir)
}

// PackageAndUploadSeed archives a remote non-Git workspace directory and uploads it to Hub Exchange.
func PackageAndUploadSeed(ctx context.Context, cfg NodeConfig, req team.SeedPackageRequest) (*team.SeedPackageResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	tmpFile, err := os.CreateTemp("", "codex-node-seed-*.tar.gz")
	if err != nil {
		return nil, err
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	defer os.Remove(tmpPath)

	if _, err := ArchiveDirTarGz(req.LocalPath, tmpPath, MaxSeedUploadBytes); err != nil {
		return nil, err
	}
	f, err := os.Open(tmpPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	projStem := nodehub.SanitizeProjectRepoName(req.ProjectID)
	if projStem == "" {
		projStem = "project"
	}
	uploaded, err := UploadToExchange(ctx, cfg, ExchangePutHeaders{
		ProjectID: req.ProjectID,
		Filename:  "seed-" + projStem + ".tar.gz",
		MimeType:  "application/gzip",
		Scope:     "seed",
	}, f)
	if err != nil {
		return nil, err
	}
	return &team.SeedPackageResult{
		ObjectID:  uploaded.ID,
		URI:       uploaded.URI,
		SHA256:    uploaded.SHA256,
		SizeBytes: uploaded.SizeBytes,
	}, nil
}

// UnpackSeedSnapshot materializes a non-Git seed in an isolated role/task workspace.
// Local work survives source conflicts and transient refresh failures; reports make
// retained source versions and incoming snapshots visible to the next task turn.
func UnpackSeedSnapshot(ctx context.Context, cfg NodeConfig, projectID, roleID, taskID, seedObjectID string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cfg = cfg.Normalized("")
	projToken := nodehub.SanitizeProjectRepoName(projectID)
	if projToken == "" {
		projToken = sanitizeNodeToken(projectID, "default")
	}
	wtToken := sanitizeNodeToken(roleID, "role")
	if strings.TrimSpace(taskID) != "" {
		wtToken = "task_" + sanitizeNodeToken(taskID, "task")
	}
	workDir := filepath.Join(cfg.WorkspaceRootDir, projToken, "seed-"+wtToken)
	err := workspaceseed.Materialize(ctx, workDir, seedObjectID, func(ctx context.Context, objectID, archivePath string) error {
		_, err := DownloadFromExchange(ctx, cfg, objectID, archivePath)
		return err
	})
	if err != nil {
		return "", err
	}
	return workDir, nil
}

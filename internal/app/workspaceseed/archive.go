package workspaceseed

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const MaxSeedExtractBytes int64 = 1 << 30

func ExtractTarGzSafe(archivePath, dstDir string) error {
	cleanDst := filepath.Clean(strings.TrimSpace(dstDir))
	if err := os.MkdirAll(cleanDst, 0o755); err != nil {
		return err
	}
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()

	limited := io.LimitReader(gz, MaxSeedExtractBytes+1)
	tr := tar.NewReader(limited)
	var extracted int64
	dstPrefix := cleanDst + string(filepath.Separator)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		rel := strings.TrimPrefix(filepath.Clean(filepath.FromSlash(hdr.Name)), string(filepath.Separator))
		if rel == "" || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(hdr.Name) {
			return fmt.Errorf("unsafe tar entry path %q", hdr.Name)
		}
		target := filepath.Clean(filepath.Join(cleanDst, rel))
		if target != cleanDst && !strings.HasPrefix(target, dstPrefix) {
			return fmt.Errorf("tar entry escapes destination: %q", hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg, tar.TypeRegA:
			if hdr.Size < 0 || extracted+hdr.Size > MaxSeedExtractBytes {
				return fmt.Errorf("seed archive exceeds maximum extracted size (%d bytes)", MaxSeedExtractBytes)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			mode := os.FileMode(hdr.Mode).Perm()
			if mode == 0 {
				mode = 0o644
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
			if err != nil {
				return err
			}
			n, copyErr := io.Copy(out, io.LimitReader(tr, MaxSeedExtractBytes-extracted+1))
			extracted += n
			if copyErr != nil {
				_ = out.Close()
				return copyErr
			}
			if extracted > MaxSeedExtractBytes {
				_ = out.Close()
				return fmt.Errorf("seed archive exceeds maximum extracted size (%d bytes)", MaxSeedExtractBytes)
			}
			if err := out.Close(); err != nil {
				return err
			}
		}
	}
	return nil
}

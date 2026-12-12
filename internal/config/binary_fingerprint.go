package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

type BinaryFingerprint struct {
	ResolvedPath    string              `json:"resolvedPath,omitempty"`
	RealPath        string              `json:"realPath,omitempty"`
	NativePath      string              `json:"nativePath,omitempty"`
	Source          BinaryResolveSource `json:"source,omitempty"`
	Version         string              `json:"version,omitempty"`
	Size            int64               `json:"size,omitempty"`
	ModTimeUnixNano int64               `json:"modTimeUnixNano,omitempty"`
	Device          uint64              `json:"device,omitempty"`
	Inode           uint64              `json:"inode,omitempty"`
	NativeSize      int64               `json:"nativeSize,omitempty"`
	NativeModTime   int64               `json:"nativeModTime,omitempty"`
	NativeDevice    uint64              `json:"nativeDevice,omitempty"`
	NativeInode     uint64              `json:"nativeInode,omitempty"`
}

func (f BinaryFingerprint) Key() string {
	if strings.TrimSpace(f.RealPath) == "" && strings.TrimSpace(f.ResolvedPath) == "" {
		return ""
	}
	return fmt.Sprintf(
		"real=%s|sz=%d|mt=%d|dev=%d|ino=%d|nat=%s|nsz=%d|nmt=%d|ndev=%d|nino=%d|ver=%s",
		f.RealPath,
		f.Size,
		f.ModTimeUnixNano,
		f.Device,
		f.Inode,
		f.NativePath,
		f.NativeSize,
		f.NativeModTime,
		f.NativeDevice,
		f.NativeInode,
		f.Version,
	)
}

func ComputeBinaryFingerprint(resolved ResolvedBackendBinary) BinaryFingerprint {
	resolved = withRealExecutablePath(resolved)
	fp := BinaryFingerprint{
		ResolvedPath: resolved.Path,
		RealPath:     resolved.RealPath,
		Source:       resolved.Source,
	}
	statTarget := strings.TrimSpace(fp.RealPath)
	if statTarget == "" {
		statTarget = strings.TrimSpace(fp.ResolvedPath)
	}
	if statTarget == "" {
		return fp
	}
	if info, err := os.Stat(statTarget); err == nil && !info.IsDir() {
		fp.Size = info.Size()
		fp.ModTimeUnixNano = info.ModTime().UnixNano()
		fp.Device, fp.Inode = statDeviceInode(info)
	}

	if pkgRoot, pkgName, pkgVer := readNodePackageMetadataForBinary(statTarget); pkgRoot != "" {
		if pkgVer != "" {
			fp.Version = pkgVer
		}
		if pkgName == "@openai/codex" {
			if nativePath := findCodexNativeVendorBinary(pkgRoot); nativePath != "" {
				fp.NativePath = nativePath
				if info, err := os.Stat(nativePath); err == nil && !info.IsDir() {
					fp.NativeSize = info.Size()
					fp.NativeModTime = info.ModTime().UnixNano()
					fp.NativeDevice, fp.NativeInode = statDeviceInode(info)
				}
			}
		}
	}
	if fp.Version == "" {
		fp.Version = readCodexPackageJSONVersion(statTarget)
	}
	return fp
}

func readNodePackageMetadataForBinary(binaryPath string) (pkgRoot, pkgName, pkgVersion string) {
	cleaned := filepath.Clean(strings.TrimSpace(binaryPath))
	if cleaned == "" || cleaned == "." {
		return "", "", ""
	}
	normalized := filepath.ToSlash(cleaned)
	parts := strings.Split(normalized, "/")
	nodeModsIdx := -1
	for i := len(parts) - 1; i >= 0; i-- {
		if strings.EqualFold(parts[i], "node_modules") {
			nodeModsIdx = i
			break
		}
	}
	if nodeModsIdx < 0 || nodeModsIdx+1 >= len(parts) || parts[nodeModsIdx+1] == "" {
		return "", "", ""
	}
	pkgLen := 1
	if strings.HasPrefix(parts[nodeModsIdx+1], "@") && nodeModsIdx+2 < len(parts) && parts[nodeModsIdx+2] != "" {
		pkgLen = 2
	}
	pkgRoot = filepath.FromSlash(strings.Join(parts[:nodeModsIdx+1+pkgLen], "/"))
	raw, err := os.ReadFile(filepath.Join(pkgRoot, "package.json"))
	if err != nil {
		return pkgRoot, "", ""
	}
	var pkg struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	}
	if json.Unmarshal(raw, &pkg) != nil {
		return pkgRoot, "", ""
	}
	return pkgRoot, strings.TrimSpace(pkg.Name), strings.TrimSpace(pkg.Version)
}

func findCodexNativeVendorBinary(pkgRoot string) string {
	triple, platformPkg := codexPlatformTarget()
	if triple == "" {
		return ""
	}
	binName := "codex"
	if runtime.GOOS == "windows" {
		binName = "codex.exe"
	}
	candidates := []string{
		filepath.Join(pkgRoot, "node_modules", "@openai", platformPkg, "vendor", triple, "bin", binName),
		filepath.Join(filepath.Dir(pkgRoot), platformPkg, "vendor", triple, "bin", binName),
		filepath.Join(pkgRoot, "vendor", triple, "bin", binName),
	}
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			if real, err := filepath.EvalSymlinks(candidate); err == nil && strings.TrimSpace(real) != "" {
				return filepath.Clean(real)
			}
			return filepath.Clean(candidate)
		}
	}
	return ""
}

func codexPlatformTarget() (triple, platformPkg string) {
	switch runtime.GOOS {
	case "linux", "android":
		switch runtime.GOARCH {
		case "amd64":
			return "x86_64-unknown-linux-musl", "codex-linux-x64"
		case "arm64":
			return "aarch64-unknown-linux-musl", "codex-linux-arm64"
		}
	case "darwin":
		switch runtime.GOARCH {
		case "amd64":
			return "x86_64-apple-darwin", "codex-darwin-x64"
		case "arm64":
			return "aarch64-apple-darwin", "codex-darwin-arm64"
		}
	case "windows":
		switch runtime.GOARCH {
		case "amd64":
			return "x86_64-pc-windows-msvc", "codex-win32-x64"
		case "arm64":
			return "aarch64-pc-windows-msvc", "codex-win32-arm64"
		}
	}
	return "", ""
}

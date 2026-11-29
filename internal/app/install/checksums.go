package install

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
)

const archiveChecksumMarkerFile = ".archive.sha256"

func resolveReleaseAssetChecksum(ctx context.Context, client *http.Client, repository, baseURL, version, assetName string) (string, error) {
	trimmedBaseURL := strings.TrimSpace(baseURL)
	checksumsURL := releaseAssetURL(repository, trimmedBaseURL, version, "checksums.txt")
	if client == nil {
		client = &http.Client{}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, checksumsURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("fetch %s: %w", checksumsURL, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		// Fail closed on official GitHub Releases URLs; only allow 404 for custom mirrors/test fixtures.
		if trimmedBaseURL == "" {
			return "", fmt.Errorf("release checksums.txt not found at %s", checksumsURL)
		}
		return "", nil
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("fetch %s: http %d", checksumsURL, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("read %s: %w", checksumsURL, err)
	}
	return parseSHA256FromChecksums(string(body), assetName)
}

func parseSHA256FromChecksums(content, assetName string) (string, error) {
	wantName := strings.TrimSpace(assetName)
	for _, rawLine := range strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		sum := strings.ToLower(strings.TrimSpace(fields[0]))
		name := strings.TrimPrefix(strings.TrimSpace(fields[1]), "*")
		if name == wantName || filepath.Base(name) == wantName {
			if !isValidHexSHA256(sum) {
				return "", fmt.Errorf("checksums.txt has invalid sha256 %q for %s", fields[0], wantName)
			}
			return sum, nil
		}
	}
	return "", fmt.Errorf("checksums.txt missing entry for %s", wantName)
}

func isValidHexSHA256(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, ch := range value {
		if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f')) {
			return false
		}
	}
	return true
}

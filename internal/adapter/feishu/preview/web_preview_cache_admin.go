package preview

import (
	"os"
	"path/filepath"
	"time"
)

func (p *DriveMarkdownPreviewer) WebPreviewCacheStatus() (WebPreviewCacheStatus, error) {
	if p == nil || p.config.CacheDir == "" {
		return WebPreviewCacheStatus{}, nil
	}
	p.webPreviewMu.Lock()
	defer p.webPreviewMu.Unlock()

	blobInfos, err := p.listPreviewBlobInfos()
	if err != nil {
		return WebPreviewCacheStatus{}, err
	}
	var totalBytes int64
	for _, info := range blobInfos {
		totalBytes += info.SizeBytes
	}
	recordCount := 0
	if manifestPaths, mErr := p.listPreviewScopeManifestPaths(); mErr == nil {
		for _, mPath := range manifestPaths {
			scopeID := filepath.Base(mPath)
			if len(scopeID) > len(".json") {
				scopeID = scopeID[:len(scopeID)-len(".json")]
			}
			if m, lErr := p.loadWebPreviewScopeManifest(scopeID); lErr == nil && m != nil {
				recordCount += len(m.Records)
			}
		}
	}
	return WebPreviewCacheStatus{
		RootDir:     p.config.CacheDir,
		FileCount:   len(blobInfos),
		RecordCount: recordCount,
		TotalBytes:  totalBytes,
		MaxBytes:    defaultPreviewCacheBudgetBytes,
		TTLHours:    int(defaultPreviewBlobTTL / time.Hour),
	}, nil
}

func (p *DriveMarkdownPreviewer) CleanupWebPreviewCache(now time.Time, olderThanHours int, purgeAll bool) (WebPreviewCacheCleanupResult, error) {
	if p == nil || p.config.CacheDir == "" {
		return WebPreviewCacheCleanupResult{}, nil
	}
	if now.IsZero() {
		now = p.nowUTC()
	}

	p.webPreviewMu.Lock()
	defer p.webPreviewMu.Unlock()

	beforeBlobs, err := p.listPreviewBlobInfos()
	if err != nil {
		return WebPreviewCacheCleanupResult{}, err
	}
	var beforeBytes int64
	for _, info := range beforeBlobs {
		beforeBytes += info.SizeBytes
	}

	if purgeAll {
		for _, info := range beforeBlobs {
			if err := removePreviewFileIfExists(info.Path); err != nil {
				return WebPreviewCacheCleanupResult{}, err
			}
		}
		manifestPaths, err := p.listPreviewScopeManifestPaths()
		if err != nil {
			return WebPreviewCacheCleanupResult{}, err
		}
		for _, mPath := range manifestPaths {
			if err := removePreviewFileIfExists(mPath); err != nil {
				return WebPreviewCacheCleanupResult{}, err
			}
		}
		return WebPreviewCacheCleanupResult{
			RootDir:            p.config.CacheDir,
			DeletedFiles:       len(beforeBlobs),
			DeletedBytes:       beforeBytes,
			RemainingFileCount: 0,
			RemainingBytes:     0,
		}, nil
	}

	if olderThanHours > 0 {
		cutoff := now.Add(-time.Duration(olderThanHours) * time.Hour)
		if err := p.cleanupWebPreviewCacheWithCutoffLocked(now, cutoff); err != nil {
			return WebPreviewCacheCleanupResult{}, err
		}
	} else {
		if err := p.cleanupWebPreviewCacheLocked(now); err != nil {
			return WebPreviewCacheCleanupResult{}, err
		}
	}

	afterBlobs, err := p.listPreviewBlobInfos()
	if err != nil {
		return WebPreviewCacheCleanupResult{}, err
	}
	var afterBytes int64
	for _, info := range afterBlobs {
		afterBytes += info.SizeBytes
	}
	deletedFiles := len(beforeBlobs) - len(afterBlobs)
	if deletedFiles < 0 {
		deletedFiles = 0
	}
	deletedBytes := beforeBytes - afterBytes
	if deletedBytes < 0 {
		deletedBytes = 0
	}
	return WebPreviewCacheCleanupResult{
		RootDir:            p.config.CacheDir,
		DeletedFiles:       deletedFiles,
		DeletedBytes:       deletedBytes,
		RemainingFileCount: len(afterBlobs),
		RemainingBytes:     afterBytes,
	}, nil
}

func (p *DriveMarkdownPreviewer) cleanupWebPreviewCacheWithCutoffLocked(now, cutoff time.Time) error {
	manifestPaths, err := p.listPreviewScopeManifestPaths()
	if err != nil {
		return err
	}
	for _, mPath := range manifestPaths {
		scopeID := filepath.Base(mPath)
		if len(scopeID) > len(".json") {
			scopeID = scopeID[:len(scopeID)-len(".json")]
		}
		manifest, lErr := p.loadWebPreviewScopeManifest(scopeID)
		if lErr != nil || manifest == nil {
			continue
		}
		changed := false
		for previewID, record := range manifest.Records {
			if record == nil || (!record.LastUsedAt.IsZero() && record.LastUsedAt.Before(cutoff)) || (!record.ExpiresAt.IsZero() && record.ExpiresAt.Before(now)) {
				delete(manifest.Records, previewID)
				changed = true
			}
		}
		if !changed {
			continue
		}
		if len(manifest.Records) == 0 {
			if err := removePreviewFileIfExists(mPath); err != nil {
				return err
			}
		} else if err := p.saveWebPreviewScopeManifest(manifest); err != nil {
			return err
		}
	}
	blobInfos, err := p.listPreviewBlobInfos()
	if err != nil {
		return err
	}
	for _, info := range blobInfos {
		if !info.LastUsedAt.IsZero() && info.LastUsedAt.Before(cutoff) {
			if err := os.Remove(info.Path); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
	}
	return p.cleanupWebPreviewCacheLocked(now)
}

package xutil

import "testing"

func TestCompareSemverAndDowngradeDetection(t *testing.T) {
	if !IsNewerSemver("v1.11.0", "v1.11.0-beta.1") {
		t.Fatalf("expected stable release to be newer than beta prerelease")
	}
	if IsNewerSemver("v1.10.0", "v1.11.0-beta.1") {
		t.Fatalf("expected older stable release not to be newer than beta prerelease")
	}
	if !IsDowngradeSemver("v1.10.0", "v1.11.0-beta.1") {
		t.Fatalf("expected v1.10.0 vs v1.11.0-beta.1 to be detected as downgrade")
	}
	if IsDowngradeSemver("v1.10.0", "dev-abc1234") {
		t.Fatalf("expected non-semver current build not to be flagged as semver downgrade")
	}
	if cmp, ok := CompareSemver("v2.0.0-alpha.2", "v2.0.0-alpha.1"); !ok || cmp != 1 {
		t.Fatalf("CompareSemver prerelease = (%d, %v), want (1, true)", cmp, ok)
	}
}

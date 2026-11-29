package xutil

import (
	"strconv"
	"strings"
)

// ParsedSemver represents a parsed major.minor[.patch][-prerelease] semantic version.
type ParsedSemver struct {
	Major      int
	Minor      int
	Patch      int
	Prerelease string
}

// ParseSemver parses a version string like "v1.2.3-beta.1+build" into semantic version components.
func ParseSemver(raw string) (ParsedSemver, bool) {
	trimmed := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(raw, "v"), "V"))
	if trimmed == "" {
		return ParsedSemver{}, false
	}
	if plus := strings.IndexByte(trimmed, '+'); plus >= 0 {
		trimmed = trimmed[:plus]
	}
	core := trimmed
	pre := ""
	if dash := strings.IndexByte(trimmed, '-'); dash >= 0 {
		core = trimmed[:dash]
		pre = trimmed[dash+1:]
	}
	parts := strings.Split(core, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return ParsedSemver{}, false
	}
	major, err := strconv.Atoi(parts[0])
	if err != nil || major < 0 {
		return ParsedSemver{}, false
	}
	minor, err := strconv.Atoi(parts[1])
	if err != nil || minor < 0 {
		return ParsedSemver{}, false
	}
	patch := 0
	if len(parts) == 3 {
		patch, err = strconv.Atoi(parts[2])
		if err != nil || patch < 0 {
			return ParsedSemver{}, false
		}
	}
	return ParsedSemver{
		Major:      major,
		Minor:      minor,
		Patch:      patch,
		Prerelease: pre,
	}, true
}

// CompareSemver compares two semantic versions, returning (-1|0|1, true) when both parse as semver.
func CompareSemver(left, right string) (int, bool) {
	lVer, lOK := ParseSemver(left)
	rVer, rOK := ParseSemver(right)
	if !lOK || !rOK {
		return 0, false
	}
	if lVer.Major != rVer.Major {
		if lVer.Major > rVer.Major {
			return 1, true
		}
		return -1, true
	}
	if lVer.Minor != rVer.Minor {
		if lVer.Minor > rVer.Minor {
			return 1, true
		}
		return -1, true
	}
	if lVer.Patch != rVer.Patch {
		if lVer.Patch > rVer.Patch {
			return 1, true
		}
		return -1, true
	}
	if rVer.Prerelease == "" && lVer.Prerelease == "" {
		return 0, true
	}
	if rVer.Prerelease != "" && lVer.Prerelease == "" {
		return 1, true
	}
	if rVer.Prerelease == "" && lVer.Prerelease != "" {
		return -1, true
	}
	return compareSemverPrerelease(lVer.Prerelease, rVer.Prerelease), true
}

// IsNewerSemver reports whether latest represents a newer version than current.
func IsNewerSemver(latest, current string) bool {
	trimmedLatest := strings.TrimSpace(latest)
	trimmedCurrent := strings.TrimSpace(current)
	if trimmedLatest == "" {
		return false
	}
	if trimmedCurrent == "" {
		return true
	}
	if cmp, ok := CompareSemver(trimmedLatest, trimmedCurrent); ok {
		return cmp > 0
	}
	return trimmedLatest != trimmedCurrent
}

// IsDowngradeSemver reports whether both target and current parse as semver and target is strictly older than current.
func IsDowngradeSemver(target, current string) bool {
	cmp, ok := CompareSemver(target, current)
	return ok && cmp < 0
}

func compareSemverPrerelease(left, right string) int {
	lp := strings.Split(left, ".")
	rp := strings.Split(right, ".")
	limit := len(lp)
	if len(rp) < limit {
		limit = len(rp)
	}
	for i := 0; i < limit; i++ {
		if lp[i] == rp[i] {
			continue
		}
		li, lErr := strconv.Atoi(lp[i])
		ri, rErr := strconv.Atoi(rp[i])
		switch {
		case lErr == nil && rErr == nil:
			if li > ri {
				return 1
			}
			return -1
		case lErr == nil:
			return -1
		case rErr == nil:
			return 1
		case lp[i] > rp[i]:
			return 1
		default:
			return -1
		}
	}
	if len(lp) > len(rp) {
		return 1
	}
	if len(lp) < len(rp) {
		return -1
	}
	return 0
}

package main

import (
	"strconv"
	"strings"
)

// semanticVersion is the SemVer precedence tuple. Build metadata is retained
// only for exact identity matching; it does not affect precedence.
type semanticVersion struct {
	major, minor, patch uint64
	prerelease          []string
	build               string
}

func parseSemanticVersion(text string) (semanticVersion, bool) {
	var version semanticVersion
	if text == "" || strings.TrimSpace(text) != text {
		return version, false
	}
	coreAndPrerelease, build, hasBuild := strings.Cut(text, "+")
	if hasBuild {
		if build == "" || !validSemVerIdentifiers(build, false) {
			return version, false
		}
		version.build = build
	}
	core, prerelease, hasPrerelease := strings.Cut(coreAndPrerelease, "-")
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return semanticVersion{}, false
	}
	values := []*uint64{&version.major, &version.minor, &version.patch}
	for index, part := range parts {
		if part == "" || (len(part) > 1 && part[0] == '0') {
			return semanticVersion{}, false
		}
		value, err := strconv.ParseUint(part, 10, 64)
		if err != nil {
			return semanticVersion{}, false
		}
		*values[index] = value
	}
	if hasPrerelease {
		if prerelease == "" || !validSemVerIdentifiers(prerelease, true) {
			return semanticVersion{}, false
		}
		version.prerelease = strings.Split(prerelease, ".")
	}
	return version, true
}

func validSemVerIdentifiers(text string, rejectLeadingZeroNumeric bool) bool {
	for _, identifier := range strings.Split(text, ".") {
		if identifier == "" {
			return false
		}
		numeric := true
		for _, character := range identifier {
			if !((character >= '0' && character <= '9') || (character >= 'A' && character <= 'Z') || (character >= 'a' && character <= 'z') || character == '-') {
				return false
			}
			if character < '0' || character > '9' {
				numeric = false
			}
		}
		if numeric && rejectLeadingZeroNumeric && len(identifier) > 1 && identifier[0] == '0' {
			return false
		}
	}
	return true
}

func validVersionRequirement(requirement string) bool {
	if strings.HasPrefix(requirement, "^") {
		_, ok := parseSemanticVersion(strings.TrimPrefix(requirement, "^"))
		return ok
	}
	_, ok := parseSemanticVersion(requirement)
	return ok
}

func versionSatisfiesRequirement(candidate, requirement string) bool {
	version, validVersion := parseSemanticVersion(candidate)
	baseText := strings.TrimPrefix(requirement, "^")
	base, validRequirement := parseSemanticVersion(baseText)
	if !validVersion || !validRequirement {
		return false
	}
	if !strings.HasPrefix(requirement, "^") {
		// An exact requirement identifies the full package version, including
		// build metadata, because the lockfile treats that string as identity.
		return candidate == requirement
	}
	if compareSemanticVersions(version, base) < 0 {
		return false
	}
	var upper semanticVersion
	switch {
	case base.major > 0:
		if base.major == ^uint64(0) {
			return false
		}
		upper.major = base.major + 1
	case base.minor > 0:
		if base.minor == ^uint64(0) {
			return false
		}
		upper.minor = base.minor + 1
	case base.patch < ^uint64(0):
		upper.patch = base.patch + 1
	default:
		return false
	}
	if compareSemanticVersions(version, upper) >= 0 {
		return false
	}
	// SemVer range matching excludes prereleases except on the same core tuple
	// named by a prerelease in the range's lower bound.
	if len(version.prerelease) != 0 && len(base.prerelease) == 0 {
		return false
	}
	if len(version.prerelease) != 0 && !sameCore(version, base) {
		return false
	}
	return true
}

func sameCore(left, right semanticVersion) bool {
	return left.major == right.major && left.minor == right.minor && left.patch == right.patch
}

func compareSemanticVersions(left, right semanticVersion) int {
	for _, pair := range [][2]uint64{{left.major, right.major}, {left.minor, right.minor}, {left.patch, right.patch}} {
		if pair[0] < pair[1] {
			return -1
		}
		if pair[0] > pair[1] {
			return 1
		}
	}
	if len(left.prerelease) == 0 && len(right.prerelease) == 0 {
		return 0
	}
	if len(left.prerelease) == 0 {
		return 1
	}
	if len(right.prerelease) == 0 {
		return -1
	}
	for index := 0; index < len(left.prerelease) && index < len(right.prerelease); index++ {
		a, b := left.prerelease[index], right.prerelease[index]
		if a == b {
			continue
		}
		aNumeric, bNumeric := isNumericIdentifier(a), isNumericIdentifier(b)
		switch {
		case aNumeric && bNumeric:
			if len(a) < len(b) {
				return -1
			}
			if len(a) > len(b) {
				return 1
			}
			if a < b {
				return -1
			}
			return 1
		case aNumeric:
			return -1
		case bNumeric:
			return 1
		default:
			if a < b {
				return -1
			}
			return 1
		}
	}
	if len(left.prerelease) < len(right.prerelease) {
		return -1
	}
	if len(left.prerelease) > len(right.prerelease) {
		return 1
	}
	return 0
}

func isNumericIdentifier(identifier string) bool {
	if identifier == "" {
		return false
	}
	for _, character := range identifier {
		if character < '0' || character > '9' {
			return false
		}
	}
	return true
}

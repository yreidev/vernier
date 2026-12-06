package release

import "strings"

// DefaultVersion is the single source of truth for the Vernier release version
// when no -ldflags "-X main.version=..." override is supplied.
const DefaultVersion = "0.1.0-beta.11"

type parsedVersion struct {
	major      string
	minor      string
	patch      string
	prerelease []string
}

// Valid reports whether v is a valid SemVer 2.0.0 version string in the form
// X.Y.Z or X.Y.Z-prerelease (for example "0.2.0", "0.2.0-beta.1", "0.2.0-rc.2").
// Leading "v" prefixes, whitespace, and build metadata suffixes are rejected.
func Valid(v string) bool {
	_, ok := parseVersion(v)
	return ok
}

// IsPrerelease reports whether v is a valid SemVer 2.0.0 version with a
// pre-release identifier (for example "0.2.0-alpha.1").
func IsPrerelease(v string) bool {
	p, ok := parseVersion(v)
	return ok && len(p.prerelease) > 0
}

// Compare compares two SemVer 2.0.0 strings and returns:
//   - -1 if a < b
//   - 0 if a == b
//   - +1 if a > b
//
// Pre-release versions always have lower precedence than the associated normal
// version (0.2.0-alpha.1 < 0.2.0-beta.1 < 0.2.0-rc.1 < 0.2.0). Purely numeric
// pre-release identifiers are compared numerically without integer overflow,
// and numeric identifiers always have lower precedence than non-numeric ones.
func Compare(a, b string) int {
	pa, oka := parseVersion(a)
	pb, okb := parseVersion(b)
	switch {
	case !oka && !okb:
		return strings.Compare(a, b)
	case !oka:
		return -1
	case !okb:
		return 1
	}

	if cmp := compareNumericStrings(pa.major, pb.major); cmp != 0 {
		return cmp
	}
	if cmp := compareNumericStrings(pa.minor, pb.minor); cmp != 0 {
		return cmp
	}
	if cmp := compareNumericStrings(pa.patch, pb.patch); cmp != 0 {
		return cmp
	}

	// Normal release > pre-release.
	hasPreA := len(pa.prerelease) > 0
	hasPreB := len(pb.prerelease) > 0
	switch {
	case !hasPreA && !hasPreB:
		return 0
	case !hasPreA:
		return 1
	case !hasPreB:
		return -1
	}

	minLen := len(pa.prerelease)
	if len(pb.prerelease) < minLen {
		minLen = len(pb.prerelease)
	}
	for i := 0; i < minLen; i++ {
		idA := pa.prerelease[i]
		idB := pb.prerelease[i]
		if idA == idB {
			continue
		}
		numA := isAllDigits(idA)
		numB := isAllDigits(idB)
		switch {
		case numA && numB:
			if cmp := compareNumericStrings(idA, idB); cmp != 0 {
				return cmp
			}
		case numA && !numB:
			return -1
		case !numA && numB:
			return 1
		default:
			return strings.Compare(idA, idB)
		}
	}

	switch {
	case len(pa.prerelease) < len(pb.prerelease):
		return -1
	case len(pa.prerelease) > len(pb.prerelease):
		return 1
	default:
		return 0
	}
}

func parseVersion(v string) (parsedVersion, bool) {
	if v == "" || strings.ContainsAny(v, " \t\r\n+/\\") {
		return parsedVersion{}, false
	}
	if v[0] == 'v' || v[0] == 'V' {
		return parsedVersion{}, false
	}

	core := v
	preRaw := ""
	if idx := strings.IndexByte(v, '-'); idx >= 0 {
		core = v[:idx]
		preRaw = v[idx+1:]
		if preRaw == "" {
			return parsedVersion{}, false
		}
	}

	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return parsedVersion{}, false
	}
	for _, part := range parts {
		if !isValidNumericIdent(part) {
			return parsedVersion{}, false
		}
	}

	var preParts []string
	if preRaw != "" {
		preParts = strings.Split(preRaw, ".")
		for _, id := range preParts {
			if !isValidPrereleaseIdent(id) {
				return parsedVersion{}, false
			}
		}
	}

	return parsedVersion{
		major:      parts[0],
		minor:      parts[1],
		patch:      parts[2],
		prerelease: preParts,
	}, true
}

func isValidNumericIdent(s string) bool {
	if s == "" || !isAllDigits(s) {
		return false
	}
	// SemVer 2.0.0 disallows leading zeroes on numeric identifiers.
	if len(s) > 1 && s[0] == '0' {
		return false
	}
	return true
}

func isValidPrereleaseIdent(s string) bool {
	if s == "" {
		return false
	}
	allDigits := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= '0' && c <= '9':
		case (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '-':
			allDigits = false
		default:
			return false
		}
	}
	if allDigits && len(s) > 1 && s[0] == '0' {
		return false
	}
	return true
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func compareNumericStrings(a, b string) int {
	if len(a) < len(b) {
		return -1
	}
	if len(a) > len(b) {
		return 1
	}
	return strings.Compare(a, b)
}

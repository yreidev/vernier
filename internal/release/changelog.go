package release

import (
	"sort"
	"strings"
)

// Group represents a categorized list of bullet entries under a release section
// (for example, "### Features" or "### 修复").
type Group struct {
	Title string   `json:"title"`
	Items []string `json:"items"`
}

// Release represents one structured version entry parsed from CHANGELOG.md.
type Release struct {
	Version    string  `json:"version"`
	Date       string  `json:"date,omitempty"`
	Summary    string  `json:"summary,omitempty"`
	Prerelease bool    `json:"prerelease"`
	Groups     []Group `json:"groups"`
}

// ParseChangelog parses a Keep-a-Changelog style markdown document into structured
// Release entries in document order.
//
// Recognized release headers have the form:
//
//	## [X.Y.Z] - YYYY-MM-DD
//	## [X.Y.Z]
//
// Non-SemVer headers such as "## [Unreleased]" are skipped cleanly.
func ParseChangelog(md string) []Release {
	normalized := strings.ReplaceAll(md, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")

	releases := make([]Release, 0)
	var (
		cur          *Release
		summaryLines []string
		curGroupIdx  = -1
		inCodeBlock  bool
		flushRelease = func() {
			if cur == nil {
				return
			}
			cur.Summary = formatSummary(summaryLines)
			if cur.Groups == nil {
				cur.Groups = make([]Group, 0)
			}
			releases = append(releases, *cur)
			cur = nil
			summaryLines = nil
			curGroupIdx = -1
		}
	)

	for _, rawLine := range lines {
		trimmed := strings.TrimSpace(rawLine)

		if strings.HasPrefix(trimmed, "```") {
			inCodeBlock = !inCodeBlock
			continue
		}
		if inCodeBlock {
			continue
		}

		// Top-level release heading: "## [...]"
		if strings.HasPrefix(trimmed, "## ") {
			flushRelease()
			ver, date, ok := parseReleaseHeader(strings.TrimSpace(trimmed[3:]))
			if ok {
				cur = &Release{
					Version:    ver,
					Date:       date,
					Prerelease: IsPrerelease(ver),
					Groups:     make([]Group, 0),
				}
			}
			continue
		}

		if cur == nil {
			continue
		}

		// Ignore markdown reference link definitions (e.g. "[0.1.0]: https://...").
		if isLinkReferenceDef(trimmed) {
			continue
		}

		// Group heading: "### Group Title"
		if strings.HasPrefix(trimmed, "### ") {
			title := strings.TrimSpace(trimmed[4:])
			cur.Groups = append(cur.Groups, Group{
				Title: title,
				Items: make([]string, 0),
			})
			curGroupIdx = len(cur.Groups) - 1
			continue
		}

		// Blank line: preserve paragraph separation in summary only.
		if trimmed == "" {
			if curGroupIdx < 0 && len(summaryLines) > 0 && summaryLines[len(summaryLines)-1] != "" {
				summaryLines = append(summaryLines, "")
			}
			continue
		}

		// Bullet item ("- ..." or "* ...").
		if item, isBullet := parseBulletLine(rawLine); isBullet {
			if curGroupIdx < 0 {
				cur.Groups = append(cur.Groups, Group{
					Title: "",
					Items: make([]string, 0),
				})
				curGroupIdx = len(cur.Groups) - 1
			}
			cur.Groups[curGroupIdx].Items = append(cur.Groups[curGroupIdx].Items, item)
			continue
		}

		// Continuation line for an active bullet or summary paragraph before groups.
		if curGroupIdx >= 0 {
			items := cur.Groups[curGroupIdx].Items
			if len(items) > 0 && (strings.HasPrefix(rawLine, "  ") || strings.HasPrefix(rawLine, "\t")) {
				items[len(items)-1] = items[len(items)-1] + " " + trimmed
				cur.Groups[curGroupIdx].Items = items
			}
			continue
		}

		// Ignore HTML comment lines inside summary.
		if strings.HasPrefix(trimmed, "<!--") && strings.HasSuffix(trimmed, "-->") {
			continue
		}
		summaryLines = append(summaryLines, trimmed)
	}

	flushRelease()
	return releases
}

// FilterByChannel filters releases according to the update channel.
// Channel "prerelease" includes all releases; "stable" (and any unrecognized
// value) excludes prerelease versions.
func FilterByChannel(rels []Release, channel string) []Release {
	ch := strings.ToLower(strings.TrimSpace(channel))
	out := make([]Release, 0, len(rels))
	for _, r := range rels {
		if ch != "prerelease" && r.Prerelease {
			continue
		}
		out = append(out, cloneRelease(r))
	}
	return out
}

// Newer returns all releases with a valid SemVer strictly greater than current,
// sorted newest-first. Returns an empty non-nil slice when current is invalid.
func Newer(rels []Release, current string) []Release {
	out := make([]Release, 0)
	if !Valid(current) {
		return out
	}
	for _, r := range rels {
		if !Valid(r.Version) {
			continue
		}
		if Compare(r.Version, current) > 0 {
			out = append(out, cloneRelease(r))
		}
	}
	sortNewestFirst(out)
	return out
}

// Between returns all releases r satisfying since < r <= current, sorted
// newest-first. When both since and current are stable releases, intermediate
// prerelease entries are skipped.
func Between(rels []Release, since, current string) []Release {
	out := make([]Release, 0)
	if !Valid(since) || !Valid(current) || Compare(since, current) >= 0 {
		return out
	}
	skipPrereleases := !IsPrerelease(since) && !IsPrerelease(current)
	for _, r := range rels {
		if !Valid(r.Version) {
			continue
		}
		if skipPrereleases && r.Prerelease {
			continue
		}
		if Compare(r.Version, since) > 0 && Compare(r.Version, current) <= 0 {
			out = append(out, cloneRelease(r))
		}
	}
	sortNewestFirst(out)
	return out
}

func sortNewestFirst(rels []Release) {
	sort.SliceStable(rels, func(i, j int) bool {
		return Compare(rels[i].Version, rels[j].Version) > 0
	})
}

func cloneRelease(r Release) Release {
	cp := r
	cp.Groups = make([]Group, len(r.Groups))
	for i, g := range r.Groups {
		items := make([]string, len(g.Items))
		copy(items, g.Items)
		cp.Groups[i] = Group{
			Title: g.Title,
			Items: items,
		}
	}
	return cp
}

func parseReleaseHeader(rest string) (version, date string, ok bool) {
	if !strings.HasPrefix(rest, "[") {
		return "", "", false
	}
	closeIdx := strings.IndexByte(rest, ']')
	if closeIdx <= 1 {
		return "", "", false
	}
	ver := strings.TrimSpace(rest[1:closeIdx])
	if !Valid(ver) {
		return "", "", false
	}

	tail := strings.TrimSpace(rest[closeIdx+1:])
	if strings.HasPrefix(tail, "-") {
		date = strings.TrimSpace(tail[1:])
	} else if strings.HasPrefix(tail, "—") {
		date = strings.TrimSpace(strings.TrimPrefix(tail, "—"))
	} else if strings.HasPrefix(tail, "(") && strings.HasSuffix(tail, ")") {
		date = strings.TrimSpace(tail[1 : len(tail)-1])
	}
	// Strip any trailing markdown link annotations or extra tags after whitespace.
	if fields := strings.Fields(date); len(fields) > 0 {
		date = fields[0]
	}
	return ver, date, true
}

func parseBulletLine(raw string) (string, bool) {
	// Only treat non-indented (or <=1 space) "- " / "* " as primary items.
	if strings.HasPrefix(raw, "  ") || strings.HasPrefix(raw, "\t") {
		return "", false
	}
	trimmed := strings.TrimLeft(raw, " ")
	switch {
	case strings.HasPrefix(trimmed, "- "):
		return strings.TrimSpace(trimmed[2:]), true
	case strings.HasPrefix(trimmed, "* "):
		return strings.TrimSpace(trimmed[2:]), true
	default:
		return "", false
	}
}

func isLinkReferenceDef(trimmed string) bool {
	if !strings.HasPrefix(trimmed, "[") {
		return false
	}
	idx := strings.Index(trimmed, "]:")
	return idx > 1
}

func formatSummary(lines []string) string {
	// Trim trailing empty markers.
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) == 0 {
		return ""
	}
	var paragraphs []string
	var cur []string
	for _, line := range lines {
		if line == "" {
			if len(cur) > 0 {
				paragraphs = append(paragraphs, strings.Join(cur, " "))
				cur = nil
			}
			continue
		}
		cur = append(cur, line)
	}
	if len(cur) > 0 {
		paragraphs = append(paragraphs, strings.Join(cur, " "))
	}
	return strings.Join(paragraphs, "\n\n")
}

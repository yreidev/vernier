package release_test

import (
	"testing"

	vernier "github.com/yreidev/vernier"
	"github.com/yreidev/vernier/internal/release"
)

func TestValidAndIsPrerelease(t *testing.T) {
	validCases := []struct {
		v          string
		prerelease bool
	}{
		{"0.0.0", false},
		{"0.1.0", false},
		{"1.2.3", false},
		{"12.34.56", false},
		{"0.2.0-alpha.1", true},
		{"0.2.0-beta.1", true},
		{"0.2.0-rc.2", true},
		{"1.0.0-0", true},
		{"1.0.0-alpha.0a", true},
		{"1.0.0-x-y-z.--", true},
	}

	for _, tc := range validCases {
		if !release.Valid(tc.v) {
			t.Errorf("Valid(%q) = false, want true", tc.v)
		}
		if got := release.IsPrerelease(tc.v); got != tc.prerelease {
			t.Errorf("IsPrerelease(%q) = %v, want %v", tc.v, got, tc.prerelease)
		}
	}

	invalidCases := []string{
		"",
		"v0.1.0",
		"V0.1.0",
		"0.1",
		"0.1.0.0",
		"01.2.3",
		"1.02.3",
		"1.2.03",
		"1.2.3-",
		"1.2.3-alpha..1",
		"1.2.3-01",
		"1.2.3+build.1",
		" 0.1.0",
		"0.1.0 ",
		"../0.1.0",
		"Unreleased",
	}

	for _, v := range invalidCases {
		if release.Valid(v) {
			t.Errorf("Valid(%q) = true, want false", v)
		}
		if release.IsPrerelease(v) {
			t.Errorf("IsPrerelease(%q) = true, want false", v)
		}
	}
}

func TestCompareStrictSemVer(t *testing.T) {
	ordered := []string{
		"0.1.0-alpha.1",
		"0.1.0-alpha.2",
		"0.1.0-alpha.10",
		"0.1.0",
		"0.1.1",
		"0.2.0-1",
		"0.2.0-2",
		"0.2.0-10",
		"0.2.0-alpha",
		"0.2.0-alpha.1",
		"0.2.0-alpha.2",
		"0.2.0-alpha.10",
		"0.2.0-beta.1",
		"0.2.0-rc.1",
		"0.2.0-rc.2",
		"0.2.0-rc.10",
		"0.2.0",
		"0.10.0",
		"1.0.0-alpha.1",
		"1.0.0",
		"2.0.0",
		"10.0.0",
	}

	for i := range ordered {
		if cmp := release.Compare(ordered[i], ordered[i]); cmp != 0 {
			t.Errorf("Compare(%q, %q) = %d, want 0", ordered[i], ordered[i], cmp)
		}
		for j := i + 1; j < len(ordered); j++ {
			if cmp := release.Compare(ordered[i], ordered[j]); cmp >= 0 {
				t.Errorf("Compare(%q, %q) = %d, want < 0", ordered[i], ordered[j], cmp)
			}
			if cmp := release.Compare(ordered[j], ordered[i]); cmp <= 0 {
				t.Errorf("Compare(%q, %q) = %d, want > 0", ordered[j], ordered[i], cmp)
			}
		}
	}
}

func TestParseChangelogFilterNewerBetween(t *testing.T) {
	md := `# Changelog

Intro line ignored.

## [Unreleased]

### Planned
- Should not appear

## [0.2.0] - 2026-12-10

Stable 0.2.0 summary line.

### Features
- Added dual-channel updates
  with continuation text
- Added watchdog supervisor

### Fixes
- Fixed edge case

## [0.2.0-rc.1] - 2026-12-08

Release candidate.

### Features
- RC feature

## [0.2.0-beta.1] - 2026-12-05

### Preview
- Beta preview item

## [0.1.0] - 2026-12-02

Initial release.

### Core
- Initial gateway

[0.2.0]: https://example.com/compare/v0.1.0...v0.2.0
`

	rels := release.ParseChangelog(md)
	if len(rels) != 4 {
		t.Fatalf("ParseChangelog len = %d, want 4", len(rels))
	}

	if rels[0].Version != "0.2.0" || rels[0].Date != "2026-12-10" || rels[0].Prerelease {
		t.Fatalf("unexpected first release: %+v", rels[0])
	}
	if rels[0].Summary != "Stable 0.2.0 summary line." {
		t.Errorf("summary = %q, want %q", rels[0].Summary, "Stable 0.2.0 summary line.")
	}
	if len(rels[0].Groups) != 2 {
		t.Fatalf("groups len = %d, want 2", len(rels[0].Groups))
	}
	if got := rels[0].Groups[0].Items[0]; got != "Added dual-channel updates with continuation text" {
		t.Errorf("continuation item = %q", got)
	}
	if !rels[1].Prerelease || rels[1].Version != "0.2.0-rc.1" {
		t.Errorf("expected prerelease 0.2.0-rc.1, got %+v", rels[1])
	}
	if !rels[2].Prerelease || rels[2].Version != "0.2.0-beta.1" {
		t.Errorf("expected prerelease 0.2.0-beta.1, got %+v", rels[2])
	}

	// Channel filtering
	stable := release.FilterByChannel(rels, "stable")
	if len(stable) != 2 || stable[0].Version != "0.2.0" || stable[1].Version != "0.1.0" {
		t.Fatalf("FilterByChannel(stable) = %+v", stable)
	}
	pre := release.FilterByChannel(rels, "prerelease")
	if len(pre) != 4 {
		t.Fatalf("FilterByChannel(prerelease) len = %d, want 4", len(pre))
	}

	// Newer (also verify sorting regardless of input order)
	shuffled := []release.Release{rels[3], rels[2], rels[0], rels[1]}
	newerAll := release.Newer(shuffled, "0.1.0")
	wantNewer := []string{"0.2.0", "0.2.0-rc.1", "0.2.0-beta.1"}
	if len(newerAll) != len(wantNewer) {
		t.Fatalf("Newer len = %d, want %d", len(newerAll), len(wantNewer))
	}
	for i, w := range wantNewer {
		if newerAll[i].Version != w {
			t.Errorf("Newer[%d] = %q, want %q", i, newerAll[i].Version, w)
		}
	}

	newerStable := release.Newer(release.FilterByChannel(shuffled, "stable"), "0.1.0")
	if len(newerStable) != 1 || newerStable[0].Version != "0.2.0" {
		t.Fatalf("Newer(stable) = %+v", newerStable)
	}

	// Between: stable -> stable skips intermediate prereleases
	betweenStable := release.Between(shuffled, "0.1.0", "0.2.0")
	if len(betweenStable) != 1 || betweenStable[0].Version != "0.2.0" {
		t.Fatalf("Between(0.1.0, 0.2.0) = %+v, want only [0.2.0]", betweenStable)
	}

	// Between: stable -> prerelease includes prereleases
	betweenToRC := release.Between(shuffled, "0.1.0", "0.2.0-rc.1")
	if len(betweenToRC) != 2 || betweenToRC[0].Version != "0.2.0-rc.1" || betweenToRC[1].Version != "0.2.0-beta.1" {
		t.Fatalf("Between(0.1.0, 0.2.0-rc.1) = %+v", betweenToRC)
	}

	// Between: prerelease -> stable includes prerelease upgrades too
	betweenFromBeta := release.Between(shuffled, "0.2.0-beta.1", "0.2.0")
	if len(betweenFromBeta) != 2 || betweenFromBeta[0].Version != "0.2.0" || betweenFromBeta[1].Version != "0.2.0-rc.1" {
		t.Fatalf("Between(0.2.0-beta.1, 0.2.0) = %+v", betweenFromBeta)
	}

	// Between with invalid/none since returns empty non-nil slice
	if got := release.Between(rels, "none", "0.2.0"); got == nil || len(got) != 0 {
		t.Errorf("Between(none, 0.2.0) = %#v, want empty non-nil", got)
	}
}

func TestEmbeddedChangelogMatchesDefaultVersion(t *testing.T) {
	if !release.Valid(release.DefaultVersion) {
		t.Fatalf("DefaultVersion %q is not valid SemVer", release.DefaultVersion)
	}
	rels := release.ParseChangelog(vernier.EmbeddedChangelog)
	if len(rels) == 0 {
		t.Fatalf("EmbeddedChangelog parsed zero releases")
	}
	top := rels[0]
	if top.Version != release.DefaultVersion {
		t.Fatalf("EmbeddedChangelog top version = %q, want DefaultVersion %q", top.Version, release.DefaultVersion)
	}
	if len(top.Groups) == 0 {
		t.Fatalf("EmbeddedChangelog top release %q has no groups", top.Version)
	}
	for _, g := range top.Groups {
		if g.Title == "" || len(g.Items) == 0 {
			t.Errorf("EmbeddedChangelog release %q has empty group: %+v", top.Version, g)
		}
	}
}

#!/usr/bin/env bash
set -euo pipefail

# Idempotently publishes, finalizes, or repairs a versioned GitHub Release v<VERSION>.
#
# Usage:
#   publish-version.sh <version> <prerelease:true|false> <rolling:true|false>
#
# Environment:
#   DIST_DIR    Directory containing release archives and checksums.txt (default: dist)
#   NOTES_FILE  Markdown release notes file (default: notes.md)
#   TARGET_SHA  Commit SHA to target when creating the tag/release (default: GITHUB_SHA or HEAD)
#   GH_TOKEN    GitHub token with contents:write permission

if [[ $# -lt 1 || -z "${1:-}" ]]; then
  echo "Usage: $0 <version> [prerelease] [rolling]" >&2
  exit 2
fi

VERSION="${1#v}"
PRERELEASE="${2:-}"
ROLLING="${3:-false}"

if [[ ! "$VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]]; then
  echo "Error: invalid SemVer version '${1}'" >&2
  exit 1
fi

# Defense-in-depth dual-channel invariant: any version containing '-' is ALWAYS a
# prerelease and NEVER touches the 'latest' badge or rolling channel.
if [[ "$VERSION" == *-* ]]; then
  PRERELEASE="true"
  ROLLING="false"
elif [[ -z "$PRERELEASE" ]]; then
  PRERELEASE="false"
fi

if [[ "$PRERELEASE" != "true" && "$PRERELEASE" != "false" ]]; then
  echo "Error: prerelease flag must be 'true' or 'false' (got '${PRERELEASE}')" >&2
  exit 1
fi

if [[ "$ROLLING" != "true" && "$ROLLING" != "false" ]]; then
  echo "Error: rolling flag must be 'true' or 'false' (got '${ROLLING}')" >&2
  exit 1
fi

# Only a stable, current-tip release claims GitHub's official 'Latest' badge.
if [[ "$PRERELEASE" == "false" && "$ROLLING" == "true" ]]; then
  IS_LATEST="true"
else
  IS_LATEST="false"
fi

DIST_DIR="${DIST_DIR:-dist}"
NOTES_FILE="${NOTES_FILE:-notes.md}"
TARGET_SHA="${TARGET_SHA:-${GITHUB_SHA:-$(git rev-parse HEAD)}}"
TAG="v${VERSION}"
TITLE="Vernier ${TAG}"

if [[ ! -d "$DIST_DIR" ]]; then
  echo "Error: artifact directory '${DIST_DIR}' does not exist" >&2
  exit 1
fi

if [[ ! -s "$NOTES_FILE" ]]; then
  echo "Error: release notes file '${NOTES_FILE}' is missing or empty" >&2
  exit 1
fi

mapfile -t ASSETS < <(find "$DIST_DIR" -maxdepth 1 -type f | LC_ALL=C sort)
if [[ ${#ASSETS[@]} -eq 0 ]]; then
  echo "Error: no release assets found in '${DIST_DIR}'" >&2
  exit 1
fi

if [[ ! -f "${DIST_DIR}/checksums.txt" ]]; then
  echo "Error: '${DIST_DIR}/checksums.txt' is required" >&2
  exit 1
fi

echo "Publishing ${TAG} (prerelease=${PRERELEASE}, latest=${IS_LATEST}, target=${TARGET_SHA}, assets=${#ASSETS[@]})"

RELEASE_JSON=""
if RELEASE_JSON="$(gh release view "$TAG" --json isDraft,isPrerelease,assets 2>/dev/null)"; then
  IS_DRAFT="$(printf '%s' "$RELEASE_JSON" | node -e 'const d = JSON.parse(require("fs").readFileSync(0,"utf8")); console.log(d.isDraft ? "true" : "false");')"

  if [[ "$IS_DRAFT" == "true" ]]; then
    echo "Found existing draft release ${TAG}; uploading assets and finalizing..."
    gh release upload "$TAG" "${ASSETS[@]}" --clobber
    gh release edit "$TAG" \
      --draft=false \
      --title "$TITLE" \
      --notes-file "$NOTES_FILE" \
      --prerelease="$PRERELEASE" \
      --latest="$IS_LATEST"
    echo "Finalized release ${TAG}."
    exit 0
  fi

  echo "Release ${TAG} is already published; checking for missing assets..."
  EXISTING_NAMES="$(printf '%s' "$RELEASE_JSON" | node -e 'const d = JSON.parse(require("fs").readFileSync(0,"utf8")); for (const a of (d.assets || [])) console.log(a.name);')"

  MISSING_ASSETS=()
  CHECKSUMS_MISSING="false"
  for asset in "${ASSETS[@]}"; do
    name="$(basename "$asset")"
    if ! grep -qxF "$name" <<<"$EXISTING_NAMES"; then
      MISSING_ASSETS+=("$asset")
      if [[ "$name" == "checksums.txt" ]]; then
        CHECKSUMS_MISSING="true"
      fi
    fi
  done

  if [[ ${#MISSING_ASSETS[@]} -eq 0 ]]; then
    echo "Release ${TAG} already contains all ${#ASSETS[@]} expected assets; nothing to repair."
    exit 0
  fi

  echo "Repairing ${#MISSING_ASSETS[@]} missing asset(s) on release ${TAG}..."
  gh release upload "$TAG" "${MISSING_ASSETS[@]}"

  # Refresh checksums.txt if binary assets were repaired and checksums.txt already existed.
  if [[ "$CHECKSUMS_MISSING" == "false" ]]; then
    gh release upload "$TAG" "${DIST_DIR}/checksums.txt" --clobber
  fi

  echo "Repaired release ${TAG}."
  exit 0
fi

# Release does not exist yet: create as draft with all assets first, then publish atomically.
echo "Creating draft release ${TAG}..."
gh release create "$TAG" "${ASSETS[@]}" \
  --draft \
  --target "$TARGET_SHA" \
  --title "$TITLE" \
  --notes-file "$NOTES_FILE" \
  --prerelease="$PRERELEASE"

echo "Publishing draft release ${TAG}..."
gh release edit "$TAG" \
  --draft=false \
  --title "$TITLE" \
  --notes-file "$NOTES_FILE" \
  --prerelease="$PRERELEASE" \
  --latest="$IS_LATEST"

echo "Published release ${TAG}."

#!/usr/bin/env bash
set -euo pipefail

# Evaluates Vernier dual-channel release policy from SemVer version, GitHub Actions
# event context, and git refs/tags.
#
# Usage:
#   release-policy.sh <version>
#
# Outputs (printed to stdout and appended to $GITHUB_OUTPUT when set):
#   version=<X.Y.Z[-pre]>
#   tag=v<X.Y.Z[-pre]>
#   prerelease=true|false
#   versioned=true|false
#   rolling=true|false
#   reason=<short-diagnostic>

usage() {
  echo "Usage: $0 <semver-version>" >&2
  exit 2
}

if [[ $# -ne 1 || -z "${1:-}" ]]; then
  usage
fi

VERSION="${1#v}"
if [[ ! "$VERSION" =~ ^([0-9]+)\.([0-9]+)\.([0-9]+)(-[0-9A-Za-z.-]+)?$ ]]; then
  echo "Error: invalid SemVer version '${1}' (expected X.Y.Z or X.Y.Z-prerelease)" >&2
  exit 1
fi

BASE_VERSION="${BASH_REMATCH[1]}.${BASH_REMATCH[2]}.${BASH_REMATCH[3]}"
PRERELEASE_SUFFIX="${BASH_REMATCH[4]:-}"
TAG="v${VERSION}"

if [[ -n "$PRERELEASE_SUFFIX" ]]; then
  PRERELEASE="true"
else
  PRERELEASE="false"
fi

emit_outputs() {
  local versioned="$1"
  local rolling="$2"
  local reason="$3"

  cat <<EOF
version=${VERSION}
tag=${TAG}
prerelease=${PRERELEASE}
versioned=${versioned}
rolling=${rolling}
reason=${reason}
EOF

  if [[ -n "${GITHUB_OUTPUT:-}" ]]; then
    cat <<EOF >>"${GITHUB_OUTPUT}"
version=${VERSION}
tag=${TAG}
prerelease=${PRERELEASE}
versioned=${versioned}
rolling=${rolling}
reason=${reason}
EOF
  fi
}

semver_gt_stable() {
  # Returns 0 if stable version $1 is strictly greater than stable version $2.
  local a_maj a_min a_pat b_maj b_min b_pat
  IFS=. read -r a_maj a_min a_pat <<<"$1"
  IFS=. read -r b_maj b_min b_pat <<<"$2"
  if ((10#$a_maj != 10#$b_maj)); then
    ((10#$a_maj > 10#$b_maj))
    return
  fi
  if ((10#$a_min != 10#$b_min)); then
    ((10#$a_min > 10#$b_min))
    return
  fi
  ((10#$a_pat > 10#$b_pat))
}

EVENT_NAME="${GITHUB_EVENT_NAME:-}"
REF_NAME="${GITHUB_REF:-}"
MAIN_BRANCH="${RELEASE_MAIN_BRANCH:-main}"
MAIN_REF="refs/heads/${MAIN_BRANCH}"
REMOTE="${GIT_REMOTE:-origin}"

# Only pushes to the primary release branch may publish versioned or rolling artifacts.
if [[ "$EVENT_NAME" != "push" ]]; then
  emit_outputs "false" "false" "non-push-event:${EVENT_NAME:-unset}"
  exit 0
fi

if [[ "$REF_NAME" != "$MAIN_REF" ]]; then
  emit_outputs "false" "false" "non-main-ref:${REF_NAME:-unset}"
  exit 0
fi

HEAD_SHA="$(git rev-parse HEAD)"
REMOTE_MAIN_SHA=""
TAG_RAW_SHA=""
TAG_PEELED_SHA=""
HIGHER_STABLE_TAG=""

if git remote get-url "$REMOTE" >/dev/null 2>&1; then
  LS_REMOTE_OUT="$(git ls-remote "$REMOTE" "$MAIN_REF" "refs/tags/*")"
  while IFS=$'\t' read -r sha ref; do
    [[ -z "${sha:-}" || -z "${ref:-}" ]] && continue
    if [[ "$ref" == "$MAIN_REF" ]]; then
      REMOTE_MAIN_SHA="$sha"
    elif [[ "$ref" == "refs/tags/${TAG}^{}" ]]; then
      TAG_PEELED_SHA="$sha"
    elif [[ "$ref" == "refs/tags/${TAG}" ]]; then
      TAG_RAW_SHA="$sha"
    fi

    if [[ "$ref" =~ ^refs/tags/v([0-9]+\.[0-9]+\.[0-9]+)$ ]]; then
      candidate="${BASH_REMATCH[1]}"
      if semver_gt_stable "$candidate" "$BASE_VERSION"; then
        HIGHER_STABLE_TAG="v${candidate}"
      fi
    fi
  done <<<"$LS_REMOTE_OUT"
else
  REMOTE_MAIN_SHA="$(git rev-parse --verify "${MAIN_REF}^{commit}" 2>/dev/null || true)"
  TAG_PEELED_SHA="$(git rev-parse --verify "refs/tags/${TAG}^{commit}" 2>/dev/null || true)"
  while IFS= read -r local_tag; do
    [[ -z "${local_tag:-}" ]] && continue
    if [[ "$local_tag" =~ ^v([0-9]+\.[0-9]+\.[0-9]+)$ ]]; then
      candidate="${BASH_REMATCH[1]}"
      if semver_gt_stable "$candidate" "$BASE_VERSION"; then
        HIGHER_STABLE_TAG="v${candidate}"
      fi
    fi
  done < <(git tag -l 'v*')
fi

TAG_SHA="${TAG_PEELED_SHA:-$TAG_RAW_SHA}"

# Determine versioned release eligibility:
# - True when v<VERSION> does not exist yet (new release)
# - True when v<VERSION> already points to HEAD (idempotent re-run / asset repair)
# - False when v<VERSION> points to a different commit (unchanged version push)
if [[ -z "$TAG_SHA" ]]; then
  VERSIONED="true"
  VERSION_REASON="new-tag"
elif [[ "$TAG_SHA" == "$HEAD_SHA" ]]; then
  VERSIONED="true"
  VERSION_REASON="tag-matches-head"
else
  VERSIONED="false"
  VERSION_REASON="tag-already-exists-elsewhere"
fi

# Determine rolling 'latest' eligibility:
# - Never for prereleases (strict dual-channel isolation)
# - Never when HEAD is behind the remote tip of main (prevents re-run regression)
# - Never when a higher stable SemVer tag already exists
if [[ "$PRERELEASE" == "true" ]]; then
  ROLLING="false"
  ROLLING_REASON="prerelease-isolated"
elif [[ -n "$REMOTE_MAIN_SHA" && "$HEAD_SHA" != "$REMOTE_MAIN_SHA" ]]; then
  ROLLING="false"
  ROLLING_REASON="older-commit-than-main-tip"
elif [[ -n "$HIGHER_STABLE_TAG" ]]; then
  ROLLING="false"
  ROLLING_REASON="higher-stable-tag:${HIGHER_STABLE_TAG}"
else
  ROLLING="true"
  ROLLING_REASON="main-tip-stable"
fi

emit_outputs "$VERSIONED" "$ROLLING" "${VERSION_REASON};${ROLLING_REASON}"

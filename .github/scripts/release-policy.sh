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

semver_gt() {
  # Full SemVer 2.0.0 comparison: returns 0 if $1 > $2, 1 otherwise.
  local a="$1" b="$2"
  [[ "$a" == "$b" ]] && return 1

  local a_base="${a%%-*}" b_base="${b%%-*}"
  local a_pre="" b_pre=""
  [[ "$a" == *-* ]] && a_pre="${a#*-}"
  [[ "$b" == *-* ]] && b_pre="${b#*-}"

  if [[ "$a_base" != "$b_base" ]]; then
    semver_gt_stable "$a_base" "$b_base"
    return
  fi

  # Same X.Y.Z core: normal release > pre-release.
  if [[ -z "$a_pre" && -n "$b_pre" ]]; then
    return 0
  fi
  if [[ -n "$a_pre" && -z "$b_pre" ]]; then
    return 1
  fi

  local -a pa pb
  IFS=. read -r -a pa <<<"$a_pre"
  IFS=. read -r -a pb <<<"$b_pre"
  local len="${#pa[@]}"
  (( ${#pb[@]} < len )) && len="${#pb[@]}"

  local i ia ib na nb
  for ((i = 0; i < len; i++)); do
    ia="${pa[$i]}"
    ib="${pb[$i]}"
    [[ "$ia" == "$ib" ]] && continue
    na=0; [[ "$ia" =~ ^[0-9]+$ ]] && na=1
    nb=0; [[ "$ib" =~ ^[0-9]+$ ]] && nb=1
    if (( na == 1 && nb == 1 )); then
      if (( ${#ia} != ${#ib} )); then
        (( ${#ia} > ${#ib} ))
        return
      fi
      [[ "$ia" > "$ib" ]]
      return
    elif (( na == 1 && nb == 0 )); then
      # Numeric identifiers always have lower precedence than non-numeric.
      return 1
    elif (( na == 0 && nb == 1 )); then
      return 0
    else
      [[ "$ia" > "$ib" ]]
      return
    fi
  done

  (( ${#pa[@]} > ${#pb[@]} ))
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
HIGHER_ANY_TAG=""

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
    if [[ "$ref" =~ ^refs/tags/v([0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?)$ ]]; then
      any_cand="${BASH_REMATCH[1]}"
      if semver_gt "$any_cand" "$VERSION"; then
        if [[ -z "$HIGHER_ANY_TAG" ]] || semver_gt "$any_cand" "${HIGHER_ANY_TAG#v}"; then
          HIGHER_ANY_TAG="v${any_cand}"
        fi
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
    if [[ "$local_tag" =~ ^v([0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?)$ ]]; then
      any_cand="${BASH_REMATCH[1]}"
      if semver_gt "$any_cand" "$VERSION"; then
        if [[ -z "$HIGHER_ANY_TAG" ]] || semver_gt "$any_cand" "${HIGHER_ANY_TAG#v}"; then
          HIGHER_ANY_TAG="v${any_cand}"
        fi
      fi
    fi
  done < <(git tag -l 'v*')
fi

TAG_SHA="${TAG_PEELED_SHA:-$TAG_RAW_SHA}"

# Guard against publishing a brand-new pre-release whose SemVer is lower than an
# already-published release (for example pushing 0.1.0-beta.2 after stable v0.1.0,
# or pushing 0.2.0-beta.1 after v0.2.0-rc.1), which no client could ever upgrade to.
if [[ -z "$TAG_SHA" && "$PRERELEASE" == "true" && -n "$HIGHER_ANY_TAG" ]]; then
  echo "Error: refusing to publish regressive pre-release '${TAG}' because higher release '${HIGHER_ANY_TAG}' already exists (in SemVer, ${VERSION} < ${HIGHER_ANY_TAG#v}). Bump the base version (e.g. next patch/minor -beta.1)." >&2
  exit 1
fi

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

#!/usr/bin/env bash
set -euo pipefail

# Vernier Linux installer, upgrader, and rollback helper.
#
# Examples:
#   sudo ./scripts/install-linux.sh
#   sudo ./scripts/install-linux.sh --version v0.2.0
#   sudo ./scripts/install-linux.sh --mirror https://ghfast.top/
#   sudo ./scripts/install-linux.sh --rollback
#   sudo ./scripts/install-linux.sh --rollback --rollback-target base --restore-db

REPO="${VERNIER_REPO:-yreidev/vernier}"
VERSION="latest"
MIRROR="${UPDATE_MIRROR_PREFIX:-}"
BIN_DIR="/usr/local/bin"
DATA_DIR="/var/lib/vernier"
ENV_FILE="/etc/vernier/vernier.env"
SERVICE_NAME="vernier"
SERVICE_USER="vernier"
SETUP_SYSTEMD="true"
SKIP_SELF_TEST="false"
DO_ROLLBACK="false"
ROLLBACK_TARGET=""
ROLLBACK_BASE_BINARY="false"
RESTORE_DB="false"
INSTALL_TMP_DIR=""

cleanup_tmp() {
  if [[ -n "${INSTALL_TMP_DIR:-}" && -d "${INSTALL_TMP_DIR}" ]]; then
    rm -rf "${INSTALL_TMP_DIR}"
  fi
}
trap cleanup_tmp EXIT

usage() {
  cat <<'EOF'
Vernier Linux Installer & Rollback Helper

Usage:
  install-linux.sh [options]
  install-linux.sh --rollback [options]

Options:
  --repo <owner/repo>       GitHub repository slug (default: yreidev/vernier)
  --version <latest|vX.Y.Z> Release tag to install (default: latest)
  --mirror <url-prefix>     Optional download mirror prefix (e.g. https://ghfast.top/)
  --bin-dir <path>          Binary install directory (default: /usr/local/bin)
  --data-dir <path>         Data directory (default: /var/lib/vernier)
  --env-file <path>         EnvironmentFile path (default: /etc/vernier/vernier.env)
  --no-systemd              Install binary only; skip systemd unit setup
  --skip-self-test          Skip running 'vernier --self-test' before activation
  --rollback                Roll back active online slot or restore previous base binary
  --rollback-target <tgt>   Explicit slot rollback target (previous | base | <version>)
  --base-binary             Force restoring /usr/local/bin/vernier.prev during --rollback
  --restore-db              Restore pre-upgrade SQLite snapshot during slot rollback
  -h, --help                Show this help message
EOF
}

log() {
  printf '[vernier-install] %s\n' "$*"
}

die() {
  printf '[vernier-install] ERROR: %s\n' "$*" >&2
  exit 1
}

need_cmd() {
  command -v "$1" >/dev/null 2>&1 || die "Required command '$1' is not installed."
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --repo)
      [[ $# -ge 2 ]] || die "--repo requires a value"
      REPO="$2"
      shift 2
      ;;
    --version)
      [[ $# -ge 2 ]] || die "--version requires a value"
      VERSION="$2"
      shift 2
      ;;
    --mirror)
      [[ $# -ge 2 ]] || die "--mirror requires a value"
      MIRROR="$2"
      shift 2
      ;;
    --bin-dir)
      [[ $# -ge 2 ]] || die "--bin-dir requires a value"
      BIN_DIR="$2"
      shift 2
      ;;
    --data-dir)
      [[ $# -ge 2 ]] || die "--data-dir requires a value"
      DATA_DIR="$2"
      shift 2
      ;;
    --env-file)
      [[ $# -ge 2 ]] || die "--env-file requires a value"
      ENV_FILE="$2"
      shift 2
      ;;
    --no-systemd)
      SETUP_SYSTEMD="false"
      shift
      ;;
    --skip-self-test)
      SKIP_SELF_TEST="true"
      shift
      ;;
    --rollback)
      DO_ROLLBACK="true"
      shift
      ;;
    --rollback-target)
      [[ $# -ge 2 ]] || die "--rollback-target requires a value"
      ROLLBACK_TARGET="$2"
      shift 2
      ;;
    --base-binary)
      ROLLBACK_BASE_BINARY="true"
      shift
      ;;
    --restore-db)
      RESTORE_DB="true"
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      die "Unknown option: $1 (use --help for usage)"
      ;;
  esac
done

detect_platform() {
  local os arch
  os="$(uname -s)"
  [[ "$os" == "Linux" ]] || die "This installer only supports Linux (detected: ${os})."

  arch="$(uname -m)"
  case "$arch" in
    x86_64|amd64)
      echo "amd64"
      ;;
    aarch64|arm64)
      echo "arm64"
      ;;
    *)
      die "Unsupported Linux architecture: ${arch} (supported: amd64, arm64)."
      ;;
  esac
}

download_file() {
  local url="$1"
  local dest="$2"
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL --retry 3 --retry-delay 2 -o "$dest" "$url"
  elif command -v wget >/dev/null 2>&1; then
    wget -qO "$dest" "$url"
  else
    die "Neither curl nor wget is available for downloading files."
  fi
}

verify_sha256() {
  local checksums_file="$1"
  local archive_name="$2"
  local archive_path="$3"

  local expected actual
  expected="$(awk -v target="$archive_name" '$2 == target || $2 == "*" target { print $1; exit }' "$checksums_file")"
  [[ -n "$expected" ]] || die "Checksum entry for '${archive_name}' not found in checksums.txt."

  if command -v sha256sum >/dev/null 2>&1; then
    actual="$(sha256sum "$archive_path" | awk '{print $1}')"
  elif command -v shasum >/dev/null 2>&1; then
    actual="$(shasum -a 256 "$archive_path" | awk '{print $1}')"
  else
    die "Neither sha256sum nor shasum is available to verify SHA-256."
  fi

  if [[ "${actual,,}" != "${expected,,}" ]]; then
    die "SHA-256 mismatch for ${archive_name}: expected ${expected}, got ${actual}."
  fi
  log "SHA-256 verified: ${archive_name} (${actual})"
}

require_root_if_needed() {
  if [[ "$SETUP_SYSTEMD" == "true" && "${EUID:-$(id -u)}" -ne 0 ]]; then
    die "Root privileges are required for systemd installation (re-run with sudo, or pass --no-systemd)."
  fi
}

read_active_slot_version() {
  local manifest_file="${DATA_DIR}/updates/manifest.json"
  if [[ ! -f "$manifest_file" ]]; then
    return 0
  fi
  sed -n 's/.*"activeVersion"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$manifest_file" | head -n 1
}

perform_rollback() {
  require_root_if_needed

  local bin_path="${BIN_DIR}/vernier"
  local prev_path="${BIN_DIR}/vernier.prev"
  local active_slot=""
  active_slot="$(read_active_slot_version)"

  if [[ "$ROLLBACK_BASE_BINARY" != "true" && ( -n "$ROLLBACK_TARGET" || -n "$active_slot" ) ]]; then
    [[ -x "$bin_path" ]] || die "Vernier binary not found at ${bin_path}."
    local args=("--rollback")
    if [[ -n "$ROLLBACK_TARGET" ]]; then
      args+=("--rollback-target=${ROLLBACK_TARGET}")
    fi
    if [[ "$RESTORE_DB" == "true" ]]; then
      args+=("--restore-db")
    fi

    log "Invoking built-in slot rollback (${args[*]}) on DATA_DIR=${DATA_DIR}..."
    if id "$SERVICE_USER" >/dev/null 2>&1 && [[ "${EUID:-$(id -u)}" -eq 0 ]]; then
      su -s /bin/sh "$SERVICE_USER" -c "DATA_DIR=$(printf '%q' "$DATA_DIR") $(printf '%q' "$bin_path") $(printf '%q ' "${args[@]}")"
    else
      DATA_DIR="$DATA_DIR" "$bin_path" "${args[@]}"
    fi

    if [[ "$SETUP_SYSTEMD" == "true" ]] && command -v systemctl >/dev/null 2>&1; then
      if ! systemctl is-active --quiet "${SERVICE_NAME}"; then
        log "Service ${SERVICE_NAME} is not active; starting it..."
        systemctl start "${SERVICE_NAME}"
      fi
      systemctl status --no-pager --lines=10 "${SERVICE_NAME}" || true
    fi
    log "Slot rollback completed."
    exit 0
  fi

  if [[ -x "$prev_path" ]]; then
    log "Restoring previous base binary ${prev_path} -> ${bin_path}..."
    if [[ -x "$bin_path" ]]; then
      cp -p "$bin_path" "${bin_path}.rollback-bak"
    fi
    install -m 0755 "$prev_path" "${bin_path}.tmp"
    mv -f "${bin_path}.tmp" "$bin_path"

    if [[ "$SETUP_SYSTEMD" == "true" ]] && command -v systemctl >/dev/null 2>&1; then
      systemctl restart "${SERVICE_NAME}"
      systemctl status --no-pager --lines=10 "${SERVICE_NAME}" || true
    fi
    log "Base binary restored successfully."
    exit 0
  fi

  die "No active online update slot in ${DATA_DIR}/updates/manifest.json and no base backup at ${prev_path}. You can also boot with VERNIER_SAFE_MODE=1 or install an explicit version with --version vX.Y.Z."
}

ensure_service_user_and_dirs() {
  if ! id "$SERVICE_USER" >/dev/null 2>&1; then
    local nologin_shell="/usr/sbin/nologin"
    [[ -x "$nologin_shell" ]] || nologin_shell="/sbin/nologin"
    [[ -x "$nologin_shell" ]] || nologin_shell="/bin/false"
    log "Creating system user '${SERVICE_USER}'..."
    useradd --system --home-dir "$DATA_DIR" --shell "$nologin_shell" --user-group "$SERVICE_USER"
  fi

  mkdir -p "$DATA_DIR"
  chown -R "${SERVICE_USER}:${SERVICE_USER}" "$DATA_DIR"
  chmod 0750 "$DATA_DIR"

  local env_dir
  env_dir="$(dirname "$ENV_FILE")"
  mkdir -p "$env_dir"
  if [[ ! -f "$ENV_FILE" ]]; then
    log "Creating default environment file at ${ENV_FILE}..."
    cat <<EOF > "$ENV_FILE"
# Vernier runtime configuration
ADDR=:8080
DATA_DIR=${DATA_DIR}

# Strongly recommended in production:
# ADMIN_PASSWORD=change-me-to-a-strong-password
# ENCRYPTION_KEY=

# Optional PostgreSQL / Redis cluster:
# DATABASE_URL=postgres://user:pass@127.0.0.1:5432/vernier?sslmode=disable
# REDIS_URL=redis://127.0.0.1:6379/0
# REDIS_FAILOPEN_MS=300

# Dual-channel release updates (stable | prerelease; leave UPDATE_CHANNEL commented to auto-follow binary channel):
UPDATE_CHECK_ENABLED=true
# UPDATE_CHANNEL=stable
UPDATE_REPO=${REPO}
# UPDATE_MIRROR_PREFIX=https://ghfast.top/

# Emergency escape hatch: uncomment to skip all online update slots and boot base binary
# VERNIER_SAFE_MODE=1
EOF
    chown "root:${SERVICE_USER}" "$ENV_FILE"
    chmod 0640 "$ENV_FILE"
  else
    log "Keeping existing environment file at ${ENV_FILE}."
  fi
}

install_systemd_unit() {
  need_cmd systemctl
  local unit_path="/etc/systemd/system/${SERVICE_NAME}.service"
  log "Installing systemd unit at ${unit_path}..."

  cat <<EOF > "$unit_path"
[Unit]
Description=Vernier LLM API Gateway
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=${SERVICE_USER}
Group=${SERVICE_USER}
WorkingDirectory=${DATA_DIR}
Environment=ADDR=:8080
Environment=DATA_DIR=${DATA_DIR}
EnvironmentFile=-${ENV_FILE}
ExecStart=${BIN_DIR}/vernier
Restart=on-failure
RestartSec=3
TimeoutStopSec=30
LimitNOFILE=65535

NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
ReadWritePaths=${DATA_DIR}

[Install]
WantedBy=multi-user.target
EOF

  chmod 0644 "$unit_path"
  systemctl daemon-reload
  systemctl enable "${SERVICE_NAME}"
  systemctl restart "${SERVICE_NAME}"
  log "Service '${SERVICE_NAME}' enabled and started."
  systemctl status --no-pager --lines=10 "${SERVICE_NAME}" || true
}

main() {
  if [[ "$DO_ROLLBACK" == "true" ]]; then
    perform_rollback
  fi

  [[ -n "$REPO" ]] || die "Repository slug is required. Pass --repo <owner/repo> or set VERNIER_REPO."
  if [[ ! "$REPO" =~ ^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$ ]]; then
    die "Invalid --repo format '${REPO}' (expected owner/repo)."
  fi

  require_root_if_needed
  need_cmd tar

  local arch
  arch="$(detect_platform)"

  INSTALL_TMP_DIR="$(mktemp -d "${TMPDIR:-/tmp}/vernier-install.XXXXXX")"

  local base_url archive_name
  if [[ "$VERSION" == "latest" ]]; then
    base_url="${MIRROR}https://github.com/${REPO}/releases/download/latest"
    archive_name="vernier-linux-${arch}.tar.gz"
    log "Downloading checksums from ${base_url}/checksums.txt..."
    if ! download_file "${base_url}/checksums.txt" "${INSTALL_TMP_DIR}/checksums.txt" 2>/dev/null; then
      log "Rolling 'latest' release not found yet; querying GitHub Releases API for newest pre-release..."
      local api_json fallback_tag fallback_ver
      if command -v curl >/dev/null 2>&1; then
        api_json="$(curl -fsSL "https://api.github.com/repos/${REPO}/releases?per_page=10")"
      else
        api_json="$(wget -qO- "https://api.github.com/repos/${REPO}/releases?per_page=10")"
      fi
      fallback_tag="$(printf '%s' "$api_json" | sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\(v[0-9][^"]*\)".*/\1/p' | head -n 1)"
      [[ -n "$fallback_tag" ]] || die "No published releases found on https://github.com/${REPO}/releases."
      fallback_ver="${fallback_tag#v}"
      log "Falling back to latest available release ${fallback_tag}..."
      base_url="${MIRROR}https://github.com/${REPO}/releases/download/${fallback_tag}"
      archive_name="vernier-v${fallback_ver}-linux-${arch}.tar.gz"
      download_file "${base_url}/checksums.txt" "${INSTALL_TMP_DIR}/checksums.txt"
    fi
  else
    local clean_ver="${VERSION#v}"
    local tag="v${clean_ver}"
    base_url="${MIRROR}https://github.com/${REPO}/releases/download/${tag}"
    archive_name="vernier-v${clean_ver}-linux-${arch}.tar.gz"
    log "Downloading checksums from ${base_url}/checksums.txt..."
    download_file "${base_url}/checksums.txt" "${INSTALL_TMP_DIR}/checksums.txt"
  fi

  log "Downloading ${archive_name}..."
  download_file "${base_url}/${archive_name}" "${INSTALL_TMP_DIR}/${archive_name}"

  verify_sha256 "${INSTALL_TMP_DIR}/checksums.txt" "${archive_name}" "${INSTALL_TMP_DIR}/${archive_name}"

  mkdir -p "${INSTALL_TMP_DIR}/extract"
  tar -xzf "${INSTALL_TMP_DIR}/${archive_name}" -C "${INSTALL_TMP_DIR}/extract"

  local extracted_bin=""
  if [[ -f "${INSTALL_TMP_DIR}/extract/vernier" ]]; then
    extracted_bin="${INSTALL_TMP_DIR}/extract/vernier"
  else
    extracted_bin="$(find "${INSTALL_TMP_DIR}/extract" -maxdepth 2 -type f -name vernier | head -n 1 || true)"
  fi
  [[ -n "$extracted_bin" ]] || die "Extracted archive did not contain a 'vernier' binary."
  chmod 0755 "$extracted_bin"

  if [[ "$SKIP_SELF_TEST" != "true" ]]; then
    log "Running pre-activation self-test..."
    if ! "$extracted_bin" --self-test; then
      die "Downloaded binary failed '--self-test'; aborting installation."
    fi
  fi

  mkdir -p "$BIN_DIR"
  local target_bin="${BIN_DIR}/vernier"
  if [[ -f "$target_bin" ]]; then
    log "Backing up previous binary to ${target_bin}.prev..."
    cp -p "$target_bin" "${target_bin}.prev"
  fi

  install -m 0755 "$extracted_bin" "${target_bin}.new"
  mv -f "${target_bin}.new" "$target_bin"
  log "Installed Vernier binary to ${target_bin}."

  if [[ "$SETUP_SYSTEMD" == "true" ]]; then
    ensure_service_user_and_dirs
    install_systemd_unit
  else
    log "Skipped systemd setup (--no-systemd)."
  fi

  log "Done! Check health with: curl -fsS http://127.0.0.1:8080/healthz"
}

main "$@"

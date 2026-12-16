#!/usr/bin/env bash
set -euo pipefail

# Hydra Hub one-command server installer.
# Downloads a verified prebuilt Hub release binary (with embedded Web UI),
# initializes the Owner account & Vault key derivation, optionally installs
# and configures Caddy for automatic HTTPS/WSS, and registers a persistent
# OS service (Linux systemd or macOS launchd) ready for 1-click OTA updates.

REPO="${REPO:-66Ronghua99/Hydra}"
CHANNEL="${CHANNEL:-auto}"
VERSION_TAG="${VERSION_TAG:-}"
DOMAIN="${DOMAIN:-}"
ADDR="${ADDR:-127.0.0.1:8080}"
PUBLIC_URL="${PUBLIC_URL:-}"
SECURE_COOKIES="${SECURE_COOKIES:-}"
INSTALL_DIR="${INSTALL_DIR:-}"
DB_PATH="${DB_PATH:-}"
SERVICE_NAME="${SERVICE_NAME:-hydra-hub}"
SERVICE_LABEL="${SERVICE_LABEL:-com.hydra.hub}"
CADDYFILE="${CADDYFILE:-/etc/caddy/Caddyfile}"
INSTALL_CADDY=1
SYSTEM_MODE=""
DO_START=1
REINIT=0

usage() {
  cat <<EOF
Usage: $(basename "$0") [options]

One-command installer for Hydra Pure Relay Hub (Linux / macOS).

Examples:
  # Interactive production install with automatic HTTPS via Caddy:
  curl -fsSL https://raw.githubusercontent.com/${REPO}/main/scripts/install-hub.sh | bash -s -- --domain hub.example.com

  # Install from the dev channel without Caddy (e.g. behind your own proxy or SSH tunnel):
  curl -fsSL https://raw.githubusercontent.com/${REPO}/dev/scripts/install-hub.sh | bash -s -- --channel dev --no-caddy

Options:
  --domain <host>           Public domain for automatic HTTPS/WSS via Caddy (e.g. hub.example.com)
  --channel <auto|release|dev>
                            Release channel: 'auto' uses latest stable release or falls back to dev-latest (default: ${CHANNEL})
  --version <tag>           Install a specific GitHub Release tag (e.g. v0.1.0 or dev-latest)
  --repo <owner/repo>       GitHub repository slug (default: ${REPO})
  --install-dir <dir>       Installation directory (default: /opt/hydra for system, ~/.hydra/hub-install for user)
  --db <path>               SQLite database path (default: <install-dir>/data/hub.db)
  --addr <host:port>        Hub listen address (default: ${ADDR})
  --public-url <url>        External Hub URL (default: https://<domain> or http://${ADDR})
  --secure-cookies <bool>   Set Secure cookie flag: true|false (default: true for https://, false for http://)
  --no-caddy                Skip Caddy installation and reverse-proxy setup
  --system                  Linux: install system-wide systemd service (/etc/systemd/system/${SERVICE_NAME}.service)
  --user                    Linux: install user systemd service (~/.config/systemd/user/${SERVICE_NAME}.service)
  --service <name>          Linux systemd service name (default: ${SERVICE_NAME})
  --label <label>           macOS launchd label (default: ${SERVICE_LABEL})
  --reinit                  Back up existing hub.db and re-run interactive initialization
  --no-start                Write service config without starting the service immediately
  -h, --help                Show this help message
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --domain)
      [[ $# -ge 2 && -n "$2" ]] || { echo "Error: missing value for --domain" >&2; exit 1; }
      DOMAIN="$2"
      shift 2
      ;;
    --channel)
      [[ $# -ge 2 && -n "$2" ]] || { echo "Error: missing value for --channel" >&2; exit 1; }
      CHANNEL="$2"
      shift 2
      ;;
    --version)
      [[ $# -ge 2 && -n "$2" ]] || { echo "Error: missing value for --version" >&2; exit 1; }
      VERSION_TAG="$2"
      shift 2
      ;;
    --repo)
      [[ $# -ge 2 && -n "$2" ]] || { echo "Error: missing value for --repo" >&2; exit 1; }
      REPO="$2"
      shift 2
      ;;
    --install-dir)
      [[ $# -ge 2 && -n "$2" ]] || { echo "Error: missing value for --install-dir" >&2; exit 1; }
      INSTALL_DIR="$2"
      shift 2
      ;;
    --db)
      [[ $# -ge 2 && -n "$2" ]] || { echo "Error: missing value for --db" >&2; exit 1; }
      DB_PATH="$2"
      shift 2
      ;;
    --addr)
      [[ $# -ge 2 && -n "$2" ]] || { echo "Error: missing value for --addr" >&2; exit 1; }
      ADDR="$2"
      shift 2
      ;;
    --public-url)
      [[ $# -ge 2 && -n "$2" ]] || { echo "Error: missing value for --public-url" >&2; exit 1; }
      PUBLIC_URL="$2"
      shift 2
      ;;
    --secure-cookies)
      [[ $# -ge 2 && -n "$2" ]] || { echo "Error: missing value for --secure-cookies" >&2; exit 1; }
      SECURE_COOKIES="$2"
      shift 2
      ;;
    --no-caddy)
      INSTALL_CADDY=0
      shift
      ;;
    --system)
      SYSTEM_MODE="1"
      shift
      ;;
    --user)
      SYSTEM_MODE="0"
      shift
      ;;
    --service)
      [[ $# -ge 2 && -n "$2" ]] || { echo "Error: missing value for --service" >&2; exit 1; }
      SERVICE_NAME="$2"
      shift 2
      ;;
    --label)
      [[ $# -ge 2 && -n "$2" ]] || { echo "Error: missing value for --label" >&2; exit 1; }
      SERVICE_LABEL="$2"
      shift 2
      ;;
    --reinit)
      REINIT=1
      shift
      ;;
    --no-start)
      DO_START=0
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "Error: unknown argument '$1'" >&2
      usage >&2
      exit 1
      ;;
  esac
done

# ---------------------------------------------------------------------------
# Input validation
# ---------------------------------------------------------------------------

reject_control_chars() {
  local name="$1"
  local val="$2"
  if [[ "${val}" =~ [[:cntrl:]] ]]; then
    echo "Error: ${name} must not contain control characters" >&2
    exit 1
  fi
}

reject_control_chars "--install-dir" "${INSTALL_DIR}"
reject_control_chars "--db" "${DB_PATH}"
reject_control_chars "--public-url" "${PUBLIC_URL}"

if [[ ! "${REPO}" =~ ^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$ ]]; then
  echo "Error: invalid --repo '${REPO}' (expected owner/repo)" >&2
  exit 1
fi
if [[ "${CHANNEL}" != "auto" && "${CHANNEL}" != "release" && "${CHANNEL}" != "dev" ]]; then
  echo "Error: --channel must be 'auto', 'release', or 'dev' (got '${CHANNEL}')" >&2
  exit 1
fi
if [[ -n "${VERSION_TAG}" && ! "${VERSION_TAG}" =~ ^[A-Za-z0-9._+-]+$ ]]; then
  echo "Error: invalid --version '${VERSION_TAG}'" >&2
  exit 1
fi
if [[ -n "${DOMAIN}" && ! "${DOMAIN}" =~ ^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$ ]]; then
  echo "Error: invalid --domain '${DOMAIN}'" >&2
  exit 1
fi
if [[ -z "${ADDR}" || "${ADDR}" =~ [[:space:]] || ! "${ADDR}" =~ ^(\[[0-9A-Fa-f:]+\]|[A-Za-z0-9._-]*):[0-9]+$ ]]; then
  echo "Error: invalid --addr '${ADDR}' (expected host:port or [ipv6]:port, e.g. 127.0.0.1:8080)" >&2
  exit 1
fi
if [[ ! "${SERVICE_NAME}" =~ ^[A-Za-z0-9@._-]+$ ]]; then
  echo "Error: invalid --service '${SERVICE_NAME}'" >&2
  exit 1
fi
if [[ ! "${SERVICE_LABEL}" =~ ^[A-Za-z0-9._-]+$ ]]; then
  echo "Error: invalid --label '${SERVICE_LABEL}'" >&2
  exit 1
fi

for cmd in curl tar; do
  if ! command -v "${cmd}" >/dev/null 2>&1; then
    echo "Error: required tool '${cmd}' is not installed." >&2
    exit 1
  fi
done

# ---------------------------------------------------------------------------
# Detect platform & defaults
# ---------------------------------------------------------------------------

RAW_OS="$(uname -s)"
RAW_ARCH="$(uname -m)"

case "${RAW_OS}" in
  Linux)  GOOS="linux" ;;
  Darwin) GOOS="darwin" ;;
  *)
    echo "Error: unsupported OS '${RAW_OS}' (supported: Linux, Darwin)" >&2
    exit 1
    ;;
esac

case "${RAW_ARCH}" in
  x86_64|amd64)  GOARCH="amd64" ;;
  aarch64|arm64) GOARCH="arm64" ;;
  *)
    echo "Error: unsupported architecture '${RAW_ARCH}' (supported: amd64, arm64)" >&2
    exit 1
    ;;
esac

if [[ "${GOOS}" == "darwin" && "${GOARCH}" != "arm64" ]]; then
  echo "Error: prebuilt macOS releases currently target darwin/arm64 (got ${GOOS}/${GOARCH}). Build from source with Go instead." >&2
  exit 1
fi

if [[ "${GOOS}" == "darwin" ]]; then
  if [[ "${SYSTEM_MODE}" == "1" ]]; then
    echo "Error: --system is only supported on Linux systemd" >&2
    exit 1
  fi
  SYSTEM_MODE="0"
  if [[ "${INSTALL_CADDY}" == "1" && -n "${DOMAIN}" ]]; then
    echo "Note: automatic Caddy setup is Linux-only; configure TLS reverse proxy to http://${ADDR} manually on macOS." >&2
  fi
  INSTALL_CADDY=0
elif [[ -z "${SYSTEM_MODE}" ]]; then
  if [[ "$(id -u)" == "0" ]]; then
    SYSTEM_MODE="1"
  else
    SYSTEM_MODE="0"
  fi
fi

if [[ "${SYSTEM_MODE}" == "1" && "$(id -u)" != "0" ]]; then
  if ! command -v sudo >/dev/null 2>&1; then
    echo "Error: --system requires root or sudo" >&2
    exit 1
  fi
fi

run_priv() {
  if [[ "$(id -u)" == "0" ]]; then
    "$@"
  else
    sudo "$@"
  fi
}

# Interactive prompt helper that works even when piped via `curl ... | bash`
TTY_IN="/dev/tty"
has_tty() {
  [[ -r "${TTY_IN}" && -w "${TTY_IN}" ]]
}

if [[ -z "${DOMAIN}" && "${INSTALL_CADDY}" == "1" && "${GOOS}" == "linux" ]]; then
  if has_tty; then
    echo "Enter your public domain for automatic HTTPS via Caddy (leave blank to skip Caddy / use local HTTP):"
    read -r -p "Domain (e.g. hub.example.com): " DOMAIN < "${TTY_IN}"
    DOMAIN="${DOMAIN//[[:space:]]/}"
    if [[ -n "${DOMAIN}" && ! "${DOMAIN}" =~ ^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$ ]]; then
      echo "Error: invalid domain '${DOMAIN}'" >&2
      exit 1
    fi
  fi
fi

if [[ -z "${DOMAIN}" ]]; then
  INSTALL_CADDY=0
fi

if [[ -z "${PUBLIC_URL}" ]]; then
  if [[ -n "${DOMAIN}" ]]; then
    PUBLIC_URL="https://${DOMAIN}"
  else
    PUBLIC_URL="http://${ADDR}"
  fi
fi

if [[ ! "${PUBLIC_URL}" =~ ^https?://[^[:space:]]+$ ]]; then
  echo "Error: --public-url must be an http:// or https:// URL (got '${PUBLIC_URL}')" >&2
  exit 1
fi

if [[ -z "${SECURE_COOKIES}" ]]; then
  if [[ "${PUBLIC_URL}" == https://* ]]; then
    SECURE_COOKIES="true"
  else
    SECURE_COOKIES="false"
  fi
fi
if [[ "${SECURE_COOKIES}" != "true" && "${SECURE_COOKIES}" != "false" ]]; then
  echo "Error: --secure-cookies must be 'true' or 'false' (got '${SECURE_COOKIES}')" >&2
  exit 1
fi

if [[ -z "${INSTALL_DIR}" ]]; then
  if [[ "${SYSTEM_MODE}" == "1" ]]; then
    INSTALL_DIR="/opt/hydra"
  else
    INSTALL_DIR="${HOME}/.hydra/hub-install"
  fi
fi

abs_path() {
  local p="$1"
  if [[ "${p}" == /* ]]; then
    printf '%s' "${p}"
  else
    printf '%s/%s' "$(pwd)" "${p}"
  fi
}

INSTALL_DIR="$(abs_path "${INSTALL_DIR}")"
HUB_BIN="${INSTALL_DIR}/bin/hub"
if [[ -z "${DB_PATH}" ]]; then
  DB_PATH="${INSTALL_DIR}/data/hub.db"
else
  DB_PATH="$(abs_path "${DB_PATH}")"
fi
LOG_DIR="${HOME}/.hydra/logs"

echo "=============================================="
echo "  Hydra Pure Relay Hub Installer"
echo "=============================================="
echo "Platform:    ${GOOS}/${GOARCH}"
echo "Repository:  ${REPO}"
echo "Install dir: ${INSTALL_DIR}"
echo "Database:    ${DB_PATH}"
echo "Listen addr: ${ADDR}"
echo "Public URL:  ${PUBLIC_URL}"
echo "Caddy HTTPS: $( [[ "${INSTALL_CADDY}" == "1" ]] && echo "enabled (${DOMAIN})" || echo "skipped" )"
echo

# ---------------------------------------------------------------------------
# Resolve release tag & download + verify SHA-256 checksum
# ---------------------------------------------------------------------------

resolve_latest_stable_tag() {
  local effective_url=""
  effective_url="$(curl -fsSLI -o /dev/null -w '%{url_effective}' "https://github.com/${REPO}/releases/latest" 2>/dev/null || true)"
  if [[ "${effective_url}" == */releases/tag/* ]]; then
    local tag="${effective_url##*/releases/tag/}"
    tag="${tag%%\?*}"
    if [[ "${tag}" =~ ^[A-Za-z0-9._+-]+$ ]]; then
      printf '%s' "${tag}"
      return 0
    fi
  fi
  return 1
}

TAG="${VERSION_TAG}"
if [[ -z "${TAG}" ]]; then
  if [[ "${CHANNEL}" == "dev" ]]; then
    TAG="dev-latest"
  elif [[ "${CHANNEL}" == "release" ]]; then
    if ! TAG="$(resolve_latest_stable_tag)"; then
      echo "Error: no stable GitHub Release found for ${REPO}. Try --channel dev to install dev-latest." >&2
      exit 1
    fi
  else
    if TAG="$(resolve_latest_stable_tag)"; then
      echo "Resolved latest stable release: ${TAG}"
    else
      TAG="dev-latest"
      echo "No stable release tag found yet; falling back to pre-release tag: ${TAG}"
    fi
  fi
fi

TARBALL="hydra-hub-${GOOS}-${GOARCH}.tar.gz"
BASE_DL="https://github.com/${REPO}/releases/download/${TAG}"

TMP_DIR="$(mktemp -d "${TMPDIR:-/tmp}/hydra-hub-install.XXXXXX")"
cleanup() {
  rm -rf "${TMP_DIR}"
}
trap cleanup EXIT

sha256_file() {
  local file="$1"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "${file}" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "${file}" | awk '{print $1}'
  elif command -v openssl >/dev/null 2>&1; then
    openssl dgst -sha256 "${file}" | awk '{print $NF}'
  else
    echo "Error: no SHA-256 tool found (need sha256sum, shasum, or openssl)" >&2
    exit 1
  fi
}

echo "1. Downloading ${TARBALL} and checksums.txt (${TAG})..."
curl -fsSL --retry 3 --retry-delay 2 -o "${TMP_DIR}/${TARBALL}" "${BASE_DL}/${TARBALL}"
curl -fsSL --retry 3 --retry-delay 2 -o "${TMP_DIR}/checksums.txt" "${BASE_DL}/checksums.txt"

EXPECTED_SHA="$(awk -v f="${TARBALL}" '$2 == f { print $1; exit }' "${TMP_DIR}/checksums.txt")"
if [[ -z "${EXPECTED_SHA}" ]]; then
  echo "Error: ${TARBALL} not found in checksums.txt for release ${TAG}" >&2
  exit 1
fi
ACTUAL_SHA="$(sha256_file "${TMP_DIR}/${TARBALL}")"
if [[ "${ACTUAL_SHA}" != "${EXPECTED_SHA}" ]]; then
  echo "Error: SHA-256 verification failed for ${TARBALL}!" >&2
  echo "  Expected: ${EXPECTED_SHA}" >&2
  echo "  Actual:   ${ACTUAL_SHA}" >&2
  exit 1
fi
echo "   SHA-256 verified: ${ACTUAL_SHA}"

echo "2. Extracting and installing hub binary -> ${HUB_BIN}..."
tar -xzf "${TMP_DIR}/${TARBALL}" -C "${TMP_DIR}" hub
chmod 0755 "${TMP_DIR}/hub"
"${TMP_DIR}/hub" version

if [[ "${SYSTEM_MODE}" == "1" ]]; then
  run_priv mkdir -p "${INSTALL_DIR}/bin" "$(dirname "${DB_PATH}")"
  run_priv chmod 0700 "$(dirname "${DB_PATH}")"
  run_priv install -m 0755 "${TMP_DIR}/hub" "${HUB_BIN}.new.$$"
  run_priv mv -f "${HUB_BIN}.new.$$" "${HUB_BIN}"
else
  mkdir -p "${INSTALL_DIR}/bin" "$(dirname "${DB_PATH}")"
  chmod 0700 "$(dirname "${DB_PATH}")"
  install -m 0755 "${TMP_DIR}/hub" "${HUB_BIN}.new.$$"
  mv -f "${HUB_BIN}.new.$$" "${HUB_BIN}"
fi

# ---------------------------------------------------------------------------
# Initialize Owner account & Vault key derivation (idempotent)
# ---------------------------------------------------------------------------

prompt_secret() {
  local label="$1"
  local var_name="$2"
  local p1="" p2=""
  while true; do
    read -r -s -p "${label} (min 8 chars): " p1 < "${TTY_IN}"
    echo
    if [[ ${#p1} -lt 8 ]]; then
      echo "Must be at least 8 characters. Please try again."
      continue
    fi
    read -r -s -p "Confirm ${label}: " p2 < "${TTY_IN}"
    echo
    if [[ "${p1}" != "${p2}" ]]; then
      echo "Entries do not match. Please try again."
      continue
    fi
    printf -v "${var_name}" '%s' "${p1}"
    break
  done
}

NEED_INIT=0
if [[ ! -f "${DB_PATH}" ]]; then
  NEED_INIT=1
elif [[ "${REINIT}" == "1" ]]; then
  TS="$(date +%Y%m%d_%H%M%S)"
  echo "Backing up existing database to ${DB_PATH}.bak.${TS}..."
  if [[ "${SYSTEM_MODE}" == "1" ]]; then
    run_priv mv "${DB_PATH}" "${DB_PATH}.bak.${TS}"
    run_priv rm -f "${DB_PATH}-wal" "${DB_PATH}-shm"
  else
    mv "${DB_PATH}" "${DB_PATH}.bak.${TS}"
    rm -f "${DB_PATH}-wal" "${DB_PATH}-shm"
  fi
  NEED_INIT=1
fi

if [[ "${NEED_INIT}" == "1" ]]; then
  echo
  echo "3. Initializing Hydra Hub Owner account..."
  OWNER_PASS="${HYDRA_PASSWORD:-${ACTRLS_PASSWORD:-}}"
  VAULT_PASS="${HYDRA_VAULT_PASSPHRASE:-${ACTRLS_VAULT_PASSPHRASE:-}}"
  if [[ -z "${OWNER_PASS}" || -z "${VAULT_PASS}" ]]; then
    if ! has_tty; then
      echo "Error: interactive terminal (/dev/tty) unavailable. Set HYDRA_PASSWORD and HYDRA_VAULT_PASSPHRASE env vars for headless init." >&2
      exit 1
    fi
    if [[ -z "${OWNER_PASS}" ]]; then
      prompt_secret "Owner login password" OWNER_PASS
    fi
    if [[ -z "${VAULT_PASS}" ]]; then
      echo
      prompt_secret "Vault passphrase (derives Ed25519 signing key; use a different secret)" VAULT_PASS
    fi
  fi

  echo
  if [[ "${SYSTEM_MODE}" == "1" && "$(id -u)" != "0" ]]; then
    # Avoid exposing secrets in sudo/env process argv by passing via a 0600 temp file immediately unlinked by the child.
    TMP_ENV="${TMP_DIR}/init-secrets.env"
    (
      umask 077
      printf 'HYDRA_PASSWORD=%q\nHYDRA_VAULT_PASSPHRASE=%q\n' "${OWNER_PASS}" "${VAULT_PASS}" > "${TMP_ENV}"
    )
    run_priv bash -c 'set -euo pipefail; source "$1"; rm -f "$1"; export HYDRA_PASSWORD HYDRA_VAULT_PASSPHRASE; exec "$2" init --db "$3"' _ "${TMP_ENV}" "${HUB_BIN}" "${DB_PATH}"
    rm -f "${TMP_ENV}"
    run_priv chmod 0600 "${DB_PATH}"
  else
    HYDRA_PASSWORD="${OWNER_PASS}" HYDRA_VAULT_PASSPHRASE="${VAULT_PASS}" \
      "${HUB_BIN}" init --db "${DB_PATH}"
    chmod 0600 "${DB_PATH}"
  fi
  unset OWNER_PASS VAULT_PASS

  echo
  echo ">>> IMPORTANT: Save the TOTP Secret, Owner Public Key Fingerprint, and Recovery Codes above now! <<<"
  echo
else
  echo "3. Existing database found at ${DB_PATH}; skipping initialization (pass --reinit to reset)."
fi

# ---------------------------------------------------------------------------
# Optional Caddy installation & reverse-proxy setup (Linux)
# ---------------------------------------------------------------------------

install_caddy_if_needed() {
  if command -v caddy >/dev/null 2>&1; then
    return 0
  fi
  echo "   Caddy not found; installing Caddy..."
  if command -v apt-get >/dev/null 2>&1; then
    run_priv apt-get update -qq
    run_priv apt-get install -y -qq debian-keyring debian-archive-keyring apt-transport-https curl gnupg
    curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/gpg.key' \
      | run_priv gpg --dearmor --yes -o /usr/share/keyrings/caddy-stable-archive-keyring.gpg
    curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/debian.deb.txt' \
      | run_priv tee /etc/apt/sources.list.d/caddy-stable.list >/dev/null
    run_priv apt-get update -qq
    run_priv apt-get install -y -qq caddy
  elif command -v dnf >/dev/null 2>&1; then
    run_priv dnf install -y 'dnf-command(copr)'
    run_priv dnf copr enable -y @caddy/caddy
    run_priv dnf install -y caddy
  elif command -v yum >/dev/null 2>&1; then
    run_priv yum install -y yum-plugin-copr
    run_priv yum copr enable -y @caddy/caddy
    run_priv yum install -y caddy
  elif command -v pacman >/dev/null 2>&1; then
    run_priv pacman -Sy --noconfirm caddy
  else
    echo "Error: could not install Caddy automatically on this distro. Install Caddy manually (https://caddyserver.com/docs/install) or re-run with --no-caddy." >&2
    exit 1
  fi
}

if [[ "${INSTALL_CADDY}" == "1" ]]; then
  echo "4. Configuring Caddy automatic HTTPS for https://${DOMAIN} -> ${ADDR}..."
  install_caddy_if_needed

  TMP_CADDY="${TMP_DIR}/Caddyfile"
  if [[ -f "${CADDYFILE}" ]]; then
    awk '
      /^# BEGIN (HYDRA|ACTRLS)$/ { skip=1; next }
      /^# END (HYDRA|ACTRLS)$/ { skip=0; next }
      !skip { print }
    ' "${CADDYFILE}" > "${TMP_CADDY}"
    echo "" >> "${TMP_CADDY}"
  fi

  cat >> "${TMP_CADDY}" <<EOF
# BEGIN HYDRA
${DOMAIN} {
	encode gzip zstd

	header {
		Strict-Transport-Security "max-age=31536000; includeSubDomains"
		X-Content-Type-Options "nosniff"
		X-Frame-Options "DENY"
		Referrer-Policy "no-referrer"
	}

	reverse_proxy ${ADDR} {
		# Disable response buffering for NDJSON session streaming (/api/machines/sessions/stream).
		# WebSocket upgrades (/ws/agent, /ws/client) are handled natively by Caddy v2.
		flush_interval -1
	}
}
# END HYDRA
EOF

  caddy validate --config "${TMP_CADDY}" --adapter caddyfile
  if [[ -f "${CADDYFILE}" ]]; then
    TS="$(date +%Y%m%d_%H%M%S)"
    run_priv cp "${CADDYFILE}" "${CADDYFILE}.bak.${TS}"
  fi
  run_priv mkdir -p "$(dirname "${CADDYFILE}")"
  run_priv install -m 0644 "${TMP_CADDY}" "${CADDYFILE}"
  run_priv systemctl enable caddy >/dev/null 2>&1 || true
  if ! run_priv systemctl reload caddy 2>/dev/null; then
    run_priv systemctl restart caddy
  fi
  echo "   Caddy active: https://${DOMAIN} -> ${ADDR}"
else
  echo "4. Skipping Caddy setup."
fi

# ---------------------------------------------------------------------------
# Install persistent OS service (systemd / launchd) with OTA self-update flags
# ---------------------------------------------------------------------------

xml_escape() {
  shopt -u patsub_replacement 2>/dev/null || true
  local s="$1"
  s="${s//&/&amp;}"
  s="${s//</&lt;}"
  s="${s//>/&gt;}"
  s="${s//\"/&quot;}"
  s="${s//\'/&apos;}"
  printf '%s' "$s"
}

systemd_escape() {
  local s="$1"
  s="${s//\\/\\\\}"
  s="${s//\"/\\\"}"
  s="${s//%/%%}"
  s="${s//\$/\$\$}"
  printf '%s' "$s"
}

systemd_env_escape() {
  local s="$1"
  s="${s//\\/\\\\}"
  s="${s//\"/\\\"}"
  s="${s//%/%%}"
  printf '%s' "$s"
}

systemd_path_escape() {
  local s="$1"
  s="${s//%/%%}"
  printf '%s' "$s"
}

WORK_DIR="$(dirname "${DB_PATH}")"
echo "5. Installing persistent OS service..."

case "${GOOS}" in
  linux)
    EXEC_START="\"$(systemd_escape "${HUB_BIN}")\" serve --db \"$(systemd_escape "${DB_PATH}")\" --addr \"$(systemd_escape "${ADDR}")\" --public-url \"$(systemd_escape "${PUBLIC_URL}")\" --secure-cookies=${SECURE_COOKIES} --hub-service-name \"$(systemd_escape "${SERVICE_NAME}")\""
    if [[ "${SYSTEM_MODE}" == "1" ]]; then
      EXEC_START="${EXEC_START} --hub-systemd-system=true"
      UNIT_PATH="/etc/systemd/system/${SERVICE_NAME}.service"
      TMP_UNIT="${TMP_DIR}/${SERVICE_NAME}.service"
      cat > "${TMP_UNIT}" <<EOF
[Unit]
Description=Hydra Pure Relay Hub
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
WorkingDirectory=$(systemd_path_escape "${WORK_DIR}")
ExecStart=${EXEC_START}
Restart=always
RestartSec=3

[Install]
WantedBy=multi-user.target
EOF
      run_priv install -m 0644 "${TMP_UNIT}" "${UNIT_PATH}"
      run_priv systemctl daemon-reload
      run_priv systemctl enable "${SERVICE_NAME}.service" >/dev/null
      if [[ "${DO_START}" == "1" ]]; then
        run_priv systemctl restart "${SERVICE_NAME}.service"
      fi
      STATUS_CMD="sudo systemctl status ${SERVICE_NAME}.service"
      LOGS_CMD="sudo journalctl -u ${SERVICE_NAME}.service -f"
    else
      UNIT_DIR="${HOME}/.config/systemd/user"
      mkdir -p "${UNIT_DIR}"
      UNIT_PATH="${UNIT_DIR}/${SERVICE_NAME}.service"
      TMP_UNIT="${TMP_DIR}/${SERVICE_NAME}.service"
      cat > "${TMP_UNIT}" <<EOF
[Unit]
Description=Hydra Pure Relay Hub
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
WorkingDirectory=$(systemd_path_escape "${WORK_DIR}")
Environment="HOME=$(systemd_env_escape "${HOME}")"
Environment="LANG=$(systemd_env_escape "${LANG:-C.UTF-8}")"
ExecStart=${EXEC_START}
Restart=always
RestartSec=3

[Install]
WantedBy=default.target
EOF
      install -m 0644 "${TMP_UNIT}" "${UNIT_PATH}"
      if command -v loginctl >/dev/null 2>&1; then
        loginctl enable-linger "${USER:-$(id -un)}" >/dev/null 2>&1 || true
      fi
      if systemctl --user daemon-reload 2>/dev/null && systemctl --user enable "${SERVICE_NAME}.service" >/dev/null 2>&1; then
        if [[ "${DO_START}" == "1" ]]; then
          systemctl --user restart "${SERVICE_NAME}.service"
        fi
      else
        echo "   Warning: could not reach user systemd bus (common in headless SSH before lingering is active)." >&2
        echo "   Run: sudo loginctl enable-linger ${USER:-$(id -un)} && systemctl --user enable --now ${SERVICE_NAME}.service" >&2
        echo "   Or re-run this installer with --system for a system-wide systemd service." >&2
        DO_START=0
      fi
      STATUS_CMD="systemctl --user status ${SERVICE_NAME}.service"
      LOGS_CMD="journalctl --user -u ${SERVICE_NAME}.service -f"
    fi
    ;;

  darwin)
    mkdir -p "${LOG_DIR}" "${HOME}/Library/LaunchAgents"
    chmod 0700 "${LOG_DIR}"
    PLIST_PATH="${HOME}/Library/LaunchAgents/${SERVICE_LABEL}.plist"
    TMP_PLIST="${TMP_DIR}/${SERVICE_LABEL}.plist"
    cat > "${TMP_PLIST}" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>$(xml_escape "${SERVICE_LABEL}")</string>

  <key>ProgramArguments</key>
  <array>
    <string>$(xml_escape "${HUB_BIN}")</string>
    <string>serve</string>
    <string>--db</string>
    <string>$(xml_escape "${DB_PATH}")</string>
    <string>--addr</string>
    <string>$(xml_escape "${ADDR}")</string>
    <string>--public-url</string>
    <string>$(xml_escape "${PUBLIC_URL}")</string>
    <string>--secure-cookies=$(xml_escape "${SECURE_COOKIES}")</string>
    <string>--hub-service-label</string>
    <string>$(xml_escape "${SERVICE_LABEL}")</string>
  </array>

  <key>WorkingDirectory</key>
  <string>$(xml_escape "${WORK_DIR}")</string>

  <key>RunAtLoad</key>
  <true/>

  <key>KeepAlive</key>
  <true/>

  <key>ThrottleInterval</key>
  <integer>3</integer>

  <key>StandardOutPath</key>
  <string>$(xml_escape "${LOG_DIR}/hub.log")</string>

  <key>StandardErrorPath</key>
  <string>$(xml_escape "${LOG_DIR}/hub.log")</string>

  <key>EnvironmentVariables</key>
  <dict>
    <key>HOME</key>
    <string>$(xml_escape "${HOME}")</string>
    <key>LANG</key>
    <string>$(xml_escape "${LANG:-en_US.UTF-8}")</string>
  </dict>
</dict>
</plist>
EOF
    plutil -lint "${TMP_PLIST}" >/dev/null
    install -m 0644 "${TMP_PLIST}" "${PLIST_PATH}"
    if [[ "${DO_START}" == "1" ]]; then
      UID_NUM="$(id -u)"
      /bin/launchctl bootout "gui/${UID_NUM}/${SERVICE_LABEL}" >/dev/null 2>&1 || true
      /bin/launchctl bootstrap "gui/${UID_NUM}" "${PLIST_PATH}"
    fi
    STATUS_CMD="launchctl print gui/$(id -u)/${SERVICE_LABEL}"
    LOGS_CMD="tail -f ${LOG_DIR}/hub.log"
    ;;
esac

# ---------------------------------------------------------------------------
# Health verification
# ---------------------------------------------------------------------------

if [[ "${DO_START}" == "1" ]]; then
  HEALTH_HOST="${ADDR%:*}"
  HEALTH_PORT="${ADDR##*:}"
  if [[ -z "${HEALTH_HOST}" || "${HEALTH_HOST}" == "0.0.0.0" || "${HEALTH_HOST}" == "::" || "${HEALTH_HOST}" == "[::]" ]]; then
    HEALTH_HOST="127.0.0.1"
  fi
  HEALTH_URL="http://${HEALTH_HOST}:${HEALTH_PORT}/healthz"
  HEALTHY=0
  for _ in 1 2 3 4 5; do
    if curl -fsS --max-time 2 "${HEALTH_URL}" 2>/dev/null | grep -q '^ok$'; then
      HEALTHY=1
      break
    fi
    sleep 1
  done
  if [[ "${HEALTHY}" == "1" ]]; then
    echo "   Health check passed (${HEALTH_URL} -> ok)"
  else
    echo "   Warning: Hub did not respond at ${HEALTH_URL} within 5s. Check logs with: ${LOGS_CMD}" >&2
  fi
fi

echo
echo "=============================================="
echo "  Hydra Hub is installed!"
echo "=============================================="
echo "  Hub URL:  ${PUBLIC_URL}"
echo "  Binary:   ${HUB_BIN}"
echo "  Database: ${DB_PATH}"
echo "  Status:   ${STATUS_CMD}"
echo "  Logs:     ${LOGS_CMD}"
echo
echo "Next steps:"
echo "  1. Open ${PUBLIC_URL} and sign in with your Owner password + TOTP."
echo "  2. Generate a one-time Pairing Token in Settings -> Machines."
echo "  3. On each dev machine, paste the onboarding prompt from README.md into your CLI coding agent."
echo "=============================================="

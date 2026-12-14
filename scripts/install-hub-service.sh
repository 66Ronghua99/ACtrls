#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"

OS_NAME="$(uname -s)"
HUB_BIN="${HUB_BIN:-${ROOT_DIR}/bin/hub}"
DB_PATH="${DB_PATH:-${ROOT_DIR}/hub.db}"
ADDR="${ADDR:-127.0.0.1:8080}"
PUBLIC_URL="${PUBLIC_URL:-https://localhost:8080}"
SECURE_COOKIES="${SECURE_COOKIES:-true}"
TLS_CERT="${TLS_CERT:-}"
TLS_KEY="${TLS_KEY:-}"
LOG_DIR="${LOG_DIR:-${HOME}/.actrl/logs}"
SERVICE_LABEL="${SERVICE_LABEL:-com.actrls.hub}"
SERVICE_NAME="${SERVICE_NAME:-actrls-hub}"
SYSTEM_MODE=0
RUN_USER="${RUN_USER:-}"
DO_BUILD=0
DO_START=1

usage() {
  cat <<EOF
Usage: $(basename "$0") [options]

Install a persistent OS-managed ACtrls Hub service:
  - macOS: LaunchAgent (~/Library/LaunchAgents/${SERVICE_LABEL}.plist)
  - Linux: systemd user unit (~/.config/systemd/user/${SERVICE_NAME}.service)
           or system unit (/etc/systemd/system/${SERVICE_NAME}.service with --system)

Options:
  --bin <path>              Path to hub binary (default: ${HUB_BIN})
  --db <path>               Path to hub SQLite database (default: ${DB_PATH})
  --addr <addr>             Listen address (default: ${ADDR})
  --public-url <url>        External Hub URL (default: ${PUBLIC_URL})
  --secure-cookies <bool>   Set Secure flag on auth cookies: true|false (default: ${SECURE_COOKIES})
  --tls-cert <path>         Optional TLS certificate PEM path
  --tls-key <path>          Optional TLS private key PEM path
  --log-dir <dir>           Log directory for macOS launchd output (default: ${LOG_DIR})
  --label <label>           macOS launchd label (default: ${SERVICE_LABEL})
  --service <name>          Linux systemd service name (default: ${SERVICE_NAME})
  --system                  Linux only: install system-wide unit under /etc/systemd/system
  --user <username>         Linux --system only: service User= account (default: current/SUDO_USER)
  --build                   Build bin/hub from source before installing
  --no-start                Write/enable service config only; do not start/restart now
  -h, --help                Show this help message
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --bin)
      [[ $# -ge 2 && -n "$2" ]] || { echo "Error: missing value for --bin" >&2; exit 1; }
      HUB_BIN="$2"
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
    --secure-cookies=*)
      SECURE_COOKIES="${1#*=}"
      shift
      ;;
    --tls-cert)
      [[ $# -ge 2 && -n "$2" ]] || { echo "Error: missing value for --tls-cert" >&2; exit 1; }
      TLS_CERT="$2"
      shift 2
      ;;
    --tls-key)
      [[ $# -ge 2 && -n "$2" ]] || { echo "Error: missing value for --tls-key" >&2; exit 1; }
      TLS_KEY="$2"
      shift 2
      ;;
    --log-dir)
      [[ $# -ge 2 && -n "$2" ]] || { echo "Error: missing value for --log-dir" >&2; exit 1; }
      LOG_DIR="$2"
      shift 2
      ;;
    --label)
      [[ $# -ge 2 && -n "$2" ]] || { echo "Error: missing value for --label" >&2; exit 1; }
      SERVICE_LABEL="$2"
      shift 2
      ;;
    --service)
      [[ $# -ge 2 && -n "$2" ]] || { echo "Error: missing value for --service" >&2; exit 1; }
      SERVICE_NAME="$2"
      shift 2
      ;;
    --system)
      SYSTEM_MODE=1
      shift
      ;;
    --user)
      [[ $# -ge 2 && -n "$2" ]] || { echo "Error: missing value for --user" >&2; exit 1; }
      RUN_USER="$2"
      shift 2
      ;;
    --build)
      DO_BUILD=1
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

reject_control_chars() {
  local name="$1"
  local val="$2"
  if [[ "${val}" == *$'\n'* || "${val}" == *$'\r'* ]]; then
    echo "Error: ${name} must not contain newline characters" >&2
    exit 1
  fi
}

reject_control_chars "--bin" "${HUB_BIN}"
reject_control_chars "--db" "${DB_PATH}"
reject_control_chars "--addr" "${ADDR}"
reject_control_chars "--public-url" "${PUBLIC_URL}"
reject_control_chars "--log-dir" "${LOG_DIR}"
reject_control_chars "--tls-cert" "${TLS_CERT}"
reject_control_chars "--tls-key" "${TLS_KEY}"

if [[ ! "${SERVICE_LABEL}" =~ ^[A-Za-z0-9._-]+$ ]]; then
  echo "Error: invalid launchd label '${SERVICE_LABEL}'" >&2
  exit 1
fi

if [[ ! "${SERVICE_NAME}" =~ ^[A-Za-z0-9@._-]+$ ]]; then
  echo "Error: invalid systemd service name '${SERVICE_NAME}'" >&2
  exit 1
fi

if [[ "${SECURE_COOKIES}" != "true" && "${SECURE_COOKIES}" != "false" ]]; then
  echo "Error: --secure-cookies must be 'true' or 'false' (got '${SECURE_COOKIES}')" >&2
  exit 1
fi

if [[ "${ADDR}" =~ [[:space:]] || -z "${ADDR}" ]]; then
  echo "Error: invalid --addr '${ADDR}'" >&2
  exit 1
fi

if [[ ! "${PUBLIC_URL}" =~ ^https?://[^[:space:]]+$ ]]; then
  echo "Error: --public-url must be an http:// or https:// URL (got '${PUBLIC_URL}')" >&2
  exit 1
fi

if [[ ( -n "${TLS_CERT}" && -z "${TLS_KEY}" ) || ( -z "${TLS_CERT}" && -n "${TLS_KEY}" ) ]]; then
  echo "Error: --tls-cert and --tls-key must either both be provided or both be empty" >&2
  exit 1
fi

abs_path() {
  local p="$1"
  if [[ "${p}" == /* ]]; then
    printf '%s' "${p}"
  else
    printf '%s/%s' "$(pwd)" "${p}"
  fi
}

HUB_BIN="$(abs_path "${HUB_BIN}")"
DB_PATH="$(abs_path "${DB_PATH}")"
LOG_DIR="$(abs_path "${LOG_DIR}")"
if [[ -n "${TLS_CERT}" ]]; then
  TLS_CERT="$(abs_path "${TLS_CERT}")"
  TLS_KEY="$(abs_path "${TLS_KEY}")"
fi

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

if [[ "${DO_BUILD}" == "1" ]]; then
  mkdir -p "$(dirname "${HUB_BIN}")"
  TMP_BIN="${HUB_BIN}.build.$$"
  trap 'rm -f "${TMP_BIN}"' EXIT
  echo "Building hub -> ${HUB_BIN}..."
  (cd "${ROOT_DIR}" && go build -o "${TMP_BIN}" ./cmd/hub)
  chmod 0755 "${TMP_BIN}"
  mv -f "${TMP_BIN}" "${HUB_BIN}"
  trap - EXIT
fi

if [[ ! -x "${HUB_BIN}" ]]; then
  echo "Error: executable hub binary not found at: ${HUB_BIN}" >&2
  echo "Hint: run with --build or compile via: go build -o ${HUB_BIN} ./cmd/hub" >&2
  exit 1
fi

if [[ ! -f "${DB_PATH}" ]]; then
  echo "Error: Hub database not found at ${DB_PATH}." >&2
  echo "Hint: initialize first with: ${SCRIPT_DIR}/init-hub.sh ${DB_PATH}" >&2
  exit 1
fi

WORK_DIR="$(dirname "${DB_PATH}")"

case "${OS_NAME}" in
  Darwin)
    if [[ "${SYSTEM_MODE}" == "1" ]]; then
      echo "Error: --system is only supported on Linux systemd" >&2
      exit 1
    fi

    mkdir -p "${LOG_DIR}"
    chmod 0700 "${LOG_DIR}"

    AGENTS_DIR="${HOME}/Library/LaunchAgents"
    mkdir -p "${AGENTS_DIR}"
    PLIST_PATH="${AGENTS_DIR}/${SERVICE_LABEL}.plist"
    TMP_PLIST="${PLIST_PATH}.tmp.$$"
    trap 'rm -f "${TMP_PLIST}"' EXIT

    TLS_ARGS_XML=""
    if [[ -n "${TLS_CERT}" ]]; then
      TLS_ARGS_XML="    <string>--tls-cert</string>
    <string>$(xml_escape "${TLS_CERT}")</string>
    <string>--tls-key</string>
    <string>$(xml_escape "${TLS_KEY}")</string>"
    fi

    {
      cat <<EOF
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
EOF
      if [[ -n "${TLS_ARGS_XML}" ]]; then
        printf '%s\n' "${TLS_ARGS_XML}"
      fi
      cat <<EOF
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
    } > "${TMP_PLIST}"

    plutil -lint "${TMP_PLIST}" >/dev/null
    chmod 0644 "${TMP_PLIST}"
    mv -f "${TMP_PLIST}" "${PLIST_PATH}"
    trap - EXIT

    echo "Installed macOS LaunchAgent:"
    echo "  Label:      ${SERVICE_LABEL}"
    echo "  Plist:      ${PLIST_PATH}"
    echo "  Binary:     ${HUB_BIN}"
    echo "  Database:   ${DB_PATH}"
    echo "  Listen:     ${ADDR}"
    echo "  Public URL: ${PUBLIC_URL}"
    echo "  Log file:   ${LOG_DIR}/hub.log"

    if [[ "${DO_START}" == "1" ]]; then
      UID_NUM="$(id -u)"
      /bin/launchctl bootout "gui/${UID_NUM}/${SERVICE_LABEL}" >/dev/null 2>&1 || true
      /bin/launchctl bootstrap "gui/${UID_NUM}" "${PLIST_PATH}"
      echo
      echo "Started LaunchAgent: gui/${UID_NUM}/${SERVICE_LABEL}"
    else
      echo
      echo "Service written (--no-start). Start with:"
      echo "  launchctl bootstrap gui/$(id -u) ${PLIST_PATH}"
    fi
    ;;

  Linux)
    EXEC_START="\"$(systemd_escape "${HUB_BIN}")\" serve --db \"$(systemd_escape "${DB_PATH}")\" --addr \"$(systemd_escape "${ADDR}")\" --public-url \"$(systemd_escape "${PUBLIC_URL}")\" --secure-cookies=${SECURE_COOKIES} --hub-service-name \"$(systemd_escape "${SERVICE_NAME}")\""
    if [[ "${SYSTEM_MODE}" == "1" ]]; then
      EXEC_START="${EXEC_START} --hub-systemd-system=true"
    fi
    if [[ -n "${TLS_CERT}" ]]; then
      EXEC_START="${EXEC_START} --tls-cert \"$(systemd_escape "${TLS_CERT}")\" --tls-key \"$(systemd_escape "${TLS_KEY}")\""
    fi

    if [[ "${SYSTEM_MODE}" == "1" ]]; then
      if [[ "$(id -u)" != "0" ]]; then
        echo "Error: --system requires root privileges (run with sudo)" >&2
        exit 1
      fi
      RUN_USER="${RUN_USER:-${SUDO_USER:-$(id -un)}}"
      if [[ ! "${RUN_USER}" =~ ^[a-z_][a-z0-9_-]*\$?$ ]]; then
        echo "Error: invalid --user '${RUN_USER}'" >&2
        exit 1
      fi

      UNIT_DIR="/etc/systemd/system"
      UNIT_PATH="${UNIT_DIR}/${SERVICE_NAME}.service"
      TMP_UNIT="${UNIT_PATH}.tmp.$$"
      trap 'rm -f "${TMP_UNIT}"' EXIT

      cat > "${TMP_UNIT}" <<EOF
[Unit]
Description=ACtrls Pure Relay Hub
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=${RUN_USER}
WorkingDirectory=$(systemd_path_escape "${WORK_DIR}")
ExecStart=${EXEC_START}
Restart=always
RestartSec=3

[Install]
WantedBy=multi-user.target
EOF

      chmod 0644 "${TMP_UNIT}"
      mv -f "${TMP_UNIT}" "${UNIT_PATH}"
      trap - EXIT

      systemctl daemon-reload
      systemctl enable "${SERVICE_NAME}.service" >/dev/null

      echo "Installed Linux systemd system service:"
      echo "  Service:    ${SERVICE_NAME}.service"
      echo "  Unit file:  ${UNIT_PATH}"
      echo "  User:       ${RUN_USER}"
      echo "  Binary:     ${HUB_BIN}"
      echo "  Database:   ${DB_PATH}"
      echo "  Listen:     ${ADDR}"
      echo "  Public URL: ${PUBLIC_URL}"

      if [[ "${DO_START}" == "1" ]]; then
        systemctl restart "${SERVICE_NAME}.service"
        echo
        echo "Started systemd service: ${SERVICE_NAME}.service"
      else
        echo
        echo "Service enabled (--no-start). Start with:"
        echo "  sudo systemctl start ${SERVICE_NAME}.service"
      fi
    else
      UNIT_DIR="${HOME}/.config/systemd/user"
      mkdir -p "${UNIT_DIR}"
      UNIT_PATH="${UNIT_DIR}/${SERVICE_NAME}.service"
      TMP_UNIT="${UNIT_PATH}.tmp.$$"
      trap 'rm -f "${TMP_UNIT}"' EXIT

      cat > "${TMP_UNIT}" <<EOF
[Unit]
Description=ACtrls Pure Relay Hub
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

      chmod 0644 "${TMP_UNIT}"
      mv -f "${TMP_UNIT}" "${UNIT_PATH}"
      trap - EXIT

      systemctl --user daemon-reload
      systemctl --user enable "${SERVICE_NAME}.service" >/dev/null

      if command -v loginctl >/dev/null 2>&1; then
        CURRENT_USER="${USER:-$(id -un)}"
        if ! loginctl enable-linger "${CURRENT_USER}" >/dev/null 2>&1; then
          echo "Note: could not enable linger automatically. For headless persistence across logout, run:"
          echo "  sudo loginctl enable-linger ${CURRENT_USER}"
        fi
      fi

      echo "Installed Linux systemd user service:"
      echo "  Service:    ${SERVICE_NAME}.service"
      echo "  Unit file:  ${UNIT_PATH}"
      echo "  Binary:     ${HUB_BIN}"
      echo "  Database:   ${DB_PATH}"
      echo "  Listen:     ${ADDR}"
      echo "  Public URL: ${PUBLIC_URL}"

      if [[ "${DO_START}" == "1" ]]; then
        systemctl --user restart "${SERVICE_NAME}.service"
        echo
        echo "Started systemd user service: ${SERVICE_NAME}.service"
      else
        echo
        echo "Service enabled (--no-start). Start with:"
        echo "  systemctl --user start ${SERVICE_NAME}.service"
      fi
    fi
    ;;

  *)
    echo "Error: unsupported OS '${OS_NAME}' (supported: Darwin, Linux)" >&2
    exit 1
    ;;
esac

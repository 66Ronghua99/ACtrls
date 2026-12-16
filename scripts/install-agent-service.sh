#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"

OS_NAME="$(uname -s)"
AGENT_BIN="${AGENT_BIN:-${ROOT_DIR}/bin/agent-server}"
CONFIG_DIR="${CONFIG_DIR:-${HOME}/.hydra}"
LOG_DIR="${LOG_DIR:-${CONFIG_DIR}/logs}"
SERVICE_LABEL="${SERVICE_LABEL:-com.hydra.agent}"
SERVICE_NAME="${SERVICE_NAME:-hydra-agent}"
SERVICE_PATH="${SERVICE_PATH:-}"
DO_BUILD=0
DO_START=1
DELAY_SEC=2

usage() {
  cat <<EOF
Usage: $(basename "$0") [options]

Install a persistent OS-managed agent-server service:
  - macOS: LaunchAgent (~/Library/LaunchAgents/${SERVICE_LABEL}.plist)
  - Linux: systemd user unit (~/.config/systemd/user/${SERVICE_NAME}.service)

Options:
  --build             Build bin/agent-server from source before installing
  --no-start          Write/enable service config only; do not start/restart now
  --bin <path>        Path to agent-server binary (default: ${AGENT_BIN})
  --config-dir <dir>  Agent config directory (default: ${CONFIG_DIR})
  --log-dir <dir>     Log directory (default: ${LOG_DIR})
  --label <label>     macOS launchd label (default: ${SERVICE_LABEL})
  --service <name>    Linux systemd user service name (default: ${SERVICE_NAME})
  --path <PATH>       Explicit PATH embedded in service environment
  --delay <sec>       Detached start/restart delay in seconds (default: ${DELAY_SEC})
  -h, --help          Show this help message
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --build)
      DO_BUILD=1
      shift
      ;;
    --no-start)
      DO_START=0
      shift
      ;;
    --bin)
      AGENT_BIN="${2:?missing value for --bin}"
      shift 2
      ;;
    --config-dir)
      CONFIG_DIR="${2:?missing value for --config-dir}"
      shift 2
      ;;
    --log-dir)
      LOG_DIR="${2:?missing value for --log-dir}"
      shift 2
      ;;
    --label)
      SERVICE_LABEL="${2:?missing value for --label}"
      shift 2
      ;;
    --service)
      SERVICE_NAME="${2:?missing value for --service}"
      shift 2
      ;;
    --path)
      SERVICE_PATH="${2:?missing value for --path}"
      shift 2
      ;;
    --delay)
      DELAY_SEC="${2:?missing value for --delay}"
      shift 2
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

if [[ ! "${DELAY_SEC}" =~ ^[0-9]+$ ]]; then
  echo "Error: --delay must be a non-negative integer (got '${DELAY_SEC}')" >&2
  exit 1
fi

if [[ ! "${SERVICE_LABEL}" =~ ^[A-Za-z0-9._-]+$ ]]; then
  echo "Error: invalid launchd label '${SERVICE_LABEL}'" >&2
  exit 1
fi

if [[ ! "${SERVICE_NAME}" =~ ^[A-Za-z0-9@._-]+$ ]]; then
  echo "Error: invalid systemd service name '${SERVICE_NAME}'" >&2
  exit 1
fi

xml_escape() {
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
  printf '%s' "$s"
}

build_effective_path() {
  if [[ -n "${SERVICE_PATH}" ]]; then
    printf '%s' "${SERVICE_PATH}"
    return
  fi

  local login_path=""
  if [[ -n "${SHELL:-}" && -x "${SHELL}" ]]; then
    login_path="$("${SHELL}" -lc 'printf "\n__HYDRA_PATH__=%s\n" "$PATH"' 2>/dev/null | awk -F'__HYDRA_PATH__=' 'NF>1 {p=$2} END {printf "%s", p}' || true)"
  fi

  local combined="${PATH:-}:${login_path}:${HOME}/.local/bin:${HOME}/.kimi-code/bin:${HOME}/.gemini/antigravity-cli/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
  local IFS=':'
  local -a entries=()
  local seen=":"
  local dir
  for dir in ${combined}; do
    [[ -z "${dir}" ]] && continue
    if [[ "${seen}" == *":${dir}:"* ]]; then
      continue
    fi
    seen="${seen}${dir}:"
    entries+=("${dir}")
  done
  local joined=""
  for dir in "${entries[@]}"; do
    if [[ -z "${joined}" ]]; then
      joined="${dir}"
    else
      joined="${joined}:${dir}"
    fi
  done
  printf '%s' "${joined}"
}

if [[ "${DO_BUILD}" == "1" ]]; then
  mkdir -p "$(dirname "${AGENT_BIN}")"
  TMP_BIN="${AGENT_BIN}.build.$$"
  trap 'rm -f "${TMP_BIN}"' EXIT
  echo "Building agent-server -> ${AGENT_BIN}..."
  (cd "${ROOT_DIR}" && go build -o "${TMP_BIN}" ./cmd/agent-server)
  chmod 0755 "${TMP_BIN}"
  mv -f "${TMP_BIN}" "${AGENT_BIN}"
  trap - EXIT
fi

if [[ ! -x "${AGENT_BIN}" ]]; then
  echo "Error: executable agent-server binary not found at: ${AGENT_BIN}" >&2
  echo "Hint: run with --build or compile via: go build -o ${AGENT_BIN} ./cmd/agent-server" >&2
  exit 1
fi

if [[ ! -f "${CONFIG_DIR}/config.yaml" || ! -f "${CONFIG_DIR}/machine.key" ]]; then
  echo "Error: enrolled config not found in ${CONFIG_DIR} (need config.yaml and machine.key)." >&2
  echo "Hint: enroll first with: ${AGENT_BIN} enroll --hub <url> --token <token> --owner-pubkey <fp>" >&2
  exit 1
fi

mkdir -p "${LOG_DIR}"
chmod 0700 "${LOG_DIR}"
EFFECTIVE_PATH="$(build_effective_path)"

case "${OS_NAME}" in
  Darwin)
    AGENTS_DIR="${HOME}/Library/LaunchAgents"
    mkdir -p "${AGENTS_DIR}"
    PLIST_PATH="${AGENTS_DIR}/${SERVICE_LABEL}.plist"
    TMP_PLIST="${PLIST_PATH}.tmp.$$"
    trap 'rm -f "${TMP_PLIST}"' EXIT

    cat > "${TMP_PLIST}" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>$(xml_escape "${SERVICE_LABEL}")</string>

  <key>ProgramArguments</key>
  <array>
    <string>$(xml_escape "${AGENT_BIN}")</string>
    <string>serve</string>
    <string>--config-dir</string>
    <string>$(xml_escape "${CONFIG_DIR}")</string>
  </array>

  <key>WorkingDirectory</key>
  <string>$(xml_escape "${HOME}")</string>

  <key>RunAtLoad</key>
  <true/>

  <key>KeepAlive</key>
  <true/>

  <key>AbandonProcessGroup</key>
  <true/>

  <key>ThrottleInterval</key>
  <integer>3</integer>

  <key>ProcessType</key>
  <string>Interactive</string>

  <key>StandardOutPath</key>
  <string>$(xml_escape "${LOG_DIR}/agent-server.log")</string>

  <key>StandardErrorPath</key>
  <string>$(xml_escape "${LOG_DIR}/agent-server.log")</string>

  <key>EnvironmentVariables</key>
  <dict>
    <key>HOME</key>
    <string>$(xml_escape "${HOME}")</string>
    <key>PATH</key>
    <string>$(xml_escape "${EFFECTIVE_PATH}")</string>
    <key>LANG</key>
    <string>$(xml_escape "${LANG:-en_US.UTF-8}")</string>
  </dict>
</dict>
</plist>
EOF

    plutil -lint "${TMP_PLIST}" >/dev/null
    chmod 0644 "${TMP_PLIST}"
    mv -f "${TMP_PLIST}" "${PLIST_PATH}"
    trap - EXIT

    echo "Installed macOS LaunchAgent:"
    echo "  Label:      ${SERVICE_LABEL}"
    echo "  Plist:      ${PLIST_PATH}"
    echo "  Binary:     ${AGENT_BIN}"
    echo "  Config dir: ${CONFIG_DIR}"
    echo "  Log file:   ${LOG_DIR}/agent-server.log"

    if [[ "${DO_START}" == "1" ]]; then
      echo
      "${SCRIPT_DIR}/update-agent.sh" \
        --no-build \
        --delay "${DELAY_SEC}" \
        --bin "${AGENT_BIN}" \
        --config-dir "${CONFIG_DIR}" \
        --log-dir "${LOG_DIR}" \
        --label "${SERVICE_LABEL}"
    else
      echo
      echo "Service written (--no-start). Start/restart independently with:"
      echo "  ${SCRIPT_DIR}/update-agent.sh --no-build --label ${SERVICE_LABEL}"
    fi
    ;;

  Linux)
    UNIT_DIR="${HOME}/.config/systemd/user"
    mkdir -p "${UNIT_DIR}"
    UNIT_PATH="${UNIT_DIR}/${SERVICE_NAME}.service"
    TMP_UNIT="${UNIT_PATH}.tmp.$$"
    trap 'rm -f "${TMP_UNIT}"' EXIT

    cat > "${TMP_UNIT}" <<EOF
[Unit]
Description=Hydra Agent Server
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
WorkingDirectory=%h
Environment="HOME=$(systemd_escape "${HOME}")"
Environment="PATH=$(systemd_escape "${EFFECTIVE_PATH}")"
Environment="LANG=$(systemd_escape "${LANG:-C.UTF-8}")"
ExecStart="$(systemd_escape "${AGENT_BIN}")" serve --config-dir "$(systemd_escape "${CONFIG_DIR}")"
KillMode=process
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
    echo "  Binary:     ${AGENT_BIN}"
    echo "  Config dir: ${CONFIG_DIR}"

    if [[ "${DO_START}" == "1" ]]; then
      echo
      "${SCRIPT_DIR}/update-agent.sh" \
        --no-build \
        --delay "${DELAY_SEC}" \
        --bin "${AGENT_BIN}" \
        --config-dir "${CONFIG_DIR}" \
        --log-dir "${LOG_DIR}" \
        --service "${SERVICE_NAME}"
    else
      echo
      echo "Service enabled (--no-start). Start/restart independently with:"
      echo "  ${SCRIPT_DIR}/update-agent.sh --no-build --service ${SERVICE_NAME}"
    fi
    ;;

  *)
    echo "Error: unsupported OS '${OS_NAME}' (supported: Darwin, Linux)" >&2
    exit 1
    ;;
esac

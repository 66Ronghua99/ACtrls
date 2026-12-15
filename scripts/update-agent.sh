#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"

OS_NAME="$(uname -s)"
AGENT_BIN="${AGENT_BIN:-${ROOT_DIR}/bin/agent-server}"
CONFIG_DIR="${CONFIG_DIR:-${HOME}/.actrl}"
LOG_DIR="${LOG_DIR:-${CONFIG_DIR}/logs}"
SERVICE_LABEL="${SERVICE_LABEL:-com.actrls.agent}"
SERVICE_NAME="${SERVICE_NAME:-actrls-agent}"
DELAY_SEC="${DELAY_SEC:-3}"
DO_BUILD=1
AUTO_INSTALL=0
ENABLE_ROLLBACK=1

usage() {
  cat <<EOF
Usage: $(basename "$0") [options]

Build agent-server atomically and trigger an independent, detached service restart
that survives parent ACP/session termination (macOS launchd & Linux systemd --user).

Options:
  --no-build          Skip go build; restart/migrate service with existing binary
  --delay <sec>       Seconds to wait before restarting (default: ${DELAY_SEC})
  --install           Auto-install launchd/systemd service if not installed yet
  --no-rollback       Disable automatic rollback to .bak if new binary fails health check
  --bin <path>        Path to agent-server binary (default: ${AGENT_BIN})
  --config-dir <dir>  Agent config directory (default: ${CONFIG_DIR})
  --log-dir <dir>     Log directory (default: ${LOG_DIR})
  --label <label>     macOS launchd label (default: ${SERVICE_LABEL})
  --service <name>    Linux systemd user service name (default: ${SERVICE_NAME})
  -h, --help          Show this help message
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --no-build)
      DO_BUILD=0
      shift
      ;;
    --delay)
      DELAY_SEC="${2:?missing value for --delay}"
      shift 2
      ;;
    --install)
      AUTO_INSTALL=1
      shift
      ;;
    --no-rollback)
      ENABLE_ROLLBACK=0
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

if [[ ! -f "${CONFIG_DIR}/config.yaml" || ! -f "${CONFIG_DIR}/machine.key" ]]; then
  echo "Error: enrolled config not found in ${CONFIG_DIR} (need config.yaml and machine.key)." >&2
  exit 1
fi

# Verify service is installed before modifying binaries or scheduling restart.
case "${OS_NAME}" in
  Darwin)
    PLIST_PATH="${HOME}/Library/LaunchAgents/${SERVICE_LABEL}.plist"
    if [[ ! -f "${PLIST_PATH}" ]]; then
      if [[ "${AUTO_INSTALL}" == "1" ]]; then
        "${SCRIPT_DIR}/install-agent-service.sh" --no-start --bin "${AGENT_BIN}" --config-dir "${CONFIG_DIR}" --log-dir "${LOG_DIR}" --label "${SERVICE_LABEL}"
      else
        echo "Error: LaunchAgent plist not found at ${PLIST_PATH}" >&2
        echo "Run first: ${SCRIPT_DIR}/install-agent-service.sh --no-start" >&2
        exit 1
      fi
    fi
    ;;
  Linux)
    UNIT_PATH="${HOME}/.config/systemd/user/${SERVICE_NAME}.service"
    if [[ ! -f "${UNIT_PATH}" ]]; then
      if [[ "${AUTO_INSTALL}" == "1" ]]; then
        "${SCRIPT_DIR}/install-agent-service.sh" --no-start --bin "${AGENT_BIN}" --config-dir "${CONFIG_DIR}" --log-dir "${LOG_DIR}" --service "${SERVICE_NAME}"
      else
        echo "Error: systemd user unit not found at ${UNIT_PATH}" >&2
        echo "Run first: ${SCRIPT_DIR}/install-agent-service.sh --no-start" >&2
        exit 1
      fi
    fi
    ;;
  *)
    echo "Error: unsupported OS '${OS_NAME}' (supported: Darwin, Linux)" >&2
    exit 1
    ;;
esac

BACKUP_READY=0
if [[ "${DO_BUILD}" == "1" ]]; then
  mkdir -p "$(dirname "${AGENT_BIN}")"
  TMP_BIN="${AGENT_BIN}.new.$$"
  trap 'rm -f "${TMP_BIN}"' EXIT

  echo "Building new agent-server binary..."
  (cd "${ROOT_DIR}" && go build -o "${TMP_BIN}" ./cmd/agent-server)
  chmod 0755 "${TMP_BIN}"

  # Smoke-check that the compiled binary executes on this host before swapping.
  if ! "${TMP_BIN}" serve -h >/dev/null 2>&1; then
    echo "Error: newly built binary failed startup smoke check (${TMP_BIN} serve -h)" >&2
    exit 1
  fi

  if [[ -f "${AGENT_BIN}" ]]; then
    cp -pf "${AGENT_BIN}" "${AGENT_BIN}.bak"
    BACKUP_READY=1
  fi

  mv -f "${TMP_BIN}" "${AGENT_BIN}"
  trap - EXIT
  echo "Atomically updated ${AGENT_BIN}"
else
  if [[ ! -x "${AGENT_BIN}" ]]; then
    echo "Error: executable agent-server binary not found at ${AGENT_BIN}" >&2
    exit 1
  fi
  if [[ -f "${AGENT_BIN}.bak" ]]; then
    BACKUP_READY=1
  fi
fi

mkdir -p "${LOG_DIR}"
chmod 0700 "${LOG_DIR}"
UPDATE_LOG="${LOG_DIR}/update-agent.log"

CAN_ROLLBACK=0
if [[ "${ENABLE_ROLLBACK}" == "1" && "${BACKUP_READY}" == "1" ]]; then
  CAN_ROLLBACK=1
fi

case "${OS_NAME}" in
  Darwin)
    UID_NUM="$(id -u)"
    RESTART_LABEL="${SERVICE_LABEL}.restart"
    HELPER_SCRIPT="${LOG_DIR}/${RESTART_LABEL}.sh"
    RESTART_PLIST="${LOG_DIR}/${RESTART_LABEL}.plist"

    cat > "${HELPER_SCRIPT}" <<EOF
#!/usr/bin/env bash
set -uo pipefail

UID_NUM=$(printf '%q' "${UID_NUM}")
SERVICE_LABEL=$(printf '%q' "${SERVICE_LABEL}")
RESTART_LABEL=$(printf '%q' "${RESTART_LABEL}")
PLIST_PATH=$(printf '%q' "${PLIST_PATH}")
RESTART_PLIST=$(printf '%q' "${RESTART_PLIST}")
HELPER_SCRIPT=$(printf '%q' "${HELPER_SCRIPT}")
AGENT_BIN=$(printf '%q' "${AGENT_BIN}")
UPDATE_LOG=$(printf '%q' "${UPDATE_LOG}")
DELAY_SEC=$(printf '%q' "${DELAY_SEC}")
CAN_ROLLBACK=$(printf '%q' "${CAN_ROLLBACK}")
DOMAIN="gui/\${UID_NUM}"
TARGET="\${DOMAIN}/\${SERVICE_LABEL}"

log() {
  printf '[%s] %s\n' "\$(date '+%Y-%m-%d %H:%M:%S')" "\$*" >> "\${UPDATE_LOG}"
}

cleanup() {
  rm -f "\${RESTART_PLIST}" "\${HELPER_SCRIPT}"
  /bin/launchctl bootout "\${DOMAIN}/\${RESTART_LABEL}" >/dev/null 2>&1 || true
}
trap cleanup EXIT

stop_legacy_unmanaged() {
  local pids=()
  local pid cmd
  while IFS= read -r pid; do
    [[ -z "\${pid}" || "\${pid}" == "\$\$" || "\${pid}" == "\${PPID}" ]] && continue
    cmd="\$(/bin/ps -o args= -p "\${pid}" 2>/dev/null || true)"
    case "\${cmd}" in
      *agent-server\ serve*|*agent-server\ *\ serve*)
        pids+=("\${pid}")
        ;;
    esac
  done < <(/usr/bin/pgrep -u "\${UID_NUM}" -f 'agent-server.*serve' 2>/dev/null || true)

  if [[ \${#pids[@]} -eq 0 ]]; then
    return 0
  fi

  log "Stopping legacy unmanaged agent-server PID(s): \${pids[*]}"
  kill -TERM "\${pids[@]}" 2>/dev/null || true
  for _ in \$(seq 1 40); do
    local alive=0
    for pid in "\${pids[@]}"; do
      if kill -0 "\${pid}" 2>/dev/null; then
        alive=1
        break
      fi
    done
    if [[ "\${alive}" == "0" ]]; then
      return 0
    fi
    sleep 0.2
  done
  log "Legacy PID(s) still running after 8s; sending SIGKILL"
  kill -KILL "\${pids[@]}" 2>/dev/null || true
  sleep 0.5
}

get_running_pid() {
  local out pid
  out="\$(/bin/launchctl print "\${TARGET}" 2>/dev/null || true)"
  if [[ "\${out}" != *"state = running"* ]]; then
    return 1
  fi
  pid="\$(printf '%s\n' "\${out}" | /usr/bin/awk '/^[[:space:]]*pid = [0-9]+/ {print \$3; exit}')"
  if [[ -n "\${pid}" ]] && kill -0 "\${pid}" 2>/dev/null; then
    printf '%s' "\${pid}"
    return 0
  fi
  return 1
}

verify_stable_running() {
  sleep 2
  local pid1 pid2
  pid1="\$(get_running_pid)" || return 1
  sleep 2
  pid2="\$(get_running_pid)" || return 1
  [[ -n "\${pid1}" && "\${pid1}" == "\${pid2}" ]] && printf '%s' "\${pid2}"
}

migrate_plist_abandon_process_group() {
  [[ -f "\${PLIST_PATH}" ]] || return 1
  if /usr/bin/grep -q '<key>AbandonProcessGroup</key>' "\${PLIST_PATH}" 2>/dev/null; then
    return 1
  fi
  local tmp_plist="\${PLIST_PATH}.migrate.\$\$"
  if ! cp -pf "\${PLIST_PATH}" "\${tmp_plist}"; then
    rm -f "\${tmp_plist}"
    log "WARN: failed copying \${PLIST_PATH} for AbandonProcessGroup migration"
    return 1
  fi
  if ! /usr/libexec/PlistBuddy -c "Add :AbandonProcessGroup bool true" "\${tmp_plist}" >> "\${UPDATE_LOG}" 2>&1 \
     && ! /usr/libexec/PlistBuddy -c "Set :AbandonProcessGroup true" "\${tmp_plist}" >> "\${UPDATE_LOG}" 2>&1; then
    rm -f "\${tmp_plist}"
    log "WARN: PlistBuddy failed adding AbandonProcessGroup to \${PLIST_PATH}"
    return 1
  fi
  if ! /usr/bin/plutil -lint "\${tmp_plist}" >/dev/null 2>&1; then
    rm -f "\${tmp_plist}"
    log "WARN: plutil -lint failed after patching \${PLIST_PATH}; leaving original untouched"
    return 1
  fi
  if ! mv -f "\${tmp_plist}" "\${PLIST_PATH}"; then
    rm -f "\${tmp_plist}"
    log "WARN: failed atomically replacing \${PLIST_PATH}"
    return 1
  fi
  log "Migrated \${PLIST_PATH}: added AbandonProcessGroup=true"
  return 0
}

log "Detached launchd updater started (delay=\${DELAY_SEC}s, target=\${TARGET})"
if (( DELAY_SEC > 0 )); then
  sleep "\${DELAY_SEC}"
fi

if migrate_plist_abandon_process_group; then
  if /bin/launchctl print "\${TARGET}" >/dev/null 2>&1; then
    log "Reloading \${TARGET} via bootout/bootstrap to apply AbandonProcessGroup=true"
    /bin/launchctl bootout "\${TARGET}" >> "\${UPDATE_LOG}" 2>&1 || true
    for _ in \$(seq 1 25); do
      if ! /bin/launchctl print "\${TARGET}" >/dev/null 2>&1; then
        break
      fi
      sleep 0.2
    done
  else
    stop_legacy_unmanaged
  fi
  log "Bootstrapping migrated launchd service from \${PLIST_PATH}"
  if ! /bin/launchctl bootstrap "\${DOMAIN}" "\${PLIST_PATH}" >> "\${UPDATE_LOG}" 2>&1; then
    sleep 1
    if ! /bin/launchctl bootstrap "\${DOMAIN}" "\${PLIST_PATH}" >> "\${UPDATE_LOG}" 2>&1; then
      log "Bootstrap returned non-zero; attempting kickstart fallback"
      /bin/launchctl kickstart -k -p "\${TARGET}" >> "\${UPDATE_LOG}" 2>&1 || true
    fi
  fi
elif /bin/launchctl print "\${TARGET}" >/dev/null 2>&1; then
  log "Kickstarting managed launchd service \${TARGET}"
  /bin/launchctl kickstart -k -p "\${TARGET}" >> "\${UPDATE_LOG}" 2>&1 || true
else
  stop_legacy_unmanaged
  log "Bootstrapping launchd service from \${PLIST_PATH}"
  if ! /bin/launchctl bootstrap "\${DOMAIN}" "\${PLIST_PATH}" >> "\${UPDATE_LOG}" 2>&1; then
    log "Bootstrap returned non-zero; attempting kickstart fallback"
    /bin/launchctl kickstart -k -p "\${TARGET}" >> "\${UPDATE_LOG}" 2>&1 || true
  fi
fi

if NEW_PID="\$(verify_stable_running)"; then
  log "SUCCESS: \${TARGET} is running healthy (pid=\${NEW_PID})"
  exit 0
fi

log "ERROR: \${TARGET} failed startup health check"
if [[ "\${CAN_ROLLBACK}" == "1" && -x "\${AGENT_BIN}.bak" ]]; then
  log "ROLLBACK: atomically restoring \${AGENT_BIN}.bak -> \${AGENT_BIN}"
  if cp -pf "\${AGENT_BIN}.bak" "\${AGENT_BIN}.rollback.\$\$" && mv -f "\${AGENT_BIN}.rollback.\$\$" "\${AGENT_BIN}"; then
    /bin/launchctl kickstart -k -p "\${TARGET}" >> "\${UPDATE_LOG}" 2>&1 || true
    if RB_PID="\$(verify_stable_running)"; then
      log "ROLLBACK SUCCEEDED: \${TARGET} running previous binary (pid=\${RB_PID})"
      exit 0
    fi
  fi
  log "CRITICAL: rollback binary also failed health check"
fi
exit 1
EOF
    chmod 0700 "${HELPER_SCRIPT}"

    cat > "${RESTART_PLIST}" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>$(xml_escape "${RESTART_LABEL}")</string>
  <key>ProgramArguments</key>
  <array>
    <string>/bin/bash</string>
    <string>$(xml_escape "${HELPER_SCRIPT}")</string>
  </array>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <false/>
  <key>StandardOutPath</key>
  <string>$(xml_escape "${UPDATE_LOG}")</string>
  <key>StandardErrorPath</key>
  <string>$(xml_escape "${UPDATE_LOG}")</string>
</dict>
</plist>
EOF
    chmod 0600 "${RESTART_PLIST}"
    plutil -lint "${RESTART_PLIST}" >/dev/null

    /bin/launchctl bootout "gui/${UID_NUM}/${RESTART_LABEL}" >/dev/null 2>&1 || true
    /bin/launchctl bootstrap "gui/${UID_NUM}" "${RESTART_PLIST}"

    echo "Scheduled independent launchd restart job:"
    echo "  Job:        gui/${UID_NUM}/${RESTART_LABEL}"
    echo "  Target:     gui/${UID_NUM}/${SERVICE_LABEL}"
    echo "  Delay:      ${DELAY_SEC}s"
    echo "  Rollback:   $( [[ "${CAN_ROLLBACK}" == "1" ]] && echo "enabled (${AGENT_BIN}.bak)" || echo "disabled" )"
    echo "  Update log: ${UPDATE_LOG}"
    ;;

  Linux)
    HELPER_SCRIPT="${LOG_DIR}/${SERVICE_NAME}-restart.sh"
    UNIT_FILE="${SERVICE_NAME}.service"

    cat > "${HELPER_SCRIPT}" <<EOF
#!/usr/bin/env bash
set -uo pipefail

SERVICE_NAME=$(printf '%q' "${SERVICE_NAME}")
UNIT_FILE=$(printf '%q' "${UNIT_FILE}")
UNIT_PATH=$(printf '%q' "${UNIT_PATH}")
HELPER_SCRIPT=$(printf '%q' "${HELPER_SCRIPT}")
AGENT_BIN=$(printf '%q' "${AGENT_BIN}")
UPDATE_LOG=$(printf '%q' "${UPDATE_LOG}")
DELAY_SEC=$(printf '%q' "${DELAY_SEC}")
CAN_ROLLBACK=$(printf '%q' "${CAN_ROLLBACK}")
USE_INTERNAL_SLEEP="\${1:-0}"

log() {
  printf '[%s] %s\n' "\$(date '+%Y-%m-%d %H:%M:%S')" "\$*" >> "\${UPDATE_LOG}"
}

cleanup() {
  rm -f "\${HELPER_SCRIPT}"
}
trap cleanup EXIT

stop_legacy_unmanaged() {
  local uid_num="\$(id -u)"
  local pids=()
  local pid cmd
  while IFS= read -r pid; do
    [[ -z "\${pid}" || "\${pid}" == "\$\$" || "\${pid}" == "\${PPID}" ]] && continue
    cmd="\$(ps -o args= -p "\${pid}" 2>/dev/null || true)"
    case "\${cmd}" in
      *agent-server\ serve*|*agent-server\ *\ serve*)
        pids+=("\${pid}")
        ;;
    esac
  done < <(pgrep -u "\${uid_num}" -f 'agent-server.*serve' 2>/dev/null || true)

  if [[ \${#pids[@]} -eq 0 ]]; then
    return 0
  fi

  log "Stopping legacy unmanaged agent-server PID(s): \${pids[*]}"
  kill -TERM "\${pids[@]}" 2>/dev/null || true
  for _ in \$(seq 1 40); do
    local alive=0
    for pid in "\${pids[@]}"; do
      if kill -0 "\${pid}" 2>/dev/null; then
        alive=1
        break
      fi
    done
    if [[ "\${alive}" == "0" ]]; then
      return 0
    fi
    sleep 0.2
  done
  kill -KILL "\${pids[@]}" 2>/dev/null || true
  sleep 0.5
}

verify_stable_active() {
  sleep 2
  systemctl --user is-active --quiet "\${UNIT_FILE}" || return 1
  local pid1 pid2
  pid1="\$(systemctl --user show -p MainPID --value "\${UNIT_FILE}" 2>/dev/null || true)"
  [[ -n "\${pid1}" && "\${pid1}" != "0" ]] || return 1
  sleep 2
  systemctl --user is-active --quiet "\${UNIT_FILE}" || return 1
  pid2="\$(systemctl --user show -p MainPID --value "\${UNIT_FILE}" 2>/dev/null || true)"
  [[ "\${pid1}" == "\${pid2}" ]] && printf '%s' "\${pid2}"
}

migrate_unit_kill_mode() {
  [[ -f "\${UNIT_PATH}" ]] || return 0
  if grep -Eq '^KillMode=process$' "\${UNIT_PATH}" 2>/dev/null; then
    return 0
  fi
  local tmp_unit="\${UNIT_PATH}.migrate.\$\$"
  if ! cp -pf "\${UNIT_PATH}" "\${tmp_unit}"; then
    rm -f "\${tmp_unit}"
    log "WARN: failed copying \${UNIT_PATH} for KillMode=process migration"
    return 1
  fi
  if awk '
BEGIN { in_svc = 0; inserted = 0 }
/^\[Service\][ \t\r]*$/ {
  in_svc = 1
  print
  if (!inserted) {
    print "KillMode=process"
    inserted = 1
  }
  next
}
/^\[.*\][ \t\r]*$/ {
  in_svc = 0
  print
  next
}
in_svc && /^[ \t\r]*KillMode=/ {
  next
}
{ print }
END {
  if (!inserted) {
    exit 1
  }
}
' "\${UNIT_PATH}" > "\${tmp_unit}"; then
    if mv -f "\${tmp_unit}" "\${UNIT_PATH}"; then
      log "Migrated \${UNIT_PATH}: added KillMode=process"
      return 0
    fi
  fi
  rm -f "\${tmp_unit}"
  log "WARN: failed migrating \${UNIT_PATH} to KillMode=process; leaving original untouched"
  return 1
}

log "Detached systemd updater started (delay=\${DELAY_SEC}s, unit=\${UNIT_FILE})"
if [[ "\${USE_INTERNAL_SLEEP}" == "1" ]] && (( DELAY_SEC > 0 )); then
  sleep "\${DELAY_SEC}"
fi

if ! systemctl --user is-active --quiet "\${UNIT_FILE}"; then
  stop_legacy_unmanaged
fi

migrate_unit_kill_mode || true
systemctl --user daemon-reload >> "\${UPDATE_LOG}" 2>&1 || true
systemctl --user restart "\${UNIT_FILE}" >> "\${UPDATE_LOG}" 2>&1 || true

if NEW_PID="\$(verify_stable_active)"; then
  log "SUCCESS: \${UNIT_FILE} is active (pid=\${NEW_PID})"
  exit 0
fi

log "ERROR: \${UNIT_FILE} failed startup health check"
if [[ "\${CAN_ROLLBACK}" == "1" && -x "\${AGENT_BIN}.bak" ]]; then
  log "ROLLBACK: atomically restoring \${AGENT_BIN}.bak -> \${AGENT_BIN}"
  if cp -pf "\${AGENT_BIN}.bak" "\${AGENT_BIN}.rollback.\$\$" && mv -f "\${AGENT_BIN}.rollback.\$\$" "\${AGENT_BIN}"; then
    systemctl --user restart "\${UNIT_FILE}" >> "\${UPDATE_LOG}" 2>&1 || true
    if RB_PID="\$(verify_stable_active)"; then
      log "ROLLBACK SUCCEEDED: \${UNIT_FILE} running previous binary (pid=\${RB_PID})"
      exit 0
    fi
  fi
  log "CRITICAL: rollback binary also failed health check"
fi
exit 1
EOF
    chmod 0700 "${HELPER_SCRIPT}"

    if command -v systemd-run >/dev/null 2>&1; then
      UNIT_JOB="actrls-agent-restart-$(date +%s)"
      systemd-run --user --on-active="${DELAY_SEC}s" --unit="${UNIT_JOB}" --collect "${HELPER_SCRIPT}" 0 >/dev/null
      echo "Scheduled independent systemd-run restart job:"
      echo "  Job:        ${UNIT_JOB}.timer"
    else
      setsid -f "${HELPER_SCRIPT}" 1 </dev/null >>"${UPDATE_LOG}" 2>&1
      echo "Scheduled detached setsid restart helper:"
    fi
    echo "  Target:     ${UNIT_FILE}"
    echo "  Delay:      ${DELAY_SEC}s"
    echo "  Rollback:   $( [[ "${CAN_ROLLBACK}" == "1" ]] && echo "enabled (${AGENT_BIN}.bak)" || echo "disabled" )"
    echo "  Update log: ${UPDATE_LOG}"
    ;;
esac

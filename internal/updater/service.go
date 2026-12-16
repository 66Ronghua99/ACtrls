package updater

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type scriptHooks struct {
	launchctlBin     string
	plistBuddyBin    string
	plutilBin        string
	systemctlBin     string
	curlBin          string
	awkBin           string
	unitPath         string
	checkIntervalSec int
	uid              int
}

func defaultScriptHooks() scriptHooks {
	return scriptHooks{
		launchctlBin:     "/bin/launchctl",
		plistBuddyBin:    "/usr/libexec/PlistBuddy",
		plutilBin:        "/usr/bin/plutil",
		systemctlBin:     "systemctl",
		curlBin:          "curl",
		awkBin:           "/usr/bin/awk",
		checkIntervalSec: 2,
		uid:              os.Getuid(),
	}
}

const (
	legacyHubLabel     = "com.actrls.hub"
	legacyAgentLabel   = "com.actrls.agent"
	legacyHubService   = "actrls-hub"
	legacyAgentService = "actrls-agent"
)

func (u *Updater) legacyDefaultLabel() string {
	if u.opts.Role == RoleHub && u.serviceLabel == DefaultHubLabel {
		return legacyHubLabel
	}
	if u.opts.Role == RoleAgent && u.serviceLabel == DefaultAgentLabel {
		return legacyAgentLabel
	}
	return ""
}

func (u *Updater) legacyDefaultService() string {
	if u.opts.Role == RoleHub && u.serviceName == DefaultHubService {
		return legacyHubService
	}
	if u.opts.Role == RoleAgent && u.serviceName == DefaultAgentService {
		return legacyAgentService
	}
	return ""
}

func darwinPlistInstalled(home, label string) (string, bool) {
	plistPath := filepath.Join(home, "Library", "LaunchAgents", label+".plist")
	info, err := os.Stat(plistPath)
	return plistPath, err == nil && info.Mode().IsRegular()
}

func linuxUnitInstalled(unitFile string, systemMode bool) bool {
	if systemMode {
		for _, candidate := range []string{
			filepath.Join("/etc/systemd/system", unitFile),
			filepath.Join("/lib/systemd/system", unitFile),
			filepath.Join("/usr/lib/systemd/system", unitFile),
		} {
			if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
				return true
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		return exec.CommandContext(ctx, "systemctl", "cat", unitFile).Run() == nil
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		unitPath := filepath.Join(home, ".config", "systemd", "user", unitFile)
		if info, statErr := os.Stat(unitPath); statErr == nil && info.Mode().IsRegular() {
			return true
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "systemctl", "--user", "cat", unitFile).Run() == nil
}

// resolveInstalledService verifies that the configured OS service is installed.
// When using the default Hydra service identifiers on an upgraded host that still
// runs the legacy ACtrls LaunchAgent/systemd unit, it falls back cleanly to that
// installed legacy service so self-updates keep working without interruption.
func (u *Updater) resolveInstalledService() (label, serviceName string, ok bool, reason string) {
	label = u.serviceLabel
	serviceName = u.serviceName
	switch targetOS() {
	case "darwin":
		home, err := os.UserHomeDir()
		if err != nil || strings.TrimSpace(home) == "" {
			return label, serviceName, false, "could not resolve home directory to check LaunchAgent plist"
		}
		plistPath, installed := darwinPlistInstalled(home, label)
		if installed {
			return label, serviceName, true, ""
		}
		if leg := u.legacyDefaultLabel(); leg != "" {
			if _, legInstalled := darwinPlistInstalled(home, leg); legInstalled {
				return leg, serviceName, true, ""
			}
		}
		return label, serviceName, false, fmt.Sprintf("macOS LaunchAgent plist not found at %s; install the service first with %s", plistPath, u.installScriptHint())

	case "linux":
		unitFile := serviceName + ".service"
		if linuxUnitInstalled(unitFile, u.opts.SystemdSystem) {
			return label, serviceName, true, ""
		}
		if leg := u.legacyDefaultService(); leg != "" {
			if linuxUnitInstalled(leg+".service", u.opts.SystemdSystem) {
				return label, leg, true, ""
			}
		}
		scope := "user"
		if u.opts.SystemdSystem {
			scope = "system"
		}
		return label, serviceName, false, fmt.Sprintf("Linux systemd %s unit %s not found; install the service first with %s", scope, unitFile, u.installScriptHint())

	default:
		return label, serviceName, false, fmt.Sprintf("self-update is only supported on macOS (launchd) and Linux (systemd), got %s", runtime.GOOS)
	}
}

func (u *Updater) checkServiceInstalled() (bool, string) {
	_, _, ok, reason := u.resolveInstalledService()
	return ok, reason
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func xmlEscape(s string) string {
	r := strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
		`"`, "&quot;",
		"'", "&apos;",
	)
	return r.Replace(s)
}

func delaySeconds(d time.Duration) int {
	if d <= 0 {
		return 0
	}
	secs := int(d / time.Second)
	if d%time.Second != 0 {
		secs++
	}
	return secs
}

func renderDarwinRestartScript(plan RestartPlan, restartLabel, plistPath, restartPlistPath, helperScriptPath string, hooks scriptHooks) string {
	var b strings.Builder
	b.WriteString("#!/usr/bin/env bash\n")
	b.WriteString("set -uo pipefail\n\n")
	fmt.Fprintf(&b, "UID_NUM=%s\n", shellQuote(strconv.Itoa(hooks.uid)))
	fmt.Fprintf(&b, "SERVICE_LABEL=%s\n", shellQuote(plan.ServiceLabel))
	fmt.Fprintf(&b, "RESTART_LABEL=%s\n", shellQuote(restartLabel))
	fmt.Fprintf(&b, "PLIST_PATH=%s\n", shellQuote(plistPath))
	fmt.Fprintf(&b, "RESTART_PLIST=%s\n", shellQuote(restartPlistPath))
	fmt.Fprintf(&b, "HELPER_SCRIPT=%s\n", shellQuote(helperScriptPath))
	fmt.Fprintf(&b, "BINARY_PATH=%s\n", shellQuote(plan.BinaryPath))
	fmt.Fprintf(&b, "BACKUP_PATH=%s\n", shellQuote(plan.BackupPath))
	fmt.Fprintf(&b, "COMPANION_PATH=%s\n", shellQuote(plan.CompanionPath))
	fmt.Fprintf(&b, "COMPANION_BACKUP_PATH=%s\n", shellQuote(plan.CompanionBackupPath))
	fmt.Fprintf(&b, "HEALTH_URL=%s\n", shellQuote(plan.HealthURL))
	fmt.Fprintf(&b, "UPDATE_LOG=%s\n", shellQuote(plan.LogPath))
	fmt.Fprintf(&b, "DELAY_SEC=%s\n", shellQuote(strconv.Itoa(delaySeconds(plan.Delay))))
	fmt.Fprintf(&b, "CHECK_INTERVAL_SEC=%s\n", shellQuote(strconv.Itoa(hooks.checkIntervalSec)))
	fmt.Fprintf(&b, "LAUNCHCTL=%s\n", shellQuote(hooks.launchctlBin))
	fmt.Fprintf(&b, "CURL=%s\n", shellQuote(hooks.curlBin))
	fmt.Fprintf(&b, "AWK=%s\n", shellQuote(hooks.awkBin))
	if plan.PreserveDetachedChildren {
		plistBuddyBin := strings.TrimSpace(hooks.plistBuddyBin)
		if plistBuddyBin == "" {
			plistBuddyBin = "/usr/libexec/PlistBuddy"
		}
		plutilBin := strings.TrimSpace(hooks.plutilBin)
		if plutilBin == "" {
			plutilBin = "/usr/bin/plutil"
		}
		fmt.Fprintf(&b, "PLIST_BUDDY=%s\n", shellQuote(plistBuddyBin))
		fmt.Fprintf(&b, "PLUTIL=%s\n", shellQuote(plutilBin))
	}
	b.WriteString(`DOMAIN="gui/${UID_NUM}"
TARGET="${DOMAIN}/${SERVICE_LABEL}"

log() {
  printf '[%s] %s\n' "$(date '+%Y-%m-%d %H:%M:%S')" "$*" >> "${UPDATE_LOG}"
}

cleanup() {
  rm -f "${RESTART_PLIST}" "${HELPER_SCRIPT}"
  "${LAUNCHCTL}" bootout "${DOMAIN}/${RESTART_LABEL}" >/dev/null 2>&1 || true
}
trap cleanup EXIT

get_running_pid() {
  local out pid
  out="$("${LAUNCHCTL}" print "${TARGET}" 2>/dev/null || true)"
  if [[ "${out}" != *"state = running"* ]]; then
    return 1
  fi
  pid="$(printf '%s\n' "${out}" | "${AWK}" '/^[[:space:]]*pid = [0-9]+/ {print $3; exit}')"
  if [[ -n "${pid}" ]] && kill -0 "${pid}" 2>/dev/null; then
    printf '%s' "${pid}"
    return 0
  fi
  return 1
}

check_health_url() {
  if [[ -z "${HEALTH_URL}" ]]; then
    return 0
  fi
  "${CURL}" -fsS --max-time 3 "${HEALTH_URL}" >/dev/null 2>&1
}

verify_stable_running() {
  if (( CHECK_INTERVAL_SEC > 0 )); then
    sleep "${CHECK_INTERVAL_SEC}"
  fi
  local pid1 pid2
  pid1="$(get_running_pid)" || return 1
  check_health_url || return 1
  if (( CHECK_INTERVAL_SEC > 0 )); then
    sleep "${CHECK_INTERVAL_SEC}"
  fi
  pid2="$(get_running_pid)" || return 1
  check_health_url || return 1
  [[ -n "${pid1}" && "${pid1}" == "${pid2}" ]] && printf '%s' "${pid2}"
}

restore_backup() {
  local src="$1"
  local dst="$2"
  [[ -n "${src}" && -n "${dst}" && -f "${src}" ]] || return 1
  local tmp="${dst}.rollback.$$"
  if cp -pf "${src}" "${tmp}" && chmod 0755 "${tmp}" && mv -f "${tmp}" "${dst}"; then
    return 0
  fi
  rm -f "${tmp}"
  return 1
}
`)
	if plan.PreserveDetachedChildren {
		b.WriteString(`
migrate_plist_abandon_process_group() {
  [[ -f "${PLIST_PATH}" ]] || return 1
  if grep -q '<key>AbandonProcessGroup</key>' "${PLIST_PATH}" 2>/dev/null; then
    return 1
  fi
  local tmp_plist="${PLIST_PATH}.migrate.$$"
  if ! cp -pf "${PLIST_PATH}" "${tmp_plist}"; then
    rm -f "${tmp_plist}"
    log "WARN: failed copying ${PLIST_PATH} for AbandonProcessGroup migration"
    return 1
  fi
  if ! "${PLIST_BUDDY}" -c "Add :AbandonProcessGroup bool true" "${tmp_plist}" >> "${UPDATE_LOG}" 2>&1 \
     && ! "${PLIST_BUDDY}" -c "Set :AbandonProcessGroup true" "${tmp_plist}" >> "${UPDATE_LOG}" 2>&1; then
    rm -f "${tmp_plist}"
    log "WARN: PlistBuddy failed adding AbandonProcessGroup to ${PLIST_PATH}"
    return 1
  fi
  if ! "${PLUTIL}" -lint "${tmp_plist}" >/dev/null 2>&1; then
    rm -f "${tmp_plist}"
    log "WARN: plutil -lint failed after patching ${PLIST_PATH}; leaving original untouched"
    return 1
  fi
  if ! mv -f "${tmp_plist}" "${PLIST_PATH}"; then
    rm -f "${tmp_plist}"
    log "WARN: failed atomically replacing ${PLIST_PATH}"
    return 1
  fi
  log "Migrated ${PLIST_PATH}: added AbandonProcessGroup=true"
  return 0
}

restart_target() {
  if migrate_plist_abandon_process_group; then
    if "${LAUNCHCTL}" print "${TARGET}" >/dev/null 2>&1; then
      log "Reloading ${TARGET} via bootout/bootstrap to apply AbandonProcessGroup=true"
      "${LAUNCHCTL}" bootout "${TARGET}" >> "${UPDATE_LOG}" 2>&1 || true
      for _ in $(seq 1 25); do
        if ! "${LAUNCHCTL}" print "${TARGET}" >/dev/null 2>&1; then
          break
        fi
        sleep 0.2
      done
    fi
    log "Bootstrapping migrated launchd service from ${PLIST_PATH}"
    if ! "${LAUNCHCTL}" bootstrap "${DOMAIN}" "${PLIST_PATH}" >> "${UPDATE_LOG}" 2>&1; then
      sleep 1
      if ! "${LAUNCHCTL}" bootstrap "${DOMAIN}" "${PLIST_PATH}" >> "${UPDATE_LOG}" 2>&1; then
        log "Bootstrap returned non-zero; attempting kickstart fallback"
        "${LAUNCHCTL}" kickstart -k -p "${TARGET}" >> "${UPDATE_LOG}" 2>&1 || true
      fi
    fi
    return 0
  fi
  if "${LAUNCHCTL}" print "${TARGET}" >/dev/null 2>&1; then
    log "Kickstarting managed launchd service ${TARGET}"
    "${LAUNCHCTL}" kickstart -k -p "${TARGET}" >> "${UPDATE_LOG}" 2>&1 || true
  else
    log "Bootstrapping launchd service from ${PLIST_PATH}"
    if ! "${LAUNCHCTL}" bootstrap "${DOMAIN}" "${PLIST_PATH}" >> "${UPDATE_LOG}" 2>&1; then
      log "Bootstrap returned non-zero; attempting kickstart fallback"
      "${LAUNCHCTL}" kickstart -k -p "${TARGET}" >> "${UPDATE_LOG}" 2>&1 || true
    fi
  fi
}
`)
	} else {
		b.WriteString(`
restart_target() {
  if "${LAUNCHCTL}" print "${TARGET}" >/dev/null 2>&1; then
    log "Kickstarting managed launchd service ${TARGET}"
    "${LAUNCHCTL}" kickstart -k -p "${TARGET}" >> "${UPDATE_LOG}" 2>&1 || true
  else
    log "Bootstrapping launchd service from ${PLIST_PATH}"
    if ! "${LAUNCHCTL}" bootstrap "${DOMAIN}" "${PLIST_PATH}" >> "${UPDATE_LOG}" 2>&1; then
      log "Bootstrap returned non-zero; attempting kickstart fallback"
      "${LAUNCHCTL}" kickstart -k -p "${TARGET}" >> "${UPDATE_LOG}" 2>&1 || true
    fi
  fi
}
`)
	}
	b.WriteString(`
log "Detached launchd self-updater started (delay=${DELAY_SEC}s, target=${TARGET})"
if (( DELAY_SEC > 0 )); then
  sleep "${DELAY_SEC}"
fi

restart_target

if NEW_PID="$(verify_stable_running)"; then
  log "SUCCESS: ${TARGET} is running healthy (pid=${NEW_PID})"
  exit 0
fi

log "ERROR: ${TARGET} failed startup health check"
if [[ -n "${BACKUP_PATH}" && -f "${BACKUP_PATH}" ]]; then
  log "ROLLBACK: atomically restoring ${BACKUP_PATH} -> ${BINARY_PATH}"
  if restore_backup "${BACKUP_PATH}" "${BINARY_PATH}"; then
    if [[ -n "${COMPANION_PATH}" && -n "${COMPANION_BACKUP_PATH}" && -f "${COMPANION_BACKUP_PATH}" ]]; then
      log "ROLLBACK: atomically restoring ${COMPANION_BACKUP_PATH} -> ${COMPANION_PATH}"
      restore_backup "${COMPANION_BACKUP_PATH}" "${COMPANION_PATH}" || log "WARN: failed restoring companion binary"
    fi
    restart_target
    if RB_PID="$(verify_stable_running)"; then
      log "ROLLBACK SUCCEEDED: ${TARGET} running previous binary (pid=${RB_PID})"
      exit 0
    fi
  fi
  log "CRITICAL: rollback binary also failed health check"
fi
exit 1
`)
	return b.String()
}

func renderDarwinRestartPlist(restartLabel, helperScriptPath, logPath string) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>%s</string>
  <key>ProgramArguments</key>
  <array>
    <string>/bin/bash</string>
    <string>%s</string>
  </array>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <false/>
  <key>StandardOutPath</key>
  <string>%s</string>
  <key>StandardErrorPath</key>
  <string>%s</string>
</dict>
</plist>
`, xmlEscape(restartLabel), xmlEscape(helperScriptPath), xmlEscape(logPath), xmlEscape(logPath))
}

func renderLinuxRestartScript(plan RestartPlan, helperScriptPath string, hooks scriptHooks) string {
	unitFile := plan.ServiceName + ".service"
	systemMode := "0"
	if plan.SystemdSystem {
		systemMode = "1"
	}

	var b strings.Builder
	b.WriteString("#!/usr/bin/env bash\n")
	b.WriteString("set -uo pipefail\n\n")
	fmt.Fprintf(&b, "UNIT_FILE=%s\n", shellQuote(unitFile))
	fmt.Fprintf(&b, "SYSTEMD_SYSTEM=%s\n", shellQuote(systemMode))
	fmt.Fprintf(&b, "HELPER_SCRIPT=%s\n", shellQuote(helperScriptPath))
	fmt.Fprintf(&b, "BINARY_PATH=%s\n", shellQuote(plan.BinaryPath))
	fmt.Fprintf(&b, "BACKUP_PATH=%s\n", shellQuote(plan.BackupPath))
	fmt.Fprintf(&b, "COMPANION_PATH=%s\n", shellQuote(plan.CompanionPath))
	fmt.Fprintf(&b, "COMPANION_BACKUP_PATH=%s\n", shellQuote(plan.CompanionBackupPath))
	fmt.Fprintf(&b, "HEALTH_URL=%s\n", shellQuote(plan.HealthURL))
	fmt.Fprintf(&b, "UPDATE_LOG=%s\n", shellQuote(plan.LogPath))
	fmt.Fprintf(&b, "DELAY_SEC=%s\n", shellQuote(strconv.Itoa(delaySeconds(plan.Delay))))
	fmt.Fprintf(&b, "CHECK_INTERVAL_SEC=%s\n", shellQuote(strconv.Itoa(hooks.checkIntervalSec)))
	fmt.Fprintf(&b, "SYSTEMCTL=%s\n", shellQuote(hooks.systemctlBin))
	fmt.Fprintf(&b, "CURL=%s\n", shellQuote(hooks.curlBin))
	if plan.PreserveDetachedChildren && !plan.SystemdSystem {
		if strings.TrimSpace(hooks.unitPath) != "" {
			fmt.Fprintf(&b, "UNIT_PATH=%s\n", shellQuote(hooks.unitPath))
		} else {
			b.WriteString("UNIT_PATH=\"${HOME}/.config/systemd/user/${UNIT_FILE}\"\n")
		}
	}
	b.WriteString(`USE_INTERNAL_SLEEP="${1:-0}"

log() {
  printf '[%s] %s\n' "$(date '+%Y-%m-%d %H:%M:%S')" "$*" >> "${UPDATE_LOG}"
}

cleanup() {
  rm -f "${HELPER_SCRIPT}"
}
trap cleanup EXIT

run_systemctl() {
  if [[ "${SYSTEMD_SYSTEM}" == "1" ]]; then
    "${SYSTEMCTL}" "$@"
  else
    "${SYSTEMCTL}" --user "$@"
  fi
}

check_health_url() {
  if [[ -z "${HEALTH_URL}" ]]; then
    return 0
  fi
  "${CURL}" -fsS --max-time 3 "${HEALTH_URL}" >/dev/null 2>&1
}

verify_stable_active() {
  if (( CHECK_INTERVAL_SEC > 0 )); then
    sleep "${CHECK_INTERVAL_SEC}"
  fi
  run_systemctl is-active --quiet "${UNIT_FILE}" || return 1
  local pid1 pid2
  pid1="$(run_systemctl show -p MainPID --value "${UNIT_FILE}" 2>/dev/null || true)"
  [[ -n "${pid1}" && "${pid1}" != "0" ]] || return 1
  check_health_url || return 1
  if (( CHECK_INTERVAL_SEC > 0 )); then
    sleep "${CHECK_INTERVAL_SEC}"
  fi
  run_systemctl is-active --quiet "${UNIT_FILE}" || return 1
  pid2="$(run_systemctl show -p MainPID --value "${UNIT_FILE}" 2>/dev/null || true)"
  check_health_url || return 1
  [[ "${pid1}" == "${pid2}" ]] && printf '%s' "${pid2}"
}

restore_backup() {
  local src="$1"
  local dst="$2"
  [[ -n "${src}" && -n "${dst}" && -f "${src}" ]] || return 1
  local tmp="${dst}.rollback.$$"
  if cp -pf "${src}" "${tmp}" && chmod 0755 "${tmp}" && mv -f "${tmp}" "${dst}"; then
    return 0
  fi
  rm -f "${tmp}"
  return 1
}
`)
	if plan.PreserveDetachedChildren && !plan.SystemdSystem {
		b.WriteString(`
migrate_unit_kill_mode() {
  [[ -f "${UNIT_PATH}" ]] || return 0
  if grep -Eq '^KillMode=process$' "${UNIT_PATH}" 2>/dev/null; then
    return 0
  fi
  local tmp_unit="${UNIT_PATH}.migrate.$$"
  if ! cp -pf "${UNIT_PATH}" "${tmp_unit}"; then
    rm -f "${tmp_unit}"
    log "WARN: failed copying ${UNIT_PATH} for KillMode=process migration"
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
' "${UNIT_PATH}" > "${tmp_unit}"; then
    if mv -f "${tmp_unit}" "${UNIT_PATH}"; then
      log "Migrated ${UNIT_PATH}: added KillMode=process"
      return 0
    fi
  fi
  rm -f "${tmp_unit}"
  log "WARN: failed migrating ${UNIT_PATH} to KillMode=process; leaving original untouched"
  return 1
}
`)
	}
	b.WriteString(`
log "Detached systemd self-updater started (delay=${DELAY_SEC}s, unit=${UNIT_FILE}, system=${SYSTEMD_SYSTEM})"
if [[ "${USE_INTERNAL_SLEEP}" == "1" ]] && (( DELAY_SEC > 0 )); then
  sleep "${DELAY_SEC}"
fi
`)
	if plan.PreserveDetachedChildren && !plan.SystemdSystem {
		b.WriteString("\nmigrate_unit_kill_mode || true\n")
	}
	b.WriteString(`
run_systemctl daemon-reload >> "${UPDATE_LOG}" 2>&1 || true
run_systemctl restart "${UNIT_FILE}" >> "${UPDATE_LOG}" 2>&1 || true

if NEW_PID="$(verify_stable_active)"; then
  log "SUCCESS: ${UNIT_FILE} is active (pid=${NEW_PID})"
  exit 0
fi

log "ERROR: ${UNIT_FILE} failed startup health check"
if [[ -n "${BACKUP_PATH}" && -f "${BACKUP_PATH}" ]]; then
  log "ROLLBACK: atomically restoring ${BACKUP_PATH} -> ${BINARY_PATH}"
  if restore_backup "${BACKUP_PATH}" "${BINARY_PATH}"; then
    if [[ -n "${COMPANION_PATH}" && -n "${COMPANION_BACKUP_PATH}" && -f "${COMPANION_BACKUP_PATH}" ]]; then
      log "ROLLBACK: atomically restoring ${COMPANION_BACKUP_PATH} -> ${COMPANION_PATH}"
      restore_backup "${COMPANION_BACKUP_PATH}" "${COMPANION_PATH}" || log "WARN: failed restoring companion binary"
    fi
    run_systemctl restart "${UNIT_FILE}" >> "${UPDATE_LOG}" 2>&1 || true
    if RB_PID="$(verify_stable_active)"; then
      log "ROLLBACK SUCCEEDED: ${UNIT_FILE} running previous binary (pid=${RB_PID})"
      exit 0
    fi
  fi
  log "CRITICAL: rollback binary also failed health check"
fi
exit 1
`)
	return b.String()
}

func scheduleDetachedRestart(ctx context.Context, plan RestartPlan) error {
	if err := validateServiceIdentifiers(plan.ServiceLabel, plan.ServiceName); err != nil {
		return err
	}
	if err := validateHealthURL(plan.HealthURL); err != nil {
		return err
	}

	logPath := strings.TrimSpace(plan.LogPath)
	if logPath == "" {
		logPath = filepath.Join(filepath.Dir(plan.BinaryPath), "self-update.log")
		plan.LogPath = logPath
	}
	logDir := filepath.Dir(logPath)
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		return fmt.Errorf("create log dir %s: %w", logDir, err)
	}

	hooks := defaultScriptHooks()

	switch targetOS() {
	case "darwin":
		return scheduleDarwinRestart(ctx, plan, logDir, hooks)
	case "linux":
		return scheduleLinuxRestart(ctx, plan, logDir, hooks)
	default:
		return fmt.Errorf("%w: unsupported OS %s", ErrNotSupported, runtime.GOOS)
	}
}

func scheduleDarwinRestart(ctx context.Context, plan RestartPlan, logDir string, hooks scriptHooks) error {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return fmt.Errorf("resolve home dir: %w", err)
	}
	plistPath := filepath.Join(home, "Library", "LaunchAgents", plan.ServiceLabel+".plist")
	restartLabel := plan.ServiceLabel + ".restart"
	helperScriptPath := filepath.Join(logDir, restartLabel+".sh")
	restartPlistPath := filepath.Join(logDir, restartLabel+".plist")

	scriptContent := renderDarwinRestartScript(plan, restartLabel, plistPath, restartPlistPath, helperScriptPath, hooks)
	if err := writeHelperFile(helperScriptPath, []byte(scriptContent), 0o700); err != nil {
		return fmt.Errorf("write darwin restart helper: %w", err)
	}

	plistContent := renderDarwinRestartPlist(restartLabel, helperScriptPath, plan.LogPath)
	if err := writeHelperFile(restartPlistPath, []byte(plistContent), 0o600); err != nil {
		_ = os.Remove(helperScriptPath)
		return fmt.Errorf("write darwin restart plist: %w", err)
	}

	domain := fmt.Sprintf("gui/%d", hooks.uid)
	_ = exec.CommandContext(ctx, hooks.launchctlBin, "bootout", domain+"/"+restartLabel).Run()
	out, err := exec.CommandContext(ctx, hooks.launchctlBin, "bootstrap", domain, restartPlistPath).CombinedOutput()
	if err != nil {
		_ = os.Remove(restartPlistPath)
		_ = os.Remove(helperScriptPath)
		return fmt.Errorf("launchctl bootstrap %s: %w (%s)", restartLabel, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func scheduleLinuxRestart(ctx context.Context, plan RestartPlan, logDir string, hooks scriptHooks) error {
	if plan.PreserveDetachedChildren && !plan.SystemdSystem && strings.TrimSpace(hooks.unitPath) == "" {
		if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
			hooks.unitPath = filepath.Join(home, ".config", "systemd", "user", plan.ServiceName+".service")
		}
	}
	helperScriptPath := filepath.Join(logDir, plan.ServiceName+"-restart.sh")
	scriptContent := renderLinuxRestartScript(plan, helperScriptPath, hooks)
	if err := writeHelperFile(helperScriptPath, []byte(scriptContent), 0o700); err != nil {
		return fmt.Errorf("write linux restart helper: %w", err)
	}

	if systemdRunPath, err := exec.LookPath("systemd-run"); err == nil && systemdRunPath != "" {
		unitJob := fmt.Sprintf("%s-restart-%d", plan.ServiceName, time.Now().Unix())
		args := make([]string, 0, 8)
		if !plan.SystemdSystem {
			args = append(args, "--user")
		}
		args = append(args,
			fmt.Sprintf("--on-active=%ds", delaySeconds(plan.Delay)),
			"--unit="+unitJob,
			"--collect",
			helperScriptPath,
			"0",
		)
		out, runErr := exec.CommandContext(ctx, systemdRunPath, args...).CombinedOutput()
		if runErr == nil {
			return nil
		}
		// Fall back to detached setsid execution if systemd-run fails (e.g. non-systemd session bus).
		_ = out
	}

	logFile, err := os.OpenFile(plan.LogPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		_ = os.Remove(helperScriptPath)
		return fmt.Errorf("open update log: %w", err)
	}
	cmd := exec.Command("/bin/bash", helperScriptPath, "1")
	cmd.Stdin = nil
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		_ = os.Remove(helperScriptPath)
		return fmt.Errorf("start detached restart helper: %w", err)
	}
	_ = logFile.Close()
	_ = cmd.Process.Release()
	return nil
}

func writeHelperFile(dst string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(dst)
	tmp, err := os.CreateTemp(dir, ".hydra-helper-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return err
	}
	cleanup = false
	return nil
}

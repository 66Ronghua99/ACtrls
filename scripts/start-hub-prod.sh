#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"

DOMAIN="${1:-${DOMAIN:-}}"
DB_PATH="${2:-${DB_PATH:-${ROOT_DIR}/hub.db}}"
HUB_BIN="${HUB_BIN:-${ROOT_DIR}/bin/hub}"
ADDR="${ADDR:-127.0.0.1:8080}"
TMUX_SESSION="${TMUX_SESSION:-actrls-hub}"
LOG_FILE="${LOG_FILE:-${ROOT_DIR}/logs/hub.log}"
FOREGROUND="${FOREGROUND:-0}"

if [[ -z "${DOMAIN}" ]]; then
  echo "Usage: $0 <domain> [db_path]" >&2
  echo "   or: DOMAIN=hub.example.com $0" >&2
  exit 1
fi
if [[ ! "${DOMAIN}" =~ ^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$ ]]; then
  echo "Error: invalid domain name '${DOMAIN}'" >&2
  exit 1
fi
if [[ ! -x "${HUB_BIN}" ]]; then
  echo "Error: executable Hub binary not found at: ${HUB_BIN}" >&2
  exit 1
fi
if [[ ! -f "${DB_PATH}" ]]; then
  echo "Error: database not found at ${DB_PATH}. Run ./scripts/init-hub.sh first." >&2
  exit 1
fi

PUBLIC_URL="https://${DOMAIN}"
mkdir -p "$(dirname "${LOG_FILE}")"

if [[ "${FOREGROUND}" == "1" ]] || ! command -v tmux >/dev/null 2>&1; then
  exec "${HUB_BIN}" serve \
    --db "${DB_PATH}" \
    --addr "${ADDR}" \
    --public-url "${PUBLIC_URL}" \
    --secure-cookies=true
fi

if tmux has-session -t "${TMUX_SESSION}" 2>/dev/null; then
  echo "Restarting existing tmux session '${TMUX_SESSION}'..."
  tmux kill-session -t "${TMUX_SESSION}"
fi

printf -v CMD 'cd %q && %q serve --db %q --addr %q --public-url %q --secure-cookies=true 2>&1 | tee -a %q' \
  "${ROOT_DIR}" "${HUB_BIN}" "${DB_PATH}" "${ADDR}" "${PUBLIC_URL}" "${LOG_FILE}"
tmux new-session -d -s "${TMUX_SESSION}" "bash -lc $(printf '%q' "${CMD}")"

for _ in $(seq 1 25); do
  if curl -fsS "http://${ADDR}/healthz" >/dev/null 2>&1; then
    echo "ACtrls Hub (production HTTPS mode) is running."
    echo "  Listen:       ${ADDR} (--secure-cookies=true, behind TLS reverse proxy)"
    echo "  Public URL:   ${PUBLIC_URL}"
    echo "  Database:     ${DB_PATH}"
    echo "  tmux session: ${TMUX_SESSION} (attach with: tmux attach -t ${TMUX_SESSION})"
    echo "  Log file:     ${LOG_FILE}"
    echo
    echo "Ensure your reverse proxy (e.g., ./scripts/setup-caddy.sh ${DOMAIN}) forwards 443 -> ${ADDR}."
    exit 0
  fi
  sleep 0.2
done

echo "Error: Hub did not become healthy in time. Check logs: tail -n 50 ${LOG_FILE}" >&2
exit 1

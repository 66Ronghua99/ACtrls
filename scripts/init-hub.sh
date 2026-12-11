#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"

HUB_BIN="${HUB_BIN:-${ROOT_DIR}/bin/hub}"
DB_PATH="${1:-${DB_PATH:-${ROOT_DIR}/hub.db}}"
TMUX_SESSION="${TMUX_SESSION:-actrls-hub}"

if [[ ! -x "${HUB_BIN}" ]]; then
  echo "Error: executable Hub binary not found at: ${HUB_BIN}" >&2
  echo "Build it first (e.g., go build -o bin/hub ./cmd/hub) or set HUB_BIN=/path/to/hub." >&2
  exit 1
fi

echo "=============================================="
echo "  ACtrls Hub Interactive Initialization"
echo "=============================================="
echo "Hub binary: ${HUB_BIN}"
echo "Database:   ${DB_PATH}"
echo

if [[ -f "${DB_PATH}" ]]; then
  echo "Warning: database already exists at ${DB_PATH}."
  read -r -p "Back up the existing database and re-initialize? Type 'yes' to continue: " confirm
  if [[ "${confirm}" != "yes" ]]; then
    echo "Cancelled."
    exit 0
  fi
  if command -v tmux >/dev/null 2>&1 && tmux has-session -t "${TMUX_SESSION}" 2>/dev/null; then
    echo "Stopping running tmux session '${TMUX_SESSION}'..."
    tmux kill-session -t "${TMUX_SESSION}"
  fi
  TS="$(date +%Y%m%d_%H%M%S)"
  mv "${DB_PATH}" "${DB_PATH}.bak.${TS}"
  rm -f "${DB_PATH}-wal" "${DB_PATH}-shm"
  echo "Backed up old database to: ${DB_PATH}.bak.${TS}"
  echo
fi

prompt_secret() {
  local label="$1"
  local var_name="$2"
  local p1="" p2=""
  while true; do
    read -r -s -p "${label} (min 8 chars): " p1
    echo
    if [[ ${#p1} -lt 8 ]]; then
      echo "Must be at least 8 characters. Please try again."
      continue
    fi
    read -r -s -p "Confirm ${label}: " p2
    echo
    if [[ "${p1}" != "${p2}" ]]; then
      echo "Entries do not match. Please try again."
      continue
    fi
    printf -v "${var_name}" '%s' "${p1}"
    break
  done
}

OWNER_PASS=""
VAULT_PASS=""
prompt_secret "Owner login password" OWNER_PASS
echo
prompt_secret "Vault passphrase (derives Ed25519 signing key; recommended distinct from login password)" VAULT_PASS
echo

if [[ "${OWNER_PASS}" == "${VAULT_PASS}" ]]; then
  echo "Note: Vault passphrase matches login password. Using distinct secrets is recommended for defense-in-depth."
  read -r -p "Continue with identical secrets anyway? Type 'yes' to continue: " same_ok
  if [[ "${same_ok}" != "yes" ]]; then
    echo "Cancelled. Re-run this script to choose distinct secrets."
    exit 0
  fi
fi

mkdir -p "$(dirname "${DB_PATH}")"
echo "Initializing ${DB_PATH} (passing secrets via environment variables, not CLI args)..."
echo
ACTRLS_PASSWORD="${OWNER_PASS}" ACTRLS_VAULT_PASSPHRASE="${VAULT_PASS}" \
  "${HUB_BIN}" init --db "${DB_PATH}"

unset OWNER_PASS VAULT_PASS

echo
echo "=============================================="
echo "  Save the TOTP Secret in your authenticator app"
echo "  and store the 8 recovery codes offline (shown once)."
echo
echo "  Next steps:"
echo "    Dev / SSH-tunnel mode:  ./scripts/start-hub-dev.sh"
echo "    Production HTTPS mode:  ./scripts/start-hub-prod.sh <your-domain>"
echo "=============================================="

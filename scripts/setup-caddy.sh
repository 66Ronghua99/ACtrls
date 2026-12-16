#!/usr/bin/env bash
set -euo pipefail

DOMAIN="${1:-${DOMAIN:-}}"
UPSTREAM="${UPSTREAM:-127.0.0.1:8080}"
CADDYFILE="${CADDYFILE:-/etc/caddy/Caddyfile}"

if [[ -z "${DOMAIN}" ]]; then
  read -r -p "Enter your Hydra Hub domain (e.g., hub.example.com): " DOMAIN
fi

if [[ -z "${DOMAIN}" ]] || [[ ! "${DOMAIN}" =~ ^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$ ]]; then
  echo "Error: invalid or empty domain '${DOMAIN}'." >&2
  exit 1
fi
if [[ ! "${UPSTREAM}" =~ ^[A-Za-z0-9._:-]+$ ]]; then
  echo "Error: invalid upstream address '${UPSTREAM}'." >&2
  exit 1
fi
if ! command -v caddy >/dev/null 2>&1; then
  echo "Error: caddy is not installed. See https://caddyserver.com/docs/install" >&2
  exit 1
fi

TMP_FILE="$(mktemp)"
trap 'rm -f "${TMP_FILE}"' EXIT

if [[ -f "${CADDYFILE}" ]]; then
  # Idempotently replace managed HYDRA (and any legacy ACTRLS) blocks while keeping existing sites intact.
  awk '
    /^# BEGIN (HYDRA|ACTRLS)$/ { skip=1; next }
    /^# END (HYDRA|ACTRLS)$/ { skip=0; next }
    !skip { print }
  ' "${CADDYFILE}" > "${TMP_FILE}"
  echo "" >> "${TMP_FILE}"
fi

cat >> "${TMP_FILE}" <<EOF
# BEGIN HYDRA
${DOMAIN} {
	encode gzip zstd

	header {
		Strict-Transport-Security "max-age=31536000; includeSubDomains"
		X-Content-Type-Options "nosniff"
		X-Frame-Options "DENY"
		Referrer-Policy "no-referrer"
	}

	reverse_proxy ${UPSTREAM} {
		# Disable response buffering for NDJSON session streaming (/api/machines/sessions/stream).
		# WebSocket upgrades (/ws/agent, /ws/client) are handled natively by Caddy v2.
		flush_interval -1
	}
}
# END HYDRA
EOF

echo "1. Validating merged Caddyfile..."
caddy validate --config "${TMP_FILE}" --adapter caddyfile

echo "2. Backing up ${CADDYFILE} and installing updated configuration (requires sudo)..."
TS="$(date +%Y%m%d_%H%M%S)"
if [[ -f "${CADDYFILE}" ]]; then
  sudo cp "${CADDYFILE}" "${CADDYFILE}.bak.${TS}"
  echo "   Backup saved to: ${CADDYFILE}.bak.${TS}"
fi
sudo install -m 0644 "${TMP_FILE}" "${CADDYFILE}"

echo "3. Reloading caddy..."
if sudo systemctl reload caddy 2>/dev/null; then
  :
elif caddy reload --config "${CADDYFILE}" --adapter caddyfile 2>/dev/null; then
  :
else
  sudo systemctl restart caddy
fi
sudo systemctl is-active --quiet caddy

echo "Caddy configured and reloaded successfully:"
echo "  https://${DOMAIN} -> ${UPSTREAM} (automatic HTTPS + WSS + streaming NDJSON)"

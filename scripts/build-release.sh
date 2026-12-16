#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"

CHANNEL=""
VERSION=""
TAG=""
REPO="66Ronghua99/Hydra"
OUT_DIR="${ROOT_DIR}/dist/release"
PLATFORMS="linux/amd64,linux/arm64,darwin/arm64"
SKIP_WEB_BUILD=0

usage() {
  cat <<EOF
Usage: $(basename "$0") [options]

Build Hydra multi-platform release artifacts, SHA-256 checksums, and manifest.json
conforming to protocol.UpdateManifest.

Options:
  --channel <release|dev>   Release channel (required)
  --version <ver>           Version string injected via -ldflags (default: tag for release, dev-YYYYMMDD-<sha> for dev)
  --tag <tag>               Git/GitHub Release tag (default: dev-latest for dev, --version for release)
  --repo <owner/repo>       GitHub repository slug (default: ${REPO})
  --out <dir>               Output directory for tarballs, checksums.txt, and manifest.json (default: ${OUT_DIR})
  --platforms <csv>         Comma-separated os/arch targets (default: ${PLATFORMS})
  --skip-web-build          Skip running 'pnpm --dir web build' before compiling hub
  -h, --help                Show this help message
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --channel)
      [[ $# -ge 2 && -n "$2" ]] || { echo "Error: missing value for --channel" >&2; exit 1; }
      CHANNEL="$2"
      shift 2
      ;;
    --version)
      [[ $# -ge 2 && -n "$2" ]] || { echo "Error: missing value for --version" >&2; exit 1; }
      VERSION="$2"
      shift 2
      ;;
    --tag)
      [[ $# -ge 2 && -n "$2" ]] || { echo "Error: missing value for --tag" >&2; exit 1; }
      TAG="$2"
      shift 2
      ;;
    --repo)
      [[ $# -ge 2 && -n "$2" ]] || { echo "Error: missing value for --repo" >&2; exit 1; }
      REPO="$2"
      shift 2
      ;;
    --out)
      [[ $# -ge 2 && -n "$2" ]] || { echo "Error: missing value for --out" >&2; exit 1; }
      OUT_DIR="$2"
      shift 2
      ;;
    --platforms)
      [[ $# -ge 2 && -n "$2" ]] || { echo "Error: missing value for --platforms" >&2; exit 1; }
      PLATFORMS="$2"
      shift 2
      ;;
    --skip-web-build)
      SKIP_WEB_BUILD=1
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

if [[ "${CHANNEL}" != "release" && "${CHANNEL}" != "dev" ]]; then
  echo "Error: --channel must be 'release' or 'dev' (got '${CHANNEL}')" >&2
  exit 1
fi

if [[ ! "${REPO}" =~ ^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$ ]]; then
  echo "Error: invalid --repo '${REPO}' (expected owner/repo)" >&2
  exit 1
fi

if ! command -v go >/dev/null 2>&1; then
  echo "Error: go toolchain not found in PATH" >&2
  exit 1
fi

if ! command -v python3 >/dev/null 2>&1; then
  echo "Error: python3 not found in PATH (required for safe manifest.json generation)" >&2
  exit 1
fi

COMMIT="$(git -C "${ROOT_DIR}" rev-parse HEAD)"
SHORT_COMMIT="${COMMIT:0:7}"
BUILD_TIME="$(date -u +%Y-%m-%dT%H:%M:%SZ)"

if [[ "${CHANNEL}" == "dev" ]]; then
  TAG="${TAG:-dev-latest}"
  VERSION="${VERSION:-dev-$(date -u +%Y%m%d)-${SHORT_COMMIT}}"
else
  if [[ -z "${TAG}" && -n "${VERSION}" ]]; then
    TAG="${VERSION}"
  elif [[ -z "${VERSION}" && -n "${TAG}" ]]; then
    VERSION="${TAG}"
  fi
  if [[ -z "${TAG}" || -z "${VERSION}" ]]; then
    echo "Error: --version and/or --tag is required for --channel release" >&2
    exit 1
  fi
fi

if [[ ! "${VERSION}" =~ ^[A-Za-z0-9._+-]+$ ]]; then
  echo "Error: invalid --version '${VERSION}'" >&2
  exit 1
fi

if [[ ! "${TAG}" =~ ^[A-Za-z0-9._+-]+$ ]]; then
  echo "Error: invalid --tag '${TAG}'" >&2
  exit 1
fi

sha256_file() {
  local file="$1"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "${file}" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "${file}" | awk '{print $1}'
  else
    python3 -c 'import hashlib, sys; h=hashlib.sha256(); f=open(sys.argv[1],"rb"); [h.update(c) for c in iter(lambda: f.read(1<<20), b"")]; print(h.hexdigest())' "${file}"
  fi
}

if [[ "${SKIP_WEB_BUILD}" != "1" ]]; then
  echo "Building embedded Web UI..."
  pnpm --dir "${ROOT_DIR}/web" build
fi

mkdir -p "${OUT_DIR}"
OUT_DIR="$(cd "${OUT_DIR}" && pwd)"

STAGE_ROOT="$(mktemp -d "${TMPDIR:-/tmp}/hydra-release.XXXXXX")"
cleanup() {
  rm -rf "${STAGE_ROOT}"
}
trap cleanup EXIT

VERSION_PKG="github.com/66Ronghua99/Hydra/internal/version"
LDFLAGS="-s -w -X ${VERSION_PKG}.Version=${VERSION} -X ${VERSION_PKG}.Channel=${CHANNEL} -X ${VERSION_PKG}.Commit=${COMMIT} -X ${VERSION_PKG}.BuildTime=${BUILD_TIME}"

ARTIFACTS_META="${STAGE_ROOT}/artifacts.tsv"
: > "${ARTIFACTS_META}"

IFS=',' read -r -a PLATFORM_LIST <<< "${PLATFORMS}"
if [[ ${#PLATFORM_LIST[@]} -eq 0 ]]; then
  echo "Error: --platforms cannot be empty" >&2
  exit 1
fi

for target in "${PLATFORM_LIST[@]}"; do
  target="${target//[[:space:]]/}"
  [[ -z "${target}" ]] && continue
  if [[ ! "${target}" =~ ^[a-z0-9]+/[a-z0-9]+$ ]]; then
    echo "Error: invalid platform '${target}' (expected os/arch)" >&2
    exit 1
  fi

  goos="${target%/*}"
  goarch="${target#*/}"
  hub_stage="${STAGE_ROOT}/hub-${goos}-${goarch}"
  agent_stage="${STAGE_ROOT}/agent-${goos}-${goarch}"
  mkdir -p "${hub_stage}" "${agent_stage}"

  echo "Building ${goos}/${goarch} (version=${VERSION}, channel=${CHANNEL})..."
  (
    cd "${ROOT_DIR}"
    CGO_ENABLED=0 GOOS="${goos}" GOARCH="${goarch}" \
      go build -trimpath -ldflags "${LDFLAGS}" -o "${hub_stage}/hub" ./cmd/hub
    CGO_ENABLED=0 GOOS="${goos}" GOARCH="${goarch}" \
      go build -trimpath -ldflags "${LDFLAGS}" -o "${agent_stage}/agent-server" ./cmd/agent-server
    CGO_ENABLED=0 GOOS="${goos}" GOARCH="${goarch}" \
      go build -trimpath -ldflags "${LDFLAGS}" -o "${agent_stage}/hydra" ./cmd/hydra
  )
  chmod 0755 "${hub_stage}/hub" "${agent_stage}/agent-server" "${agent_stage}/hydra"

  hub_tar="hydra-hub-${goos}-${goarch}.tar.gz"
  agent_tar="hydra-agent-${goos}-${goarch}.tar.gz"

  COPYFILE_DISABLE=1 tar -czf "${OUT_DIR}/${hub_tar}" -C "${hub_stage}" hub
  COPYFILE_DISABLE=1 tar -czf "${OUT_DIR}/${agent_tar}" -C "${agent_stage}" agent-server hydra

  hub_sha="$(sha256_file "${OUT_DIR}/${hub_tar}")"
  agent_sha="$(sha256_file "${OUT_DIR}/${agent_tar}")"

  printf 'hub-%s-%s\t%s\t%s\n' "${goos}" "${goarch}" "${hub_tar}" "${hub_sha}" >> "${ARTIFACTS_META}"
  printf 'agent-%s-%s\t%s\t%s\n' "${goos}" "${goarch}" "${agent_tar}" "${agent_sha}" >> "${ARTIFACTS_META}"
done

if [[ ! -s "${ARTIFACTS_META}" ]]; then
  echo "Error: no valid platforms were specified in --platforms" >&2
  exit 1
fi

# Write deterministic checksums.txt sorted by filename.
CHECKSUMS_FILE="${OUT_DIR}/checksums.txt"
LC_ALL=C sort -t $'\t' -k2,2 "${ARTIFACTS_META}" \
  | awk -F '\t' '{printf "%s  %s\n", $3, $2}' > "${CHECKSUMS_FILE}"

# Determine base_tag (latest SemVer vX.Y.Z tag; for release channel exclude current TAG if already created).
SEMVER_REGEX='^v[0-9]+\.[0-9]+\.[0-9]+$'
BASE_TAG=""
while IFS= read -r candidate; do
  [[ -z "${candidate}" ]] && continue
  if [[ "${CHANNEL}" == "release" && "${candidate}" == "${TAG}" ]]; then
    continue
  fi
  BASE_TAG="${candidate}"
  break
done < <(
  git -C "${ROOT_DIR}" tag --list 'v[0-9]*.[0-9]*.[0-9]*' --sort=-v:refname \
    | grep -E "${SEMVER_REGEX}" || true
)

# Collect commit history safely using ASCII record/unit separators.
COMMITS_RAW="${STAGE_ROOT}/commits.raw"
if [[ -n "${BASE_TAG}" ]]; then
  git -C "${ROOT_DIR}" log "${BASE_TAG}..HEAD" -n 50 --pretty=format:'%h%x1f%s%x1f%cI%x1e' > "${COMMITS_RAW}"
else
  git -C "${ROOT_DIR}" log -n 30 HEAD --pretty=format:'%h%x1f%s%x1f%cI%x1e' > "${COMMITS_RAW}"
fi

MANIFEST_FILE="${OUT_DIR}/manifest.json"
python3 - \
  "${MANIFEST_FILE}" \
  "${OUT_DIR}" \
  "${ARTIFACTS_META}" \
  "${COMMITS_RAW}" \
  "${CHANNEL}" \
  "${VERSION}" \
  "${TAG}" \
  "${COMMIT}" \
  "${SHORT_COMMIT}" \
  "${BUILD_TIME}" \
  "${REPO}" \
  "${BASE_TAG}" <<'PYEOF'
import json
import os
import re
import sys

(
    manifest_path,
    out_dir,
    artifacts_meta_path,
    commits_raw_path,
    channel,
    version,
    tag,
    commit,
    short_commit,
    built_at,
    repo,
    base_tag,
) = sys.argv[1:13]

conv_re = re.compile(r"^([A-Za-z0-9_-]+)(?:\([^)]+\))?!?:")

commits = []
with open(commits_raw_path, "r", encoding="utf-8", errors="replace") as fh:
    raw = fh.read()

for rec in raw.split("\x1e"):
    rec = rec.strip("\r\n")
    if not rec:
        continue
    parts = rec.split("\x1f")
    if len(parts) < 3:
        continue
    sha = parts[0].strip()
    subject = parts[1].strip()
    date_str = parts[2].strip()
    m = conv_re.match(subject)
    ctype = m.group(1).lower() if m else "other"
    commits.append({
        "sha": sha,
        "type": ctype,
        "subject": subject,
        "date": date_str,
    })

commits = commits[:50]

artifacts = {}
with open(artifacts_meta_path, "r", encoding="utf-8") as fh:
    for line in fh:
        line = line.rstrip("\r\n")
        if not line:
            continue
        key, filename, sha256_hex = line.split("\t")
        full_path = os.path.join(out_dir, filename)
        size = os.path.getsize(full_path)
        artifacts[key] = {
            "filename": filename,
            "url": f"https://github.com/{repo}/releases/download/{tag}/{filename}",
            "sha256": sha256_hex,
            "size": size,
        }

groups = {
    "feat": ("Features", []),
    "fix": ("Fixes", []),
    "refactor": ("Refactoring", []),
    "perf": ("Performance", []),
    "docs": ("Documentation", []),
    "other": ("Other Changes", []),
}
for c in commits:
    bucket = c["type"] if c["type"] in groups else "other"
    groups[bucket][1].append(c)

heading = f"## What's New in {version}" if channel == "release" else f"## Dev Build {version}"
lines = [heading, ""]
if base_tag:
    lines.append(f"Changes since `{base_tag}` (`{short_commit}`):")
else:
    lines.append(f"Recent commits (`{short_commit}`):")
lines.append("")

has_entries = False
for key in ("feat", "fix", "refactor", "perf", "docs", "other"):
    title, items = groups[key]
    if not items:
        continue
    has_entries = True
    lines.append(f"### {title}")
    for item in items:
        lines.append(f"- {item['subject']} (`{item['sha']}`)")
    lines.append("")

if not has_entries:
    lines.append("No new commits since the previous release tag.")
    lines.append("")

if base_tag and tag and tag != base_tag:
    compare_target = tag if channel == "release" else short_commit
    lines.append(f"**Full Changelog**: https://github.com/{repo}/compare/{base_tag}...{compare_target}")

notes = "\n".join(lines).strip() + "\n"

manifest = {
    "schema_version": 1,
    "channel": channel,
    "version": version,
    "tag": tag,
    "commit": commit,
    "short_commit": short_commit,
    "built_at": built_at,
    "release_url": f"https://github.com/{repo}/releases/tag/{tag}",
    "base_tag": base_tag,
    "notes": notes,
    "commits": commits,
    "artifacts": dict(sorted(artifacts.items())),
}

tmp_manifest = manifest_path + ".tmp"
with open(tmp_manifest, "w", encoding="utf-8") as fh:
    json.dump(manifest, fh, indent=2)
    fh.write("\n")
os.replace(tmp_manifest, manifest_path)
PYEOF

echo "Release artifacts written to ${OUT_DIR}:"
echo "  Manifest:  ${MANIFEST_FILE}"
echo "  Checksums: ${CHECKSUMS_FILE}"

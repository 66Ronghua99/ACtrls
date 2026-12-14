#!/usr/bin/env bash
set -euo pipefail

REPO_DIR="."

usage() {
  cat <<EOF
Usage: $(basename "$0") [options]

Compute the next SemVer release tag (vMAJOR.MINOR.PATCH) from git history:
  - If HEAD is already tagged with vX.Y.Z, prints ALREADY_TAGGED=<tag> and exits 0.
  - If no prior vX.Y.Z tag exists, prints v0.1.0.
  - Otherwise inspects commits since the latest vX.Y.Z tag:
      * Any commit subject matching ^feat(\([^)]+\))?!?: increments MINOR (vMAJOR.(MINOR+1).0)
      * Otherwise increments PATCH (vMAJOR.MINOR.(PATCH+1))

Options:
  --repo-dir <path>  Path to git repository (default: current directory)
  -h, --help         Show this help message
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --repo-dir)
      if [[ $# -lt 2 || -z "$2" ]]; then
        echo "Error: missing value for --repo-dir" >&2
        exit 1
      fi
      REPO_DIR="$2"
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

if ! git -C "${REPO_DIR}" rev-parse --git-dir >/dev/null 2>&1; then
  echo "Error: '${REPO_DIR}' is not a git repository" >&2
  exit 1
fi

if ! git -C "${REPO_DIR}" rev-parse --verify HEAD >/dev/null 2>&1; then
  echo "Error: repository '${REPO_DIR}' has no HEAD commit" >&2
  exit 1
fi

SEMVER_REGEX='^v[0-9]+\.[0-9]+\.[0-9]+$'

head_tag="$(
  git -C "${REPO_DIR}" tag --points-at HEAD --list 'v[0-9]*.[0-9]*.[0-9]*' --sort=-v:refname \
    | grep -E "${SEMVER_REGEX}" \
    | head -n 1 || true
)"

if [[ -n "${head_tag}" ]]; then
  printf 'ALREADY_TAGGED=%s\n' "${head_tag}"
  exit 0
fi

prev_tag="$(
  git -C "${REPO_DIR}" tag --list 'v[0-9]*.[0-9]*.[0-9]*' --sort=-v:refname \
    | grep -E "${SEMVER_REGEX}" \
    | head -n 1 || true
)"

if [[ -z "${prev_tag}" ]]; then
  printf 'v0.1.0\n'
  exit 0
fi

ver="${prev_tag#v}"
IFS='.' read -r major minor patch <<< "${ver}"
major=$((10#${major}))
minor=$((10#${minor}))
patch=$((10#${patch}))

if git -C "${REPO_DIR}" log "${prev_tag}..HEAD" --pretty=tformat:%s \
  | grep -E '^feat(\([^)]+\))?!?:' >/dev/null; then
  minor=$((minor + 1))
  patch=0
else
  patch=$((patch + 1))
fi

printf 'v%d.%d.%d\n' "${major}" "${minor}" "${patch}"

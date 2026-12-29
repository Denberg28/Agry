#!/usr/bin/env bash
# Single-source version synchronization & release guard for Agri Drive Thru.
# Authoritative version lives in internal/config/config.go (AppVersion).
# Verifies package.json, worker/src/types.ts, CHANGELOG.md, and optional tag/expected version.

set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
EXPECTED_VERSION="${1:-}"

extract_go_version() {
  sed -n 's/^[[:space:]]*AppVersion[[:space:]]*=[[:space:]]*"\([^"]*\)".*/\1/p' "${ROOT_DIR}/internal/config/config.go" | head -n 1
}

extract_pkg_version() {
  sed -n 's/^[[:space:]]*"version":[[:space:]]*"\([^"]*\)".*/\1/p' "${ROOT_DIR}/package.json" | head -n 1
}

extract_worker_version() {
  sed -n 's/^export const APP_VERSION = "\([^"]*\)";.*/\1/p' "${ROOT_DIR}/worker/src/types.ts" | head -n 1
}

derive_android_version_code() {
  local ver="$1"
  if [[ "$ver" =~ ^([0-9]+)\.([0-9]+)\.([0-9]+)-rc\.([0-9]+)$ ]]; then
    local maj="${BASH_REMATCH[1]}"
    local min="${BASH_REMATCH[2]}"
    local pat="${BASH_REMATCH[3]}"
    local rc="${BASH_REMATCH[4]}"
    echo $(( maj * 10000 + min * 1000 + pat * 100 + rc ))
    return 0
  elif [[ "$ver" =~ ^([0-9]+)\.([0-9]+)\.([0-9]+)$ ]]; then
    local maj="${BASH_REMATCH[1]}"
    local min="${BASH_REMATCH[2]}"
    local pat="${BASH_REMATCH[3]}"
    echo $(( maj * 10000 + min * 1000 + pat * 100 + 99 ))
    return 0
  fi
  echo "10020"
}

GO_VER="$(extract_go_version)"
PKG_VER="$(extract_pkg_version)"
WORKER_VER="$(extract_worker_version)"

if [[ -z "${GO_VER}" ]]; then
  echo "ERROR: Could not extract AppVersion from internal/config/config.go" >&2
  exit 1
fi

if [[ "${EXPECTED_VERSION}" == "--print-version" ]]; then
  echo "${GO_VER}"
  exit 0
fi

if [[ "${EXPECTED_VERSION}" == "--print-version-code" ]]; then
  derive_android_version_code "${GO_VER}"
  exit 0
fi

ERRORS=0
if [[ "${PKG_VER}" != "${GO_VER}" ]]; then
  echo "ERROR: Version drift — package.json (${PKG_VER}) != config.go (${GO_VER})" >&2
  ERRORS=$((ERRORS + 1))
fi
if [[ "${WORKER_VER}" != "${GO_VER}" ]]; then
  echo "ERROR: Version drift — worker/src/types.ts (${WORKER_VER}) != config.go (${GO_VER})" >&2
  ERRORS=$((ERRORS + 1))
fi
if ! grep -Eq "^## \[v?${GO_VER}\]" "${ROOT_DIR}/CHANGELOG.md"; then
  echo "ERROR: Missing CHANGELOG.md entry for ## [${GO_VER}]" >&2
  ERRORS=$((ERRORS + 1))
fi
if [[ -n "${EXPECTED_VERSION}" && "${EXPECTED_VERSION#v}" != "${GO_VER}" ]]; then
  echo "ERROR: Release tag/expected version (${EXPECTED_VERSION#v}) != source version (${GO_VER})" >&2
  ERRORS=$((ERRORS + 1))
fi

if [[ "${ERRORS}" -gt 0 ]]; then
  exit 1
fi

VER_CODE="$(derive_android_version_code "${GO_VER}")"
echo "Version sync OK: v${GO_VER} (android versionCode=${VER_CODE})"

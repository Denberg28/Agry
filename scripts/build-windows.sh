#!/usr/bin/env bash
# Packaging script — Offline-reproducible Windows AMD64 POS distribution ZIP
# Builds static CGO_ENABLED=0 agry.exe, bundles operational scripts & runbooks,
# verifies ZIP archive integrity, and produces self-checked SHA256SUMS.txt.

set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "${ROOT_DIR}"

DEFAULT_VERSION="$(bash scripts/verify-version-sync.sh --print-version 2>/dev/null || echo 1.0.0-rc.20)"
VERSION="${VERSION:-${DEFAULT_VERSION}}"
COMMIT="$(git rev-parse --short HEAD 2>/dev/null || echo dev)"
STAGE_DIR="dist/agry-v${VERSION}-windows-amd64"
ZIP_NAME="agry-v${VERSION}-windows-amd64.zip"
ZIP_PATH="dist/${ZIP_NAME}"
LDFLAGS="-s -w -X main.buildVersion=${VERSION} -X main.buildCommit=${COMMIT}"

rm -rf "${STAGE_DIR}" "${ZIP_PATH}"
mkdir -p "${STAGE_DIR}"

echo "Building Agri Drive Thru v${VERSION} (${COMMIT}) for windows/amd64 (CGO_ENABLED=0)..."
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "${LDFLAGS}" -o "${STAGE_DIR}/agry.exe" ./cmd/agry

cp scripts/launch-agry.bat "${STAGE_DIR}/"
cp scripts/launch-agry-lan.bat "${STAGE_DIR}/"
cp scripts/setup-booth-network.bat "${STAGE_DIR}/"
cp scripts/windows-hil-smoke.ps1 "${STAGE_DIR}/"
cp docs/WINDOWS_HIL_RUNBOOK.md "${STAGE_DIR}/"
cp docs/RELEASE_READINESS.md "${STAGE_DIR}/"
cp agry.config.example.json "${STAGE_DIR}/"
cp README.md "${STAGE_DIR}/"
cp CHANGELOG.md "${STAGE_DIR}/"
cp LICENSE "${STAGE_DIR}/"

# Record inner binary checksum inside the extracted bundle
(
  cd "${STAGE_DIR}"
  sha256sum "agry.exe" > "SHA256SUMS-bin.txt"
)

(
  cd dist
  if command -v zip >/dev/null 2>&1; then
    zip -rq "${ZIP_NAME}" "agry-v${VERSION}-windows-amd64"
  else
    python3 -c "import shutil; shutil.make_archive('agry-v${VERSION}-windows-amd64', 'zip', '.', 'agry-v${VERSION}-windows-amd64')"
  fi

  # Verify archive integrity before computing release checksum
  if command -v unzip >/dev/null 2>&1; then
    unzip -tq "${ZIP_NAME}"
  else
    python3 -c "import zipfile, sys; z = zipfile.ZipFile('${ZIP_NAME}'); bad = z.testzip(); sys.exit(1 if bad else 0)"
  fi

  # Hash ONLY the top-level release artifact so `sha256sum -c SHA256SUMS.txt` passes cleanly on GitHub Release downloads
  sha256sum "${ZIP_NAME}" > "SHA256SUMS.txt"
  sha256sum -c "SHA256SUMS.txt"
)

echo "Packaged & verified: ${ZIP_PATH}"
cat dist/SHA256SUMS.txt

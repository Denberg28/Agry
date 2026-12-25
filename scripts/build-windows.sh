#!/usr/bin/env bash
set -euo pipefail

VERSION="${VERSION:-1.0.0-rc.11}"
COMMIT="$(git rev-parse --short HEAD 2>/dev/null || echo dev)"
STAGE_DIR="dist/agry-v${VERSION}-windows-amd64"
ZIP_PATH="dist/agry-v${VERSION}-windows-amd64.zip"
LDFLAGS="-s -w -X main.buildVersion=${VERSION} -X main.buildCommit=${COMMIT}"

rm -rf "${STAGE_DIR}" "${ZIP_PATH}"
mkdir -p "${STAGE_DIR}"

echo "Building Agry v${VERSION} (${COMMIT}) for windows/amd64 (CGO_ENABLED=0)..."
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

(
  cd dist
  if command -v zip >/dev/null 2>&1; then
    zip -rq "agry-v${VERSION}-windows-amd64.zip" "agry-v${VERSION}-windows-amd64"
  else
    python3 -c "import shutil; shutil.make_archive('agry-v${VERSION}-windows-amd64', 'zip', '.', 'agry-v${VERSION}-windows-amd64')"
  fi
  sha256sum "agry-v${VERSION}-windows-amd64.zip" "agry-v${VERSION}-windows-amd64/agry.exe" > "SHA256SUMS.txt"
)

echo "Packaged: ${ZIP_PATH}"
cat dist/SHA256SUMS.txt

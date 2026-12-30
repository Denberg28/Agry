#!/usr/bin/env bash
# Packaging script — Offline-reproducible Android APKs
# Builds & verifies all 4 Agri Drive Thru Android applications:
#   1. Agri Order Online   (com.agridrivethru.order)   -> /preorder
#   2. Agri Order Kiosk    (com.agridrivethru.kiosk)   -> /kiosk
#   3. Agri Packing Tablet (com.agridrivethru.packing) -> /packing
#   4. Agri Pickup Tablet  (com.agridrivethru.pickup)  -> /pickup
# Uses Android SDK build-tools directly (aapt2, javac --release 11, d8, zipalign, apksigner)
# with zero Maven/Gradle network dependencies.

set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DEFAULT_VERSION="$(bash "${ROOT_DIR}/scripts/verify-version-sync.sh" --print-version 2>/dev/null || echo 1.0.0-rc.20)"
DEFAULT_VERSION_CODE="$(bash "${ROOT_DIR}/scripts/verify-version-sync.sh" --print-version-code 2>/dev/null || echo 10020)"
VERSION="${VERSION:-${DEFAULT_VERSION}}"
VERSION_CODE="${VERSION_CODE:-${DEFAULT_VERSION_CODE}}"
ONLINE_STORE_URL="${ONLINE_STORE_URL:-https://agry-pos.agridrivethru.workers.dev}"
DIST_DIR="${ROOT_DIR}/dist"
WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/agry-android-build.XXXXXX")"
trap 'rm -rf "${WORK_DIR}"' EXIT

# Discover Android SDK (supports dev VM /opt/android-sdk and GitHub Actions $ANDROID_HOME)
SDK_ROOT="${ANDROID_SDK_ROOT:-${ANDROID_HOME:-}}"
if [[ -z "${SDK_ROOT}" ]]; then
  for candidate in /opt/android-sdk /usr/local/lib/android/sdk "$HOME/Android/Sdk"; do
    if [[ -d "${candidate}/build-tools" && -d "${candidate}/platforms" ]]; then
      SDK_ROOT="${candidate}"
      break
    fi
  done
fi

if [[ -z "${SDK_ROOT}" || ! -d "${SDK_ROOT}/build-tools" ]]; then
  echo "ERROR: Android SDK not found. Set ANDROID_SDK_ROOT or ANDROID_HOME." >&2
  exit 1
fi

BUILD_TOOLS_DIR="$(find "${SDK_ROOT}/build-tools" -mindepth 1 -maxdepth 1 -type d | sort -V | tail -n 1)"
ANDROID_JAR="$(find "${SDK_ROOT}/platforms" -maxdepth 2 -name android.jar | sort -V | tail -n 1)"

if [[ -z "${BUILD_TOOLS_DIR}" || ! -x "${BUILD_TOOLS_DIR}/aapt2" ]]; then
  echo "ERROR: Android build-tools (aapt2/d8/zipalign/apksigner) missing under ${SDK_ROOT}/build-tools." >&2
  exit 1
fi
if [[ -z "${ANDROID_JAR}" || ! -f "${ANDROID_JAR}" ]]; then
  echo "ERROR: android.jar missing under ${SDK_ROOT}/platforms." >&2
  exit 1
fi

AAPT2="${BUILD_TOOLS_DIR}/aapt2"
D8="${BUILD_TOOLS_DIR}/d8"
ZIPALIGN="${BUILD_TOOLS_DIR}/zipalign"
APKSIGNER="${BUILD_TOOLS_DIR}/apksigner"

mkdir -p "${DIST_DIR}"

# Signing keystore resolution:
# 1) AGRY_ANDROID_KEYSTORE_B64 (persistent CI release secret, decoded into ephemeral chmod 600 temp file)
# 2) AGRY_ANDROID_KEYSTORE (explicit local path)
# 3) android/.signing/agry-tablet.keystore (auto-generated local dev signing key, gitignored)
KEYSTORE_PASS="${AGRY_ANDROID_KEYSTORE_PASS:-agry-tablet-pos-2026}"
KEY_ALIAS="${AGRY_ANDROID_KEY_ALIAS:-agry-tablet}"

if [[ -n "${AGRY_ANDROID_KEYSTORE_B64:-}" ]]; then
  KEYSTORE_PATH="${WORK_DIR}/ci-release.keystore"
  printf '%s' "${AGRY_ANDROID_KEYSTORE_B64}" | base64 -d > "${KEYSTORE_PATH}"
  chmod 600 "${KEYSTORE_PATH}"
  echo "Signing APKs with persistent CI release keystore (AGRY_ANDROID_KEYSTORE_B64)."
else
  KEYSTORE_PATH="${AGRY_ANDROID_KEYSTORE:-${ROOT_DIR}/android/.signing/agry-tablet.keystore}"
  if [[ ! -f "${KEYSTORE_PATH}" ]]; then
    mkdir -p "$(dirname "${KEYSTORE_PATH}")"
    keytool -genkeypair \
      -keystore "${KEYSTORE_PATH}" \
      -storetype PKCS12 \
      -storepass "${KEYSTORE_PASS}" \
      -keypass "${KEYSTORE_PASS}" \
      -alias "${KEY_ALIAS}" \
      -keyalg RSA \
      -keysize 2048 \
      -validity 10000 \
      -dname "CN=Agri Drive Thru POS, OU=Operations, O=Agri Drive Thru, L=Manila, C=PH" >/dev/null 2>&1
    echo "NOTICE: Generated local signing keystore at ${KEYSTORE_PATH}. Configure AGRY_ANDROID_KEYSTORE_B64 in GitHub Secrets for persistent production APK upgrade signatures."
  fi
fi

build_station_apk() {
  local station_key="$1"          # order | kiosk | packing | pickup
  local app_id="$2"               # com.agridrivethru.*
  local app_label="$3"            # Agri Order | Agri Order Kiosk | Agri Packing | Agri Pickup
  local station_path="$4"         # /preorder | /kiosk | /packing | /pickup
  local icon_drawable="$5"        # ic_launcher_*
  local out_name="${6:-agri-${station_key}-tablet-v${VERSION}.apk}"
  local screen_orientation="${7:-fullUser}"
  local default_online_url="${8:-}"
  local out_apk="${DIST_DIR}/${out_name}"

  local stage="${WORK_DIR}/${station_key}"
  local pkg_rel="${app_id//./\/}"
  mkdir -p "${stage}/res-compiled" "${stage}/src/${pkg_rel}" "${stage}/gen" "${stage}/classes" "${stage}/dex"

  # 1. Materialize AndroidManifest.xml and StationActivity.java
  sed \
    -e "s|__APP_ID__|${app_id}|g" \
    -e "s|__APP_LABEL__|${app_label}|g" \
    -e "s|__VERSION_CODE__|${VERSION_CODE}|g" \
    -e "s|__VERSION_NAME__|${VERSION}|g" \
    -e "s|__ICON_DRAWABLE__|${icon_drawable}|g" \
    -e "s|__SCREEN_ORIENTATION__|${screen_orientation}|g" \
    "${ROOT_DIR}/android/template/AndroidManifest.xml" > "${stage}/AndroidManifest.xml"

  sed \
    -e "s|__APP_ID__|${app_id}|g" \
    -e "s|__APP_LABEL__|${app_label}|g" \
    -e "s|__STATION_PATH__|${station_path}|g" \
    -e "s|__STATION_KEY__|${station_key}|g" \
    -e "s|__VERSION_NAME__|${VERSION}|g" \
    -e "s|__DEFAULT_ONLINE_URL__|${default_online_url}|g" \
    "${ROOT_DIR}/android/template/src/StationActivity.java" > "${stage}/src/${pkg_rel}/StationActivity.java"

  # 2. Compile resources & link base APK with aapt2
  "${AAPT2}" compile --dir "${ROOT_DIR}/android/template/res" -o "${stage}/res-compiled/resources.zip"
  "${AAPT2}" link \
    -I "${ANDROID_JAR}" \
    --manifest "${stage}/AndroidManifest.xml" \
    --java "${stage}/gen" \
    -o "${stage}/unsigned-unaligned.apk" \
    "${stage}/res-compiled/resources.zip"

  # 3. Compile Java sources (targeting Java 11 bytecode) and dex for Android 7+ (API 24+)
  javac --release 11 \
    -classpath "${ANDROID_JAR}" \
    -d "${stage}/classes" \
    "${stage}/src/${pkg_rel}/StationActivity.java" \
    "${stage}/gen/${pkg_rel}/R.java"

  "${D8}" \
    --min-api 24 \
    --lib "${ANDROID_JAR}" \
    --output "${stage}/dex" \
    $(find "${stage}/classes" -name '*.class')

  # 4. Pack classes.dex into APK, zipalign, sign (v1/v2/v3), and verify signature + manifest badging
  (
    cd "${stage}/dex"
    zip -q -u "${stage}/unsigned-unaligned.apk" classes.dex
  )

  "${ZIPALIGN}" -f -p 4 "${stage}/unsigned-unaligned.apk" "${stage}/unsigned-aligned.apk"

  "${APKSIGNER}" sign \
    --ks "${KEYSTORE_PATH}" \
    --ks-key-alias "${KEY_ALIAS}" \
    --ks-pass "pass:${KEYSTORE_PASS}" \
    --key-pass "pass:${KEYSTORE_PASS}" \
    --out "${out_apk}" \
    "${stage}/unsigned-aligned.apk"

  "${APKSIGNER}" verify "${out_apk}"

  local badging
  badging="$("${AAPT2}" dump badging "${out_apk}" | head -n 5)"
  if ! grep -q "name='${app_id}'" <<< "${badging}" ||
     ! grep -q "versionCode='${VERSION_CODE}'" <<< "${badging}" ||
     ! grep -q "versionName='${VERSION}'" <<< "${badging}"; then
    echo "ERROR: APK badging verification failed for ${out_apk}:" >&2
    echo "${badging}" >&2
    exit 1
  fi
  echo "Built & verified: ${out_apk} (${app_id}, v${VERSION} / code ${VERSION_CODE})"
}

echo "Building Agri Drive Thru Android APKs (v${VERSION}, code ${VERSION_CODE}) using ${BUILD_TOOLS_DIR}..."
build_station_apk "order"   "com.agridrivethru.order"   "Agri Order"       "/preorder" "ic_launcher_order"   "agri-order-online-v${VERSION}.apk" "user" "${ONLINE_STORE_URL}"
build_station_apk "kiosk"   "com.agridrivethru.kiosk"   "Agri Order Kiosk" "/kiosk"    "ic_launcher_kiosk"   "agri-kiosk-tablet-v${VERSION}.apk" "fullUser" ""
build_station_apk "packing" "com.agridrivethru.packing" "Agri Packing"     "/packing"  "ic_launcher_packing" "agri-packing-tablet-v${VERSION}.apk" "fullUser" ""
build_station_apk "pickup"  "com.agridrivethru.pickup"  "Agri Pickup"      "/pickup"   "ic_launcher_pickup"  "agri-pickup-tablet-v${VERSION}.apk" "fullUser" ""

# Verify all 4 APKs share the exact same signing certificate fingerprint (compatible with build-tools 28–37+)
FIRST_CERT_SHA256=""
for apk in \
  "${DIST_DIR}/agri-order-online-v${VERSION}.apk" \
  "${DIST_DIR}/agri-kiosk-tablet-v${VERSION}.apk" \
  "${DIST_DIR}/agri-packing-tablet-v${VERSION}.apk" \
  "${DIST_DIR}/agri-pickup-tablet-v${VERSION}.apk"; do
  cert_out="$("${APKSIGNER}" verify --print-certs "${apk}" 2>&1 || true)"
  cert_sha="$(printf '%s\n' "${cert_out}" | grep -i 'SHA-256' | grep -Eo '[0-9a-fA-F]{64}' | head -n 1 | tr 'A-F' 'a-f' || true)"
  if [[ -z "${cert_sha}" ]]; then
    cert_sha="$(keytool -printcert -jarfile "${apk}" 2>/dev/null | grep -i 'SHA256:' | grep -Eo '([0-9A-Fa-f]{2}:){31}[0-9A-Fa-f]{2}' | head -n 1 | tr -d ':' | tr 'A-F' 'a-f' || true)"
  fi
  if [[ -z "${cert_sha}" ]]; then
    echo "ERROR: Could not read signing certificate SHA-256 from ${apk}" >&2
    printf '%s\n' "${cert_out}" >&2
    exit 1
  fi
  if [[ -z "${FIRST_CERT_SHA256}" ]]; then
    FIRST_CERT_SHA256="${cert_sha}"
  elif [[ "${cert_sha}" != "${FIRST_CERT_SHA256}" ]]; then
    echo "ERROR: Signing certificate mismatch on ${apk} (${cert_sha} != ${FIRST_CERT_SHA256})" >&2
    exit 1
  fi
done
echo "Verified uniform signing cert SHA-256: ${FIRST_CERT_SHA256}"

(
  cd "${DIST_DIR}"
  sha256sum \
    "agri-order-online-v${VERSION}.apk" \
    "agri-kiosk-tablet-v${VERSION}.apk" \
    "agri-packing-tablet-v${VERSION}.apk" \
    "agri-pickup-tablet-v${VERSION}.apk" > SHA256SUMS-android.txt
  sha256sum -c SHA256SUMS-android.txt
)

echo "Android APK checksums:"
cat "${DIST_DIR}/SHA256SUMS-android.txt"

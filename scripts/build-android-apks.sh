#!/usr/bin/env bash
# Build script — Offline-reproducible Android Tablet APKs (Agri Packing & Agri Pickup)
# Uses Android SDK build-tools directly (aapt2, javac, d8, zipalign, apksigner) with zero
# Maven/Gradle network dependencies.

set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
VERSION="${VERSION:-1.0.0-rc.16}"
VERSION_CODE="${VERSION_CODE:-10016}"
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

# Signing keystore: use AGRY_ANDROID_KEYSTORE if provided, else generate a deterministic
# local signing keystore (kept outside Git under android/.signing/).
KEYSTORE_PATH="${AGRY_ANDROID_KEYSTORE:-${ROOT_DIR}/android/.signing/agry-tablet.keystore}"
KEYSTORE_PASS="${AGRY_ANDROID_KEYSTORE_PASS:-agry-tablet-pos-2026}"
KEY_ALIAS="${AGRY_ANDROID_KEY_ALIAS:-agry-tablet}"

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

  # 4. Pack classes.dex into APK, zipalign, and sign (v1/v2/v3 APK Signature Scheme)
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
  echo "Built & verified: ${out_apk}"
}

echo "Building Agri Drive Thru Android APKs (v${VERSION}) using ${BUILD_TOOLS_DIR}..."
build_station_apk "order"   "com.agridrivethru.order"   "Agri Order"       "/preorder" "ic_launcher_order"   "agri-order-online-v${VERSION}.apk" "user" "${ONLINE_STORE_URL}"
build_station_apk "kiosk"   "com.agridrivethru.kiosk"   "Agri Order Kiosk" "/kiosk"    "ic_launcher_kiosk"   "agri-kiosk-tablet-v${VERSION}.apk" "fullUser" ""
build_station_apk "packing" "com.agridrivethru.packing" "Agri Packing"     "/packing"  "ic_launcher_packing" "agri-packing-tablet-v${VERSION}.apk" "fullUser" ""
build_station_apk "pickup"  "com.agridrivethru.pickup"  "Agri Pickup"      "/pickup"   "ic_launcher_pickup"  "agri-pickup-tablet-v${VERSION}.apk" "fullUser" ""

(
  cd "${DIST_DIR}"
  sha256sum \
    "agri-order-online-v${VERSION}.apk" \
    "agri-kiosk-tablet-v${VERSION}.apk" \
    "agri-packing-tablet-v${VERSION}.apk" \
    "agri-pickup-tablet-v${VERSION}.apk" > SHA256SUMS-android.txt
)

echo "Android APK checksums:"
cat "${DIST_DIR}/SHA256SUMS-android.txt"

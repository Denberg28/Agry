# Changelog

All notable changes to **Agry** are documented in this file. Format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and Semantic Versioning.

## [1.0.0-rc.22] — 2026-12-30 (Commercial Release Candidate — Verified Persistent Android Release Signing & Build-Tools 37 Compatibility)

### Fixed
- **Android Build-Tools 37 Certificate Fingerprint Check (`scripts/build-android-apks.sh`)**: Made uniform APK signing certificate SHA-256 extraction compatible with Android SDK `build-tools/37.0.0` (eliminating `pipefail` / output-format sensitivity and adding `keytool -printcert` fallback) while verifying all 4 CI-built APKs are signed with persistent certificate `A0:4F:49:9A:91:EB:69:41:49:9D:E6:7A:E2:C3:82:B4:34:F6:C6:01:7C:59:76:1D:A9:FE:61:BF:8E:22:7C:06` (`AGRY_ANDROID_KEYSTORE_B64`).

## [1.0.0-rc.21] — 2026-12-30 (Commercial Release Candidate — Persistent Android Release Signing Certificate, Uniform Cert Verification & Updated Windows HIL Runbook)

### Added
- **Persistent Android CI Release Signing (`AGRY_ANDROID_KEYSTORE_B64` / `AGRY_ANDROID_KEYSTORE_PASS` / `AGRY_ANDROID_KEY_ALIAS`)**: Configured persistent RSA-2048 signing secrets in GitHub Actions (`SHA-256: A0:4F:49:9A:91:EB:69:41:49:9D:E6:7A:E2:C3:82:B4:34:F6:C6:01:7C:59:76:1D:A9:FE:61:BF:8E:22:7C:06`, valid until May 12, 2054). Starting from `v1.0.0-rc.21`, all future Android APK releases (`Order`, `Kiosk`, `Packing`, `Pickup`) upgrade in place cleanly without uninstalling or wiping app preferences.
- **Uniform Signing Certificate Verification (`scripts/build-android-apks.sh`)**: Added post-sign `apksigner verify --print-certs` check asserting all 4 built APKs share the exact same SHA-256 signing certificate fingerprint before publishing checksums.

### Changed
- **Windows HIL Runbook & Release Docs (`docs/WINDOWS_HIL_RUNBOOK.md`, `docs/KNOWN_ISSUES.md`, `README.md`)**: Updated `docs/WINDOWS_HIL_RUNBOOK.md` from `v1.0.0-rc.1` / `schema_version 7` to `v1.0.0-rc.21` / `schema_version 8`, adding 4-APK UDP `:8788` auto-heal and in-place upgrade verification under `HIL-05` and GCash/Maya/MariBank webhook checks under `HIL-09`.

## [1.0.0-rc.20] — 2026-12-29 (Commercial Release Candidate — Full System Engineering Audit, Payment Webhook Parity, Security & Packaging/Release Pipeline Hardening)

### Fixed
- **Cloudflare Worker `/api/v1/events` HTTP 204 Runtime Crash (`worker/src/index.ts`, `worker/src/types.ts`)**: Fixed `jsonResponse` and `withSecurityHeaders` to preserve `null` body on HTTP `204`/`304` responses (preventing Fetch API `TypeError` HTTP 500 on Cloudflare Workers) and announce `X-Agry-Sync-Mode: poll`.
- **Worker Live PayMongo & Maya Signed Webhooks (`worker/src/payments.ts`)**: Implemented constant-time HMAC-SHA256 verification, 5-minute replay-window checks, and payload parsing for **PayMongo** (`Paymongo-Signature: t=...,te=...,li=...`) and **Maya** (`X-Maya-Signature` / `Maya-Signature`) webhooks with `provider_reference` fallback lookup, achieving full live-gateway settlement parity with the Go server.
- **Online Wallet Checkout Double-Tap Idempotency (`worker/src/payments.ts`, `internal/api/payment_qr.go`)**: Added pre-gateway `idempotency_key` lookup (plus `UNIQUE` race recovery in Worker) so rapid double-taps on **Pay with GCash / Maya / MariBank** reuse the active checkout session instead of spawning duplicate gateway sessions or throwing HTTP 500.
- **LAN PIN Enforcement on Operational GET Endpoints (`internal/api/server.go`)**: Added `/api/v1/network/*`, `/api/v1/cloud-sync/*`, and `/api/v1/payments/*` to `requiresLANPin` when `AGRY_LAN_PIN` is set while preserving public `/api/v1/payment-qr`, `/api/v1/preorder/catalog`, and `/api/v1/splash`.
- **Worker Inventory Hold Enforcement & Export Security (`worker/src/orders.ts`, `worker/src/index.ts`)**: Enforced cumulative per-product `qty_milli` checks across duplicate line items in `createOrder`/`createPreorder`, enforced `requireOperationalRole` on `reports/daily`, `orders.csv`, and `payments.csv`, validated `wastage.csv` `from`/`to` dates to eliminate `Content-Disposition` injection, sanitized uncaught HTTP 500 errors, and aligned Worker favicon SVG with Go's Soft Sage `AD` icon.
- **Cloud Bridge SSE Storm & Client Background Polling (`internal/store/cloud_bridge.go`, `internal/syncbridge/bridge.go`, `web/static/js/kiosk.js`, `web/static/js/tablet-station.js`, `web/static/js/customer.js`)**: Suppressed redundant 10-second `order.updated` SSE broadcasts on unchanged paid cloud preorders, bounded the bridge `pushed` map to active orders, and paused hidden-tab polling/DOM ticks across Kiosk, Packing/Pickup tablets, and Customer Display.

### Changed
- **Packaging, Single-Source Version Sync & Release Pipeline Hardening (`scripts/verify-version-sync.sh`, `scripts/build-windows.sh`, `scripts/build-android-apks.sh`, `Makefile`, `.github/workflows/ci.yml`)**:
  - Added `scripts/verify-version-sync.sh` (`npm run verify:version`) enforcing exact version parity across `internal/config/config.go`, `package.json`, `worker/src/types.ts`, `CHANGELOG.md`, and release tags, and deriving monotonic Android `VERSION_CODE` automatically (`10020` for `1.0.0-rc.20`).
  - Standardized Windows ZIP archive layout (`agry-v<VER>-windows-amd64/`) across Linux cross-compile and Windows native CI, added ZIP integrity tests and inner `SHA256SUMS-bin.txt`, and fixed top-level `SHA256SUMS.txt` to hash ONLY the exact 5 published GitHub Release assets so `sha256sum -c SHA256SUMS.txt` passes 100%.
  - Added optional persistent CI signing secret support (`AGRY_ANDROID_KEYSTORE_B64` / `AGRY_ANDROID_KEYSTORE_PASS` / `AGRY_ANDROID_KEY_ALIAS`) and post-sign `aapt2 dump badging` package/version assertions in `build-android-apks.sh`.
  - Hardened CI `publish-release` to block publication unless tag matches source version, all 5 deliverables exist and are non-empty, and `sha256sum -c SHA256SUMS.txt` passes; release notes now auto-extract from `CHANGELOG.md`.

### Added
- **Security & Failure-Scenario Regression Tests (`internal/api/audit_hardening_test.go`, `worker/test/worker.test.ts`)**: Added Go `-race` tests for LAN PIN route guards, 8-buyer concurrent preorder oversell protection, 6-way concurrent idempotent order retries, and cloud bridge payment-sync signaling, plus Vitest tests for HTTP `204` null-body responses and PayMongo/Maya webhook HMAC/replay/dedup validation.

## [1.0.0-rc.19] — 2026-12-28 (Commercial Release Candidate — GCash, Maya & MariBank Payment Confirm Checkout, Live Gateway Deep-Link Token Preservation & Direct QR Share Handoff)

### Added
- **GCash, Maya (PayMaya) & MariBank (SeaBank PH) Payment Confirm Checkout (`web/static/preorder.html`, `web/static/css/preorder.css`, `web/static/js/preorder.js`, `internal/api/payment_qr.go`, `internal/api/server.go`, `worker/src/payments.ts`, `worker/src/index.ts`)**:
  - Upgraded **Agri Order** checkout with dedicated **GCash**, **Maya**, **MariBank**, and **Cash** wallet selector cards plus 3 quick wallet buttons on the live Order Tracker.
  - Added tracker-token-gated `POST /api/v1/preorder/orders/{id}/checkout-session` across BOTH **Cloudflare Workers + D1** (with live `fetch()` adapters for **PayMongo**, **Maya Business**, and **Xendit**) and **Go/SQLite** (`internal/payments/paymongo.go`, `maya.go`, `xendit.go` updated to forward `return_url` / `success_url` / `cancel_url` back to `/preorder?paid=1`).
  - When live gateway credentials (`AGRY_PAYMONGO_SECRET_KEY`, `AGRY_MAYA_PUBLIC_KEY` + `AGRY_MAYA_SECRET_KEY`, or `AGRY_XENDIT_SECRET_KEY`) are configured, tapping **Pay with GCash / Maya / MariBank** creates a real signed checkout session and redirects straight to the wallet's **Payment Confirm** screen with the exact ₱ total locked in. When running in free static Merchant QR Ph mode (no gateway API key), smoothly falls back to `mode: "static_qr"` with direct QR handoff.
- **Android APK Multi-Wallet Deep-Link Preservation & Direct QR Share (`android/template/AndroidManifest.xml`, `android/template/src/StationActivity.java`)**:
  - Declared Android 11–15 `<queries>` for **GCash** (`com.globe.gcash.android`), **Maya** (`com.paymaya`), **MariBank PH** (`ph.seabank.seabank`), their URI schemes (`gcash://`, `paymaya://`, `maya://`, `seabank://`, `maribank://`), and `ACTION_SEND` `image/*`.
  - Fixed `shouldOverrideUrlLoading` to dispatch the **exact payment-confirm URI + token** via `Intent.ACTION_VIEW` instead of stripping it to the wallet home screen, and added `WebView.goBack()` handling on external gateway pages.
  - Added `window.AgriTablet.openWalletPayment(wallet, checkoutUrl, amount, qrSource, note)` supporting both live gateway checkout URLs and direct zero-permission `MediaStore` + `ACTION_SEND` (`image/*`) QR handoff into GCash, Maya, or MariBank with clean package-launch fallback.

## [1.0.0-rc.18] — 2026-12-28 (Commercial Release Candidate — Auto-Heal Restart Reconnect UDP Beacon, Shopee-Style Splash Presets & Minimal Role-Focused UI)

### Added
- **Zero-Config UDP LAN Discovery Beacon (`internal/network/beacon.go`, `internal/network/beacon_test.go`, `cmd/agry/main.go`, `internal/network/firewall_windows.go`, `scripts/setup-booth-network.bat`)**:
  - When `agry.exe` runs in LAN mode (`0.0.0.0:8787`), starts a lightweight pure-Go UDP `:8788` discovery responder replying to `AGRY_DISCOVER` with the Cashier PC's active LAN IP & port in `< 200ms`, and adds Windows Firewall inbound UDP `8788` rules alongside TCP `8787`.
- **3-Layer Auto-Heal Reconnect Across Restarts & DHCP IP Changes (`android/template/src/StationActivity.java`, `web/static/js/tablet-station.js`, `web/static/js/kiosk.js`)**:
  - Booth APKs (`Agri Order Kiosk`, `Agri Packing`, `Agri Pickup`) now run 3-layer auto-heal on every launch, resume, and disconnect: **(1)** fast saved-IP check (`< 0.4s`), **(2)** instant UDP `:8788` beacon discovery (`< 0.25s`), and **(3)** parallel `/24` HTTP `:8787` subnet scan fallback — silently updating to the Cashier PC's new IP after any PC or router restart with zero IP typing.
  - Added `window.AgriTablet.requestReconnect()` bridge hook triggered automatically if 3 consecutive live sync/catalog calls fail mid-shift.
- **Shopee-Style Splash Quick Presets, Auto-Cloud Sync & Idle Resume (`web/static/js/splash.js`, `web/static/js/app.js`, `android/template/src/StationActivity.java`)**:
  - Added 4 one-click Splash Editor presets (**🌿 Harvest Promo**, **🕒 Store Notice**, **📱 GCash Notice**, **📋 Staff Reminder**) and automatic **`Save & Sync`** cloud push when Online 4G Sync is enabled.
  - Exposed `window.AgriShowSplash()` so returning to any APK after extended idle (`15 min`) smoothly refreshes and replays the Shopee-style promo splash.

### Changed
- **Role-Tailored Minimal UI & Button Reduction (`web/static/packing.html`, `web/static/pickup.html`, `web/static/js/tablet-station.js`, `web/static/kiosk.html`, `web/static/js/kiosk.js`, `web/static/preorder.html`, `web/static/index.html`, `web/static/sw.js`)**:
  - **Packing & Pickup Tablets:** Reduced cluttered 9–10 button topbars down to **4–5 crisp controls** (`Shift` [Pickup], tappable `Live` pill, Station Role, `📣`, and **`⚙ Menu`** modal holding Sound, Staff, Role, Theme, PIN, Scan & Reconnect, and Hub Setup).
  - **Self-Order Kiosk & Online Order App:** Trimmed redundant badges and shortened form/banner wording for fast scanning; bumped Service Worker shell cache to `agry-shell-v5`.
  - **Cashier POS:** Shortened shift/register banners and Preorders/Settings toolbar button labels for a calmer desktop workspace.

## [1.0.0-rc.17] — 2026-12-26 (Commercial Release Candidate — Unified Soft Sage Theme, Lazada/Shopee Launch Splash Ads & Reminders Editor & Auto-Link Across All 4 APKs)

### Added
- **Customizable Lazada / Shopee Style Launch Splash Screen — Ads, Notifications & Reminders (`internal/store/splash.go`, `internal/api/splash.go`, `internal/syncbridge/bridge.go`, `worker/src/orders.ts`, `worker/src/index.ts`, `web/static/css/splash.css`, `web/static/js/splash.js`, `web/static/js/app.js`, `web/static/index.html`)**:
  - Added full-screen responsive (Portrait & Landscape) launch splash screen featuring a customizable promo poster banner (upload + auto-resize up to 960px / < 480 KB or built-in Farm-to-Car SVG hero), top badge, headline, promo copy, 🔔 notification strip, up to 6 bulleted reminders, CTA button, and live `Skip (Ns)` countdown (`2–20s`).
  - Added Admin **`Splash / Ads`** Editor modal (in Preorders toolbar and Settings & System) with live banner preview, custom ad image upload, per-surface visibility toggles (`Online Order APK`, `In-Store Kiosk`, `Cashier / Packing / Pickup`), **`Preview Fullscreen`**, **`Reset Default`**, and **`Save Splash`** (`GET/PUT /api/v1/splash`, `POST /api/v1/splash/reset`), stored in existing `settings` KV (`splash_*`, zero schema migration) and pushed to Cloudflare D1 via **`Online 4G Sync → Push Catalog, QR & Splash`**.
  - Added `📣 Promo` / `📣 Notice` buttons on `/preorder`, `/kiosk`, `/packing`, and `/pickup` so customers and staff can reopen active announcements anytime.
- **Unified UI Theme & Visual Product Artwork Across All Surfaces (`web/static/kiosk.html`, `web/static/css/kiosk.css`, `web/static/js/kiosk.js`, `web/static/packing.html`, `web/static/pickup.html`, `web/static/css/tablet.css`, `web/static/customer.html`, `web/static/sw.js`)**:
  - Upgraded the in-store Self-Order Kiosk (`/kiosk`) with the same offline 24-SKU SVG product artwork and category emoji badges (`product-art.js`) as the Online Order Storefront (`/preorder`), plus unified Soft Sage & Eucalyptus `#264638`/`#F2F7F4` tokens, `viewport-fit=cover`, and `env(safe-area-inset-*)` padding across all 6 surfaces (`sw.js` cache bumped to `agry-shell-v4`).
- **Native Launch Splash & Zero-Typing Auto-Links Across ALL 4 APKs (`android/template/AndroidManifest.xml`, `android/template/src/StationActivity.java`, `web/static/js/app.js`)**:
  - Added a branded dark-forest native launch splash overlay across all 4 APKs (`Agri Order`, `Agri Order Kiosk`, `Agri Packing`, `Agri Pickup`), eliminating blank white WebView startup flashes.
  - Added **First-Launch Booth Wi-Fi Auto-Link** on `Agri Order Kiosk`, `Agri Packing`, and `Agri Pickup`: probes `192.168.1.10:8787` and auto-scans the local `/24` Booth Wi-Fi subnet automatically on first launch before ever showing manual IP setup.
  - Added Android deep-link auto-linking (`agridrivethru://open?hub=...&station=...&lane=...&pin=...`) in `AndroidManifest.xml` / `StationActivity.java` (`onCreate` + `onNewIntent`) and exposed one-click **`Copy APK Link`** inside the Cashier Booth Wi-Fi station pairing modal.

### Fixed
- **Cloudflare D1 Test-Payment Audit Table Name (`worker/src/orders.ts`)**: Corrected `markPreorderTestPaid` to insert into `audit_events` instead of `order_audit`.

## [1.0.0-rc.16] — 2026-12-26 (Commercial Release Candidate — Android 15 System Bar Insets Fix & Native GCash App Popup)

### Fixed
- **APK Top & Bottom System Bar Overlap (`android/template/src/StationActivity.java`, `web/static/css/preorder.css`)**:
  - Added native Android `OnApplyWindowInsetsListener` (`WindowInsets.Type.systemBars() | displayCutout() | ime()` on API 30+, system insets on API 24–29) with `#264638` forest status/navigation bar gutters and white system-bar icons, eliminating Android 15 edge-to-edge overlap behind the clock/battery status bar and bottom 3-button / gesture navigation bar across all 4 APKs in Portrait & Landscape.
  - Added CSS `env(safe-area-inset-top)` / `env(safe-area-inset-bottom)` padding to `.m-header` and `.m-basket-bar` for mobile browsers/PWAs.

### Added
- **Native GCash App Popup & Zero-Permission QR Gallery Save (`android/template/AndroidManifest.xml`, `android/template/src/StationActivity.java`, `web/static/preorder.html`, `web/static/css/preorder.css`, `web/static/js/preorder.js`)**:
  - Declared `<queries>` for `com.globe.gcash.android` and `gcash://` (Android 11–15 package visibility) and added `shouldOverrideUrlLoading` native Intent routing.
  - Added `window.AgriTablet.openGCash()` and `savePaymentQR()`: automatically copies the exact order amount to clipboard, saves the merchant GCash QR into `Pictures/AgriDriveThru` via zero-permission Android `MediaStore`, and pops open the installed **GCash** app (falling back to Google Play Store if not installed).
  - Added prominent **`Open GCash App to Pay (₱...)`** and **`Save QR`** buttons on Checkout and Order Tracker cards, plus automatic GCash app launch immediately after submitting a GCash online order (when Demo Test Payment is unchecked).

## [1.0.0-rc.15] — 2026-12-26 (Commercial Release Candidate — Shopee/Foodpanda Product-Image Online Store, Zero-Setup Online APK, Orientation Fix & Cashier Auto-Sync Overhaul)

### Added
- **Shopee / Foodpanda Style Online Storefront with Product Images (`web/static/js/product-art.js`, `web/static/preorder.html`, `web/static/css/preorder.css`, `web/static/js/preorder.js`, `web/static/sw.js`)**:
  - Added offline-first full-color illustrated SVG product artwork covering all 24 starter SKUs (Produce, Fruits, Rice & Grains, Poultry & Eggs, Root Crops, Bundles, and Meat cuts) plus smart category fallbacks and custom `image_url` support.
  - Upgraded `/preorder` into a sticky-search, promo-banner, category-icon-chip, responsive 2-column (Portrait) / 3-column (Landscape) / 4-column (Tablet) visual product card grid with Foodpanda-style circular `+` add buttons and inline `− qty +` pills.
- **Zero-Setup Auto-Open Online Order APK & Portrait/Landscape Orientation Fix (`android/template/AndroidManifest.xml`, `android/template/src/StationActivity.java`, `scripts/build-android-apks.sh`)**:
  - Pre-configured `https://agry-pos.agridrivethru.workers.dev` inside **`agri-order-online-v1.0.0-rc.15.apk`** so launching **Agri Order** opens straight into the live online store with zero HTTPS setup screen (and tapping **Open Store** connects immediately without typing a URL).
  - Replaced forced `fullSensor` orientation with per-APK `user` (customer mobile app) and `fullUser` (Kiosk/Packing/Pickup tablets) honoring Android's Auto-Rotate lock, added `onConfigurationChanged` responsive card sizing (fixing Portrait phone clipping), and preserved WebView state across rotations.
- **Cashier Auto-Sync Visibility, Audio Alerts & 2-Way Catalog/QR Cloud Push (`internal/syncbridge/bridge.go`, `internal/store/cloud_bridge.go`, `internal/api/cloud_bridge.go`, `internal/api/handlers.go`, `worker/src/index.ts`, `web/static/index.html`, `web/static/js/app.js`)**:
  - Added live **`Cloud: OFF / LIVE / RETRY / PIN?`** topbar status pill in the Cashier POS with pre-filled `https://agry-pos.agridrivethru.workers.dev` URL, incoming online-order chime + toast alert, and green `PAID` badge on settled online orders.
  - Added 2-way **`Push Catalog & QR`** (`POST /api/v1/cloud-sync/push-catalog` → Cloudflare Worker `POST /api/v1/sync/cloud-push`) so Cashier prices, stock, and GCash QR sync cleanly to Cloudflare D1 using the Staff Sync PIN.

### Fixed
- **Cloud Status Pushback Route Bug (`internal/syncbridge/bridge.go`)**: Fixed `syncRemoteStatus` calling nonexistent `/api/v1/orders/{id}/transition` instead of `/api/v1/orders/{id}/status`, added local-to-cloud `/pay` pushback, immediate `Wake()` on local order updates, and post-import remote GCash payment sync (`ImportCloudPreorder`).

## [1.0.0-rc.14] — 2026-12-25 (Commercial Release Candidate — Online Ordering APK, Bundled GCash QR + Test Payment & GCash QR Editor)

### Added
- **Online Ordering Android APK (`agri-order-online-v1.0.0-rc.14.apk`) (`android/template/res/drawable/ic_launcher_order.xml`, `android/template/src/StationActivity.java`, `scripts/build-android-apks.sh`, `.github/workflows/ci.yml`)**:
  - Built a 4th standalone, zipaligned, signed Android 7+ (`minSdk 24`, `targetSdk 35`) customer APK: **`agri-order-online-v1.0.0-rc.14.apk`** (`com.agridrivethru.order`, launcher **Agri Order**, opens `/preorder`).
  - Customer-only setup screen with zero staff credentials, PINs, or role controls: connects either over 4G/5G HTTPS (Cloudflare Worker URL) or local Booth Wi-Fi (`Scan Booth Wi-Fi`), plus hidden 3-second brand long-press to switch store URL.
- **Bundled Merchant GCash QR & Editable GCash QR Editor (`web/static/assets/gcash-qr-default.jpg`, `internal/store/payment_qr.go`, `internal/api/payment_qr.go`, `worker/src/orders.ts`, `worker/src/index.ts`, `web/static/js/app.js`, `web/static/js/api.js`, `web/static/index.html`)**:
  - Bundled the provided merchant GCash / InstaPay QR card verbatim at `/assets/gcash-qr-default.jpg` (embedded offline inside `agry.exe` and served as a static asset on Cloudflare Workers).
  - Added **GCash QR Editor** modal (accessible from Pre-orders toolbar, Catalog & Tools, and Cashier Payment modal; requires `ADMIN`/`MANAGER` role; persists in existing `settings` KV table with zero schema bump): upload and client-side resize custom PNG/JPEG/WebP QR images (`<= 720px` / `< 450 KB`), edit provider label, account name, masked mobile, and customer instructions, toggle GCash QR display, toggle **Test Payment Mode (Demo)**, or **Reset to Default QR** (`GET/PUT /api/v1/payment-qr`, `POST /api/v1/payment-qr/reset`).
- **Synced GCash QR & Sandbox Test Payment in Online Ordering APK (`/preorder`) and Windows Cashier POS (`web/static/preorder.html`, `web/static/css/preorder.css`, `web/static/js/preorder.js`, `web/static/js/app.js`)**:
  - **Online Ordering APK & `/preorder`**: displays the live synced GCash QR card at checkout and in the live order tracker with full-screen **Zoom QR**, optional GCash Ref # entry, and **`Run Test GCash Payment (Demo)`** (`POST /api/v1/preorder/orders/{id}/test-pay`, gated strictly by the order's private `X-Agry-Tracker-Token` and Admin's `test_payment_enabled` toggle, stamping `TEST-GCASH-...` and auditing `PREORDER_TEST_PAID`).
  - **Windows Cashier POS**: added **`GCash QR (Merchant QR / InstaPay)`** inside the Cashier Payment modal showing the live merchant QR, quick **`Edit QR`** button, GCash Reference # input, and **`Run Test GCash Payment (Demo)`** button when Test Payment Mode is enabled.

## [1.0.0-rc.13] — 2026-12-25 (Commercial Release Candidate — Customer Self-Order Kiosk APK, Synced Cashier+Packing Watermark Printing & Final Security/Sync Audit)

### Added
- **Dedicated Customer Self-Touch Ordering Kiosk UI (`/kiosk`) & Signed Android APK (`web/static/kiosk.html`, `web/static/css/kiosk.css`, `web/static/js/kiosk.js`, `android/template/`, `scripts/build-android-apks.sh`, `.github/workflows/ci.yml`)**:
  - Built a 3rd standalone, zipaligned, signed Android 7+ (`minSdk 24`, `targetSdk 35`) tablet APK: **`agri-kiosk-tablet-v1.0.0-rc.13.apk`** (`com.agridrivethru.kiosk`, launcher **Agri Order Kiosk**, opens `/kiosk`).
  - Zero-auth least-privilege customer kiosk: large touch categories, live stock availability badges, quick weight presets (`0.5`, `1`, `2` kg), lane selector, idempotent order submission to Cashier (`POST /api/v1/preorder/orders`, `Pay at Cashier`), full-screen **Proceed to Cashier to Pay** ticket with Queue # / Claim Code / Total Due, 20-second auto-reset for the next customer, and hidden 3-second logo long-press for staff hub configuration (zero staff credentials/PINs stored on the kiosk).
  - Added **`Order Kiosk 1`** (`role: "kiosk"`) to the Booth Wi-Fi Modem LAN setup roster & 1-scan Pair QR generator (`GET /api/v1/network/station-qr.svg?role=kiosk`).
- **Synced Cashier + Packing Section Watermark Receipt Printing — Cashier Area Only (`internal/interop/receipt.go`, `internal/hardware/escpos.go`, `internal/api/handlers.go`, `internal/api/hardware.go`, `worker/src/interop.ts`, `worker/src/index.ts`, `web/static/js/app.js`, `web/static/js/tablet-station.js`)**:
  - Added `FormatPackingSlipTextWithMeta` & `EncodePackingSlipESCPOSWithMeta` producing a dedicated **Packing Section Copy** with repeating **`*** PACKING SECTION COPY ***`** / inverted white-on-black ESC/POS watermark banners, `[ ]` item checkboxes, `[WEIGH]` tags, control barcode, and zero financial/VAT clutter.
  - Added synced dual-copy printing (`copy: "both" | "cashier" | "packing"`) inside the Cashier POS Receipt modal (defaulting to **`Synced: Cashier + Packing`** on cash payment) with diagonal translucent **`PACKING SECTION`** watermarks in preview and Browser Print.
  - Enforced **Cashier-Area-Only Direct Printing**: backend (`POST /api/v1/orders/{id}/print` and `POST /api/v1/hardware/printer/test`) restricts direct thermal printing exclusively to local Cashier PC loopback (`127.0.0.1`/`::1`) and `ADMIN`/`MANAGER`/`CASHIER` roles, rejecting remote LAN tablet print requests with HTTP `403` + `PRINT_BLOCKED_REMOTE_STATION` audit logging, and removed remote print/reprint buttons from Packing/Pickup tablets.

### Security & Audit Fixes
- **Public Catalog Redaction (`internal/api/preorders.go`, `worker/src/index.ts`)**: Stripped internal `cost_cents`, `hold_milli`, and `hold_reason` from the public `GET /api/v1/preorder/catalog` endpoint across both Go/SQLite and Cloudflare Worker/D1 so self-order kiosks and customer phones only see public retail prices and sellable `available_milli` stock.
- **Preorder Hold-Stock Check Consistency (`internal/store/preorders.go`)**: Aligned pre-transaction stock check in `CreatePreorder` to `prod.AvailableStockMilli()` (excluding held/quarantined stock).

## [1.0.0-rc.12] — 2026-12-25 (Commercial Release Candidate — Auto Cash Register Open, Receipt Popup & Close-to-Confirm Next Transaction)

### Added
- **Automatic Cash Register Open & Print Receipt Popup on Cash Payment (`web/static/index.html`, `web/static/css/app.css`, `web/static/js/app.js`, `web/static/js/tablet-station.js`)**:
  - Clicking **Confirm Cash Payment** (for both **Pay & Send** draft orders and collecting payment on existing orders) now automatically triggers the hardware RJ11 cash drawer pulse (`POST /api/v1/hardware/drawer/kick`, best-effort so browser-only mode stays uninterrupted), plays a cash-register bell chime, and immediately pops up the **Cash Register Open & Receipt** modal showing **Amount Due**, **Tendered**, and large highlighted **Change Due** above the centered 58mm/80mm receipt preview with **Thermal Print** and **Browser Print**.
  - Added a locked **Cash Register Close Confirmation Gate** (`#btn-close-cash-register`, `#cash-register-banner`, persisted in `sessionStorage`): next transactions (`Send to Packing`, `Pay & Send`, `Pay`, `F9`/`F10`) are held until the cashier clicks **`Close Cash Register — Confirm Next Transaction`** (or presses `Enter`), closing the register state and focusing the POS search bar for the next customer.
  - Added matching **Cash Register Open & Receipt** confirmation popup after cash payments collected on **Pickup** tablets (`web/static/js/tablet-station.js`).

### Fixed
- **Existing-Order Payment Total Lookup (`web/static/js/app.js`)**: Fixed `openPaymentModal` total resolution when invoked with `{ mode: "order", order }` so non-draft payment modals always read `order.total_cents`.

## [1.0.0-rc.11] — 2026-12-25 (Commercial Release Candidate — Booth Wi-Fi Modem LAN & 5-Tablet Setup Mechanism + Tablet Sync Module Fix)

### Added
- **Booth Wi-Fi Modem LAN & 5-Tablet Setup Mechanism (`internal/store/network.go`, `internal/network/`, `internal/api/network.go`, `web/static/index.html`, `web/static/js/app.js`, `web/static/js/api.js`)**:
  - Added topbar **`Wi-Fi`** setup modal (`#btn-booth-network`) enabling the Windows Cashier PC to stay online via a Wi-Fi Modem/Router LAN (for 4G/5G customer pre-orders & online payments) while locally serving all 5 Android tablets (`Packing 1`, `Packing 2`, `Pickup Lane 1`, `Pickup Lane 2`, `Pickup Walkup`) even during ISP outages.
  - Added live Cashier PC network adapter inspector (`GET /api/v1/network/status?probe=1`) ranking Ethernet LAN ahead of Wi-Fi, surfacing IPv4, MAC address (1-click **Copy MAC** for Static DHCP reservation on the modem), auto-suggested Modem Admin URL, and live Modem Internet latency probe.
  - Added persistent Booth Wi-Fi & LAN settings (`PUT /api/v1/network/config`, stored in SQLite `settings` `net_*` keys with password masking via `wifi_password_set`, plus automatic `agry.config.json` `listen_addr` persistence) and Windows Defender Firewall Private TCP `8787` helper (`POST /api/v1/network/firewall`).
  - Added offline SVG **Wi-Fi Join QR** (`GET /api/v1/network/wifi-qr.svg`, standard `WIFI:T:WPA;S:...;P:...;;`) and per-station **Pair QR** (`GET /api/v1/network/station-qr.svg?role=...&station=...&lane=...`) for 1-scan tablet onboarding without external services.
  - Added live **Connected Tablets Monitor** (`POST /api/v1/network/heartbeat` every 15s from `/packing` and `/pickup` tablets) showing real-time `ONLINE (IP · Xs)` vs `WAITING` status for all 5 booth stations.
- **1-Click Windows Booth Network Setup Script (`scripts/setup-booth-network.bat`)**:
  - Bundled in the Windows ZIP package: self-elevates UAC if needed, opens Windows Defender Firewall Private/Domain TCP `8787`, persists `listen_addr: "0.0.0.0:8787"` into `agry.config.json`, prints PC Hub IP / MAC / Modem Gateway / Tablet URLs, and launches `agry.exe --listen 0.0.0.0:8787`.

### Fixed
- **Tablet Station ES Module & Auth Sync (`web/static/packing.html`, `web/static/pickup.html`, `web/static/js/tablet-station.js`)**:
  - Switched `/packing` and `/pickup` to `<script type="module" src="/js/tablet-station.js">` importing `{ api, connectEvents, getStoredPin, setStoredPin, setAdminToken }` cleanly from `./api.js`, fixed `connectEvents({...})` invocation, synced `setAdminToken()` / `setStoredPin()` on tablet login and PIN updates, and fixed `api.updateWeight()` in touch weight verification.

## [1.0.0-rc.10] — 2026-12-25 (Commercial Release Candidate — Reference Retail Receipt Layout, Shift Cashier Details, SN/SI & 1D Control Barcode Verification)

### Added
- **Reference Philippine Retail Receipt Template & Full Receipt Editor (`internal/domain/models.go`, `internal/interop/receipt.go`, `worker/src/domain.ts`, `worker/src/interop.ts`, `web/static/js/app.js`)**:
  - Extended `ReceiptTemplate` with editable **`Operated By`**, **`VAT / NON-VAT REG TIN`**, **`SN` (Serial #)**, **`MIN #`**, **`PTU #`**, sequential **`SI` Prefix & Starting Sequence #** (`SI: 00-000001`), **`Items Purchased`** count, toggleable **`NAME / TIN / ADDRESS`** customer lines, exact integer-centavo **`VATABLE SALES / VAT AMOUNT / VAT EXEMPT SALE / ZERO RATED`** breakdown, **`Cashier`** & **`Bagger/Checker`** lines, **`Trx:`** control code + PHT timestamp + repeated **`SI:`**, optional **`Provider / Accreditation`** block, Sales Invoice footer statement, and bottom **`SALE` + 1D Control Barcode**.
- **Cashier & Bagger/Checker Capture on Shift Opening (`web/static/js/app.js`, `internal/api/operations.go`)**:
  - Added **Cashier Name (printed on receipt)** and optional **Bagger / Checker** fields directly inside **Open Cashier Shift**, automatically populating every printed receipt's `Cashier:` and `Bagger/Checker:` lines.
- **1D Control Barcode Printing & Physical Release Verification Control (`internal/hardware/escpos.go`, `internal/store/orders.go`, `internal/api/handlers.go`, `internal/store/operations.go`, `worker/src/index.ts`, `worker/src/operations.ts`, `web/static/index.html`, `web/static/js/app.js`)**:
  - Deterministic tamper-evident 15-char Control Barcode (`*X<YYMMDD><6-digit SI><2-digit checksum>*`) emitted natively via hardware **ESC/POS Code128** (`GS k 73`) on RP21/Xprinter thermal printers AND rendered as a crisp offline **Code39 SVG barcode** in the centered Receipt Preview and zero-margin Browser Print.
  - Added **`GET /api/v1/orders/lookup?code=...`** + Pickup Window **`Scan Control`** (`#btn-scan-control` / Enter-to-Verify in `#window-search`) + **`BARCODE`** pickup verification method, giving instant **`OK_TO_RELEASE`**, **`UNPAID`**, **`ALREADY_COMPLETED`** (duplicate receipt guard), **`VOIDED_OR_CANCELLED`**, or **`CHECKSUM_MISMATCH`** alerts on USB barcode scan.

## [1.0.0-rc.9] — 2026-12-25 (Commercial Release Candidate — Option 1 Booth Sync: 5-Tablet Claim/Lane Locks & Online 4G Pre-Order Bridge)

### Added
- **5-Tablet Station Identity, Packing 1/2 Claim Lock & Sticky Pickup Lane Lock (`android/template/src/StationActivity.java`, `web/static/js/tablet-station.js`, `packing.html`, `pickup.html`, `tablet.css`)**:
  - Added 1-tap booth presets inside both the Android APK setup screen and tablet Station Role modal (`Packing 1`, `Packing 2`, `Pickup Lane 1`, `Pickup Lane 2`, `Pickup Walkup`) exposed via `window.AgriTablet.getStationName()` / `getDefaultLane()`.
  - Added atomic **Claim & Start** optimistic-concurrency lock (`AssignOrder` + `expected_version` → `PACKING`) with green `Mine:` vs amber `Claimed:` badges, `Take Over` reassignment, and a `Mine Only` filter so `Packing 1` and `Packing 2` tablets never double-pack the same order.
  - Added sticky default lane locking (`Lane 1`, `Lane 2`, `Walk-up`) on Pickup tablets so each pickup window boots directly into its lane and chimes only for ready orders in its active lane.
- **Offline-Resilient Cloud 4G Pre-Order Sync Bridge (`internal/store/cloud_bridge.go`, `internal/syncbridge/bridge.go`, `internal/api/cloud_bridge.go`, `internal/config/config.go`, `cmd/agry/main.go`, `web/static/index.html`, `web/static/js/app.js`, `api.js`)**:
  - Added background pull/push bridge inside `agry.exe` (`--cloud-url`/`AGRY_CLOUD_URL`, `--cloud-pin`/`AGRY_CLOUD_PIN`, or configurable in `Preorders → Online 4G Sync`) that pulls remote 4G/5G customer pre-orders from Cloudflare Workers/D1 into local SQLite idempotently (`client_request_id = cloud-preorder:<id>`, SKU-mapped stock reservation, live SSE broadcast) and pushes local booth status transitions (`QUEUED -> PACKING -> READY -> COMPLETED / CANCELLED`) back so customer phone trackers stay live.
  - Automatically backs off (`offline_retrying`) during ISP outages so Option 1's local LAN Cashier PC + 5 tablets + RP21 thermal printer keep running 100% uninterrupted.

## [1.0.0-rc.8] — 2026-12-25 (Commercial Release Candidate — Synced Packing & Pickup Tablet APKs + Catalog Admin Button)

### Added
- **Synced Android Tablet APKs (`android/template/`, `scripts/build-android-apks.sh`, `.github/workflows/ci.yml`)**:
  - Built two standalone, zipaligned, signed Android 7+ (`minSdk 24`, `targetSdk 35`) tablet APKs with zero external runtime dependencies:
    - `agri-packing-tablet-v1.0.0-rc.8.apk` (`com.agridrivethru.packing`, launcher **Agri Packing**, opens `/packing`).
    - `agri-pickup-tablet-v1.0.0-rc.8.apk` (`com.agridrivethru.pickup`, launcher **Agri Pickup**, opens `/pickup`).
  - Features full-screen keep-awake kiosk shell, native **Auto-Scan Wi-Fi Hub** (`:8787/api/v1/health` local subnet discovery), persisted LAN PIN bridge (`window.AgriTablet`), automatic offline reconnect banner, and double-tap Back guard.
- **Dedicated Touchscreen Station UIs (`web/static/packing.html`, `web/static/pickup.html`, `web/static/css/tablet.css`, `web/static/js/tablet-station.js`, `internal/api/server.go`)**:
  - Added `GET /packing` and `GET /pickup` routes on `agry.exe` (and Cloudflare Worker assets) synced live via SSE (`/api/v1/events`) + 4s polling fallback, with 48px+ touch targets, Soft Sage & Eucalyptus + Night mode, audio chime alerts on new `QUEUED`/`READY` orders, touch weight-verification modal (with hub scale read), touch payment modal (`Exact`/`₱100`/`₱500`/`₱1000`/`₱2000`/`₱5000`), pickup release verification, and 1-tap hub thermal receipt printing.

### Changed
- **Catalog & Inventory Unlock Button (`web/static/js/app.js`)**: Renamed `Staff Sign-In` → **`Admin`** (`Switch Account` → **`Switch Admin`**) inside the Catalog & Inventory bar to match the topbar `Admin` control.
- **CI Release Pipeline (`.github/workflows/ci.yml`)**: Added `build-android-apks` job so tagged GitHub Releases automatically publish both verified Android Tablet APKs and merged `SHA256SUMS.txt` alongside `agry-v*-windows-amd64.zip`.

## [1.0.0-rc.7] — 2026-12-25 (Commercial Release Candidate — Centered Receipt Preview)

### Changed
- **Centered Thermal Receipt Preview (`web/static/css/app.css`, `web/static/js/app.js`)**: Centered the 58mm/80mm receipt slip horizontally inside `.receipt-preview-stage` as a crisp white paper card (`width: fit-content; margin: 0 auto;`) while preserving left-aligned monospace columns inside `<pre>`.

## [1.0.0-rc.6] — 2026-12-25 (Commercial Release Candidate — Booth Ergonomics, Meat Catalog, Stock Hold & 1cm Receipt Tail)

### Added
- **Starter Meat Category (`internal/store/sqlite.go`, `migrations/0006_stock_hold_and_meat.sql`)**:
  - Added 6 weighted agricultural Meat cuts (`Pork Belly (Liempo)`, `Pork Kasim (Shoulder)`, `Ground Pork (Giniling)`, `Chicken Breast Fillet`, `Beef Brisket (Pecho)`, `Beef Shank (Bulalo)`) seeded on new databases and added once idempotently to existing `agry.db` installations (keyed via `starter_meat_seeded` so future deletions stay deleted).
- **Stock Hold / Mismatch Quarantine (`internal/store/products.go`, `orders.go`, `preorders.go`, `internal/api/handlers.go`, `worker/src/products.ts`, `orders.ts`, `web/static/js/app.js`)**:
  - Added SQLite schema v8 & D1 migration `0006` (`products.hold_milli`) plus `POST /api/v1/products/{id}/hold` (`ADMIN`/`MANAGER`) with mandatory audit reason logged to both `stock_movements` and `system_audit_events`.
  - Added **Stock Hold** modal (`Catalog → Hold` button) with an **Actual Physical Count** helper that automatically computes `Hold = System Stock − Actual Count`, amber `Hold` pills across POS & Catalog, and server-side + UI enforcement preventing sales into quarantined stock.

### Changed
- **Customer Cash-Given Payment Shortcuts (`web/static/js/app.js`)**: Replaced incremental `+50`/`+100`/`+500`/`+1000` buttons with direct customer bill amounts: **`Exact`**, **`₱100`**, **`₱500`**, **`₱1000`**, **`₱2000`**, **`₱5000`**.
- **Shift Closed Transaction Lock & Red/Green Indicator (`web/static/index.html`, `app.css`, `app.js`)**:
  - Styled `#btn-cashier-shift` **red** (`Shift: Closed`) when closed and **green** (`Shift: <cashier>`) when open.
  - Greyed out and disabled all POS transactions (Order POS, Preorders, Packing, Pickup, `F9`/`F10`) while Shift is Closed with a one-click **Open Shift (F8)** banner, leaving Catalog, Settings, Hardware, Receipt Editor, and Receipts accessible.
- **Admin Titlebar Indicator (`web/static/index.html`, `app.css`, `app.js`)**: Renamed `Sign In` to **`Admin`** with a live status dot indicator (amber when locked, green with active username when authenticated).
- **1cm (`10mm`) Space Below Receipt Last Entry (`internal/hardware/escpos.go`, `web/static/js/app.js`)**:
  - Added `ESC J 80` (`10mm` at 203 dpi) below the last printed line in direct ESC/POS thermal prints and a `10mm` bottom spacer + height margin in Browser Print iframes for clean manual tear-off on 58mm RP21 rolls.

### Fixed
- **Accidental Modal Exit on Text Selection Drag (`web/static/js/app.js`)**: Tracked `mousedown` vs `click` on `#modal-backdrop` so dragging to highlight text inside any popup and releasing the pointer outside the window never closes the popup.

## [1.0.0-rc.5] — 2026-12-25 (Commercial Release Candidate — Zero-Config Windows Thermal Print & Exact Numeric 58mm Browser Print Height/Width)

### Fixed
- **One-Click Thermal Print Without Manual Hardware Setup (`internal/hardware/printer_windows.go`, `escpos.go`, `config.go`, `internal/api/hardware.go`, `web/static/js/app.js`)**:
  - Added pure-Go Windows `GetDefaultPrinterW` + `EnumPrintersW` auto-detection (`SelectAutoThermalPrinter`) that automatically identifies installed thermal printers (such as `Xprinter XP-80`, `RP21`, `POS-58`, `Thermal`, `Receipt`, `Epson`) while ignoring virtual PDF/XPS/Fax queues.
  - Clicking **Thermal Print** now routes raw ESC/POS bytes directly to the detected Windows printer via `winspool.drv` (`RAW` mode) even if `printer_mode` has not been manually switched from `browser`, and shows the detected printer right in the Receipt modal header (`Direct: Xprinter XP-80`).
- **RP21 58mm ESC/POS Paper Maximization (`internal/hardware/escpos.go`)**:
  - Emits explicit `GS L 0 0` (zero left margin), `GS W 384` (full 48mm RP21 print head width; `576` dots for 80mm), `ESC 3 26` (compact 26-dot vertical line pitch), single-width double-height queue header (`GS ! 0x01`), and omits `GS V 66 0` partial-cut extra blank paper feed on 58mm manual tear-bar rolls.
- **Browser Print Blank Tail & Right-Strip Fix (`web/static/js/app.js`)**:
  - Replaced `@page { size: 58mm auto; }` (whose `auto` height is ignored by Chromium/Edge, causing full 297mm blank sheets on `Xprinter XP-80` drivers) with exact measured numeric `@page { size: 48mm <exactHeight>mm; margin: 0mm !important; }` computed from the rendered `<pre>` height in millimeters, and auto-scaled font size to fill 98.5% of the full 48mm RP21 thermal head edge-to-edge.

## [1.0.0-rc.4] — 2026-12-25 (Commercial Release Candidate — RP21 58mm Exact Width/Height Print Fix & Receipt Editor)

### Fixed
- **RP21 58mm Thermal Print Width & Paper-Height Waste (`web/static/js/app.js`, `web/static/css/app.css`, `internal/interop/receipt.go`, `internal/hardware/escpos.go`, `internal/hardware/config.go`)**:
  - Replaced full-page `window.print()` with an isolated zero-margin hidden `<iframe>` (`printReceiptViaIframe`) sized strictly to `@page { size: 58mm auto; margin: 0mm; }` and `46.5mm` printable width (matching the RP21's physical 48mm / 384-dot thermal print head), with dynamic font auto-fitting (`pre.scrollWidth` vs `body.clientWidth`) so right-aligned totals/prices never clip and paper stops feeding immediately after the footer (eliminating the ~15cm blank tail caused by `visibility: hidden` on `.app-shell` `100vh`).
  - Updated fallback `@media print` CSS to use `display: none !important` on POS chrome and `@page { size: 58mm auto; margin: 0mm; }`.
  - Defaulted receipt width to `32` columns (`DefaultPrinterWidthCols = 32`), shortened timestamps to compact Philippine Time (`12/25/26 12:21PM`, 16 chars), guarded `writeKV` against narrow-roll overflow, and reduced default trailing ESC/POS tear-bar feed lines from `4` to `2` (configurable `0..6`).

### Added
- **Receipt Editor — Persistent Template & Live Preview (`internal/domain/models.go`, `internal/store/settings.go`, `worker/src/`, `web/static/index.html`, `web/static/js/app.js`)**:
  - Added **Receipt Editor** modal accessible from **Catalog → Settings & System → Receipt Editor** and directly inside any order's Receipt modal (`Template` button).
  - Supports customizing Header Title, Subtitle, Multi-line Header Extra (Phone/TIN/Branch), Paper Presets (`58mm RP21 (32)`, `58mm Ultra-Compact`, `80mm (42)`), custom Columns (`24..48`), Browser Print Font (`6..12 pt`), Tail Feed Lines (`0..6`), individual entry visibility toggles (`Queue & Lane`, `Order #`, `Vehicle / Plate`, `Customer / Slot`, `Order Status`, `Time (PHT)`, `Qty x Unit Price` single-line paper-saver mode, `Paid & Change`), Footer Message, and Footer Extra/Disclaimer — with a real-time monospace live preview and one-click `Test Browser Print`.
  - Persisted `receipt_template` inside the existing `settings` key/value table on both SQLite and Cloudflare D1 (zero schema migration bump; preserved automatically if omitted by older clients).
- **Per-Receipt One-Off Copy Editing (`web/static/js/app.js`, `internal/api/hardware.go`, `internal/hardware/escpos.go`)**:
  - Added an **Edit Copy** toggle inside `openReceiptModal` allowing operators to tweak any receipt line on the spot before printing via either zero-margin **Browser Print** or direct **Thermal Print** (`POST /api/v1/orders/{id}/print` with optional `custom_text`, `width`, and `feed_lines`, encoded via `EncodeCustomTextESCPOS`).

## [1.0.0-rc.3] — 2026-12-25 (Commercial Release Candidate — RP21 58mm USB+Bluetooth Optimization & Pastel Relaxing Green Palette)

### Added
- **58mm Thermal Printer (RP21 / POS-58) USB + Bluetooth Optimization (`internal/hardware/`, `internal/interop/receipt.go`, `web/static/js/app.js`, `app.css`)**:
  - Added pure-Go (`CGO_ENABLED=0`) Windows installed printer discovery (`EnumPrintersW` via `winspool.drv`) surfaced in `GET /api/v1/hardware/status` (`available_printers`) as one-click selection chips inside the **Hardware** modal.
  - Added **Bluetooth / USB COM Serial (`serial`)** raw ESC/POS printer mode (`\\.\COMx` via `kernel32.dll` on Windows; `/dev/rfcomm0` or `/dev/usb/lp0` on POSIX) so USB+Bluetooth 58mm printers like the RP21 work via either Windows printer queue (`winspool`) or Bluetooth SPP COM port (`serial`).
  - Optimized 58mm (`32`-col) receipts with compact ASCII `P` currency (matching Philippine 58mm POS rolls without wrapping), centered word-wrapped receipt footers, 4-line tear-bar feed clearance, a `58mm`/`80mm` live preview switcher in the Receipt modal, and `54mm` `@media print` formatting (`#receipt-print-area.receipt-58mm`).

### Changed
- **Pastel Relaxing Green Palette (`web/static/css/tokens.css`, `manifest.webmanifest`, `preorder.html`, `internal/api/server.go`)**:
  - Updated daylight theme to **Soft Sage & Eucalyptus** (`#F2F7F4` canvas, `#FFFFFF` cards, `#264638`/`#2F5544` muted eucalyptus-pine chrome, `#4A8B6E` calm sage-emerald CTAs, `#1E332A` charcoal-sage ink) and Night mode to **Soft Sage Night** (`#131F1A` canvas, `#86C7A8` pastel mint CTAs).
  - Further simplified Hardware and Receipt modal labels for fast booth setup.

## [1.0.0-rc.2] — 2026-12-22 (Commercial Release Candidate — Agri Drive Thru Rebrand, Commercial Palette & Simplified UI)

### Changed
- **Application Rebrand to `Agri Drive Thru`**: Updated visible application branding, page titles, `AD` emblem & inline SVG favicon, PWA manifest (`Agri Drive Thru` / `Agri Drive`), Go & Cloudflare Worker default `store_name` (`Agri Drive Thru`, `Drive-Thru Hub`), `/api/v1/health` `app` field, and Windows launcher banners while preserving full binary/header/DB backward compatibility.
- **Professional Commercial Palette (`web/static/css/tokens.css`, `app.css`, `preorder.css`, `customer.html`)**: Upgraded to a **Botanical Slate & Deep Forest** color scheme — neutral alabaster workspace (`#F4F6F5`), crisp white elevated cards (`#FFFFFF`), high-contrast forest-charcoal typography (`#111C17`), obsidian-forest titlebar (`#0B2219`), deep pine sidebar (`#113225`), restrained emerald primary CTAs (`#1F7A54`), and a polished low-glare Night Booth dark theme (`[data-theme="dark"]`).
- **UI & Text Simplification (`web/static/index.html`, `customer.html`, `preorder.html`, `app.js`, `customer.js`, `preorder.js`)**: Streamlined navigation tabs (`Order`, `Preorders`, `Packing`, `Pickup`, `Catalog`), concise action buttons (`Send (F9)`, `Pay (F10)`, `Hardware`, `Suppliers`, `Wastage`, `Stocktake`, `Valuation`, `Backup (.db)`), scannable Customer Display headings (`Preparing` / `Ready for Pickup`), and simplified Mobile Preorder checkout/tracker labels without removing any feature, ID, or shortcut.
- **Browser Visual Verification Polish**: Scoped dark-sidebar `.tab-badge` separately from light-surface `.tab-badge` for high contrast on Packing and Customer Display headers, tightened Pickup search width to prevent toolbar wrapping at 1280px, and spanned Customer Display empty-state messages across the full grid width.

## [1.0.0-rc.1] — 2026-12-22 (Commercial Release Candidate — Phase 7: Production Release Preparation)

### Added
- **Commercial Release Readiness, Security & Compliance Dossier (`docs/RELEASE_READINESS.md`)**:
  - Consolidated security assessment (RBAC, mandatory first-run password rotation, PBKDF2/lockout, CSRF/HSTS/CSP, zero-PII display, PCI/webhook posture), payment integration specification (`PayMongo`, `Maya`, `Xendit`, `Sandbox`, offline Cash), database migration & verified rollback plan (`v1`→`v7` & D1 `0001`–`0005`), Philippine BIR POS accreditation & RA 11976 compliance checklist, operator Windows install/upgrade/rollback guide, and final Gate A–F release scorecard.
- **Legacy Schema Upgrade & Rollback Regression Suite (`internal/store/upgrade_regression_test.go`)**:
  - Added `TestLegacyV1ToV7UpgradeAndRollbackCompatibility` proving an authentic `v0.1.0` (schema v1) booth SQLite database upgrades atomically to `v1.0.0-rc.1` (schema v7) with automatic `.pre-v1-to-v7.bak` safety snapshot, zero historical order/product loss, intact foreign keys, full v7 hardware/shift operation, and verified offline `--restore` rollback.
- **Complete Commercial Windows Release Bundle (`scripts/build-windows.sh`, `.github/workflows/ci.yml`)**:
  - Bundled `RELEASE_READINESS.md`, `CHANGELOG.md`, `WINDOWS_HIL_RUNBOOK.md`, and `windows-hil-smoke.ps1` alongside `agry.exe`, `launch-agry.bat`, `launch-agry-lan.bat`, `agry.config.example.json`, `README.md`, and `LICENSE` in `agry-v1.0.0-rc.1-windows-amd64.zip` with `SHA256SUMS.txt`.

### Changed
- Updated `README.md`, `docs/ARCHITECTURE.md` (added Sections 9–12 covering Phases 3–6), `docs/API_CONTRACT.md`, `docs/KNOWN_ISSUES.md`, `docs/WINDOWS_HIL_RUNBOOK.md`, and `docs/TESTING.md` to `v1.0.0-rc.1`.
- Retained prerelease tag (`-rc.1`) honestly until physical Windows 10/11 booth HIL scenarios (`HIL-01`..`HIL-09`) and live merchant payment gateway settlement checks are physically executed on real hardware.

## [0.9.0-rc.2] — 2026-12-22 (Test Candidate — Phase 6: Windows HIL Smoke Fix)

### Fixed
- **`scripts/windows-hil-smoke.ps1`**: Read `name` (instead of `filename`) from `POST /api/v1/admin/backups` JSON response and assert leaf-file existence before invoking `agry.exe --restore` on Windows 10/11.

## [0.9.0-rc.1] — 2026-12-22 (Test Candidate — Phase 6: Hardware Integration & Field Validation Kit)

### Added
- **Pure-Go (`CGO_ENABLED=0`) ESC/POS Thermal Printer & RJ11 Cash Drawer (`internal/hardware/`)**:
  - Added zero-dependency ESC/POS receipt & test-ticket encoder supporting 80mm (`42`-col) and 58mm (`32`-col) thermal paper, universal ASCII currency sanitization (`₱` → `PHP `), auto partial cut (`GS V 66 0`), and auditable RJ11 cash drawer pulse (`ESC p 0 25 250`).
  - Added four print transports: `browser` (default fallback), `winspool` (native Windows RAW spooler via `winspool.drv`), `tcp` (LAN thermal printer `:9100`), and `file` (diagnostic spooler), plus raw `.escpos` download via `GET /api/v1/orders/{id}/receipt?format=escpos`.
- **Agricultural Weighing Scale Reader, Stability Check & Freshness Watchdog (`internal/hardware/scale*.go`)**:
  - Added pure-Go scale parser supporting standard RS-232/USB-serial/TCP/file/simulator ASCII frames (`kg`, `g`, `lb` → exact integer milli-kg), rejecting overload (`OL`/`ERR`), negative, and zero readings, and explicitly flagging `US` (unstable/motion) readings.
  - Added native Windows COM serial reader via `kernel32.dll` (`\\.\COMx`, configurable baud rate) and a configurable **Freshness Watchdog** (`scale_max_age_ms`, default `5000ms`) so stale weights are rejected before packing acceptance.
- **Persisted Hardware Config, RBAC APIs & Cloudflare Worker Parity (`internal/store/hardware.go`, `internal/api/hardware.go`, `worker/src/index.ts`)**:
  - Persisted peripheral configuration in the SQLite `settings` table (`hw_*` keys — zero schema bump) with `ADMIN`/`MANAGER` RBAC enforcement and `system_audit_events` logging (`HARDWARE_CONFIG_UPDATED`, `PRINTER_TEST_PRINTED`, `CASH_DRAWER_KICKED`, `ORDER_RECEIPT_PRINTED`).
  - Added `/api/v1/hardware/{status,config,printer/test,drawer/kick,scale/read,scale/simulate}` and `POST /api/v1/orders/{id}/print` on local `agry.exe` (`hardware_mode: "local-direct"`), with clean browser-only parity (`hardware_mode: "browser-only"`, `501` on direct local endpoints) on Cloudflare Workers.
- **POS UI Peripheral Controls (`web/static/index.html`, `web/static/js/api.js`, `web/static/js/app.js`)**:
  - Added **Hardware & Peripherals** setup & diagnostics modal (`Catalog & Tools → Hardware & Peripherals`).
  - Added **Read Live Scale** capture inside Packing Bay's actual-weight modal enforcing both stability (`ST`) and freshness watchdog checks before filling weight.
  - Added **Direct Thermal Print** and **Raw .ESCPOS** download buttons to the Receipt modal alongside Browser Print.
- **Windows HIL Field Validation Kit & CI Integration (`docs/WINDOWS_HIL_RUNBOOK.md`, `scripts/windows-hil-smoke.ps1`, `.github/workflows/ci.yml`)**:
  - Added a complete 9-scenario Windows HIL validation runbook (`HIL-01`..`HIL-09`, all physical booth items honestly tracked as **BLOCKED** pending physical equipment) and a runnable PowerShell smoke harness bundled in every Windows release ZIP and executed natively in GitHub Actions `verify-windows`.
  - Hardened `scripts/contract-parity.mjs` with ephemeral free loopback port allocation and detached process-group cleanup, plus `/api/v1/hardware/status` dual-runtime parity checks.
- **Automated Tests**: Added `internal/hardware/hardware_test.go` (ESC/POS byte sequences, live TCP mock printer, file spooler, drawer gating, `kg`/`g`/`lb`/`US`/`OL` parser, deterministic freshness watchdog clock expiry) and `internal/api/hardware_test.go` (RBAC, SQLite persistence across restart, scale simulator → order weight update, direct print, `.escpos` download, audit log).

## [0.8.0-rc.1] — 2026-12-22 (Test Candidate — Phase 5: Cloud/SQLite Parity & Synchronization Hardening)

### Added
- **Authoritative API Contract & Explicit Synchronization Ownership (`docs/API_CONTRACT.md`, `tests/contract/vectors.json`)**:
  - Defined single authoritative REST API contract (`contract_version: "1.0.0"`, `schema_version: 7`) and explicit single-owner persistence model (`sync_ownership: "local-sqlite-primary"` on Windows `agry.exe` vs `"cloudflare-d1-standalone"` on Workers+D1), explicitly prohibiting unsafe multi-master replication while preserving 100% offline local POS operation.
  - Surfaced `contract_version`, `deployment_mode`, `sync_mode`, and `sync_ownership` on `GET /api/v1/health` across both runtimes.
- **Shared Cross-Runtime Contract & Financial Parity Tests (`internal/domain/contract_test.go`, `worker/test/contract.test.ts`, `scripts/contract-parity.mjs`)**:
  - Verified Go and Cloudflare Worker against the same machine-readable vectors (`tests/contract/vectors.json`) for integer centavo line totals, discount/VAT order totals, state-machine transitions, password policy, and CSV formula neutralization.
  - Added live dual-runtime parity test runner (`npm run test:contract` -> `scripts/contract-parity.mjs`) launching live Go/SQLite and `wrangler dev --local` Worker/D1 servers side-by-side and asserting byte-for-byte financial parity, idempotent replay (`201` -> `200`), optimistic concurrency (`409 Conflict`), zero-PII customer display, mandatory-reason wastage, Philippine-time reporting, and backup endpoint parity; wired into GitHub Actions CI (`verify-contract-parity`) as a required pre-release gate.
- **Verified Backup Management & Safe Offline CLI Restoration (`internal/store/recovery.go`, `cmd/agry/main.go`, `internal/store/recovery_test.go`)**:
  - Added `ADMIN`-only `GET /api/v1/admin/backups` (lists local `.db` snapshots with size, UTC mtime, and SHA256; D1 parity returns Time Travel guidance) and `POST /api/v1/admin/backups` (creates on-demand verified `VACUUM INTO` snapshots).
  - Added `agry.exe --restore <backup.db> --db <target.db>` offline restoration CLI: pre-validates `PRAGMA quick_check`, `foreign_key_check`, and `schema_migrations` version BEFORE modifying the live DB, creates a timestamped `.pre-restore-*.bak` safety copy, replaces the target atomically, removes stale WAL/SHM sidecars, and re-verifies startup integrity.
- **Disconnected Station Sync Hardening, Bounded Retries & Conflict Quarantine (`web/static/js/api.js`, `web/static/js/app.js`, `index.html`)**:
  - Added bounded exponential-backoff retries on transient `GET` failures in `api.js` (never blindly retrying non-idempotent mutations).
  - Upgraded the offline order queue (`agry_offline_order_queue_v1`) with `client_request_id` deduplication, bounded exponential backoff + jitter (`max_attempts = 5`, `2s..32s`), `401` pause-without-loss, and persistent **Sync Conflict Quarantine** (`agry_sync_conflicts_v1`) so conflicting/rejected offline orders are never silently dropped.
  - Added **Sync Queue & Backups** modal (accessible from the sidebar sync pill, banner, and Catalog & Tools) showing sync ownership, pending queue, quarantined conflicts (**Retry Once**, **Export JSON**, **Dismiss**), local backups (**Create Snapshot Now**), and the CLI restore command.

## [0.7.0-rc.1] — 2026-12-22 (Test Candidate — Phase 4: Agricultural Inventory Management & Business Reporting)

### Added
- **Suppliers, Purchase Orders & Pack-to-Base Receiving (SQLite Schema v7 & D1 Migration `0005_inventory_reporting.sql`)**:
  - Added `suppliers`, `purchase_orders`, and `purchase_order_items` tables with `/api/v1/suppliers` (`GET`/`POST`/`PUT`) and `/api/v1/purchase-orders` (`GET`/`POST`, `/{id}`, `/{id}/receive`, `/{id}/cancel`).
  - Extended `products` with `cost_cents`, `reorder_qty_milli`, `pack_unit`, and `pack_size_milli` (e.g., `1 sack = 25.000 kg`) so POs accept `pack_count` and convert cleanly to exact milli-units.
  - Partial/full PO receiving atomically increases stock, recalculates exact integer weighted moving-average `cost_cents`, logs `stock_movements`, and creates traceable harvest lots.
- **Lot / Batch & Expiry Tracking (FEFO), Spoilage/Wastage & Physical Stocktake**:
  - Added `inventory_lots` (`GET /api/v1/inventory/lots?product_id=&status=&expiring_days=`) ordered First-Expired-First-Out (FEFO) with expiring-soon and expired alerts.
  - Added `inventory_adjustments` (`GET`/`POST /api/v1/inventory/adjustments`) for `SPOILAGE`, `WASTAGE`, `DAMAGE`, `SHRINKAGE`, and `CORRECTION` with **mandatory reason**, optional `lot_id` disposal (`DISPOSED`/`DEPLETED`), and exact integer `cost_impact_cents`.
  - Added atomic multi-product **Physical Stocktake** (`POST /api/v1/inventory/stocktake`) recording `STOCKTAKE` variances across `stock_movements` and `inventory_adjustments`.
- **Immutable Order Cost Snapshots, Inventory Valuation & Philippine-Time Business Reporting**:
  - Added `order_items.unit_cost_cents` snapshotted from `products.cost_cents` at order/preorder creation so historical COGS and gross profit remain immutable even after future supplier cost updates.
  - Added `settings.branch_code` (default `MAIN`), `GET /api/v1/inventory/valuation`, and `GET /api/v1/reports/business?from=YYYY-MM-DD&to=YYYY-MM-DD` (Philippine Standard Time `UTC+8` bounds) reporting sales, COGS, gross profit, margin bps, refunds/voids, wastage losses, per-SKU profitability, and supplier purchase history.
  - Added 4 Excel/LibreOffice formula-injection-safe CSV exports (`ADMIN`/`MANAGER`): `/api/v1/interop/inventory-valuation.csv`, `/api/v1/interop/wastage.csv`, `/api/v1/interop/profitability.csv`, and `/api/v1/interop/purchases.csv`.
- **POS UI & Full Go/Cloudflare Parity**:
  - Added **Suppliers & POs**, **Lots & Expiry**, **Spoilage / Wastage**, **Stocktake**, **Valuation**, and **Business & Profit Report** modals in `web/static/js/app.js` + `index.html`, plus product Cost/Reorder/Pack fields and `Branch Code` setting.
  - Ported all Phase 4 endpoints and CSV exports 1:1 to `worker/src/procurement.ts` and `worker/src/index.ts`.
- **Automated Tests**: Added `internal/api/procurement_test.go` (full Go E2E including pack conversion, moving-average cost, immutable COGS snapshot, FEFO lots, spoilage, stocktake, valuation, PHT business report, RBAC `403`, and formula-safe CSVs) and expanded `worker/test/worker.test.ts` (8/8 tests).

## [0.6.0-rc.1] — 2026-12-21 (Test Candidate — Phase 3: Drive-Through Operational Improvements & Cashier Shifts)

### Added
- **Configurable Multi-Lane Queue Monitoring & Vehicle Matching**:
  - Extended `/api/v1/orders` with `?lane=` and `?q=` filters (matching queue number, vehicle plate/tag, claim code, or customer name).
  - Added compact **Lane Filter Strips** (with live per-lane active counts) and quick vehicle/order search bars across both **Packing Queue** and **Pickup Window**.
  - Upgraded `/api/v1/display/queue` (public, zero-PII) and `/customer` (`web/static/customer.html`, `customer.js`) with lane filter pills (`?lane=...`), live per-lane queue counts (`lane_summary`), high-contrast lane badges, and unified Go/Worker response parity.
- **Packing Assignment, Actual-Weight Verification, Controlled Recall & Pickup Verification (SQLite Schema v6 & D1 Migration `0004_operations.sql`)**:
  - Added `POST /api/v1/orders/{id}/assign` (claim/assign/unassign packer, reassign lane or vehicle tag with optimistic concurrency `version`).
  - Added `ordered_qty_milli` and `weight_verified` tracking on `order_items` so weighted produce displays **Needs Scale** vs **Weighed ✓** badges (and original ordered vs actual scale weight) in the Packing Queue.
  - Added `POST /api/v1/orders/{id}/recall` requiring a mandatory audit reason to recall `READY` or `PACKING` tickets back to `PACKING`/`QUEUED` with optional lane/packer reassignment.
  - Added `POST /api/v1/orders/{id}/verify-pickup` validating customer handoff via `CLAIM_CODE`, `VEHICLE_TAG`, or `ORDER_NO`, recording verification metadata, and optionally completing paid handoffs.
  - Added `ABANDONED` order status and `POST /api/v1/orders/{id}/abandon` (`ABANDONED`, `NO_SHOW`, `INCOMPLETE`) with mandatory reason and explicit `restore_stock` toggle (restore intact inventory vs leave unrecoverable/spoiled perishables deducted), tracked in `DailyReport.abandoned_orders`.
- **Cashier Shift Management & Cash Drawer Reconciliation**:
  - Added `cashier_shifts` and `cash_drawer_movements` tables (SQLite v6 & D1 `0004_operations.sql`) plus `/api/v1/shifts/open`, `/api/v1/shifts/current`, `/api/v1/shifts`, `/api/v1/shifts/{id}/movements` (`PAID_IN`, `PAID_OUT`, `CASH_DROP` with mandatory reason), `/api/v1/shifts/{id}/close` (exact centavo `expected_cash_cents`, `counted_cash_cents`, and over/short `variance_cents`), and formula-safe `/api/v1/interop/shifts.csv`.
  - Added live **Shift Status Pill** in the titlebar (`F8` shortcut) opening the **Cashier Shift & Cash Drawer Reconciliation** modal.
- **Automated Tests**: Added `internal/api/operations_test.go` covering full Phase 3 Go E2E workflows and expanded `worker/test/worker.test.ts` with `ABANDONED` state-machine and `exportShiftsCSV` tests.

## [0.5.0-rc.1] — 2026-12-21 (Test Candidate — Phase 2: Provider-Independent Payment Gateway Architecture)

### Added
- **Provider-Independent Payment Gateway Architecture (`internal/payments/*`)**:
  - Added single authoritative `Provider` interface and `Registry` supporting interchangeable adapters without rewriting POS logic:
    - `CashAdapter` (`cash`): Always-available offline `CASH` and `VOUCHER` settlement.
    - `SandboxAdapter` (`sandbox`): Built-in offline simulator for `QRPH`, `GCASH`, `CARD`, and `EWALLET` with dynamic QR payload generation, cryptographic HMAC-SHA256 webhooks (`X-Agry-Sandbox-Signature`), server-side verification, failure/expiry simulation, and refunds.
    - `PayMongoAdapter` (`paymongo`), `MayaAdapter` (`maya`), and `XenditAdapter` (`xendit`): Production-ready pure-Go HTTP adapters configured strictly via environment variables (never stored in frontend or plain SQLite) with exact integer centavo amounts, official signed webhook verification (`Paymongo-Signature` with 5-min replay window, `X-Maya-Signature`, `X-Callback-Token`), server-side verification, and refunds.
- **Separated Payment Ledger, Idempotent Webhooks & Daily Reconciliation (SQLite Schema v5 & D1 Migration `0003_payments.sql`)**:
  - Added `payment_transactions`, `payment_refunds`, and `payment_webhook_events` tables (never storing raw card numbers, CVVs, or card auth secrets).
  - Added `/api/v1/payments/providers`, `POST /api/v1/payments/offline-mode`, `POST /api/v1/orders/{id}/payments/session` (idempotent), `GET /api/v1/orders/{id}/payments`, `GET /api/v1/payments/{id}/qr.svg` (offline SVG dynamic QR), `POST /api/v1/payments/{id}/verify` (server-side verification), `POST /api/v1/payments/{id}/cancel` (unlocks order for retry/cash fallback), `POST /api/v1/payments/{id}/refund` (`ADMIN`/`MANAGER` full/partial centavo refund with mandatory reason), `POST /api/v1/webhooks/payments/{provider}` (cryptographically signed + idempotent deduplication), `POST /api/v1/payments/sandbox/simulate`, `GET /api/v1/payments/reconciliation`, `GET /api/v1/payments/webhooks`, and `GET /api/v1/interop/payments.csv`.
  - Direct counter `CreateOrder` (`pay_now`) and `PayOrder` automatically record matching `payment_transactions` rows in the same ACID transaction so daily reconciliation accounts for 100% of sales with zero unmatched orders.
- **Web UI Payment Upgrades (`web/static/js/app.js`, `api.js`, `index.html`)**:
  - Upgraded Checkout modal with `CASH`, `QRPH`, `GCASH`, `CARD`, `EWALLET`, and `VOUCHER`; automatically disables online methods when offline or in Cash-Only Mode while keeping Cash 100% operational.
  - Added **Dynamic Payment QR** modal (offline-rendered SVG QR, server-side **Verify Status**, **Cancel & Pay Cash** recovery, and sandbox signed-webhook simulator buttons).
  - Added **Daily Payment Reconciliation** modal (Gross/Refunded/Net PHT KPIs, provider+method table, **Payments CSV** export, and Manager/Admin **Refund** workflow) plus **Online Payments / Offline Cash-Only** toggle.
- **Automated Tests**: Added `internal/payments/payments_test.go` (mock PayMongo HTTP + HMAC replay tests, Maya/Xendit webhook verification, offline-mode isolation), `internal/api/payments_test.go` (full E2E payment session, dynamic QR, forged webhook `401`, signed webhook settlement, refund RBAC & math, offline fallback, reconciliation & CSV), and expanded `worker/test/worker.test.ts`.

## [0.4.0-rc.1] — 2026-12-21 (Test Candidate — Phase 1: RBAC Staff Accounts, Security Hardening & Go/Worker Parity)

### Added
- **Individual Staff Accounts & Role-Based Access Control (RBAC) — Go/SQLite Schema v4 & D1 Migration `0002_rbac_security.sql`**:
  - Added individual staff accounts (`ADMIN`, `MANAGER`, `CASHIER`, `PACKING`) stored in `users` with seamless migration of legacy v3 `admin` credentials.
  - Added `/api/v1/auth/*` (retaining `/api/v1/admin/*` aliases), `/api/v1/users` (`GET`/`POST`), `/api/v1/users/{id}` (`PUT`, protecting the last active `ADMIN`), and `/api/v1/users/{id}/reset-password` (`POST`).
  - Added **Manage Staff** (`ADMIN` only) and **Security Audit** (`ADMIN`/`MANAGER`) modals in the Web UI (`web/static/js/app.js`) with live role badges (`username (ROLE)`) in the titlebar.
- **Mandatory Password Rotation, Strong Password Policy & DB-Backed Lockout**:
  - Seeded default `admin` and admin-created/reset staff accounts require immediate password rotation (`must_change_password = 1`); privileged API routes return `403` (`code: "password_change_required"`) until rotated, and the Web UI immediately launches the mandatory strong-password update modal.
  - Enforced shared strong password policy (`8..128` chars, >=1 letter + >=1 number, blocks common passwords and matching username) identically in Go (`internal/domain/state.go`) and Cloudflare Worker (`worker/src/domain.ts`).
  - Enforced DB-backed 5-attempt / 5-minute account lockout (`429 Too Many Requests`) across both Go/SQLite and Cloudflare D1 isolates, plus live `active` and `password_version` session validation on every request.
- **Immutable Security Audit Trail (`system_audit_events` & `GET /api/v1/audit/system`)**:
  - Logs login successes/failures, account lockouts, password changes/resets, user creation/updates, `ACCESS_DENIED` events, product/settings/stock changes, voids, DB integrity checks, and backup downloads with actor user ID, role, target, and client IP.
- **Least-Privilege Customer Display & Transport Hardening**:
  - Added public zero-PII `GET /api/v1/display/queue` endpoint (exposing only `queue_number`, `lane`, `vehicle_tag`, `status`, `updated_at`) and switched `/customer` (`web/static/js/customer.js`) to use it without requiring Staff PIN or exposing order totals/phone numbers.
  - Enforced HTTPS/HSTS remote guard (`Strict-Transport-Security` on HTTPS, `426 Upgrade Required` on cleartext remote HTTP for non-private hosts) and protected `GET /api/v1/orders`, `/api/v1/reports/*`, `/api/v1/interop/orders.csv`, and `ADMIN`-only `backup.db`.

### Fixed
- **Go Preorder Oversell Race (`internal/store/preorders.go`)**: Checked `prod.StockMilli < spec.QtyMilli` and deducted stock atomically with `WHERE id = ? AND active = 1 AND stock_milli >= ?` (`409 Conflict`), achieving parity with the Cloudflare Worker.
- **Go `ListOrders` N+1 Query (`internal/store/orders.go`)**: Replaced per-order `order_items` queries with a single `WHERE order_id IN (...)` hydration query and added missing indexes (`idx_products_active_cat_name`, `idx_orders_claim_code`).
- **Go↔Worker Business Date & Receipt Parity**: Standardized Go `businessDate()` to Philippine Standard Time (`Asia/Manila`, UTC+8) matching Worker reporting, added `settings` to Worker `/receipt` JSON, and added compensating cleanup on failed D1 `order_items` batch inserts.

## [0.3.0-rc.1] — 2026-12-21 (Test Candidate — Cloudflare Workers + D1 & Full Offline/PWA Cloud Readiness)

### Added
- **Cloudflare Workers (with Static Assets) + Cloudflare D1 Backend (`worker/src/*`, `migrations/0001_init.sql`, `wrangler.jsonc`, `package.json`)**:
  - Full TypeScript port of Agry's `/api/v1/*` contract backed by Cloudflare D1 (`DB.batch()` atomic writes, single-query `order_items` hydration eliminating N+1 row reads, extra indexes `idx_products_active_cat_name` and `idx_orders_claim_code`, and atomic `stock_milli >= qty_milli` preorder oversell protection).
  - Stateless Web Crypto PBKDF2-HMAC-SHA256 + HMAC-SHA256 signed Admin sessions (`AGRY_SESSION_SECRET`) with D1 `admin_password_version` revocation across edge isolates, plus strict `AGRY_STAFF_PIN` enforcement across all non-public staff routes.
  - Serves `web/static/` directly via Cloudflare Workers Static Assets with edge security headers (`web/static/_headers`) and zero changes to the offline Go/Windows `agry.exe` binary.
- **Full Android PWA Installability & Windows POS Cloud-Outage Resilience**:
  - Added `192×192` and `512×512` PNG app icons (`web/static/icons/`), updated `manifest.webmanifest`, and added an app-shell Service Worker (`web/static/sw.js`) that never caches `/api/*`.
  - Added smart SSE-vs-polling detection (`sync_mode: "poll"` on Cloudflare Workers vs live SSE on local `agry.exe`), terminal-status polling stop on Android tracker, cached offline catalog (`localStorage`), and an idempotent **Offline Sale Sync Queue** that queues sales during internet drops and replays them automatically on reconnect.
- **CI & Automated Tests**: Added Vitest unit tests (`worker/test/worker.test.ts`) and a `verify-cloudflare-worker` CI job running `npm ci`, `npm run typecheck`, `npm test`, `npm run db:migrate:local`, and `npm run build` alongside existing Linux & Windows Go checks.

## [0.2.0-rc.4] — 2026-12-15 (Test Candidate — Left-Aligned POS Entry, Batch Stock Acceptance & Power-Loss Fail-Safes)

### Changed
- **Left-Aligned Order POS Central Ledger**: Left-aligned all central catalog columns (`SKU`, `Product`, `Stock`, `Price`, `Quick Add`) for effortless top-to-bottom scanning.
- **Standard `+1` + Inline Qty Entry + `Add` Row Controls**: Replaced multi-button pads with a uniform `+1` button, a compact numeric quantity input (`Qty`, supports decimals for weighted items and whole units for sacks/trays/bundles, `Enter` to submit), and an `Add` button for larger amounts without opening popups.

### Added
- **Multi-Item Batch Stock Acceptance (`Receive Stock (Batch)` & `Stock Log`, Schema v3)**:
  - Additive SQLite v3 tables (`stock_batches` + `stock_movements`) with idempotent `client_request_id` batch submission (`POST /api/v1/inventory/receive`) and movement audit log (`GET /api/v1/inventory/movements`).
  - Supports both **Receive Delivery (`+ Add`)** and **Physical Stocktake (`Set exact count`)** across multiple products in one atomic ACID transaction with live `New Stock` previews and instant multi-station SSE broadcast.
- **Power-Interruption & Data-Glitch Fail-Safes**:
  - **Startup `PRAGMA quick_check`**: Detects corrupted SQLite pages immediately on startup rather than serving silently corrupted sales data.
  - **Atomic Backups & Pre-Migration Snapshots**: `BackupTo` writes via `VACUUM INTO` temp file + atomic rename; automatic pre-migration safety backup before schema upgrades; rotating 7-day automatic daily backups under `<data-dir>/backups/agry-auto-YYYY-MM-DD.db`.
  - **Admin DB Integrity Verification (`POST /api/v1/admin/verify-db`)**: Runs full `PRAGMA integrity_check` and `PRAGMA foreign_key_check` with WAL/DB size and auto-backup diagnostics right from **Catalog & Tools**.
  - **Client Draft Ticket Crash Recovery (`localStorage`)**: Automatically preserves the active POS cart, lane, vehicle, notes, discount, and `client_request_id` across page reloads or sudden brownouts, and auto-resyncs all stations upon SSE reconnect.
  - **Hardened Input & FK Validity**: Strips control characters and enforces UTF-8/numeric bounds on product and stock batch writes; `DeleteProduct` checks both `order_items` and `stock_movements` so historical inventory audit records are never orphaned.
- **Multi-Login, Live SSE Sync & Crash-Recovery `-race` Tests**: Automated verification of concurrent 3-station admin logins, session isolation, password-change revocation, multi-client live SSE delivery, atomic/idempotent stock batch receiving, and simulated uncheckpointed-WAL power-loss recovery.

## [0.2.0-rc.3] — 2026-12-15 (Test Candidate — Admin Product Management)

### Added
- **Admin Account Authentication (`admin` / `admin`)**: Local SQLite-persisted admin credentials hashed with pure-Go PBKDF2-HMAC-SHA256 (default username `admin`, default password `admin`, changeable in-app), backed by in-memory 8-hour session tokens (`HttpOnly; SameSite=Strict` cookie + `X-Agry-Admin-Token` header) and per-IP login rate limiting (`10 attempts/min` -> `429`).
- **Admin-Protected Product Catalog Management (Add, Edit Text, Quick Edit Price, Safe Remove)**:
  - Titlebar `Admin` / `Admin ✓` indicator and Catalog lock/unlock bar (`Admin Login`, `Change Password`, `Lock Admin`, `Show Archived` toggle).
  - `+ Add Product`, 1-click **`Price`** quick-edit modal, full **`Edit`** modal (SKU, Product Name/text, Category, Unit, Price, Stock, Low-stock, Weighted, Active), and **`Remove`** confirmation (`DELETE /api/v1/products/{id}`).
  - **Foreign-Key-Safe Product Removal**: Unused products are hard-deleted permanently; products referenced by historical order receipts are safely archived (`active = 0`) so POS & Android `/preorder` hide them while keeping Z-Reports and past receipts intact.
- **Admin Guard on Catalog Writes**: `POST /api/v1/products`, `PUT /api/v1/products/{id}`, `DELETE /api/v1/products/{id}`, `POST /api/v1/interop/catalog.csv`, and `POST /api/v1/admin/password` require an authenticated admin session (`401` otherwise), while cashier Order POS, Packing, Pickup, and Android Preorder flows stay fast without admin login.

## [0.2.0-rc.2] — 2026-12-15 (Test Candidate — Compact Row-Based POS Layout)

### Changed
- **Compact Row-Based Central Catalog**: Replaced square product grid pads in Order POS with a hairline-divided horizontal ledger (`SKU`, `Product`, `Stock`, `Price`, `Quick Add`) plus a single-row scrollable category strip, displaying ~14–16 agricultural products above the fold on 1280×720 Windows laptops.
- **Compact Row-Based Upper-Right Ticket Pane**: Replaced padded lane tiles and stacked boxes with inline horizontal form rows (`Lane`, `Vehicle`, `Note`) and single-line cart item rows (`Item` | `− [qty] +` | `Total` | `×`) with live item counter.

## [0.2.0-rc.1] — 2026-12-15 (Test Candidate — Onsite Windows + Android Preorder)

### Added
- **Android Customer Preorder PWA (`/preorder` + `/manifest.webmanifest`)**: Mobile-first Dark Green & Light Green storefront inspired by Shopify/WooCommerce click-and-collect—live stock badges (`In Stock` / `Low Stock` / `Sold Out`), category chips, sticky bottom basket bar, scheduled pickup slots, Pay-at-Window options, 1-tap **Reorder Last Basket**, and a live 4-stage **Order Status Tracker** with Pickup Claim Code (`AG-XXXX`).
- **Windows Organization Preorder Hub (`Preorders` tab)**: Dedicated intake queue showing incoming Android preorders live over SSE with 1-tap **Accept to Packing** (`PREORDER -> QUEUED`) or **Decline** (restoring reserved stock), plus an offline-generated SVG QR code (`/api/v1/interop/preorder-qr.svg`) and detected hub LAN IPv4 address for drive-thru customer onboarding.
- **SQLite Schema v2 Migration**: Seamless additive upgrade adding `source`, `customer_name`, `customer_phone`, `pickup_slot`, `claim_code`, and `tracker_token` to `orders`, plus `preorders_enabled` and `pickup_slots` store settings.
- **Least-Privilege Preorder Security**: Public `/api/v1/preorder/*` endpoints stay isolated from staff `AGRY_LAN_PIN`, enforce a per-IP burst rate limiter (`10 req/min` -> `429`), respect the operator `preorders_enabled` toggle, and guard customer order tracking with a constant-time 128-bit `tracker_token`.

## [0.1.0-rc.2] — 2026-12-14 (Test Candidate)

### Changed
- **Simplified Minimalist UI (AE Reviewer style, Dark Green & Light Green)**: Slim `40px` dark-green titlebar, compact `216px` dark-green left navigation rail, monochrome Dark Green / Light Green + White palette (`tokens.css`), harmonized Night mode, concise quick-add buttons (`+0.5 / +1 / Weigh`, `+1 / +2 / +5`), and top-right non-obstructive toast notifications.

### Added
- **Order Audit Trail Modal**: New `Audit` button on Pickup Window order history displaying the immutable per-order event timeline (`GET /api/v1/orders/{id}/audit`).
- **Automated Tag-Triggered GitHub Release Publishing**: Pushing `v*` tags now runs both Linux (`-race`) and native Windows x64 build/smoke-test gates and attaches `agry-v*-windows-amd64.zip` and `SHA256SUMS.txt` directly to the GitHub Release.

### Security
- **Cross-Origin CSRF Protection**: Blocks cross-origin (`Origin` host mismatch) and `Sec-Fetch-Site: cross-site` mutating requests to `/api/*` (`403 Forbidden`).
- **LAN PIN Protection for Database Backups**: `GET /api/v1/interop/backup.db` now enforces `X-Agry-Pin` when `AGRY_LAN_PIN` is enabled; UI backup button downloads via authenticated `fetch()` Blob.
- **Strict Date Validation**: Enforces `YYYY-MM-DD` format on `date` query parameters for `/api/v1/orders`, `/api/v1/reports/daily`, and `/api/v1/interop/orders.csv` (`400 Bad Request` on malformed input), preventing header/filename injection.
- **CSV Formula Injection Neutralization**: Neutralizes leading spreadsheet formula characters (`=`, `+`, `-`, `@`, tab, CR) on exported text fields for Windows Excel safety.

## [0.1.0-rc.1] — 2026-12-14 (Test Candidate)

### Added
- **Single-binary Windows POS (`agry.exe`)** built with pure Go (`CGO_ENABLED=0`), embedded SQLite (`modernc.org/sqlite`), and embedded offline vanilla HTML/CSS/JS Web UI.
- **Order Window POS**: Fast agricultural product grid, keyboard-wedge `SKU*WEIGHT` barcode/scale parser, fractional weight & discrete unit controls, drive-thru lane & vehicle tagging, flat/percentage discounts, idempotent order creation (`Send to Packing` / `Pay & Send`).
- **Packing & Weighing Bay Queue (KDS)**: Real-time `QUEUED -> PACKING -> READY` workflow with live elapsed SLA alerts and packing-bay actual weight adjustment with automatic total and stock recalculation.
- **Pickup & Cashier Window**: Ready-queue settlement, exact change calculator (Cash, E-Wallet, Card, Voucher), auditable void/cancel with automatic stock restoration, and 80mm/58mm thermal receipt print/text export.
- **Customer Queue Display (`/customer`)**: Dedicated live status board for secondary monitors or LAN tablets/laptops.
- **Inter-System Operation & Durability**: SQLite `WAL` + `synchronous=FULL` persistence, optimistic concurrency (`version` -> `409 Conflict`), versioned `/api/v1/*` API + SSE live sync, RFC 4180 CSV catalog import/export, daily orders CSV export, daily shift Z-report, hot `VACUUM INTO` `.db` backup, and optional `AGRY_LAN_PIN` write protection.
- **CI/CD & Packaging**: GitHub Actions workflow testing Linux (`-race`) and native `windows-latest` build + `/api/v1/health` smoke test + ZIP/SHA256 packaging.

### Verification Status
- Released as **Test Candidate (`0.1.0-rc.2`)** pending physical Windows workstation, thermal receipt printer, and USB barcode/scale field validation (see `docs/TESTING.md`).

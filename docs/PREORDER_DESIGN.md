# Agry v0.2.0 — Onsite + Android Customer Preorder Design

Inspired by **Shopify POS + Online Store** and **WooCommerce Click-and-Collect**, adapted to Agry's offline-first, single-binary Windows (`agry.exe`) and mobile Android constraints.

## 1. Platform Split (Organization vs. Customer)

| Role | Platform | Route / Interface | Responsibilities |
| --- | --- | --- | --- |
| **Organization / Operations Hub** | **Windows 10/11 PC / Laptop** (`agry.exe`) | `/` (`Order POS`, `Preorders`, `Packing Queue`, `Pickup Window`, `Catalog & Tools`) & `/customer` | Authoritative SQLite catalog & stock owner, onsite drive-thru POS, incoming preorder review (`Accept` / `Decline`), actual scale-weight adjustment, payment settlement, receipts, Z-reports, CSV/DB backups, and offline QR poster generation. |
| **Customer Preorder** | **Android Phones** (Installable Mobile PWA) | `/preorder` + `/manifest.webmanifest` | Zero-Play-Store-friction mobile storefront (scan booth QR or open LAN/tunnel URL, optional "Add to Home Screen"), live stock visibility, scheduled pickup slot selection, 1-tap "Reorder Last Basket", private Pickup Claim Code (`AG-XXXX`), and live 4-stage order tracker. |

## 2. WooCommerce / Shopify Features Adapted vs. Skipped

### Adapted (High Value for Local Agri Drive-Thru)
1. **Unified Live Catalog & Stock Badges**: Android `/preorder` reads active items directly from Windows SQLite (`In Stock`, `Low Stock`, `Sold Out`) and blocks ordering out-of-stock produce.
2. **Channel Tagging (`ONSITE` vs `PREORDER`)**: Every ticket records its origin channel, customer contact, requested pickup slot, and Pickup Claim Code so booth staff match arriving vehicles instantly.
3. **Preorder Approval Intake (`PREORDER -> QUEUED`)**: Mirrors WooCommerce `Pending/On-Hold -> Processing`. Incoming Android preorders land in the Windows **Preorders** tab; staff tap **Accept to Packing** (sending it into the KDS weighing queue) or **Decline** (restoring reserved stock atomically with a reason).
4. **Live Mobile Order Tracker & Reorder**: Mirrors Shopify Shop App order status. Customers see `Preorder Sent -> Accepted -> Packing & Weighing -> Ready at Window`, including live recalculated totals once produce is weighed, plus 1-tap **Reorder Last Basket** stored locally on Android.
5. **Offline QR Code Onboarding**: Windows generates a scannable SVG QR code (`/api/v1/interop/preorder-qr.svg`) pointing to the hub's LAN IPv4 `/preorder` URL—zero external QR APIs.

### Intentionally Skipped
- External shipping couriers (J&T / Flash waybills), SaaS subscriptions, and online payment gateways requiring lengthy KYC/merchant onboarding. Settlement defaults cleanly to **Pay at Drive-Thru Window** (Cash, GCash/Maya QR, Card, Voucher).

## 3. Security Model for Public Android Preorders

- **Least-Privilege Endpoints**: Android customers only call `/api/v1/preorder/catalog`, `POST /api/v1/preorder/orders`, and `GET /api/v1/preorder/orders/{id}?token=<tracker_token>`.
- **Zero Staff Privilege Leakage**: Customer phones never receive the staff `AGRY_LAN_PIN`, cannot list other customers' orders, and cannot access staff POS/settings/backup APIs.
- **Private Order Tracking**: Each preorder generates a cryptographically random 128-bit `tracker_token` verified with constant-time comparison (`subtle.ConstantTimeCompare`).
- **Anti-Spam Rate Limiting**: `POST /api/v1/preorder/orders` enforces per-client-IP rate limiting (`10 requests / minute`) and respects the operator's `preorders_enabled` kill switch.

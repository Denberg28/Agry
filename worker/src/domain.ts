// Worker — Exact Integer Pricing, Order State Machine & Input Sanitization
// Parity with internal/domain/state.go: all money in integer centavos and all
// quantities/weights in milli-units (1000 = 1.000 kg or 1 pc). Zero float math.

import { HttpError, OrderItem, ReceiptTemplate, Settings, UserRole } from "./types";

export const MAX_ITEMS_PER_ORDER = 200;
export const MAX_QTY_MILLI = 1_000_000_000;
export const MAX_PRICE_CENTS = 1_000_000_000;
export const MAX_STOCK_MILLI = 1_000_000_000;
export const MAX_TAX_RATE_BPS = 5000;
export const MAX_DISCOUNT_BPS = 10000;
export const MAX_BATCH_STOCK_ITEMS = 200;

export const VALID_PAYMENT_METHODS = new Set(["CASH", "GCASH", "QRPH", "EWALLET", "CARD", "VOUCHER"]);
export const VALID_USER_ROLES = new Set<UserRole>(["ADMIN", "MANAGER", "CASHIER", "PACKING"]);

const COMMON_WEAK_PASSWORDS = new Set([
  "admin",
  "admin123",
  "admin1234",
  "password",
  "password1",
  "password123",
  "12345678",
  "123456789",
  "qwerty123",
  "welcome1",
  "agry1234",
]);

export function validateUserRole(raw: unknown): UserRole {
  const r = String(raw ?? "").trim().toUpperCase() as UserRole;
  if (!VALID_USER_ROLES.has(r)) {
    throw new HttpError(400, `unsupported role "${String(raw ?? "")}" (use ADMIN, MANAGER, CASHIER, or PACKING)`);
  }
  return r;
}

export function validateStrongPassword(username: string, password: string): void {
  const p = String(password ?? "");
  if (p.length < 8 || p.length > 128) {
    throw new HttpError(400, "password must be 8..128 characters");
  }
  if (!p.trim()) {
    throw new HttpError(400, "password cannot be blank");
  }
  const lower = p.trim().toLowerCase();
  if (COMMON_WEAK_PASSWORDS.has(lower)) {
    throw new HttpError(400, "password is too common; choose a stronger password");
  }
  const u = String(username || "").trim().toLowerCase();
  if (u && lower === u) {
    throw new HttpError(400, "password cannot match username");
  }
  if (!/[a-zA-Z]/.test(p) || !/[0-9]/.test(p)) {
    throw new HttpError(400, "password must include at least one letter and one number");
  }
}

export function defaultReceiptTemplate(): ReceiptTemplate {
  return {
    header_title: "",
    header_sub: "",
    header_extra: "",
    paper_width: 32,
    font_size_pt: 8,
    feed_lines: 2,
    show_queue_lane: true,
    show_order_id: true,
    show_vehicle: true,
    show_customer: true,
    show_status: false,
    show_time: true,
    show_unit_price: true,
    show_payment: true,
    footer_text: "",
    footer_extra: "",
  };
}

export function normalizeReceiptTemplate(raw?: Partial<ReceiptTemplate> | null): ReceiptTemplate {
  const def = defaultReceiptTemplate();
  if (!raw || typeof raw !== "object") return def;
  const trim = (v: unknown, max: number) => String(v ?? "").trim().slice(0, max);
  let paperWidth = Math.trunc(Number(raw.paper_width));
  if (!Number.isFinite(paperWidth) || paperWidth < 24 || paperWidth > 48) paperWidth = def.paper_width;
  let fontSizePt = Math.trunc(Number(raw.font_size_pt));
  if (!Number.isFinite(fontSizePt) || fontSizePt < 6 || fontSizePt > 12) fontSizePt = def.font_size_pt;
  let feedLines = Math.trunc(Number(raw.feed_lines));
  if (!Number.isFinite(feedLines) || feedLines < 0 || feedLines > 6) feedLines = def.feed_lines;
  return {
    header_title: trim(raw.header_title, 100),
    header_sub: trim(raw.header_sub, 160),
    header_extra: trim(raw.header_extra, 240),
    paper_width: paperWidth,
    font_size_pt: fontSizePt,
    feed_lines: feedLines,
    show_queue_lane: raw.show_queue_lane !== undefined ? Boolean(raw.show_queue_lane) : def.show_queue_lane,
    show_order_id: raw.show_order_id !== undefined ? Boolean(raw.show_order_id) : def.show_order_id,
    show_vehicle: raw.show_vehicle !== undefined ? Boolean(raw.show_vehicle) : def.show_vehicle,
    show_customer: raw.show_customer !== undefined ? Boolean(raw.show_customer) : def.show_customer,
    show_status: raw.show_status !== undefined ? Boolean(raw.show_status) : def.show_status,
    show_time: raw.show_time !== undefined ? Boolean(raw.show_time) : def.show_time,
    show_unit_price: raw.show_unit_price !== undefined ? Boolean(raw.show_unit_price) : def.show_unit_price,
    show_payment: raw.show_payment !== undefined ? Boolean(raw.show_payment) : def.show_payment,
    footer_text: trim(raw.footer_text, 240),
    footer_extra: trim(raw.footer_extra, 240),
  };
}

export function defaultSettings(): Settings {
  return {
    branch_code: "MAIN",
    store_name: "Agri Drive Thru",
    store_address: "Drive-Thru Hub",
    currency_code: "PHP",
    currency_symbol: "₱",
    tax_rate_bps: 0,
    sla_warn_sec: 180,
    sla_crit_sec: 360,
    receipt_footer: "Fresh harvest, fair price. Thank you for driving through!",
    receipt_template: defaultReceiptTemplate(),
    lanes: ["Lane 1", "Lane 2", "Walk-up"],
    preorders_enabled: true,
    pickup_slots: ["ASAP", "In 15 mins", "In 30 mins", "In 1 hour", "Today Afternoon"],
  };
}

export function canTransition(from: string, to: string): boolean {
  if (from === to) return false;
  switch (from) {
    case "PREORDER":
      return to === "QUEUED" || to === "CANCELLED";
    case "QUEUED":
      return to === "PACKING" || to === "READY" || to === "COMPLETED" || to === "CANCELLED" || to === "ABANDONED";
    case "PACKING":
      return to === "QUEUED" || to === "READY" || to === "CANCELLED" || to === "ABANDONED";
    case "READY":
      return to === "PACKING" || to === "COMPLETED" || to === "CANCELLED" || to === "ABANDONED";
    case "COMPLETED":
      return to === "VOIDED";
    default:
      return false;
  }
}

export function validatePaymentMethod(method: string): string {
  const m = String(method || "").trim().toUpperCase();
  if (!VALID_PAYMENT_METHODS.has(m)) {
    throw new HttpError(400, `unsupported payment method "${method}"`);
  }
  return m;
}

export function computeLineTotalCents(unitPriceCents: number, qtyMilli: number): number {
  if (!Number.isSafeInteger(unitPriceCents) || unitPriceCents < 0 || unitPriceCents > MAX_PRICE_CENTS) {
    throw new HttpError(400, "unit price out of bounds");
  }
  if (!Number.isSafeInteger(qtyMilli) || qtyMilli <= 0 || qtyMilli > MAX_QTY_MILLI) {
    throw new HttpError(400, "quantity/weight must be > 0");
  }
  const total = (BigInt(unitPriceCents) * BigInt(qtyMilli) + 500n) / 1000n;
  if (total > BigInt(Number.MAX_SAFE_INTEGER)) {
    throw new HttpError(400, "line total overflow");
  }
  return Number(total);
}

export interface OrderTotals {
  subtotal_cents: number;
  discount_cents: number;
  tax_cents: number;
  total_cents: number;
}

export function computeOrderTotals(
  items: Pick<OrderItem, "line_total_cents">[],
  discountType: string,
  discountValue: number,
  taxRateBps: number
): OrderTotals {
  if (!Number.isSafeInteger(taxRateBps) || taxRateBps < 0 || taxRateBps > MAX_TAX_RATE_BPS) {
    throw new HttpError(400, "tax rate out of bounds");
  }

  let subtotal = 0n;
  for (const it of items) {
    subtotal += BigInt(Math.trunc(it.line_total_cents || 0));
  }

  const dt = String(discountType || "NONE").trim().toUpperCase() || "NONE";
  const dv = Math.trunc(Number(discountValue) || 0);
  let discount = 0n;

  if (dt === "NONE") {
    discount = 0n;
  } else if (dt === "FLAT") {
    if (dv < 0) throw new HttpError(400, "discount cannot be negative");
    discount = BigInt(dv) > subtotal ? subtotal : BigInt(dv);
  } else if (dt === "PERCENT") {
    if (dv < 0 || dv > MAX_DISCOUNT_BPS) {
      throw new HttpError(400, "percentage discount out of bounds");
    }
    discount = (subtotal * BigInt(dv) + 5000n) / 10000n;
  } else {
    throw new HttpError(400, `unsupported discount type "${dt}"`);
  }

  const taxable = subtotal - discount;
  const tax = taxRateBps > 0 ? (taxable * BigInt(taxRateBps) + 5000n) / 10000n : 0n;
  const total = taxable + tax;

  return {
    subtotal_cents: Number(subtotal),
    discount_cents: Number(discount),
    tax_cents: Number(tax),
    total_cents: Number(total),
  };
}

export function normalizeSKU(raw: string): string {
  return String(raw || "")
    .trim()
    .toUpperCase()
    .replace(/\s+/g, "-");
}

export function containsControlChars(s: string): boolean {
  for (let i = 0; i < s.length; i++) {
    const c = s.charCodeAt(i);
    if (c < 0x20 || c === 0x7f) return true;
  }
  return false;
}

export function sanitizePlainText(raw: unknown, maxLen: number): string {
  const s = String(raw ?? "")
    .trim()
    .replace(/[\t\r\n]+/g, " ")
    // eslint-disable-next-line no-control-regex
    .replace(/[\x00-\x1f\x7f\ufffd]/g, "");
  return s.length <= maxLen ? s : s.slice(0, maxLen);
}

export function normalizeActor(raw: unknown, fallback: string): string {
  const cleaned = sanitizePlainText(raw, 48);
  return cleaned || fallback;
}

export function parseOptionalDate(raw: string | null): string {
  const d = String(raw || "").trim();
  if (!d) return "";
  if (!/^\d{4}-\d{2}-\d{2}$/.test(d)) {
    throw new HttpError(400, "date must use YYYY-MM-DD format");
  }
  const parsed = Date.parse(`${d}T00:00:00Z`);
  if (Number.isNaN(parsed) || new Date(parsed).toISOString().slice(0, 10) !== d) {
    throw new HttpError(400, "date must use valid YYYY-MM-DD calendar date");
  }
  return d;
}

export function parseDecimalToCents(raw: string): number {
  const num = Number(String(raw || "").trim());
  if (!Number.isFinite(num) || num < 0) return 0;
  return Math.round(num * 100);
}

export function parseDecimalToMilli(raw: string): number {
  const num = Number(String(raw || "").trim());
  if (!Number.isFinite(num)) return 0;
  return Math.round(num * 1000);
}

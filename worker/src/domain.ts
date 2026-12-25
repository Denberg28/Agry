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
    operated_by: "",
    header_sub: "",
    tin_line: "",
    header_extra: "",
    serial_number: "",
    min_number: "",
    ptu_number: "",
    si_prefix: "00-",
    si_start_number: 1,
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
    show_customer_blank: true,
    show_vat_breakdown: true,
    show_cashier: true,
    show_trx_details: true,
    provider_block: "",
    footer_text: "This serves as your SALES INVOICE. Thank you, Come again",
    footer_extra: "",
    show_barcode: true,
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
  let siStart = Math.trunc(Number(raw.si_start_number));
  if (!Number.isFinite(siStart) || siStart < 1) siStart = def.si_start_number;
  const siPrefix = trim(raw.si_prefix, 16) || def.si_prefix;
  return {
    header_title: trim(raw.header_title, 100),
    operated_by: trim(raw.operated_by, 140),
    header_sub: trim(raw.header_sub, 160),
    tin_line: trim(raw.tin_line, 80),
    header_extra: trim(raw.header_extra, 240),
    serial_number: trim(raw.serial_number, 64),
    min_number: trim(raw.min_number, 64),
    ptu_number: trim(raw.ptu_number, 80),
    si_prefix: siPrefix,
    si_start_number: siStart,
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
    show_customer_blank: raw.show_customer_blank !== undefined ? Boolean(raw.show_customer_blank) : def.show_customer_blank,
    show_vat_breakdown: raw.show_vat_breakdown !== undefined ? Boolean(raw.show_vat_breakdown) : def.show_vat_breakdown,
    show_cashier: raw.show_cashier !== undefined ? Boolean(raw.show_cashier) : def.show_cashier,
    show_trx_details: raw.show_trx_details !== undefined ? Boolean(raw.show_trx_details) : def.show_trx_details,
    provider_block: trim(raw.provider_block, 420),
    footer_text: trim(raw.footer_text, 240),
    footer_extra: trim(raw.footer_extra, 240),
    show_barcode: raw.show_barcode !== undefined ? Boolean(raw.show_barcode) : def.show_barcode,
  };
}

export function formatSINumber(orderId: number, tpl: ReceiptTemplate): string {
  const norm = normalizeReceiptTemplate(tpl);
  const seq = Math.max(1, norm.si_start_number + Math.trunc(orderId) - 1);
  return `${norm.si_prefix}${String(seq).padStart(6, "0")}`;
}

export function computeOrderControlCode(
  ord: { id: number; total_cents: number; business_date?: string; created_at?: string },
  tpl: ReceiptTemplate
): string {
  const norm = normalizeReceiptTemplate(tpl);
  const seq = Math.max(1, norm.si_start_number + Math.trunc(ord.id) - 1);
  let dateDigits = "000000";
  const cleanDate = String(ord.business_date || "").trim().replaceAll("-", "");
  if (cleanDate.length === 8) {
    dateDigits = cleanDate.slice(2, 8);
  } else if (String(ord.created_at || "").length >= 10) {
    const cd = String(ord.created_at).slice(0, 10).replaceAll("-", "");
    if (cd.length === 8) dateDigits = cd.slice(2, 8);
  }
  let sum = Math.abs((Math.trunc(ord.id) * 31 + Math.trunc(ord.total_cents) * 17 + seq * 13) % 97);
  for (let i = 0; i < dateDigits.length; i++) {
    sum = (sum * 7 + dateDigits.charCodeAt(i)) % 97;
  }
  return `X${dateDigits}${String(seq % 1000000).padStart(6, "0")}${String(sum).padStart(2, "0")}`;
}

export function parseOrderIdFromControlCode(raw: string, tpl: ReceiptTemplate): number | null {
  const code = String(raw || "").trim().replace(/^[* ]+|[* ]+$/g, "").toUpperCase();
  if (code.length !== 15 || !code.startsWith("X") || !/^\d{14}$/.test(code.slice(1))) return null;
  const seq = parseInt(code.slice(7, 13), 10);
  const norm = normalizeReceiptTemplate(tpl);
  const id = seq - norm.si_start_number + 1;
  return id > 0 ? id : null;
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

// Worker — Shared Cloudflare Env bindings, API types, and HTTP helpers

export interface Env {
  DB: D1Database;
  ASSETS: Fetcher;
  AGRY_STAFF_PIN?: string;
  AGRY_SESSION_SECRET?: string;
  AGRY_ADMIN_PASSWORD?: string;
  AGRY_DEPLOYMENT_MODE?: string;
  AGRY_ALLOWED_ORIGINS?: string;
  AGRY_OFFLINE_MODE?: string;
  AGRY_PAYMENT_SANDBOX?: string;
  AGRY_SANDBOX_WEBHOOK_SECRET?: string;
  AGRY_PAYMONGO_SECRET_KEY?: string;
  AGRY_PAYMONGO_WEBHOOK_SECRET?: string;
  AGRY_MAYA_PUBLIC_KEY?: string;
  AGRY_MAYA_SECRET_KEY?: string;
  AGRY_MAYA_WEBHOOK_SECRET?: string;
  AGRY_XENDIT_SECRET_KEY?: string;
  AGRY_XENDIT_CALLBACK_TOKEN?: string;
}

export interface Product {
  id: number;
  sku: string;
  name: string;
  category: string;
  unit: string;
  price_cents: number;
  weighted: boolean;
  stock_milli: number;
  low_stock_milli: number;
  active: boolean;
  updated_at: string;
}

export interface OrderItem {
  id: number;
  order_id: number;
  product_id: number;
  sku: string;
  product_name: string;
  unit: string;
  weighted: boolean;
  unit_price_cents: number;
  ordered_qty_milli: number;
  qty_milli: number;
  weight_verified: boolean;
  line_total_cents: number;
  notes: string;
}

export interface Order {
  id: number;
  queue_number: string;
  business_date: string;
  client_request_id: string;
  source: string;
  customer_name: string;
  customer_phone: string;
  pickup_slot: string;
  claim_code: string;
  tracker_token?: string;
  lane: string;
  vehicle_tag: string;
  notes: string;
  status: string;
  payment_status: string;
  payment_method: string;
  payment_ref: string;
  subtotal_cents: number;
  discount_type: string;
  discount_value: number;
  discount_cents: number;
  tax_rate_bps: number;
  tax_cents: number;
  total_cents: number;
  amount_tendered_cents: number;
  change_cents: number;
  void_reason: string;
  assigned_packer?: string;
  assigned_at?: string;
  pickup_verified_by?: string;
  pickup_verified_at?: string;
  pickup_verification_method?: string;
  abandoned_at?: string;
  exception_type?: string;
  version: number;
  created_at: string;
  updated_at: string;
  packing_at: string;
  ready_at: string;
  completed_at: string;
  items: OrderItem[];
}

export interface CashDrawerMovement {
  id: number;
  shift_id: number;
  movement_type: string;
  amount_cents: number;
  reason: string;
  actor: string;
  created_at: string;
}

export interface CashierShift {
  id: number;
  business_date: string;
  station_name: string;
  lane: string;
  cashier_user_id: number;
  cashier_username: string;
  status: string;
  opening_float_cents: number;
  cash_sales_cents: number;
  cash_refunds_cents: number;
  non_cash_sales_cents: number;
  paid_in_cents: number;
  paid_out_cents: number;
  cash_drop_cents: number;
  expected_cash_cents: number;
  counted_cash_cents: number;
  variance_cents: number;
  order_count: number;
  opening_notes: string;
  closing_notes: string;
  opened_at: string;
  closed_at?: string;
  closed_by?: string;
  movements?: CashDrawerMovement[];
}

export interface AuditEvent {
  id: number;
  order_id: number;
  action: string;
  actor: string;
  detail: string;
  created_at: string;
}

export interface Settings {
  store_name: string;
  store_address: string;
  currency_code: string;
  currency_symbol: string;
  tax_rate_bps: number;
  sla_warn_sec: number;
  sla_crit_sec: number;
  receipt_footer: string;
  lanes: string[];
  preorders_enabled: boolean;
  pickup_slots: string[];
}

export interface StockReceiveItem {
  product_id: number;
  mode: string;
  qty_milli: number;
}

export interface StockReceiveInput {
  client_request_id?: string;
  batch_ref?: string;
  supplier?: string;
  notes?: string;
  actor?: string;
  items: StockReceiveItem[];
}

export interface StockMovement {
  id: number;
  batch_id: number;
  batch_ref: string;
  supplier: string;
  notes: string;
  actor: string;
  product_id: number;
  sku: string;
  product_name: string;
  unit: string;
  mode: string;
  delta_milli: number;
  before_milli: number;
  after_milli: number;
  created_at: string;
}

export interface StockReceiveResult {
  batch_id: number;
  batch_ref: string;
  supplier: string;
  notes: string;
  actor: string;
  item_count: number;
  created_at: string;
  movements: StockMovement[];
}

export type UserRole = "ADMIN" | "MANAGER" | "CASHIER" | "PACKING";

export interface User {
  id: number;
  username: string;
  display_name: string;
  role: UserRole;
  active: boolean;
  must_change_password: boolean;
  password_version: number;
  failed_login_count: number;
  locked_until?: string;
  last_login_at?: string;
  created_at: string;
  updated_at: string;
}

export interface SystemAuditEvent {
  id: number;
  actor_user_id: number;
  actor_username: string;
  actor_role: string;
  action: string;
  target_type: string;
  target_id: string;
  detail: string;
  ip_addr: string;
  created_at: string;
}

export class HttpError extends Error {
  status: number;
  code?: string;
  constructor(status: number, message: string, code?: string) {
    super(message);
    this.status = status;
    this.code = code;
  }
}

export const APP_VERSION = "0.6.0-rc.1";
export const MAX_REQUEST_BYTES = 2 * 1024 * 1024;

export function securityHeaders(isHTTPS = false): Record<string, string> {
  const hdrs: Record<string, string> = {
    "X-Content-Type-Options": "nosniff",
    "X-Frame-Options": "SAMEORIGIN",
    "Referrer-Policy": "no-referrer",
    "Content-Security-Policy":
      "default-src 'self'; style-src 'self' 'unsafe-inline'; script-src 'self'; img-src 'self' data:; connect-src 'self'",
  };
  if (isHTTPS) {
    hdrs["Strict-Transport-Security"] = "max-age=31536000; includeSubDomains";
  }
  return hdrs;
}

export function withSecurityHeaders(res: Response, isHTTPS = false): Response {
  const headers = new Headers(res.headers);
  for (const [k, v] of Object.entries(securityHeaders(isHTTPS))) {
    if (!headers.has(k)) headers.set(k, v);
  }
  return new Response(res.body, {
    status: res.status,
    statusText: res.statusText,
    headers,
  });
}

export function jsonResponse(
  payload: unknown,
  status = 200,
  extraHeaders: Record<string, string> = {}
): Response {
  return new Response(JSON.stringify(payload), {
    status,
    headers: {
      "Content-Type": "application/json; charset=utf-8",
      "Cache-Control": "no-store",
      ...securityHeaders(),
      ...extraHeaders,
    },
  });
}

export function errorResponse(status: number, message: string, code?: string): Response {
  const body: Record<string, unknown> = { error: message };
  if (code) body.code = code;
  return jsonResponse(body, status);
}

export async function readJsonBody<T>(req: Request): Promise<T> {
  const text = await req.text();
  if (text.length > MAX_REQUEST_BYTES) {
    throw new HttpError(413, "request payload too large");
  }
  try {
    return JSON.parse(text) as T;
  } catch {
    throw new HttpError(400, "invalid JSON request body");
  }
}

export function parsePathId(raw: string): number {
  const id = Number(raw);
  if (!Number.isSafeInteger(id) || id <= 0) {
    throw new HttpError(400, "invalid numeric id");
  }
  return id;
}

export function nowUTC(): string {
  return new Date().toISOString().replace(/\.\d{3}Z$/, "Z");
}

export function businessDateUTC(): string {
  // Default Philippines business date (UTC+8) when running on Cloudflare edge
  const phMs = Date.now() + 8 * 60 * 60 * 1000;
  return new Date(phMs).toISOString().slice(0, 10);
}

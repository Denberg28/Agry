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
  cost_cents: number;
  weighted: boolean;
  stock_milli: number;
  hold_milli: number;
  low_stock_milli: number;
  reorder_qty_milli: number;
  pack_unit: string;
  pack_size_milli: number;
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
  unit_cost_cents: number;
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

export interface ReceiptTemplate {
  header_title: string;
  operated_by: string;
  header_sub: string;
  tin_line: string;
  header_extra: string;
  serial_number: string;
  min_number: string;
  ptu_number: string;
  si_prefix: string;
  si_start_number: number;
  paper_width: number;
  font_size_pt: number;
  feed_lines: number;
  show_queue_lane: boolean;
  show_order_id: boolean;
  show_vehicle: boolean;
  show_customer: boolean;
  show_status: boolean;
  show_time: boolean;
  show_unit_price: boolean;
  show_payment: boolean;
  show_customer_blank: boolean;
  show_vat_breakdown: boolean;
  show_cashier: boolean;
  show_trx_details: boolean;
  provider_block: string;
  footer_text: string;
  footer_extra: string;
  show_barcode: boolean;
}

export interface Settings {
  branch_code: string;
  store_name: string;
  store_address: string;
  currency_code: string;
  currency_symbol: string;
  tax_rate_bps: number;
  sla_warn_sec: number;
  sla_crit_sec: number;
  receipt_footer: string;
  receipt_template?: ReceiptTemplate;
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

// Phase 4 — Suppliers, Purchase Orders, Lots, Adjustments, Valuation & Business Reporting
export interface Supplier {
  id: number;
  code: string;
  name: string;
  contact_name: string;
  phone: string;
  address: string;
  notes: string;
  active: boolean;
  created_at: string;
  updated_at: string;
}

export interface PurchaseOrderItem {
  id: number;
  po_id: number;
  product_id: number;
  sku: string;
  product_name: string;
  unit: string;
  ordered_qty_milli: number;
  received_qty_milli: number;
  unit_cost_cents: number;
  line_cost_cents: number;
  lot_code: string;
  expiry_date: string;
}

export interface PurchaseOrder {
  id: number;
  po_number: string;
  supplier_id: number;
  supplier_name: string;
  status: string;
  expected_date: string;
  total_cost_cents: number;
  received_cost_cents: number;
  notes: string;
  created_by: string;
  created_at: string;
  updated_at: string;
  received_at: string;
  items: PurchaseOrderItem[];
}

export interface InventoryLot {
  id: number;
  product_id: number;
  sku: string;
  product_name: string;
  unit: string;
  supplier_id: number;
  supplier_name: string;
  po_id: number;
  lot_code: string;
  received_qty_milli: number;
  remaining_qty_milli: number;
  unit_cost_cents: number;
  received_at: string;
  expiry_date: string;
  status: string;
  notes: string;
}

export interface InventoryAdjustment {
  id: number;
  business_date: string;
  product_id: number;
  sku: string;
  product_name: string;
  unit: string;
  lot_id: number;
  lot_code: string;
  adjustment_type: string;
  delta_milli: number;
  before_milli: number;
  after_milli: number;
  unit_cost_cents: number;
  cost_impact_cents: number;
  reason: string;
  actor: string;
  created_at: string;
}

export interface ProductValuationRow {
  product_id: number;
  sku: string;
  name: string;
  category: string;
  unit: string;
  stock_milli: number;
  low_stock_milli: number;
  reorder_qty_milli: number;
  cost_cents: number;
  price_cents: number;
  cost_value_cents: number;
  retail_value_cents: number;
  low_stock: boolean;
}

export interface InventoryValuationReport {
  branch_code: string;
  store_name: string;
  as_of_date: string;
  total_skus: number;
  low_stock_count: number;
  expiring_soon_count: number;
  expired_lots_count: number;
  total_cost_value_cents: number;
  total_retail_value_cents: number;
  potential_margin_cents: number;
  products: ProductValuationRow[];
  expiring_lots: InventoryLot[];
}

export interface ProductProfitRow {
  sku: string;
  product_name: string;
  unit: string;
  qty_sold_milli: number;
  revenue_cents: number;
  cogs_cents: number;
  profit_cents: number;
  margin_bps: number;
}

export interface SupplierPurchaseSummary {
  supplier_id: number;
  supplier_name: string;
  po_count: number;
  total_cost_cents: number;
  received_cost_cents: number;
  last_received_at: string;
}

export interface BusinessReport {
  branch_code: string;
  store_name: string;
  from_date: string;
  to_date: string;
  completed_orders: number;
  voided_orders: number;
  cancelled_orders: number;
  abandoned_orders: number;
  gross_sales_cents: number;
  discounts_cents: number;
  tax_cents: number;
  net_sales_cents: number;
  cogs_cents: number;
  gross_profit_cents: number;
  margin_bps: number;
  voided_sales_cents: number;
  refunded_cents: number;
  refund_count: number;
  wastage_count: number;
  wastage_cost_cents: number;
  by_payment_method: Record<string, number>;
  product_profit: ProductProfitRow[];
  supplier_purchases: SupplierPurchaseSummary[];
  recent_wastage: InventoryAdjustment[];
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

export const APP_VERSION = "1.0.0-rc.21";
export const API_CONTRACT_VERSION = "1.0.0";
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
  const body = res.status === 204 || res.status === 304 ? null : res.body;
  return new Response(body, {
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
  if (status === 204 || status === 304) {
    return new Response(null, {
      status,
      headers: {
        "Cache-Control": "no-store",
        ...securityHeaders(),
        ...extraHeaders,
      },
    });
  }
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

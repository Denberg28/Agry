// Worker — Cloudflare Workers Entrypoint & /api/v1 Router
// Serves both the static offline-capable Web UI (via env.ASSETS) and the D1-backed
// /api/v1/* REST API with strict CSRF protection, HTTPS/HSTS remote guard,
// AGRY_STAFF_PIN terminal enforcement, and RBAC staff auth (ADMIN, MANAGER, CASHIER, PACKING).

import {
  checkStaffPin,
  clientIPFromRequest,
  handleAdminChangePassword,
  handleAdminLogin,
  handleAdminLogout,
  handleAdminStatus,
  handleCreateUser,
  handleListSystemAudit,
  handleListUsers,
  handleResetUserPassword,
  handleUpdateUser,
  handleVerifyDB,
  logSystemAudit,
  requireOperationalRole,
  requireRoles,
} from "./auth";
import {
  computeOrderControlCode,
  formatSINumber,
  normalizeReceiptTemplate,
  parseOptionalDate,
  parseOrderIdFromControlCode,
} from "./domain";
import {
  exportCatalogCSV,
  exportOrdersCSV,
  extractBaggerFromShiftNotes,
  formatPackingSlipText,
  formatReceiptText,
  generateQRSVG,
  parseCatalogCSV,
} from "./interop";
import {
  abandonOrder,
  assignOrder,
  closeCashierShift,
  exportShiftsCSV,
  getOpenShiftForCashier,
  listCashierShifts,
  openCashierShift,
  recallOrder,
  recordCashDrawerMovement,
  verifyOrderPickup,
} from "./operations";
import {
  createOrder,
  createPreorder,
  dailyReport,
  getOrder,
  getPaymentQRConfig,
  getPreorderByToken,
  getSplashConfig,
  listAudit,
  listDisplayQueue,
  listOrders,
  markPreorderTestPaid,
  payOrder,
  resetPaymentQRImage,
  resetSplashConfig,
  savePaymentQRConfig,
  saveSplashConfig,
  transitionOrderStatus,
  updateOrderItemWeight,
  voidOrder,
} from "./orders";
import {
  applyPaymentOutcome,
  createPaymentSession,
  createPreorderCheckoutSession,
  exportPaymentsCSV,
  getLiveGatewaySummary,
  getPaymentTransaction,
  handleSandboxWebhookOrSimulate,
  listOrderPayments,
  listPaymentProviders,
  paymentReconciliation,
  refundPayment,
  renderPaymentQRSVG,
  setOfflineMode,
  simulateSandboxPayment,
} from "./payments";
import {
  businessReport,
  cancelPurchaseOrder,
  commitStocktake,
  createPurchaseOrder,
  createSupplier,
  exportInventoryValuationCSV,
  exportProfitabilityCSV,
  exportPurchasesCSV,
  exportWastageCSV,
  getPurchaseOrder,
  inventoryValuationReport,
  listInventoryAdjustments,
  listInventoryLots,
  listPurchaseOrders,
  listSuppliers,
  receivePurchaseOrder,
  recordInventoryAdjustment,
  updateSupplier,
} from "./procurement";
import {
  createProduct,
  deleteProduct,
  getSettings,
  listProducts,
  listStockMovements,
  receiveStockBatch,
  setProductStockHold,
  updateProduct,
  updateSettings,
  upsertProductsBulk,
} from "./products";
import {
  API_CONTRACT_VERSION,
  APP_VERSION,
  Env,
  errorResponse,
  HttpError,
  jsonResponse,
  nowUTC,
  parsePathId,
  readJsonBody,
  securityHeaders,
  StockReceiveInput,
  withSecurityHeaders,
} from "./types";

const FAVICON_SVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32"><rect width="32" height="32" rx="7" fill="#264638"/><rect x="3" y="3" width="26" height="26" rx="5" fill="#4a8b6e"/><text x="16" y="21" font-family="Segoe UI,sans-serif" font-size="13" font-weight="800" text-anchor="middle" fill="#ffffff">AD</text></svg>`;

function isMutating(method: string): boolean {
  return method === "POST" || method === "PUT" || method === "PATCH" || method === "DELETE";
}

function isLocalHostname(hostname: string): boolean {
  const h = hostname.toLowerCase();
  return h === "localhost" || h === "127.0.0.1" || h === "::1" || h.endsWith(".local");
}

function isPublicApiRoute(method: string, pathname: string): boolean {
  if (pathname === "/api/v1/health" && method === "GET") return true;
  if (pathname === "/api/v1/display/queue" && method === "GET") return true;
  if ((pathname === "/api/v1/auth/status" || pathname === "/api/v1/admin/status") && method === "GET") return true;
  if ((pathname === "/api/v1/auth/login" || pathname === "/api/v1/admin/login") && method === "POST") return true;
  if ((pathname === "/api/v1/auth/logout" || pathname === "/api/v1/admin/logout") && method === "POST") return true;
  if (pathname === "/api/v1/preorder/catalog" && method === "GET") return true;
  if (pathname === "/api/v1/preorder/orders" && method === "POST") return true;
  if (/^\/api\/v1\/preorder\/orders\/\d+$/.test(pathname) && method === "GET") return true;
  if (/^\/api\/v1\/preorder\/orders\/\d+\/test-pay$/.test(pathname) && method === "POST") return true;
  if (/^\/api\/v1\/preorder\/orders\/\d+\/checkout-session$/.test(pathname) && method === "POST") return true;
  if (pathname === "/api/v1/payment-qr" && method === "GET") return true;
  if (pathname === "/api/v1/splash" && method === "GET") return true;
  if (pathname === "/api/v1/interop/preorder-qr.svg" && method === "GET") return true;
  if (pathname.startsWith("/api/v1/webhooks/payments/") && method === "POST") return true;
  return false;
}

function enforceCSRF(req: Request, url: URL, env: Env): Response | null {
  if (!url.pathname.startsWith("/api/") || !isMutating(req.method) || url.pathname.startsWith("/api/v1/webhooks/")) return null;

  const secFetchSite = (req.headers.get("Sec-Fetch-Site") || "").trim().toLowerCase();
  if (secFetchSite === "cross-site") {
    return errorResponse(403, "cross-site API mutation blocked");
  }
  const origin = (req.headers.get("Origin") || "").trim();
  if (origin) {
    try {
      const parsed = new URL(origin);
      const allowedList = (env.AGRY_ALLOWED_ORIGINS || "")
        .split(",")
        .map((s) => s.trim().toLowerCase())
        .filter(Boolean);
      const sameHost = parsed.host.toLowerCase() === url.host.toLowerCase();
      const explicitlyAllowed = allowedList.includes(parsed.origin.toLowerCase());
      if (!sameHost && !explicitlyAllowed) {
        return errorResponse(403, "cross-origin API mutation blocked");
      }
    } catch {
      return errorResponse(403, "invalid Origin header");
    }
  }
  return null;
}

async function handleApi(req: Request, url: URL, env: Env): Promise<Response> {
  const { pathname } = url;
  const method = req.method;
  const ip = clientIPFromRequest(req);

  const csrfErr = enforceCSRF(req, url, env);
  if (csrfErr) return csrfErr;

  // Enforce AGRY_STAFF_PIN on ALL non-public staff routes when configured
  if (!isPublicApiRoute(method, pathname) && !checkStaffPin(req, env)) {
    return errorResponse(401, "Staff PIN required (X-Agry-Pin)");
  }

  // Health & sync mode announcement
  if (pathname === "/api/v1/health" && method === "GET") {
    const [prodRes, activeRes, preRes] = await env.DB.batch([
      env.DB.prepare("SELECT COUNT(*) AS cnt FROM products WHERE active = 1;"),
      env.DB.prepare("SELECT COUNT(*) AS cnt FROM orders WHERE status IN ('QUEUED', 'PACKING', 'READY');"),
      env.DB.prepare("SELECT COUNT(*) AS cnt FROM orders WHERE status = 'PREORDER';"),
    ]);
    return jsonResponse({
      status: "ok",
      app: "Agri Drive Thru",
      version: APP_VERSION,
      contract_version: API_CONTRACT_VERSION,
      deployment_mode: env.AGRY_DEPLOYMENT_MODE || "cloudflare",
      hardware_mode: "browser-only",
      sync_mode: "poll",
      sync_ownership: "cloudflare-d1-standalone",
      listen_addr: url.host,
      lan_exposed: false,
      lan_pin_required: Boolean((env.AGRY_STAFF_PIN || "").trim()),
      lan_ips: [],
      preorder_url: `${url.origin}/preorder`,
      sse_clients: 0,
      db: {
        db_path: "cloudflare-d1",
        journal_mode: "d1-replicated",
        schema_version: 8,
        product_count: Number((prodRes.results?.[0] as { cnt: number } | undefined)?.cnt || 0),
        active_order_count: Number((activeRes.results?.[0] as { cnt: number } | undefined)?.cnt || 0),
        pending_preorder_count: Number((preRes.results?.[0] as { cnt: number } | undefined)?.cnt || 0),
      },
      server_time_utc: nowUTC(),
    });
  }

  // Hardware peripherals — Cloudflare Workers runs in browser-only mode (direct COM/ESC-POS runs on local Windows agry.exe)
  if (pathname === "/api/v1/hardware/status" && method === "GET") {
    await requireOperationalRole(req, env, "ADMIN", "MANAGER", "CASHIER", "PACKING");
    return jsonResponse({
      hardware_mode: "browser-only",
      config: {
        printer_mode: "browser",
        printer_target: "",
        printer_width: 42,
        drawer_enabled: false,
        scale_mode: "wedge",
        scale_target: "",
        scale_baud: 9600,
        scale_max_age_ms: 5000,
      },
      printer_ready: true,
      scale_ready: true,
      barcode_mode: "keyboard-wedge (SKU or SKU*WEIGHT + Enter)",
      notice:
        "Cloudflare Workers runs in browser-only peripheral mode. Use browser Print + USB keyboard-wedge barcode/scale, or run local Windows agry.exe for direct ESC/POS thermal printing, RJ11 cash drawer kick, and COM/TCP weighing scales.",
      checked_at_utc: nowUTC(),
    });
  }
  if (pathname.startsWith("/api/v1/hardware/")) {
    await requireOperationalRole(req, env, "ADMIN", "MANAGER", "CASHIER", "PACKING");
    return errorResponse(
      501,
      "Direct ESC/POS printing, RJ11 cash drawer kick, and COM/TCP serial scales require the local Windows agry.exe POS server (Cloudflare Workers runs in browser-only peripheral mode)."
    );
  }
  if (pathname === "/api/v1/cloud-sync/status" && method === "GET") {
    await requireOperationalRole(req, env, "ADMIN", "MANAGER", "CASHIER", "PACKING");
    return jsonResponse({
      enabled: false,
      cloud_url: url.origin,
      pin_set: Boolean((env.AGRY_STAFF_PIN || "").trim()),
      interval_sec: 10,
      state: "disabled",
      last_error: "This server IS the Cloudflare 4G Pre-Order host. Configure this URL inside your local Windows agry.exe POS.",
      pulled_count: 0,
      pushed_count: 0,
    });
  }
  if (pathname.startsWith("/api/v1/cloud-sync/")) {
    await requireOperationalRole(req, env, "ADMIN", "MANAGER", "CASHIER");
    return errorResponse(
      501,
      "Cloud Pre-Order Sync Bridge runs on the local Windows agry.exe POS server and pulls pre-orders from this Cloudflare Worker URL."
    );
  }
  if (pathname === "/api/v1/network/status" && method === "GET") {
    await requireOperationalRole(req, env, "ADMIN", "MANAGER", "CASHIER", "PACKING");
    return jsonResponse({
      deployment_mode: "cloudflare",
      listen_addr: url.origin,
      lan_exposed: false,
      lan_pin_required: Boolean((env.AGRY_STAFF_PIN || "").trim()),
      hub_ip: url.hostname,
      hub_port: 443,
      hub_url: url.origin,
      packing_url: `${url.origin}/packing`,
      pickup_url: `${url.origin}/pickup`,
      customer_url: `${url.origin}/customer`,
      preorder_url: `${url.origin}/preorder`,
      adapters: [],
      stations: [],
      online_stations: 0,
      total_stations: 0,
      notice: "Booth Wi-Fi Modem LAN & 5-tablet local hub configuration runs on your local Windows Cashier PC (agry.exe).",
      checked_at_utc: nowUTC(),
    });
  }
  if (pathname === "/api/v1/network/heartbeat" && method === "POST") {
    await requireOperationalRole(req, env, "ADMIN", "MANAGER", "CASHIER", "PACKING");
    return jsonResponse({ ok: true, server_time: nowUTC() });
  }
  if (pathname.startsWith("/api/v1/network/")) {
    await requireOperationalRole(req, env, "ADMIN", "MANAGER", "CASHIER");
    return errorResponse(
      501,
      "Booth Wi-Fi Modem LAN configuration, QR codes, and Windows Firewall helpers run on the local Windows agry.exe Cashier PC."
    );
  }

  // Least-privilege public customer queue display (zero PII / financials)
  if (pathname === "/api/v1/display/queue" && method === "GET") {
    const laneFilter = (url.searchParams.get("lane") || "").trim();
    const [cfg, entries] = await Promise.all([getSettings(env.DB), listDisplayQueue(env.DB)]);
    const laneMap = new Map<string, { lane: string; queued: number; packing: number; ready: number; total: number }>();
    for (const l of cfg.lanes) {
      laneMap.set(l, { lane: l, queued: 0, packing: 0, ready: 0, total: 0 });
    }
    const filtered: typeof entries = [];
    const preparing: typeof entries = [];
    const ready: typeof entries = [];
    for (const e of entries) {
      let sum = laneMap.get(e.lane);
      if (!sum) {
        sum = { lane: e.lane, queued: 0, packing: 0, ready: 0, total: 0 };
        laneMap.set(e.lane, sum);
      }
      sum.total++;
      if (e.status === "QUEUED") sum.queued++;
      else if (e.status === "PACKING") sum.packing++;
      else if (e.status === "READY") sum.ready++;

      if (laneFilter && e.lane.toLowerCase() !== laneFilter.toLowerCase()) continue;
      filtered.push(e);
      if (e.status === "READY") ready.push(e);
      else preparing.push(e);
    }
    return jsonResponse({
      store_name: cfg.store_name,
      store_address: cfg.store_address,
      lanes: cfg.lanes,
      lane_filter: laneFilter,
      lane_summary: [...laneMap.values()],
      orders: filtered,
      preparing,
      ready,
    });
  }

  // SSE endpoint gracefully signals polling mode on stateless Cloudflare Workers (HTTP 204 requires null body)
  if (pathname === "/api/v1/events" && method === "GET") {
    return jsonResponse(null, 204, { "X-Agry-Sync-Mode": "poll" });
  }

  // Auth, RBAC staff management & security audit (mounted at /api/v1/auth/* and /api/v1/admin/*)
  if ((pathname === "/api/v1/auth/status" || pathname === "/api/v1/admin/status") && method === "GET") {
    return handleAdminStatus(req, env);
  }
  if ((pathname === "/api/v1/auth/login" || pathname === "/api/v1/admin/login") && method === "POST") {
    return handleAdminLogin(req, env);
  }
  if ((pathname === "/api/v1/auth/logout" || pathname === "/api/v1/admin/logout") && method === "POST") {
    return handleAdminLogout(req, env);
  }
  if ((pathname === "/api/v1/auth/password" || pathname === "/api/v1/admin/password") && method === "POST") {
    return handleAdminChangePassword(req, env);
  }
  if (pathname === "/api/v1/admin/verify-db" && method === "POST") {
    return handleVerifyDB(req, env);
  }
  if (pathname === "/api/v1/admin/backups" && method === "GET") {
    await requireRoles(req, env, "ADMIN");
    return jsonResponse({
      sync_ownership: "cloudflare-d1-standalone",
      backup_dir: "Cloudflare D1 Time Travel (managed)",
      restore_hint: "wrangler d1 time-travel restore agry-db --timestamp=<ISO8601>",
      backups: [],
    });
  }

  if (pathname === "/api/v1/users" && method === "GET") return handleListUsers(req, env);
  if (pathname === "/api/v1/users" && method === "POST") return handleCreateUser(req, env);
  const userIdMatch = pathname.match(/^\/api\/v1\/users\/(\d+)$/);
  if (userIdMatch && method === "PUT") return handleUpdateUser(req, env, userIdMatch[1]);
  const userResetMatch = pathname.match(/^\/api\/v1\/users\/(\d+)\/reset-password$/);
  if (userResetMatch && method === "POST") return handleResetUserPassword(req, env, userResetMatch[1]);

  if (pathname === "/api/v1/audit/system" && method === "GET") {
    return handleListSystemAudit(req, env, url);
  }

  // Settings
  if (pathname === "/api/v1/settings" && method === "GET") {
    return jsonResponse(await getSettings(env.DB));
  }
  if (pathname === "/api/v1/settings" && method === "PUT") {
    const { user: actor } = await requireRoles(req, env, "ADMIN", "MANAGER");
    const body = await readJsonBody(req);
    const updated = await updateSettings(env.DB, body as Record<string, unknown>);
    await logSystemAudit(env.DB, {
      actor_user_id: actor.id,
      actor_username: actor.username,
      actor_role: actor.role,
      action: "SETTINGS_UPDATED",
      target_type: "settings",
      target_id: "store",
      detail: `store=${updated.store_name} tax_bps=${updated.tax_rate_bps}`,
      ip_addr: ip,
    });
    return jsonResponse(updated);
  }

  // Products
  if (pathname === "/api/v1/products" && method === "GET") {
    const inc = url.searchParams.get("include_inactive");
    const includeInactive = inc === "1" || inc === "true";
    return jsonResponse({ products: await listProducts(env.DB, includeInactive) });
  }
  if (pathname === "/api/v1/products" && method === "POST") {
    const { user: actor } = await requireRoles(req, env, "ADMIN", "MANAGER");
    const body = await readJsonBody(req);
    const created = await createProduct(env.DB, body as Record<string, unknown>);
    await logSystemAudit(env.DB, {
      actor_user_id: actor.id,
      actor_username: actor.username,
      actor_role: actor.role,
      action: "PRODUCT_CREATED",
      target_type: "product",
      target_id: String(created.id),
      detail: `sku=${created.sku} price_cents=${created.price_cents}`,
      ip_addr: ip,
    });
    return jsonResponse(created, 201);
  }
  const prodHoldMatch = pathname.match(/^\/api\/v1\/products\/(\d+)\/hold$/);
  if (prodHoldMatch && method === "POST") {
    const id = parsePathId(prodHoldMatch[1]);
    const { user: actor } = await requireRoles(req, env, "ADMIN", "MANAGER");
    const body = await readJsonBody<{ hold_milli?: number; reason?: string }>(req);
    const updated = await setProductStockHold(env.DB, id, body.hold_milli, body.reason, actor.username);
    await logSystemAudit(env.DB, {
      actor_user_id: actor.id,
      actor_username: actor.username,
      actor_role: actor.role,
      action: "PRODUCT_STOCK_HOLD_UPDATED",
      target_type: "product",
      target_id: String(id),
      detail: `sku=${updated.sku} hold_milli=${updated.hold_milli} stock_milli=${updated.stock_milli} reason=${body.reason || ""}`,
      ip_addr: ip,
    });
    return jsonResponse(updated);
  }
  const prodMatch = pathname.match(/^\/api\/v1\/products\/(\d+)$/);
  if (prodMatch) {
    const id = parsePathId(prodMatch[1]);
    if (method === "PUT") {
      const { user: actor } = await requireRoles(req, env, "ADMIN", "MANAGER");
      const body = await readJsonBody(req);
      const updated = await updateProduct(env.DB, id, body as Record<string, unknown>);
      await logSystemAudit(env.DB, {
        actor_user_id: actor.id,
        actor_username: actor.username,
        actor_role: actor.role,
        action: "PRODUCT_UPDATED",
        target_type: "product",
        target_id: String(id),
        detail: `sku=${updated.sku} price_cents=${updated.price_cents}`,
        ip_addr: ip,
      });
      return jsonResponse(updated);
    }
    if (method === "DELETE") {
      const { user: actor } = await requireRoles(req, env, "ADMIN", "MANAGER");
      const res = await deleteProduct(env.DB, id);
      await logSystemAudit(env.DB, {
        actor_user_id: actor.id,
        actor_username: actor.username,
        actor_role: actor.role,
        action: res.archived ? "PRODUCT_ARCHIVED" : "PRODUCT_DELETED",
        target_type: "product",
        target_id: String(id),
        detail: res.message,
        ip_addr: ip,
      });
      return jsonResponse(res);
    }
  }

  // Inventory batch stock receiving & audit log
  if (pathname === "/api/v1/inventory/receive" && method === "POST") {
    const { user: actor } = await requireRoles(req, env, "ADMIN", "MANAGER");
    const body = await readJsonBody<StockReceiveInput>(req);
    const { result, created } = await receiveStockBatch(env.DB, body, actor.username);
    if (created) {
      await logSystemAudit(env.DB, {
        actor_user_id: actor.id,
        actor_username: actor.username,
        actor_role: actor.role,
        action: "STOCK_BATCH_RECEIVED",
        target_type: "stock_batch",
        target_id: String(result.batch_id),
        detail: `ref=${result.batch_ref} items=${result.item_count} supplier=${result.supplier}`,
        ip_addr: ip,
      });
    }
    return jsonResponse(result, created ? 201 : 200);
  }
  if (pathname === "/api/v1/inventory/movements" && method === "GET") {
    const limit = parseInt(url.searchParams.get("limit") || "50", 10) || 50;
    return jsonResponse({ movements: await listStockMovements(env.DB, limit) });
  }

  // Phase 4 — Suppliers, Purchase Orders, Lots, Wastage, Stocktake & Valuation
  if (pathname === "/api/v1/suppliers" && method === "GET") {
    await requireOperationalRole(req, env, "ADMIN", "MANAGER", "CASHIER", "PACKING");
    const inc = url.searchParams.get("include_inactive");
    return jsonResponse({ suppliers: await listSuppliers(env.DB, inc === "1" || inc === "true") });
  }
  if (pathname === "/api/v1/suppliers" && method === "POST") {
    const { user: actor } = await requireRoles(req, env, "ADMIN", "MANAGER");
    const body = await readJsonBody<Record<string, unknown>>(req);
    const created = await createSupplier(env.DB, body as never);
    await logSystemAudit(env.DB, {
      actor_user_id: actor.id,
      actor_username: actor.username,
      actor_role: actor.role,
      action: "SUPPLIER_CREATED",
      target_type: "supplier",
      target_id: String(created.id),
      detail: `code=${created.code} name=${created.name}`,
      ip_addr: ip,
    });
    return jsonResponse(created, 201);
  }
  const supMatch = pathname.match(/^\/api\/v1\/suppliers\/(\d+)$/);
  if (supMatch && method === "PUT") {
    const { user: actor } = await requireRoles(req, env, "ADMIN", "MANAGER");
    const body = await readJsonBody<Record<string, unknown>>(req);
    const updated = await updateSupplier(env.DB, parsePathId(supMatch[1]), body as never);
    await logSystemAudit(env.DB, {
      actor_user_id: actor.id,
      actor_username: actor.username,
      actor_role: actor.role,
      action: "SUPPLIER_UPDATED",
      target_type: "supplier",
      target_id: String(updated.id),
      detail: `code=${updated.code} name=${updated.name} active=${updated.active}`,
      ip_addr: ip,
    });
    return jsonResponse(updated);
  }

  if (pathname === "/api/v1/purchase-orders" && method === "GET") {
    await requireOperationalRole(req, env, "ADMIN", "MANAGER", "CASHIER", "PACKING");
    const status = url.searchParams.get("status") || "";
    const supplierId = parseInt(url.searchParams.get("supplier_id") || "0", 10) || 0;
    const limit = parseInt(url.searchParams.get("limit") || "50", 10) || 50;
    return jsonResponse({ purchase_orders: await listPurchaseOrders(env.DB, status, supplierId, limit) });
  }
  if (pathname === "/api/v1/purchase-orders" && method === "POST") {
    const { user: actor } = await requireRoles(req, env, "ADMIN", "MANAGER");
    const body = await readJsonBody<Record<string, unknown>>(req);
    body.created_by = actor.username;
    const created = await createPurchaseOrder(env.DB, body as never);
    await logSystemAudit(env.DB, {
      actor_user_id: actor.id,
      actor_username: actor.username,
      actor_role: actor.role,
      action: "PO_CREATED",
      target_type: "purchase_order",
      target_id: String(created.id),
      detail: `po=${created.po_number} supplier=${created.supplier_name} total_cost_cents=${created.total_cost_cents}`,
      ip_addr: ip,
    });
    return jsonResponse(created, 201);
  }
  const poGetMatch = pathname.match(/^\/api\/v1\/purchase-orders\/(\d+)$/);
  if (poGetMatch && method === "GET") {
    await requireOperationalRole(req, env, "ADMIN", "MANAGER", "CASHIER", "PACKING");
    return jsonResponse(await getPurchaseOrder(env.DB, parsePathId(poGetMatch[1])));
  }
  const poRcvMatch = pathname.match(/^\/api\/v1\/purchase-orders\/(\d+)\/receive$/);
  if (poRcvMatch && method === "POST") {
    const { user: actor } = await requireRoles(req, env, "ADMIN", "MANAGER");
    const body = await readJsonBody<Record<string, unknown>>(req);
    body.actor = actor.username;
    const updated = await receivePurchaseOrder(env.DB, parsePathId(poRcvMatch[1]), body as never);
    await logSystemAudit(env.DB, {
      actor_user_id: actor.id,
      actor_username: actor.username,
      actor_role: actor.role,
      action: "PO_RECEIVED",
      target_type: "purchase_order",
      target_id: String(updated.id),
      detail: `po=${updated.po_number} status=${updated.status} received_cost_cents=${updated.received_cost_cents}`,
      ip_addr: ip,
    });
    return jsonResponse(updated);
  }
  const poCancelMatch = pathname.match(/^\/api\/v1\/purchase-orders\/(\d+)\/cancel$/);
  if (poCancelMatch && method === "POST") {
    const { user: actor } = await requireRoles(req, env, "ADMIN", "MANAGER");
    const updated = await cancelPurchaseOrder(env.DB, parsePathId(poCancelMatch[1]));
    await logSystemAudit(env.DB, {
      actor_user_id: actor.id,
      actor_username: actor.username,
      actor_role: actor.role,
      action: "PO_CANCELLED",
      target_type: "purchase_order",
      target_id: String(updated.id),
      detail: `po=${updated.po_number}`,
      ip_addr: ip,
    });
    return jsonResponse(updated);
  }

  if (pathname === "/api/v1/inventory/lots" && method === "GET") {
    await requireOperationalRole(req, env, "ADMIN", "MANAGER", "CASHIER", "PACKING");
    const productId = parseInt(url.searchParams.get("product_id") || "0", 10) || 0;
    const status = url.searchParams.get("status") || "";
    const expiringDays = parseInt(url.searchParams.get("expiring_days") || "0", 10) || 0;
    return jsonResponse({ lots: await listInventoryLots(env.DB, productId, status, expiringDays) });
  }
  if (pathname === "/api/v1/inventory/adjustments" && method === "GET") {
    await requireOperationalRole(req, env, "ADMIN", "MANAGER", "CASHIER");
    const from = url.searchParams.get("from") || "";
    const to = url.searchParams.get("to") || "";
    const type = url.searchParams.get("type") || "";
    const limit = parseInt(url.searchParams.get("limit") || "100", 10) || 100;
    return jsonResponse({ adjustments: await listInventoryAdjustments(env.DB, from, to, type, limit) });
  }
  if (pathname === "/api/v1/inventory/adjustments" && method === "POST") {
    const { user: actor } = await requireRoles(req, env, "ADMIN", "MANAGER");
    const body = await readJsonBody<Record<string, unknown>>(req);
    body.actor = actor.username;
    const created = await recordInventoryAdjustment(env.DB, body as never);
    await logSystemAudit(env.DB, {
      actor_user_id: actor.id,
      actor_username: actor.username,
      actor_role: actor.role,
      action: "INVENTORY_ADJUSTED",
      target_type: "product",
      target_id: String(created.product_id),
      detail: `type=${created.adjustment_type} sku=${created.sku} delta_milli=${created.delta_milli} reason=${created.reason}`,
      ip_addr: ip,
    });
    return jsonResponse(created, 201);
  }
  if (pathname === "/api/v1/inventory/stocktake" && method === "POST") {
    const { user: actor } = await requireRoles(req, env, "ADMIN", "MANAGER");
    const body = await readJsonBody<Record<string, unknown>>(req);
    body.actor = actor.username;
    const adjustments = await commitStocktake(env.DB, body as never);
    await logSystemAudit(env.DB, {
      actor_user_id: actor.id,
      actor_username: actor.username,
      actor_role: actor.role,
      action: "STOCKTAKE_COMMITTED",
      target_type: "inventory",
      target_id: "stocktake",
      detail: `items=${adjustments.length} reason=${String(body.reason || "")}`,
      ip_addr: ip,
    });
    return jsonResponse({ adjustments }, 201);
  }
  if (pathname === "/api/v1/inventory/valuation" && method === "GET") {
    await requireOperationalRole(req, env, "ADMIN", "MANAGER", "CASHIER");
    const expDays = parseInt(url.searchParams.get("expiring_days") || "7", 10) || 7;
    return jsonResponse(await inventoryValuationReport(env.DB, expDays));
  }

  // Orders
  if (pathname === "/api/v1/orders" && method === "GET") {
    if (url.search.includes(";")) throw new HttpError(400, "malformed query string");
    const date = parseOptionalDate(url.searchParams.get("date"));
    const active = url.searchParams.get("active");
    const status = (url.searchParams.get("status") || "").trim().toUpperCase();
    const lane = (url.searchParams.get("lane") || "").trim();
    const query = (url.searchParams.get("q") || "").trim();
    const limit = parseInt(url.searchParams.get("limit") || "0", 10) || 0;
    const orders = await listOrders(env.DB, {
      businessDate: date,
      activeOnly: active === "1" || active === "true",
      status,
      lane,
      query,
      limit,
    });
    return jsonResponse({ orders });
  }
  if (pathname === "/api/v1/orders" && method === "POST") {
    const actor = await requireOperationalRole(req, env, "ADMIN", "MANAGER", "CASHIER");
    const body = await readJsonBody<Record<string, unknown>>(req);
    if (actor.id > 0) body.actor = actor.username;
    const { order, created } = await createOrder(env.DB, body as never);
    return jsonResponse(order, created ? 201 : 200);
  }

  const orderIdMatch = pathname.match(/^\/api\/v1\/orders\/(\d+)$/);
  if (orderIdMatch && method === "GET") {
    return jsonResponse(await getOrder(env.DB, parsePathId(orderIdMatch[1])));
  }

  const statusMatch = pathname.match(/^\/api\/v1\/orders\/(\d+)\/status$/);
  if (statusMatch && method === "POST") {
    const actor = await requireOperationalRole(req, env, "ADMIN", "MANAGER", "CASHIER", "PACKING");
    const body = await readJsonBody<{ status: string; expected_version?: number; actor?: string; reason?: string }>(req);
    const targetStatus = String(body.status || "").trim().toUpperCase();
    if (actor.id > 0 && actor.role === "PACKING" && targetStatus === "COMPLETED") {
      throw new HttpError(403, "PACKING role cannot finalize/complete orders (requires CASHIER, MANAGER, or ADMIN)");
    }
    const actorName = actor.id > 0 ? actor.username : body.actor || "";
    return jsonResponse(
      await transitionOrderStatus(
        env.DB,
        parsePathId(statusMatch[1]),
        body.status,
        Math.trunc(Number(body.expected_version) || 0),
        actorName,
        body.reason || ""
      )
    );
  }

  const assignMatch = pathname.match(/^\/api\/v1\/orders\/(\d+)\/assign$/);
  if (assignMatch && method === "POST") {
    const actor = await requireOperationalRole(req, env, "ADMIN", "MANAGER", "CASHIER", "PACKING");
    const body = await readJsonBody<Record<string, unknown>>(req);
    if (actor.id > 0) body.actor = actor.username;
    return jsonResponse(await assignOrder(env.DB, parsePathId(assignMatch[1]), body as never));
  }

  const recallMatch = pathname.match(/^\/api\/v1\/orders\/(\d+)\/recall$/);
  if (recallMatch && method === "POST") {
    const actor = await requireOperationalRole(req, env, "ADMIN", "MANAGER", "CASHIER", "PACKING");
    const body = await readJsonBody<Record<string, unknown>>(req);
    if (actor.id > 0) body.actor = actor.username;
    const recalled = await recallOrder(env.DB, parsePathId(recallMatch[1]), body as never);
    await logSystemAudit(env.DB, {
      actor_user_id: actor.id,
      actor_username: actor.id > 0 ? actor.username : String(body.actor || "station"),
      actor_role: actor.role || "",
      action: "ORDER_RECALLED",
      target_type: "order",
      target_id: String(recalled.id),
      detail: `queue=${recalled.queue_number} status=${recalled.status} lane=${recalled.lane} reason=${String(body.reason || "")}`,
      ip_addr: ip,
    });
    return jsonResponse(recalled);
  }

  const verifyPickupMatch = pathname.match(/^\/api\/v1\/orders\/(\d+)\/verify-pickup$/);
  if (verifyPickupMatch && method === "POST") {
    const actor = await requireOperationalRole(req, env, "ADMIN", "MANAGER", "CASHIER");
    const body = await readJsonBody<Record<string, unknown>>(req);
    if (actor.id > 0) body.actor = actor.username;
    return jsonResponse(await verifyOrderPickup(env.DB, parsePathId(verifyPickupMatch[1]), body as never));
  }

  const abandonMatch = pathname.match(/^\/api\/v1\/orders\/(\d+)\/abandon$/);
  if (abandonMatch && method === "POST") {
    const actor = await requireOperationalRole(req, env, "ADMIN", "MANAGER", "CASHIER");
    const body = await readJsonBody<Record<string, unknown>>(req);
    if (actor.id > 0) body.actor = actor.username;
    const abandoned = await abandonOrder(env.DB, parsePathId(abandonMatch[1]), body as never);
    await logSystemAudit(env.DB, {
      actor_user_id: actor.id,
      actor_username: actor.id > 0 ? actor.username : String(body.actor || "station"),
      actor_role: actor.role || "",
      action: "ORDER_ABANDONED",
      target_type: "order",
      target_id: String(abandoned.id),
      detail: `queue=${abandoned.queue_number} type=${abandoned.exception_type || "ABANDONED"} reason=${abandoned.void_reason}`,
      ip_addr: ip,
    });
    return jsonResponse(abandoned);
  }

  // Cashier Shift Management & Cash Drawer Reconciliation (Phase 3)
  if (pathname === "/api/v1/shifts" && method === "GET") {
    await requireOperationalRole(req, env, "ADMIN", "MANAGER", "CASHIER");
    if (url.search.includes(";")) throw new HttpError(400, "malformed query string");
    const date = parseOptionalDate(url.searchParams.get("date"));
    const status = (url.searchParams.get("status") || "").trim().toUpperCase();
    const limit = parseInt(url.searchParams.get("limit") || "50", 10) || 50;
    return jsonResponse({ shifts: await listCashierShifts(env.DB, date, status, limit) });
  }
  if (pathname === "/api/v1/shifts/current" && method === "GET") {
    const actor = await requireOperationalRole(req, env, "ADMIN", "MANAGER", "CASHIER", "PACKING");
    let username = (url.searchParams.get("cashier") || "").trim();
    if (!username && actor.id > 0) username = actor.username;
    let sh = await getOpenShiftForCashier(env.DB, username);
    if (!sh && username) {
      sh = await getOpenShiftForCashier(env.DB, "");
    }
    return jsonResponse({ shift: sh });
  }
  if (pathname === "/api/v1/shifts/open" && method === "POST") {
    const actor = await requireOperationalRole(req, env, "ADMIN", "MANAGER", "CASHIER");
    const body = await readJsonBody<Record<string, unknown>>(req);
    const cashierName =
      actor.id > 0 && (actor.role === "CASHIER" || !body.cashier_username)
        ? actor.username
        : String(body.cashier_username || "cashier");
    const sh = await openCashierShift(env.DB, {
      station_name: String(body.station_name || ""),
      lane: String(body.lane || ""),
      opening_float_cents: Number(body.opening_float_cents || 0),
      opening_notes: String(body.opening_notes || ""),
      cashier_user_id: actor.id,
      cashier_username: cashierName,
    });
    await logSystemAudit(env.DB, {
      actor_user_id: actor.id,
      actor_username: actor.id > 0 ? actor.username : sh.cashier_username,
      actor_role: actor.role || "",
      action: "SHIFT_OPENED",
      target_type: "shift",
      target_id: String(sh.id),
      detail: `cashier=${sh.cashier_username} station=${sh.station_name} lane=${sh.lane} float_cents=${sh.opening_float_cents}`,
      ip_addr: ip,
    });
    return jsonResponse(sh, 201);
  }
  const shiftMovMatch = pathname.match(/^\/api\/v1\/shifts\/(\d+)\/movements$/);
  if (shiftMovMatch && method === "POST") {
    const actor = await requireOperationalRole(req, env, "ADMIN", "MANAGER", "CASHIER");
    const body = await readJsonBody<Record<string, unknown>>(req);
    if (actor.id > 0) body.actor = actor.username;
    const sh = await recordCashDrawerMovement(env.DB, parsePathId(shiftMovMatch[1]), body as never);
    await logSystemAudit(env.DB, {
      actor_user_id: actor.id,
      actor_username: actor.id > 0 ? actor.username : String(body.actor || "cashier"),
      actor_role: actor.role || "",
      action: `DRAWER_${String(body.movement_type || "").toUpperCase()}`,
      target_type: "shift",
      target_id: String(sh.id),
      detail: `amount_cents=${Number(body.amount_cents || 0)} reason=${String(body.reason || "")} expected=${sh.expected_cash_cents}`,
      ip_addr: ip,
    });
    return jsonResponse(sh);
  }
  const shiftCloseMatch = pathname.match(/^\/api\/v1\/shifts\/(\d+)\/close$/);
  if (shiftCloseMatch && method === "POST") {
    const actor = await requireOperationalRole(req, env, "ADMIN", "MANAGER", "CASHIER");
    const body = await readJsonBody<Record<string, unknown>>(req);
    if (actor.id > 0) body.closed_by = actor.username;
    const sh = await closeCashierShift(env.DB, parsePathId(shiftCloseMatch[1]), body as never);
    await logSystemAudit(env.DB, {
      actor_user_id: actor.id,
      actor_username: actor.id > 0 ? actor.username : String(sh.closed_by || "cashier"),
      actor_role: actor.role || "",
      action: "SHIFT_CLOSED",
      target_type: "shift",
      target_id: String(sh.id),
      detail: `cashier=${sh.cashier_username} expected=${sh.expected_cash_cents} counted=${sh.counted_cash_cents} variance=${sh.variance_cents}`,
      ip_addr: ip,
    });
    return jsonResponse(sh);
  }

  const weightMatch = pathname.match(/^\/api\/v1\/orders\/(\d+)\/items\/(\d+)\/weight$/);
  if (weightMatch && method === "POST") {
    const actor = await requireOperationalRole(req, env, "ADMIN", "MANAGER", "PACKING");
    const body = await readJsonBody<{ qty_milli: number; expected_version?: number; actor?: string }>(req);
    const actorName = actor.id > 0 ? actor.username : body.actor || "";
    return jsonResponse(
      await updateOrderItemWeight(
        env.DB,
        parsePathId(weightMatch[1]),
        parsePathId(weightMatch[2]),
        body.qty_milli,
        Math.trunc(Number(body.expected_version) || 0),
        actorName
      )
    );
  }

  const payMatch = pathname.match(/^\/api\/v1\/orders\/(\d+)\/pay$/);
  if (payMatch && method === "POST") {
    const actor = await requireOperationalRole(req, env, "ADMIN", "MANAGER", "CASHIER");
    const body = await readJsonBody<Record<string, unknown>>(req);
    if (actor.id > 0) body.actor = actor.username;
    const paid = await payOrder(env.DB, parsePathId(payMatch[1]), body as never);
    if (actor.id > 0) {
      await logSystemAudit(env.DB, {
        actor_user_id: actor.id,
        actor_username: actor.username,
        actor_role: actor.role,
        action: "ORDER_PAID",
        target_type: "order",
        target_id: String(paid.id),
        detail: `queue=${paid.queue_number} method=${paid.payment_method} total_cents=${paid.total_cents}`,
        ip_addr: ip,
      });
    }
    return jsonResponse(paid);
  }

  const voidMatch = pathname.match(/^\/api\/v1\/orders\/(\d+)\/void$/);
  if (voidMatch && method === "POST") {
    const { user: actor } = await requireRoles(req, env, "ADMIN", "MANAGER");
    const body = await readJsonBody<{ expected_version?: number; reason: string; actor?: string }>(req);
    const voided = await voidOrder(
      env.DB,
      parsePathId(voidMatch[1]),
      Math.trunc(Number(body.expected_version) || 0),
      body.reason,
      actor.username
    );
    await logSystemAudit(env.DB, {
      actor_user_id: actor.id,
      actor_username: actor.username,
      actor_role: actor.role,
      action: "ORDER_VOIDED",
      target_type: "order",
      target_id: String(voided.id),
      detail: `queue=${voided.queue_number} total_cents=${voided.total_cents} reason=${voided.void_reason}`,
      ip_addr: ip,
    });
    return jsonResponse(voided);
  }

  if (pathname === "/api/v1/orders/lookup" && method === "GET") {
    await requireOperationalRole(req, env, "ADMIN", "MANAGER", "CASHIER", "PACKING");
    const rawCode = (url.searchParams.get("code") || "").trim();
    if (!rawCode) return errorResponse(400, "query parameter 'code' is required");
    const cfg = await getSettings(env.DB);
    const tpl = normalizeReceiptTemplate(cfg.receipt_template);
    const stripped = rawCode.replace(/^[* ]+|[* ]+$/g, "").toUpperCase();
    let matchedOrd = null;
    let matchedBy = "";
    let tamperOK = true;
    const barcodeId = parseOrderIdFromControlCode(stripped, tpl);
    if (barcodeId !== null) {
      matchedBy = "barcode";
      matchedOrd = await getOrder(env.DB, barcodeId);
      tamperOK = computeOrderControlCode(matchedOrd, tpl).toUpperCase() === stripped;
    } else {
      const siClean = rawCode.replace(/^SI:/i, "").trim();
      const siDigits = tpl.si_prefix && siClean.startsWith(tpl.si_prefix) ? siClean.slice(tpl.si_prefix.length) : siClean;
      if (/^\d{1,10}$/.test(siDigits)) {
        const siId = parseInt(siDigits, 10) - tpl.si_start_number + 1;
        if (siId > 0) {
          try {
            matchedOrd = await getOrder(env.DB, siId);
            matchedBy = "si";
          } catch (_) {}
        }
      }
      if (!matchedOrd) {
        const row = await env.DB.prepare(
          "SELECT id FROM orders WHERE UPPER(claim_code) = UPPER(?) OR UPPER(queue_number) = UPPER(?) ORDER BY id DESC LIMIT 1;"
        )
          .bind(stripped, stripped)
          .first<{ id: number }>();
        if (!row) return errorResponse(404, "order not found");
        matchedOrd = await getOrder(env.DB, Number(row.id));
        matchedBy = "queue_or_claim";
      }
    }
    const openShift = await getOpenShiftForCashier(env.DB, "").catch(() => null);
    const cashierName = (openShift && openShift.cashier_username) || "Cashier";
    const baggerName = matchedOrd.assigned_packer || (openShift ? extractBaggerFromShiftNotes(openShift.opening_notes) : "");
    const siNumber = formatSINumber(matchedOrd.id, tpl);
    const controlCode = computeOrderControlCode(matchedOrd, tpl);
    let verdict = "OK_TO_RELEASE";
    let msg = "Receipt verified & PAID — OK to release items.";
    if (!tamperOK) {
      verdict = "CHECKSUM_MISMATCH";
      msg = "WARNING: Barcode checksum mismatch! Verify items & total manually before releasing.";
    } else if (["VOIDED", "CANCELLED", "ABANDONED"].includes(matchedOrd.status)) {
      verdict = "VOIDED_OR_CANCELLED";
      msg = `DO NOT RELEASE: Order is ${matchedOrd.status}.`;
    } else if (matchedOrd.status === "COMPLETED") {
      verdict = "ALREADY_COMPLETED";
      msg = "DUPLICATE RECEIPT WARNING: Order was already released/completed!";
    } else if (matchedOrd.payment_status !== "PAID") {
      verdict = "UNPAID";
      msg = `UNPAID ORDER (${matchedOrd.payment_status}): Collect payment before releasing.`;
    }
    return jsonResponse({
      found: true,
      matched_by: matchedBy,
      tamper_ok: tamperOK,
      release_verdict: verdict,
      verdict_message: msg,
      si_number: siNumber,
      control_code: controlCode,
      cashier_name: cashierName,
      bagger_name: baggerName,
      order: matchedOrd,
    });
  }

  const receiptMatch = pathname.match(/^\/api\/v1\/orders\/(\d+)\/receipt$/);
  if (receiptMatch && method === "GET") {
    const ord = await getOrder(env.DB, parsePathId(receiptMatch[1]));
    const cfg = await getSettings(env.DB);
    const tpl = normalizeReceiptTemplate(cfg.receipt_template);
    const rawW = url.searchParams.get("width");
    const width = rawW ? parseInt(rawW, 10) || tpl.paper_width || 32 : tpl.paper_width || 32;
    const openShift = await getOpenShiftForCashier(env.DB, "").catch(() => null);
    const cashierName = (openShift && openShift.cashier_username) || "";
    const baggerName = ord.assigned_packer || (openShift ? extractBaggerFromShiftNotes(openShift.opening_notes) : "");
    const cashierText = formatReceiptText(ord, cfg, width, { cashier_name: cashierName, bagger_name: baggerName });
    const packingText = formatPackingSlipText(ord, cfg, width, { cashier_name: cashierName, bagger_name: baggerName });
    const copyMode = (url.searchParams.get("copy") || "cashier").trim().toLowerCase();
    const resolvedCopy = copyMode === "packing" || copyMode === "both" ? copyMode : "cashier";
    const text = resolvedCopy === "packing" ? packingText : resolvedCopy === "both" ? `${cashierText}\n${packingText}` : cashierText;
    if (url.searchParams.get("format") === "text") {
      return new Response(text, {
        status: 200,
        headers: { "Content-Type": "text/plain; charset=utf-8", "Cache-Control": "no-store", ...securityHeaders() },
      });
    }
    return jsonResponse({
      order: ord,
      settings: cfg,
      width,
      copy: resolvedCopy,
      text,
      packing_text: packingText,
      si_number: formatSINumber(ord.id, tpl),
      control_code: computeOrderControlCode(ord, tpl),
      cashier_name: cashierName,
      bagger_name: baggerName,
      show_barcode: tpl.show_barcode,
    });
  }

  const printMatch = pathname.match(/^\/api\/v1\/orders\/(\d+)\/print$/);
  if (printMatch && method === "POST") {
    await requireOperationalRole(req, env, "ADMIN", "MANAGER", "CASHIER", "PACKING");
    return errorResponse(
      501,
      "Direct ESC/POS thermal printing requires local Windows agry.exe. Use Browser Print from the receipt view when running on Cloudflare Workers."
    );
  }

  const auditMatch = pathname.match(/^\/api\/v1\/orders\/(\d+)\/audit$/);
  if (auditMatch && method === "GET") {
    return jsonResponse({ events: await listAudit(env.DB, parsePathId(auditMatch[1])) });
  }

  const orderPayListMatch = pathname.match(/^\/api\/v1\/orders\/(\d+)\/payments$/);
  if (orderPayListMatch && method === "GET") {
    return jsonResponse({ payments: await listOrderPayments(env.DB, parsePathId(orderPayListMatch[1])) });
  }
  const orderPaySessMatch = pathname.match(/^\/api\/v1\/orders\/(\d+)\/payments\/session$/);
  if (orderPaySessMatch && method === "POST") {
    const actor = await requireOperationalRole(req, env, "ADMIN", "MANAGER", "CASHIER");
    const body = await readJsonBody<Record<string, unknown>>(req);
    const { payment, order, created } = await createPaymentSession(
      env,
      parsePathId(orderPaySessMatch[1]),
      body as never,
      actor.id > 0 ? actor.username : "cashier"
    );
    return jsonResponse({ payment, order }, created ? 201 : 200);
  }

  // Provider-independent payment endpoints
  if (pathname === "/api/v1/payments/providers" && method === "GET") {
    return jsonResponse(await listPaymentProviders(env));
  }
  if (pathname === "/api/v1/payments/offline-mode" && method === "POST") {
    const { user: actor } = await requireRoles(req, env, "ADMIN", "MANAGER");
    const body = await readJsonBody<{ offline_mode?: boolean }>(req);
    await setOfflineMode(env, Boolean(body.offline_mode));
    await logSystemAudit(env.DB, {
      actor_user_id: actor.id,
      actor_username: actor.username,
      actor_role: actor.role,
      action: "PAYMENT_OFFLINE_MODE_UPDATED",
      target_type: "payments",
      target_id: "registry",
      detail: `offline_mode=${Boolean(body.offline_mode)}`,
      ip_addr: ip,
    });
    return jsonResponse(await listPaymentProviders(env));
  }
  if (pathname === "/api/v1/payments/reconciliation" && method === "GET") {
    if (url.search.includes(";")) throw new HttpError(400, "malformed query string");
    const date = parseOptionalDate(url.searchParams.get("date"));
    return jsonResponse(await paymentReconciliation(env.DB, date));
  }
  if (pathname === "/api/v1/payments/webhooks" && method === "GET") {
    await requireRoles(req, env, "ADMIN", "MANAGER");
    const limit = Math.min(Math.max(parseInt(url.searchParams.get("limit") || "50", 10) || 50, 1), 200);
    const res = await env.DB.prepare("SELECT * FROM payment_webhook_events ORDER BY id DESC LIMIT ?;").bind(limit).all();
    return jsonResponse({ events: res.results || [] });
  }
  if (pathname === "/api/v1/payments/sandbox/simulate" && method === "POST") {
    await requireOperationalRole(req, env, "ADMIN", "MANAGER", "CASHIER");
    const body = await readJsonBody<{ payment_id?: number; outcome?: string; reason?: string }>(req);
    return jsonResponse(
      await simulateSandboxPayment(env, Math.trunc(Number(body.payment_id) || 0), String(body.outcome || ""), String(body.reason || ""), ip)
    );
  }
  const payGetMatch = pathname.match(/^\/api\/v1\/payments\/(\d+)$/);
  if (payGetMatch && method === "GET") {
    return jsonResponse(await getPaymentTransaction(env.DB, parsePathId(payGetMatch[1])));
  }
  const payQRMatch = pathname.match(/^\/api\/v1\/payments\/(\d+)\/qr\.svg$/);
  if (payQRMatch && method === "GET") {
    const tx = await getPaymentTransaction(env.DB, parsePathId(payQRMatch[1]));
    return new Response(renderPaymentQRSVG(tx), {
      status: 200,
      headers: { "Content-Type": "image/svg+xml; charset=utf-8", "Cache-Control": "no-store", ...securityHeaders() },
    });
  }
  const payVerifyMatch = pathname.match(/^\/api\/v1\/payments\/(\d+)\/verify$/);
  if (payVerifyMatch && method === "POST") {
    const actor = await requireOperationalRole(req, env, "ADMIN", "MANAGER", "CASHIER");
    const tx = await getPaymentTransaction(env.DB, parsePathId(payVerifyMatch[1]));
    if (tx.expires_at && ["PENDING", "AWAITING_PAYMENT"].includes(tx.status) && Date.parse(tx.expires_at) <= Date.now()) {
      const out = await applyPaymentOutcome(env.DB, tx.id, "EXPIRED", "", "payment session expired", actor.username || "verify-api", false);
      return jsonResponse({ ...out, verified: false });
    }
    const ord = await getOrder(env.DB, tx.order_id);
    return jsonResponse({ payment: tx, order: ord, verified: tx.status === "PAID" });
  }
  const payCancelMatch = pathname.match(/^\/api\/v1\/payments\/(\d+)\/cancel$/);
  if (payCancelMatch && method === "POST") {
    const actor = await requireOperationalRole(req, env, "ADMIN", "MANAGER", "CASHIER");
    const body = await readJsonBody<{ reason?: string }>(req).catch(() => ({ reason: "" }));
    const tx = await getPaymentTransaction(env.DB, parsePathId(payCancelMatch[1]));
    if (["PAID", "REFUNDED", "PARTIALLY_REFUNDED"].includes(tx.status)) {
      throw new HttpError(400, "paid transactions must be refunded, not cancelled");
    }
    return jsonResponse(
      await applyPaymentOutcome(env.DB, tx.id, "CANCELLED", "", body.reason || "cancelled by cashier", actor.username || "cashier", false)
    );
  }
  const payRefundMatch = pathname.match(/^\/api\/v1\/payments\/(\d+)\/refund$/);
  if (payRefundMatch && method === "POST") {
    const { user: actor } = await requireRoles(req, env, "ADMIN", "MANAGER");
    const body = await readJsonBody<{ client_request_id?: string; amount_cents?: number; reason?: string }>(req);
    const out = await refundPayment(env, parsePathId(payRefundMatch[1]), body, actor.username);
    await logSystemAudit(env.DB, {
      actor_user_id: actor.id,
      actor_username: actor.username,
      actor_role: actor.role,
      action: "PAYMENT_REFUNDED",
      target_type: "payment",
      target_id: String(out.payment.id),
      detail: `refund_id=${out.refund.id} amount_cents=${out.refund.amount_cents} reason=${out.refund.reason}`,
      ip_addr: ip,
    });
    return jsonResponse({ refund: out.refund, payment: out.payment, order: out.order }, out.created ? 201 : 200);
  }
  const whMatch = pathname.match(/^\/api\/v1\/webhooks\/payments\/([a-z0-9_-]+)$/i);
  if (whMatch && method === "POST") {
    const rawBody = await req.text();
    const res = await handleSandboxWebhookOrSimulate(env, whMatch[1], req.headers, rawBody, ip);
    return jsonResponse(res);
  }

  // Daily Z-Report & Comprehensive Philippine-Time Business Report (Phase 4)
  if (pathname === "/api/v1/reports/daily" && method === "GET") {
    await requireOperationalRole(req, env, "ADMIN", "MANAGER", "CASHIER");
    if (url.search.includes(";")) throw new HttpError(400, "malformed query string");
    const date = parseOptionalDate(url.searchParams.get("date"));
    return jsonResponse(await dailyReport(env.DB, date));
  }
  if (pathname === "/api/v1/reports/business" && method === "GET") {
    await requireOperationalRole(req, env, "ADMIN", "MANAGER", "CASHIER");
    if (url.search.includes(";")) throw new HttpError(400, "malformed query string");
    return jsonResponse(await businessReport(env.DB, url.searchParams.get("from") || "", url.searchParams.get("to") || ""));
  }

  // Public Android Customer Preorder & Self-Order Kiosk endpoints
  if (pathname === "/api/v1/preorder/catalog" && method === "GET") {
    const [cfg, products] = await Promise.all([getSettings(env.DB), listProducts(env.DB, false)]);
    const publicProducts = products.map((p) => {
      const avail = Math.max(0, (p.stock_milli || 0) - (p.hold_milli || 0));
      return {
        id: p.id,
        sku: p.sku,
        name: p.name,
        category: p.category,
        unit: p.unit,
        price_cents: p.price_cents,
        weighted: p.weighted,
        stock_milli: avail,
        available_milli: avail,
        low_stock_milli: p.low_stock_milli,
        active: p.active,
      };
    });
    return jsonResponse({
      store_name: cfg.store_name,
      store_address: cfg.store_address,
      currency_code: cfg.currency_code,
      currency_symbol: cfg.currency_symbol,
      tax_rate_bps: cfg.tax_rate_bps,
      preorders_enabled: cfg.preorders_enabled,
      pickup_slots: cfg.pickup_slots,
      lanes: cfg.lanes,
      products: publicProducts,
    });
  }
  if (pathname === "/api/v1/preorder/orders" && method === "POST") {
    const body = await readJsonBody(req);
    const { view, created } = await createPreorder(env.DB, body as never);
    return jsonResponse(view, created ? 201 : 200);
  }
  const preTrackMatch = pathname.match(/^\/api\/v1\/preorder\/orders\/(\d+)$/);
  if (preTrackMatch && method === "GET") {
    const token =
      (req.headers.get("X-Agry-Tracker-Token") || "").trim() ||
      (url.searchParams.get("token") || "").trim();
    return jsonResponse(await getPreorderByToken(env.DB, parsePathId(preTrackMatch[1]), token));
  }
  const preTestPayMatch = pathname.match(/^\/api\/v1\/preorder\/orders\/(\d+)\/test-pay$/);
  if (preTestPayMatch && method === "POST") {
    const body = (await readJsonBody(req).catch(() => ({}))) as { tracker_token?: string; reference?: string };
    const token = (req.headers.get("X-Agry-Tracker-Token") || "").trim() || String(body.tracker_token || "").trim();
    return jsonResponse(await markPreorderTestPaid(env.DB, parsePathId(preTestPayMatch[1]), token, body.reference));
  }
  const preCheckoutMatch = pathname.match(/^\/api\/v1\/preorder\/orders\/(\d+)\/checkout-session$/);
  if (preCheckoutMatch && method === "POST") {
    const body = (await readJsonBody(req).catch(() => ({}))) as {
      tracker_token?: string;
      wallet?: string;
      return_url?: string;
    };
    const token = (req.headers.get("X-Agry-Tracker-Token") || "").trim() || String(body.tracker_token || "").trim();
    return jsonResponse(await createPreorderCheckoutSession(env, parsePathId(preCheckoutMatch[1]), token, body));
  }
  if (pathname === "/api/v1/payment-qr" && method === "GET") {
    const [qr, liveGateway] = await Promise.all([getPaymentQRConfig(env.DB), getLiveGatewaySummary(env)]);
    return jsonResponse({ ...qr, live_gateway: liveGateway });
  }
  if (pathname === "/api/v1/payment-qr" && method === "PUT") {
    const { user: actor } = await requireRoles(req, env, "ADMIN", "MANAGER");
    const body = (await readJsonBody(req)) as Record<string, unknown>;
    const saved = await savePaymentQRConfig(env.DB, body as never);
    await logSystemAudit(env.DB, {
      actor_user_id: actor.id,
      actor_username: actor.username,
      actor_role: actor.role,
      action: "PAYMENT_QR_UPDATED",
      target_type: "payment_qr",
      target_id: "gcash",
      detail: `enabled=${saved.enabled} label=${saved.provider_label} test_mode=${saved.test_payment_enabled} custom_img=${saved.has_custom_image}`,
      ip_addr: clientIPFromRequest(req),
    });
    return jsonResponse(saved);
  }
  if (pathname === "/api/v1/payment-qr/reset" && method === "POST") {
    const { user: actor } = await requireRoles(req, env, "ADMIN", "MANAGER");
    const saved = await resetPaymentQRImage(env.DB);
    await logSystemAudit(env.DB, {
      actor_user_id: actor.id,
      actor_username: actor.username,
      actor_role: actor.role,
      action: "PAYMENT_QR_RESET",
      target_type: "payment_qr",
      target_id: "gcash",
      detail: "restored bundled default GCash QR image",
      ip_addr: clientIPFromRequest(req),
    });
    return jsonResponse(saved);
  }
  if (pathname === "/api/v1/splash" && method === "GET") {
    return jsonResponse(await getSplashConfig(env.DB));
  }
  if (pathname === "/api/v1/splash" && method === "PUT") {
    const { user: actor } = await requireRoles(req, env, "ADMIN", "MANAGER");
    const body = (await readJsonBody(req)) as Record<string, unknown>;
    const saved = await saveSplashConfig(env.DB, body as never);
    await logSystemAudit(env.DB, {
      actor_user_id: actor.id,
      actor_username: actor.username,
      actor_role: actor.role,
      action: "SPLASH_CONFIG_UPDATED",
      target_type: "splash",
      target_id: "launch",
      detail: `enabled=${saved.enabled} title=${saved.title} duration=${saved.duration_sec}s custom_img=${saved.has_custom_image}`,
      ip_addr: clientIPFromRequest(req),
    });
    return jsonResponse(saved);
  }
  if (pathname === "/api/v1/splash/reset" && method === "POST") {
    const { user: actor } = await requireRoles(req, env, "ADMIN", "MANAGER");
    const saved = await resetSplashConfig(env.DB);
    await logSystemAudit(env.DB, {
      actor_user_id: actor.id,
      actor_username: actor.username,
      actor_role: actor.role,
      action: "SPLASH_CONFIG_RESET",
      target_type: "splash",
      target_id: "launch",
      detail: "restored default splash ad & reminders",
      ip_addr: clientIPFromRequest(req),
    });
    return jsonResponse(saved);
  }
  if (pathname === "/api/v1/sync/cloud-push" && method === "POST") {
    // Authorized by AGRY_STAFF_PIN (already verified by router when set), else requires Admin/Manager session.
    if (!(env.AGRY_STAFF_PIN || "").trim()) {
      await requireRoles(req, env, "ADMIN", "MANAGER");
    }
    const body = (await readJsonBody(req)) as {
      products?: Array<{
        sku?: string;
        name?: string;
        category?: string;
        unit?: string;
        price_cents?: number;
        cost_cents?: number;
        weighted?: boolean;
        stock_milli?: number;
        hold_milli?: number;
        low_stock_milli?: number;
        active?: boolean;
      }>;
      payment_qr?: Record<string, unknown>;
      splash?: Record<string, unknown>;
    };
    const now = nowUTC();
    let syncedProducts = 0;
    if (Array.isArray(body.products) && body.products.length > 0) {
      const stmts: D1PreparedStatement[] = [];
      for (const p of body.products.slice(0, 500)) {
        const sku = String(p.sku || "").trim().toUpperCase().slice(0, 48);
        const name = String(p.name || "").trim().slice(0, 120);
        if (!sku || !name) continue;
        const category = String(p.category || "Produce").trim().slice(0, 48) || "Produce";
        const unit = String(p.unit || "kg").trim().slice(0, 24) || "kg";
        const priceCents = Math.max(0, Math.round(Number(p.price_cents) || 0));
        const costCents = Math.max(0, Math.round(Number(p.cost_cents) || 0));
        const weighted = p.weighted ? 1 : 0;
        const stockMilli = Math.max(0, Math.round(Number(p.stock_milli) || 0));
        const holdMilli = Math.max(0, Math.min(stockMilli, Math.round(Number(p.hold_milli) || 0)));
        const lowMilli = Math.max(0, Math.round(Number(p.low_stock_milli) || 0));
        const active = p.active === false ? 0 : 1;
        stmts.push(
          env.DB.prepare(`
            INSERT INTO products (sku, name, category, unit, price_cents, cost_cents, weighted, stock_milli, hold_milli, low_stock_milli, active, updated_at)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
            ON CONFLICT(sku) DO UPDATE SET
              name = excluded.name,
              category = excluded.category,
              unit = excluded.unit,
              price_cents = excluded.price_cents,
              cost_cents = excluded.cost_cents,
              weighted = excluded.weighted,
              stock_milli = excluded.stock_milli,
              hold_milli = excluded.hold_milli,
              low_stock_milli = excluded.low_stock_milli,
              active = excluded.active,
              updated_at = excluded.updated_at;
          `).bind(sku, name, category, unit, priceCents, costCents, weighted, stockMilli, holdMilli, lowMilli, active, now)
        );
        syncedProducts++;
      }
      if (stmts.length > 0) {
        await env.DB.batch(stmts);
      }
    }
    let qrSynced = false;
    if (body.payment_qr && typeof body.payment_qr === "object") {
      await savePaymentQRConfig(env.DB, body.payment_qr as never);
      qrSynced = true;
    }
    let splashSynced = false;
    if (body.splash && typeof body.splash === "object") {
      await saveSplashConfig(env.DB, body.splash as never);
      splashSynced = true;
    }
    return jsonResponse({ status: "ok", products_synced: syncedProducts, payment_qr_synced: qrSynced, splash_synced: splashSynced, synced_at: now });
  }

  // Interop CSV / QR / Backup
  if (pathname === "/api/v1/interop/catalog.csv" && method === "GET") {
    const csv = exportCatalogCSV(await listProducts(env.DB, true));
    return new Response(csv, {
      status: 200,
      headers: {
        "Content-Type": "text/csv; charset=utf-8",
        "Content-Disposition": 'attachment; filename="agry-catalog.csv"',
        "Cache-Control": "no-store",
        ...securityHeaders(),
      },
    });
  }
  if (pathname === "/api/v1/interop/catalog.csv" && method === "POST") {
    const { user: actor } = await requireRoles(req, env, "ADMIN", "MANAGER");
    const text = await req.text();
    const items = parseCatalogCSV(text);
    const count = await upsertProductsBulk(env.DB, items);
    await logSystemAudit(env.DB, {
      actor_user_id: actor.id,
      actor_username: actor.username,
      actor_role: actor.role,
      action: "CATALOG_CSV_IMPORT",
      target_type: "product",
      target_id: "bulk",
      detail: `imported=${count}`,
      ip_addr: ip,
    });
    return jsonResponse({ imported: count });
  }
  if (pathname === "/api/v1/interop/orders.csv" && method === "GET") {
    await requireOperationalRole(req, env, "ADMIN", "MANAGER", "CASHIER");
    if (url.search.includes(";")) throw new HttpError(400, "malformed query string");
    const date = parseOptionalDate(url.searchParams.get("date"));
    const orders = await listOrders(env.DB, { businessDate: date, limit: 500 });
    const name = date ? `agry-orders-${date}.csv` : "agry-orders.csv";
    return new Response(exportOrdersCSV(orders), {
      status: 200,
      headers: {
        "Content-Type": "text/csv; charset=utf-8",
        "Content-Disposition": `attachment; filename="${name}"`,
        "Cache-Control": "no-store",
        ...securityHeaders(),
      },
    });
  }
  if (pathname === "/api/v1/interop/payments.csv" && method === "GET") {
    await requireOperationalRole(req, env, "ADMIN", "MANAGER", "CASHIER");
    if (url.search.includes(";")) throw new HttpError(400, "malformed query string");
    const date = parseOptionalDate(url.searchParams.get("date"));
    const rep = await paymentReconciliation(env.DB, date);
    return new Response(exportPaymentsCSV(rep.transactions), {
      status: 200,
      headers: {
        "Content-Type": "text/csv; charset=utf-8",
        "Content-Disposition": `attachment; filename="agry-payments-${rep.business_date}.csv"`,
        "Cache-Control": "no-store",
        ...securityHeaders(),
      },
    });
  }
  if (pathname === "/api/v1/interop/shifts.csv" && method === "GET") {
    await requireOperationalRole(req, env, "ADMIN", "MANAGER", "CASHIER");
    if (url.search.includes(";")) throw new HttpError(400, "malformed query string");
    const date = parseOptionalDate(url.searchParams.get("date"));
    const shifts = await listCashierShifts(env.DB, date, "", 200);
    const name = date ? `agry-shifts-${date}.csv` : "agry-shifts.csv";
    return new Response(exportShiftsCSV(shifts), {
      status: 200,
      headers: {
        "Content-Type": "text/csv; charset=utf-8",
        "Content-Disposition": `attachment; filename="${name}"`,
        "Cache-Control": "no-store",
        ...securityHeaders(),
      },
    });
  }
  if (pathname === "/api/v1/interop/inventory-valuation.csv" && method === "GET") {
    await requireRoles(req, env, "ADMIN", "MANAGER");
    const rep = await inventoryValuationReport(env.DB, 7);
    return new Response(exportInventoryValuationCSV(rep), {
      status: 200,
      headers: {
        "Content-Type": "text/csv; charset=utf-8",
        "Content-Disposition": `attachment; filename="agry-inventory-valuation-${rep.as_of_date}.csv"`,
        "Cache-Control": "no-store",
        ...securityHeaders(),
      },
    });
  }
  if (pathname === "/api/v1/interop/wastage.csv" && method === "GET") {
    await requireRoles(req, env, "ADMIN", "MANAGER");
    if (url.search.includes(";")) throw new HttpError(400, "malformed query string");
    const from = parseOptionalDate(url.searchParams.get("from"));
    const to = parseOptionalDate(url.searchParams.get("to"));
    const type = url.searchParams.get("type") || "";
    const rows = await listInventoryAdjustments(env.DB, from, to, type, 250);
    const label = from || "all";
    return new Response(exportWastageCSV(rows), {
      status: 200,
      headers: {
        "Content-Type": "text/csv; charset=utf-8",
        "Content-Disposition": `attachment; filename="agry-wastage-adjustments-${label}.csv"`,
        "Cache-Control": "no-store",
        ...securityHeaders(),
      },
    });
  }
  if (pathname === "/api/v1/interop/profitability.csv" && method === "GET") {
    await requireRoles(req, env, "ADMIN", "MANAGER");
    const rep = await businessReport(env.DB, url.searchParams.get("from") || "", url.searchParams.get("to") || "");
    return new Response(exportProfitabilityCSV(rep), {
      status: 200,
      headers: {
        "Content-Type": "text/csv; charset=utf-8",
        "Content-Disposition": `attachment; filename="agry-profitability-${rep.from_date}-to-${rep.to_date}.csv"`,
        "Cache-Control": "no-store",
        ...securityHeaders(),
      },
    });
  }
  if (pathname === "/api/v1/interop/purchases.csv" && method === "GET") {
    await requireRoles(req, env, "ADMIN", "MANAGER");
    const status = url.searchParams.get("status") || "";
    const supplierId = parseInt(url.searchParams.get("supplier_id") || "0", 10) || 0;
    const pos = await listPurchaseOrders(env.DB, status, supplierId, 200);
    return new Response(exportPurchasesCSV(pos), {
      status: 200,
      headers: {
        "Content-Type": "text/csv; charset=utf-8",
        "Content-Disposition": 'attachment; filename="agry-supplier-purchases.csv"',
        "Cache-Control": "no-store",
        ...securityHeaders(),
      },
    });
  }
  if (pathname === "/api/v1/interop/preorder-qr.svg" && method === "GET") {
    const target = (url.searchParams.get("url") || "").trim() || `${url.origin}/preorder`;
    if (target.length > 256 || (!target.startsWith("http://") && !target.startsWith("https://"))) {
      throw new HttpError(400, "url must start with http:// or https://");
    }
    return new Response(generateQRSVG(target), {
      status: 200,
      headers: {
        "Content-Type": "image/svg+xml; charset=utf-8",
        "Cache-Control": "no-store",
        ...securityHeaders(),
      },
    });
  }
  if (pathname === "/api/v1/interop/backup.db" && method === "GET") {
    const { user: actor } = await requireRoles(req, env, "ADMIN");
    const [settings, products, orders, movements] = await Promise.all([
      getSettings(env.DB),
      listProducts(env.DB, true),
      listOrders(env.DB, { limit: 500 }),
      listStockMovements(env.DB, 200),
    ]);
    await logSystemAudit(env.DB, {
      actor_user_id: actor.id,
      actor_username: actor.username,
      actor_role: actor.role,
      action: "BACKUP_DOWNLOADED",
      target_type: "database",
      target_id: "d1-snapshot",
      detail: `products=${products.length} orders=${orders.length}`,
      ip_addr: ip,
    });
    const stamp = nowUTC().replace(/[-:T]/g, "").slice(0, 14);
    return new Response(
      JSON.stringify({ exported_at_utc: nowUTC(), schema_version: 8, settings, products, orders, movements }, null, 2),
      {
        status: 200,
        headers: {
          "Content-Type": "application/json; charset=utf-8",
          "Content-Disposition": `attachment; filename="agry-d1-snapshot-${stamp}.json"`,
          "Cache-Control": "no-store",
          ...securityHeaders(),
        },
      }
    );
  }

  return errorResponse(404, "API route not found");
}

export default {
  async fetch(request: Request, env: Env): Promise<Response> {
    const url = new URL(request.url);
    const isHTTPS =
      url.protocol === "https:" ||
      (request.headers.get("X-Forwarded-Proto") || "").toLowerCase() === "https";

    // Block cleartext HTTP on public/remote hostnames
    if (!isHTTPS && !isLocalHostname(url.hostname)) {
      return errorResponse(426, "HTTPS is required for remote access to Agry POS");
    }

    try {
      let res: Response;
      if (url.pathname.startsWith("/api/")) {
        res = await handleApi(request, url, env);
      } else if (url.pathname === "/favicon.ico") {
        res = new Response(FAVICON_SVG, {
          status: 200,
          headers: {
            "Content-Type": "image/svg+xml",
            "Cache-Control": "public, max-age=86400",
            ...securityHeaders(isHTTPS),
          },
        });
      } else {
        res = await env.ASSETS.fetch(request);
      }
      return withSecurityHeaders(res, isHTTPS);
    } catch (err) {
      if (err instanceof HttpError) {
        return withSecurityHeaders(errorResponse(err.status, err.message, err.code), isHTTPS);
      }
      console.error("[agry-worker] unhandled error:", err);
      return withSecurityHeaders(errorResponse(500, "internal server error"), isHTTPS);
    }
  },
};

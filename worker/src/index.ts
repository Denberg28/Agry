// Worker — Cloudflare Workers Entrypoint & /api/v1 Router
// Serves both the static offline-capable Web UI (via env.ASSETS) and the D1-backed
// /api/v1/* REST API with strict CSRF protection, optional AGRY_STAFF_PIN enforcement
// on all staff routes, and stateless Web Crypto Admin auth for product/stock writes.

import {
  checkStaffPin,
  handleAdminChangePassword,
  handleAdminLogin,
  handleAdminLogout,
  handleAdminStatus,
  handleVerifyDB,
  requireAdmin,
} from "./auth";
import { parseOptionalDate } from "./domain";
import {
  exportCatalogCSV,
  exportOrdersCSV,
  formatReceiptText,
  generateQRSVG,
  parseCatalogCSV,
} from "./interop";
import {
  createOrder,
  createPreorder,
  dailyReport,
  getOrder,
  getPreorderByToken,
  listAudit,
  listOrders,
  payOrder,
  transitionOrderStatus,
  updateOrderItemWeight,
  voidOrder,
} from "./orders";
import {
  createProduct,
  deleteProduct,
  getSettings,
  listProducts,
  listStockMovements,
  receiveStockBatch,
  updateProduct,
  updateSettings,
  upsertProductsBulk,
} from "./products";
import {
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

const FAVICON_SVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32"><rect width="32" height="32" rx="6" fill="#0b3321"/><text x="16" y="22" font-family="Segoe UI,sans-serif" font-size="18" font-weight="700" text-anchor="middle" fill="#86d4ac">A</text></svg>`;

function isMutating(method: string): boolean {
  return method === "POST" || method === "PUT" || method === "PATCH" || method === "DELETE";
}

function isPublicApiRoute(method: string, pathname: string): boolean {
  if (pathname === "/api/v1/health" && method === "GET") return true;
  if (pathname === "/api/v1/admin/status" && method === "GET") return true;
  if (pathname === "/api/v1/admin/login" && method === "POST") return true;
  if (pathname === "/api/v1/admin/logout" && method === "POST") return true;
  if (pathname === "/api/v1/preorder/catalog" && method === "GET") return true;
  if (pathname === "/api/v1/preorder/orders" && method === "POST") return true;
  if (/^\/api\/v1\/preorder\/orders\/\d+$/.test(pathname) && method === "GET") return true;
  if (pathname === "/api/v1/interop/preorder-qr.svg" && method === "GET") return true;
  return false;
}

function enforceCSRF(req: Request, url: URL, env: Env): Response | null {
  if (!url.pathname.startsWith("/api/") || !isMutating(req.method)) return null;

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
      app: "Agry",
      version: APP_VERSION,
      deployment_mode: env.AGRY_DEPLOYMENT_MODE || "cloudflare",
      sync_mode: "poll",
      listen_addr: url.host,
      lan_exposed: false,
      lan_pin_required: Boolean((env.AGRY_STAFF_PIN || "").trim()),
      lan_ips: [],
      preorder_url: `${url.origin}/preorder`,
      sse_clients: 0,
      db: {
        db_path: "cloudflare-d1",
        journal_mode: "d1-replicated",
        schema_version: 3,
        product_count: Number((prodRes.results?.[0] as { cnt: number } | undefined)?.cnt || 0),
        active_order_count: Number((activeRes.results?.[0] as { cnt: number } | undefined)?.cnt || 0),
        pending_preorder_count: Number((preRes.results?.[0] as { cnt: number } | undefined)?.cnt || 0),
      },
      server_time_utc: nowUTC(),
    });
  }

  // SSE endpoint gracefully signals polling mode on stateless Cloudflare Workers
  if (pathname === "/api/v1/events" && method === "GET") {
    return jsonResponse({ sync_mode: "poll", message: "Use polling sync on Cloudflare Workers" }, 204);
  }

  // Admin auth & DB integrity
  if (pathname === "/api/v1/admin/status" && method === "GET") return handleAdminStatus(req, env);
  if (pathname === "/api/v1/admin/login" && method === "POST") return handleAdminLogin(req, env);
  if (pathname === "/api/v1/admin/logout" && method === "POST") return handleAdminLogout(req);
  if (pathname === "/api/v1/admin/password" && method === "POST") return handleAdminChangePassword(req, env);
  if (pathname === "/api/v1/admin/verify-db" && method === "POST") return handleVerifyDB(req, env);

  // Settings
  if (pathname === "/api/v1/settings" && method === "GET") {
    return jsonResponse(await getSettings(env.DB));
  }
  if (pathname === "/api/v1/settings" && method === "PUT") {
    await requireAdmin(req, env);
    const body = await readJsonBody(req);
    return jsonResponse(await updateSettings(env.DB, body as Record<string, unknown>));
  }

  // Products
  if (pathname === "/api/v1/products" && method === "GET") {
    const inc = url.searchParams.get("include_inactive");
    const includeInactive = inc === "1" || inc === "true";
    return jsonResponse({ products: await listProducts(env.DB, includeInactive) });
  }
  if (pathname === "/api/v1/products" && method === "POST") {
    await requireAdmin(req, env);
    const body = await readJsonBody(req);
    return jsonResponse(await createProduct(env.DB, body as Record<string, unknown>), 201);
  }
  const prodMatch = pathname.match(/^\/api\/v1\/products\/(\d+)$/);
  if (prodMatch) {
    const id = parsePathId(prodMatch[1]);
    if (method === "PUT") {
      await requireAdmin(req, env);
      const body = await readJsonBody(req);
      return jsonResponse(await updateProduct(env.DB, id, body as Record<string, unknown>));
    }
    if (method === "DELETE") {
      await requireAdmin(req, env);
      return jsonResponse(await deleteProduct(env.DB, id));
    }
  }

  // Inventory batch stock receiving & audit log
  if (pathname === "/api/v1/inventory/receive" && method === "POST") {
    const { username } = await requireAdmin(req, env);
    const body = await readJsonBody<StockReceiveInput>(req);
    const { result, created } = await receiveStockBatch(env.DB, body, username);
    return jsonResponse(result, created ? 201 : 200);
  }
  if (pathname === "/api/v1/inventory/movements" && method === "GET") {
    const limit = parseInt(url.searchParams.get("limit") || "50", 10) || 50;
    return jsonResponse({ movements: await listStockMovements(env.DB, limit) });
  }

  // Orders
  if (pathname === "/api/v1/orders" && method === "GET") {
    if (url.search.includes(";")) throw new HttpError(400, "malformed query string");
    const date = parseOptionalDate(url.searchParams.get("date"));
    const active = url.searchParams.get("active");
    const status = (url.searchParams.get("status") || "").trim().toUpperCase();
    const limit = parseInt(url.searchParams.get("limit") || "0", 10) || 0;
    const orders = await listOrders(env.DB, {
      businessDate: date,
      activeOnly: active === "1" || active === "true",
      status,
      limit,
    });
    return jsonResponse({ orders });
  }
  if (pathname === "/api/v1/orders" && method === "POST") {
    const body = await readJsonBody(req);
    const { order, created } = await createOrder(env.DB, body as never);
    return jsonResponse(order, created ? 201 : 200);
  }

  const orderIdMatch = pathname.match(/^\/api\/v1\/orders\/(\d+)$/);
  if (orderIdMatch && method === "GET") {
    return jsonResponse(await getOrder(env.DB, parsePathId(orderIdMatch[1])));
  }

  const statusMatch = pathname.match(/^\/api\/v1\/orders\/(\d+)\/status$/);
  if (statusMatch && method === "POST") {
    const body = await readJsonBody<{ status: string; expected_version?: number; actor?: string; reason?: string }>(req);
    return jsonResponse(
      await transitionOrderStatus(
        env.DB,
        parsePathId(statusMatch[1]),
        body.status,
        Math.trunc(Number(body.expected_version) || 0),
        body.actor || "",
        body.reason || ""
      )
    );
  }

  const weightMatch = pathname.match(/^\/api\/v1\/orders\/(\d+)\/items\/(\d+)\/weight$/);
  if (weightMatch && method === "POST") {
    const body = await readJsonBody<{ qty_milli: number; expected_version?: number; actor?: string }>(req);
    return jsonResponse(
      await updateOrderItemWeight(
        env.DB,
        parsePathId(weightMatch[1]),
        parsePathId(weightMatch[2]),
        body.qty_milli,
        Math.trunc(Number(body.expected_version) || 0),
        body.actor || ""
      )
    );
  }

  const payMatch = pathname.match(/^\/api\/v1\/orders\/(\d+)\/pay$/);
  if (payMatch && method === "POST") {
    const body = await readJsonBody(req);
    return jsonResponse(await payOrder(env.DB, parsePathId(payMatch[1]), body as never));
  }

  const voidMatch = pathname.match(/^\/api\/v1\/orders\/(\d+)\/void$/);
  if (voidMatch && method === "POST") {
    const body = await readJsonBody<{ expected_version?: number; reason: string; actor?: string }>(req);
    return jsonResponse(
      await voidOrder(
        env.DB,
        parsePathId(voidMatch[1]),
        Math.trunc(Number(body.expected_version) || 0),
        body.reason,
        body.actor || ""
      )
    );
  }

  const receiptMatch = pathname.match(/^\/api\/v1\/orders\/(\d+)\/receipt$/);
  if (receiptMatch && method === "GET") {
    const ord = await getOrder(env.DB, parsePathId(receiptMatch[1]));
    const cfg = await getSettings(env.DB);
    const width = parseInt(url.searchParams.get("width") || "42", 10) || 42;
    const text = formatReceiptText(ord, cfg, width);
    if (url.searchParams.get("format") === "text") {
      return new Response(text, {
        status: 200,
        headers: { "Content-Type": "text/plain; charset=utf-8", "Cache-Control": "no-store", ...securityHeaders() },
      });
    }
    return jsonResponse({ order: ord, text });
  }

  const auditMatch = pathname.match(/^\/api\/v1\/orders\/(\d+)\/audit$/);
  if (auditMatch && method === "GET") {
    return jsonResponse({ events: await listAudit(env.DB, parsePathId(auditMatch[1])) });
  }

  // Daily Z-Report
  if (pathname === "/api/v1/reports/daily" && method === "GET") {
    if (url.search.includes(";")) throw new HttpError(400, "malformed query string");
    const date = parseOptionalDate(url.searchParams.get("date"));
    return jsonResponse(await dailyReport(env.DB, date));
  }

  // Public Android Customer Preorder endpoints
  if (pathname === "/api/v1/preorder/catalog" && method === "GET") {
    const [cfg, products] = await Promise.all([getSettings(env.DB), listProducts(env.DB, false)]);
    return jsonResponse({
      store_name: cfg.store_name,
      store_address: cfg.store_address,
      currency_code: cfg.currency_code,
      currency_symbol: cfg.currency_symbol,
      tax_rate_bps: cfg.tax_rate_bps,
      preorders_enabled: cfg.preorders_enabled,
      pickup_slots: cfg.pickup_slots,
      products,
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
    await requireAdmin(req, env);
    const text = await req.text();
    const items = parseCatalogCSV(text);
    const count = await upsertProductsBulk(env.DB, items);
    return jsonResponse({ imported: count });
  }
  if (pathname === "/api/v1/interop/orders.csv" && method === "GET") {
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
    await requireAdmin(req, env);
    // D1 manages point-in-time Time Travel backups; return JSON snapshot export on cloud deploys
    const [settings, products, orders, movements] = await Promise.all([
      getSettings(env.DB),
      listProducts(env.DB, true),
      listOrders(env.DB, { limit: 500 }),
      listStockMovements(env.DB, 200),
    ]);
    const stamp = nowUTC().replace(/[-:T]/g, "").slice(0, 14);
    return new Response(
      JSON.stringify({ exported_at_utc: nowUTC(), schema_version: 3, settings, products, orders, movements }, null, 2),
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

    try {
      if (url.pathname.startsWith("/api/")) {
        return await handleApi(request, url, env);
      }

      if (url.pathname === "/favicon.ico") {
        return new Response(FAVICON_SVG, {
          status: 200,
          headers: {
            "Content-Type": "image/svg+xml",
            "Cache-Control": "public, max-age=86400",
            ...securityHeaders(),
          },
        });
      }

      return withSecurityHeaders(await env.ASSETS.fetch(request));
    } catch (err) {
      if (err instanceof HttpError) {
        return errorResponse(err.status, err.message);
      }
      const message = err instanceof Error ? err.message : "internal server error";
      return errorResponse(500, message);
    }
  },
};

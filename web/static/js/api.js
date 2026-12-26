// API — Local / LAN HTTP client & resilient SSE live-sync connector

const PIN_STORAGE_KEY = "agry_lan_pin";
const ADMIN_TOKEN_STORAGE_KEY = "agry_admin_token";

export function getStoredPin() {
  return sessionStorage.getItem(PIN_STORAGE_KEY) || "";
}

export function setStoredPin(pin) {
  if (pin) sessionStorage.setItem(PIN_STORAGE_KEY, pin);
  else sessionStorage.removeItem(PIN_STORAGE_KEY);
}

export function getAdminToken() {
  return sessionStorage.getItem(ADMIN_TOKEN_STORAGE_KEY) || "";
}

export function setAdminToken(token) {
  if (token) sessionStorage.setItem(ADMIN_TOKEN_STORAGE_KEY, token);
  else sessionStorage.removeItem(ADMIN_TOKEN_STORAGE_KEY);
}

export function makeIdempotencyKey() {
  if (window.crypto && typeof window.crypto.randomUUID === "function") {
    return "pos-" + window.crypto.randomUUID();
  }
  return `pos-${Date.now()}-${Math.random().toString(16).slice(2, 10)}`;
}

const READ_MAX_RETRIES = 2;
const READ_RETRY_BASE_MS = 350;

function sleep(ms) {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

async function request(path, options = {}) {
  const method = String(options.method || "GET").toUpperCase();
  const headers = new Headers(options.headers || {});
  const pin = getStoredPin();
  if (pin) {
    headers.set("X-Agry-Pin", pin);
  }
  const adminToken = getAdminToken();
  if (adminToken) {
    headers.set("X-Agry-Auth-Token", adminToken);
    headers.set("X-Agry-Admin-Token", adminToken);
  }
  if (options.body && typeof options.body === "object" && !(options.body instanceof FormData) && !headers.has("Content-Type")) {
    headers.set("Content-Type", "application/json");
    options = { ...options, body: JSON.stringify(options.body) };
  }

  const maxAttempts = method === "GET" ? READ_MAX_RETRIES + 1 : 1;
  let lastErr = null;
  for (let attempt = 1; attempt <= maxAttempts; attempt++) {
    try {
      const res = await fetch(path, { ...options, headers });
      if (method === "GET" && attempt < maxAttempts && (res.status === 502 || res.status === 503 || res.status === 504)) {
        await sleep(READ_RETRY_BASE_MS * attempt * attempt);
        continue;
      }
      const contentType = res.headers.get("Content-Type") || "";
      let data = null;
      if (contentType.includes("application/json")) {
        data = await res.json();
      } else {
        data = await res.text();
      }

      if (!res.ok) {
        const msg = (data && data.error) ? data.error : `Request failed (${res.status})`;
        const err = new Error(msg);
        err.status = res.status;
        err.code = (data && data.code) ? String(data.code) : "";
        throw err;
      }
      return data;
    } catch (err) {
      lastErr = err;
      const isNetworkErr = !err || typeof err.status !== "number";
      if (method === "GET" && isNetworkErr && attempt < maxAttempts) {
        await sleep(READ_RETRY_BASE_MS * attempt * attempt);
        continue;
      }
      throw err;
    }
  }
  throw lastErr;
}

export const api = {
  health: () => request("/api/v1/health"),
  displayQueue: (lane = "") =>
    request(lane ? `/api/v1/display/queue?lane=${encodeURIComponent(lane)}` : "/api/v1/display/queue"),
  getSettings: () => request("/api/v1/settings"),
  updateSettings: (payload) => request("/api/v1/settings", { method: "PUT", body: payload }),

  adminStatus: () => request("/api/v1/auth/status"),
  adminLogin: (username, password) =>
    request("/api/v1/auth/login", { method: "POST", body: { username, password } }),
  adminLogout: () => request("/api/v1/auth/logout", { method: "POST" }),
  changeAdminPassword: (current_password, new_password) =>
    request("/api/v1/auth/password", { method: "POST", body: { current_password, new_password } }),
  verifyDB: () => request("/api/v1/admin/verify-db", { method: "POST" }),
  listBackups: () => request("/api/v1/admin/backups"),
  createBackup: () => request("/api/v1/admin/backups", { method: "POST", body: {} }),

  listUsers: () => request("/api/v1/users"),
  createUser: (payload) => request("/api/v1/users", { method: "POST", body: payload }),
  updateUser: (id, payload) => request(`/api/v1/users/${id}`, { method: "PUT", body: payload }),
  resetUserPassword: (id, new_password) =>
    request(`/api/v1/users/${id}/reset-password`, { method: "POST", body: { new_password } }),
  listSystemAudit: (limit = 100) => request(`/api/v1/audit/system?limit=${limit}`),

  listProducts: (includeInactive = false) =>
    request(`/api/v1/products?include_inactive=${includeInactive ? "1" : "0"}`),
  createProduct: (payload) => request("/api/v1/products", { method: "POST", body: payload }),
  updateProduct: (id, payload) => request(`/api/v1/products/${id}`, { method: "PUT", body: payload }),
  setProductHold: (id, payload) => request(`/api/v1/products/${id}/hold`, { method: "POST", body: payload }),
  deleteProduct: (id) => request(`/api/v1/products/${id}`, { method: "DELETE" }),

  receiveStockBatch: (payload) => request("/api/v1/inventory/receive", { method: "POST", body: payload }),
  listStockMovements: (limit = 50) => request(`/api/v1/inventory/movements?limit=${limit}`),

  // Phase 4 — Suppliers, Purchase Orders, Lots, Wastage, Stocktake, Valuation & Business Reporting
  listSuppliers: (includeInactive = false) =>
    request(`/api/v1/suppliers?include_inactive=${includeInactive ? "1" : "0"}`),
  createSupplier: (payload) => request("/api/v1/suppliers", { method: "POST", body: payload }),
  updateSupplier: (id, payload) => request(`/api/v1/suppliers/${id}`, { method: "PUT", body: payload }),
  listPurchaseOrders: (params = {}) => {
    const qs = new URLSearchParams();
    if (params.status) qs.set("status", params.status);
    if (params.supplier_id) qs.set("supplier_id", String(params.supplier_id));
    if (params.limit) qs.set("limit", String(params.limit));
    return request(`/api/v1/purchase-orders?${qs.toString()}`);
  },
  createPurchaseOrder: (payload) => request("/api/v1/purchase-orders", { method: "POST", body: payload }),
  receivePurchaseOrder: (id, payload) =>
    request(`/api/v1/purchase-orders/${id}/receive`, { method: "POST", body: payload }),
  cancelPurchaseOrder: (id) => request(`/api/v1/purchase-orders/${id}/cancel`, { method: "POST", body: {} }),
  listInventoryLots: (params = {}) => {
    const qs = new URLSearchParams();
    if (params.product_id) qs.set("product_id", String(params.product_id));
    if (params.status) qs.set("status", params.status);
    if (params.expiring_days) qs.set("expiring_days", String(params.expiring_days));
    return request(`/api/v1/inventory/lots?${qs.toString()}`);
  },
  listInventoryAdjustments: (params = {}) => {
    const qs = new URLSearchParams();
    if (params.from) qs.set("from", params.from);
    if (params.to) qs.set("to", params.to);
    if (params.type) qs.set("type", params.type);
    if (params.limit) qs.set("limit", String(params.limit));
    return request(`/api/v1/inventory/adjustments?${qs.toString()}`);
  },
  recordInventoryAdjustment: (payload) =>
    request("/api/v1/inventory/adjustments", { method: "POST", body: payload }),
  commitStocktake: (payload) => request("/api/v1/inventory/stocktake", { method: "POST", body: payload }),
  inventoryValuation: (expiringDays = 7) =>
    request(`/api/v1/inventory/valuation?expiring_days=${encodeURIComponent(String(expiringDays))}`),
  businessReport: (from, to) =>
    request(`/api/v1/reports/business?from=${encodeURIComponent(from || "")}&to=${encodeURIComponent(to || "")}`),

  listOrders: (params = {}) => {
    const qs = new URLSearchParams();
    if (params.active) qs.set("active", "1");
    if (params.date) qs.set("date", params.date);
    if (params.status) qs.set("status", params.status);
    if (params.lane) qs.set("lane", params.lane);
    if (params.q) qs.set("q", params.q);
    if (params.limit) qs.set("limit", String(params.limit));
    return request(`/api/v1/orders?${qs.toString()}`);
  },
  createOrder: (payload) => request("/api/v1/orders", { method: "POST", body: payload }),
  transitionOrder: (id, payload) => request(`/api/v1/orders/${id}/status`, { method: "POST", body: payload }),
  assignOrder: (id, payload) => request(`/api/v1/orders/${id}/assign`, { method: "POST", body: payload }),
  recallOrder: (id, payload) => request(`/api/v1/orders/${id}/recall`, { method: "POST", body: payload }),
  verifyPickup: (id, payload) => request(`/api/v1/orders/${id}/verify-pickup`, { method: "POST", body: payload }),
  abandonOrder: (id, payload) => request(`/api/v1/orders/${id}/abandon`, { method: "POST", body: payload }),
  updateWeight: (orderId, itemId, payload) =>
    request(`/api/v1/orders/${orderId}/items/${itemId}/weight`, { method: "POST", body: payload }),
  payOrder: (id, payload) => request(`/api/v1/orders/${id}/pay`, { method: "POST", body: payload }),
  voidOrder: (id, payload) => request(`/api/v1/orders/${id}/void`, { method: "POST", body: payload }),
  getReceipt: (id, width = 42) => request(`/api/v1/orders/${id}/receipt?width=${width}`),
  printOrderDirect: (id, payload = {}) => request(`/api/v1/orders/${id}/print`, { method: "POST", body: payload }),
  listAudit: (id) => request(`/api/v1/orders/${id}/audit`),
  dailyReport: (date) => request(`/api/v1/reports/daily?date=${encodeURIComponent(date)}`),

  hardwareStatus: () => request("/api/v1/hardware/status"),
  updateHardwareConfig: (payload) => request("/api/v1/hardware/config", { method: "PUT", body: payload }),
  testPrinter: (kick_drawer = false) =>
    request("/api/v1/hardware/printer/test", { method: "POST", body: { kick_drawer: Boolean(kick_drawer) } }),
  kickCashDrawer: (reason = "") =>
    request("/api/v1/hardware/drawer/kick", { method: "POST", body: { reason } }),
  readScale: () => request("/api/v1/hardware/scale/read"),
  simulateScale: (frame) => request("/api/v1/hardware/scale/simulate", { method: "POST", body: { frame } }),

  currentShift: () => request("/api/v1/shifts/current"),
  listShifts: (date = "") =>
    request(date ? `/api/v1/shifts?date=${encodeURIComponent(date)}` : "/api/v1/shifts"),
  openShift: (payload) => request("/api/v1/shifts/open", { method: "POST", body: payload }),
  recordDrawerMovement: (shiftId, payload) =>
    request(`/api/v1/shifts/${shiftId}/movements`, { method: "POST", body: payload }),
  closeShift: (shiftId, payload) =>
    request(`/api/v1/shifts/${shiftId}/close`, { method: "POST", body: payload }),

  paymentProviders: () => request("/api/v1/payments/providers"),
  setPaymentOfflineMode: (offline_mode) =>
    request("/api/v1/payments/offline-mode", { method: "POST", body: { offline_mode: Boolean(offline_mode) } }),
  createPaymentSession: (orderId, payload) =>
    request(`/api/v1/orders/${orderId}/payments/session`, { method: "POST", body: payload }),
  listOrderPayments: (orderId) => request(`/api/v1/orders/${orderId}/payments`),
  verifyPayment: (paymentId, complete_after_pay = false) =>
    request(`/api/v1/payments/${paymentId}/verify`, { method: "POST", body: { complete_after_pay } }),
  cancelPayment: (paymentId, reason = "") =>
    request(`/api/v1/payments/${paymentId}/cancel`, { method: "POST", body: { reason } }),
  refundPayment: (paymentId, payload) =>
    request(`/api/v1/payments/${paymentId}/refund`, { method: "POST", body: payload }),
  simulateSandboxPayment: (payment_id, outcome, reason = "") =>
    request("/api/v1/payments/sandbox/simulate", { method: "POST", body: { payment_id, outcome, reason } }),
  paymentReconciliation: (date) =>
    request(`/api/v1/payments/reconciliation?date=${encodeURIComponent(date || "")}`),

  downloadBackup: async () => {
    const headers = new Headers();
    const pin = getStoredPin();
    if (pin) headers.set("X-Agry-Pin", pin);
    const adminToken = getAdminToken();
    if (adminToken) {
      headers.set("X-Agry-Auth-Token", adminToken);
      headers.set("X-Agry-Admin-Token", adminToken);
    }
    const res = await fetch("/api/v1/interop/backup.db", { headers });
    if (!res.ok) {
      let msg = `Backup failed (${res.status})`;
      let code = "";
      try {
        const j = await res.json();
        if (j && j.error) msg = j.error;
        if (j && j.code) code = String(j.code);
      } catch (_) {}
      const err = new Error(msg);
      err.status = res.status;
      err.code = code;
      throw err;
    }
    const disp = res.headers.get("Content-Disposition") || "";
    const match = disp.match(/filename="([^"]+)"/);
    return { blob: await res.blob(), filename: match ? match[1] : "agry-backup.db" };
  },

  importCatalogCSV: (csvText) =>
    request("/api/v1/interop/catalog.csv", {
      method: "POST",
      headers: { "Content-Type": "text/csv" },
      body: csvText,
    }),

  // Cloud Pre-Order Sync Bridge (Option 1 Router: Local LAN + Online 4G Preorders)
  cloudSyncStatus: () => request("/api/v1/cloud-sync/status"),
  updateCloudSyncConfig: (payload) => request("/api/v1/cloud-sync/config", { method: "PUT", body: payload }),
  triggerCloudSync: () => request("/api/v1/cloud-sync/trigger", { method: "POST" }),
  pushCloudCatalogAndQR: () => request("/api/v1/cloud-sync/push-catalog", { method: "POST" }),

  // Booth Wi-Fi Modem LAN & 5-Tablet Setup
  networkStatus: (probe = false) =>
    request(probe ? "/api/v1/network/status?probe=1" : "/api/v1/network/status"),
  updateNetworkConfig: (payload) => request("/api/v1/network/config", { method: "PUT", body: payload }),
  applyNetworkFirewall: () => request("/api/v1/network/firewall", { method: "POST" }),
  sendStationHeartbeat: (payload) => request("/api/v1/network/heartbeat", { method: "POST", body: payload }),
  fetchNetworkQRSVG: async (path) => {
    const headers = new Headers();
    const pin = getStoredPin();
    if (pin) headers.set("X-Agry-Pin", pin);
    const adminToken = getAdminToken();
    if (adminToken) {
      headers.set("X-Agry-Auth-Token", adminToken);
      headers.set("X-Agry-Admin-Token", adminToken);
    }
    const res = await fetch(path, { headers });
    if (!res.ok) {
      let msg = `QR failed (${res.status})`;
      try {
        const j = await res.json();
        if (j && j.error) msg = j.error;
      } catch (_) {}
      throw new Error(msg);
    }
    return await res.text();
  },

  // Editable Merchant GCash QR & Test Payment Config
  getPaymentQR: () => request("/api/v1/payment-qr"),
  updatePaymentQR: (payload) => request("/api/v1/payment-qr", { method: "PUT", body: payload }),
  resetPaymentQR: () => request("/api/v1/payment-qr/reset", { method: "POST" }),

  // Customizable Launch Splash Screen (Ads, Notifications & Reminders)
  getSplash: () => request("/api/v1/splash"),
  updateSplash: (payload) => request("/api/v1/splash", { method: "PUT", body: payload }),
  resetSplash: () => request("/api/v1/splash/reset", { method: "POST" }),

  // Receipt Control Barcode / SI / Queue Lookup
  lookupOrderByControlCode: (code) => request(`/api/v1/orders/lookup?code=${encodeURIComponent(String(code || "").trim())}`),
};

// Connection — Live SSE on local Windows hub, smart visibility-aware polling on Cloudflare Workers
export function connectEvents({ onEvent, onStatus, syncMode = "sse", pollIntervalMs = 8000 }) {
  let source = null;
  let pollTimer = null;
  let retryDelay = 1000;
  let stopped = false;

  if (syncMode === "poll") {
    onStatus(navigator.onLine !== false);
    const tick = () => {
      if (stopped) return;
      if (navigator.onLine === false) {
        onStatus(false);
        return;
      }
      if (document.visibilityState === "visible") {
        onStatus(true);
        onEvent("poll.tick", {});
      }
    };
    pollTimer = setInterval(tick, Math.max(4000, pollIntervalMs));
    const onVis = () => {
      if (document.visibilityState === "visible") tick();
    };
    document.addEventListener("visibilitychange", onVis);
    return () => {
      stopped = true;
      if (pollTimer) clearInterval(pollTimer);
      document.removeEventListener("visibilitychange", onVis);
    };
  }

  function open() {
    if (stopped) return;
    source = new EventSource("/api/v1/events");

    source.onopen = () => {
      retryDelay = 1000;
      onStatus(true);
    };
    source.addEventListener("connected", () => {
      retryDelay = 1000;
      onStatus(true);
    });
    for (const evtName of ["order.created", "order.updated", "preorder.created", "product.updated", "inventory.updated", "settings.updated"]) {
      source.addEventListener(evtName, (e) => {
        onStatus(true);
        let parsed = {};
        try { parsed = JSON.parse(e.data); } catch (_) {}
        onEvent(evtName, parsed);
      });
    }
    source.onerror = () => {
      onStatus(false);
      if (source) {
        source.close();
        source = null;
      }
      if (!stopped) {
        setTimeout(open, retryDelay);
        retryDelay = Math.min(retryDelay * 2, 10000);
      }
    };
  }

  open();
  return () => {
    stopped = true;
    if (source) source.close();
  };
}

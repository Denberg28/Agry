#!/usr/bin/env node
// Shared Live Cross-Runtime API Contract & Financial Parity Suite
// Spins up BOTH a live Go/SQLite server and a live Cloudflare Worker/D1 server
// in isolated temp directories, executes the identical POS/Inventory/Reporting
// contract against each runtime, and asserts byte-for-byte financial & API parity.

import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import { mkdtempSync, rmSync } from "node:fs";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";

function getFreePort() {
  return new Promise((resolve, reject) => {
    const srv = createServer();
    srv.listen(0, "127.0.0.1", () => {
      const addr = srv.address();
      const port = typeof addr === "object" && addr ? addr.port : 0;
      srv.close(() => resolve(port));
    });
    srv.on("error", reject);
  });
}

const GO_PORT = await getFreePort();
const WORKER_PORT = await getFreePort();
const GO_BASE = `http://127.0.0.1:${GO_PORT}`;
const WORKER_BASE = `http://127.0.0.1:${WORKER_PORT}`;

const tmpRoot = mkdtempSync(join(tmpdir(), "agry-contract-parity-"));
const goBin = join(tmpRoot, "agry-contract-bin");
const goDB = join(tmpRoot, "agry.db");
const d1Dir = join(tmpRoot, "d1-persist");

const procs = [];

function cleanup() {
  for (const p of procs) {
    try {
      if (p.pid) process.kill(-p.pid, "SIGTERM");
    } catch {
      try {
        p.kill("SIGTERM");
      } catch {}
    }
  }
  try {
    rmSync(tmpRoot, { recursive: true, force: true });
  } catch {}
}

async function waitForHealth(baseUrl, label, timeoutMs = 25000) {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    try {
      const res = await fetch(`${baseUrl}/api/v1/health`);
      if (res.ok) return await res.json();
    } catch {}
    await new Promise((r) => setTimeout(r, 350));
  }
  throw new Error(`${label} failed to become healthy at ${baseUrl}/api/v1/health within ${timeoutMs}ms`);
}

async function apiReq(baseUrl, method, path, { token = "", body = null } = {}) {
  const headers = {};
  if (token) headers["X-Agry-Auth-Token"] = token;
  if (body !== null) headers["Content-Type"] = "application/json";
  const res = await fetch(`${baseUrl}${path}`, {
    method,
    headers,
    body: body !== null ? JSON.stringify(body) : undefined,
  });
  const ct = res.headers.get("Content-Type") || "";
  const data = ct.includes("application/json") ? await res.json() : await res.text();
  return { status: res.status, data };
}

async function runContractAgainstRuntime(baseUrl, expectedOwnership) {
  // 1. Health & explicit sync ownership
  const health = await apiReq(baseUrl, "GET", "/api/v1/health");
  assert.equal(health.status, 200);
  assert.equal(health.data.status, "ok");
  assert.equal(health.data.contract_version, "1.0.0");
  assert.equal(health.data.sync_ownership, expectedOwnership);
  assert.equal(health.data.db.schema_version, 7);

  // 2. Mandatory password rotation + weak password rejection
  const login0 = await apiReq(baseUrl, "POST", "/api/v1/auth/login", {
    body: { username: "admin", password: "admin" },
  });
  assert.equal(login0.status, 200);
  assert.equal(login0.data.must_change_password, true);
  const tok0 = login0.data.token;

  // Privileged endpoint blocked until default password is rotated
  const blocked = await apiReq(baseUrl, "GET", "/api/v1/users", { token: tok0 });
  assert.equal(blocked.status, 403);
  assert.equal(blocked.data.code, "password_change_required");

  // Weak password rejected with 400
  const weakPw = await apiReq(baseUrl, "POST", "/api/v1/auth/password", {
    token: tok0,
    body: { current_password: "admin", new_password: "password123" },
  });
  assert.equal(weakPw.status, 400);

  // Rotate to strong password & re-login
  const rot = await apiReq(baseUrl, "POST", "/api/v1/auth/password", {
    token: tok0,
    body: { current_password: "admin", new_password: "ParityStrong!2026" },
  });
  assert.equal(rot.status, 200);

  const login1 = await apiReq(baseUrl, "POST", "/api/v1/auth/login", {
    body: { username: "admin", password: "ParityStrong!2026" },
  });
  assert.equal(login1.status, 200);
  assert.equal(login1.data.must_change_password, false);
  const token = login1.data.token;

  // 3. Settings update (branch_code + 12% VAT)
  const setRes = await apiReq(baseUrl, "PUT", "/api/v1/settings", {
    token,
    body: {
      branch_code: "PARITY-01",
      store_name: "Agry Parity Hub",
      store_address: "Laguna Agri Highway",
      currency_code: "PHP",
      currency_symbol: "₱",
      tax_rate_bps: 1200,
      sla_warn_sec: 180,
      sla_crit_sec: 360,
      lanes: ["Lane 1", "Lane 2"],
      preorders_enabled: true,
      pickup_slots: ["ASAP"],
      receipt_footer: "Parity Verified",
    },
  });
  assert.equal(setRes.status, 200);
  assert.equal(setRes.data.branch_code, "PARITY-01");
  assert.equal(setRes.data.tax_rate_bps, 1200);

  // 4. Create product with pack conversion (1 crate = 20 kg) & initial cost
  const prodRes = await apiReq(baseUrl, "POST", "/api/v1/products", {
    token,
    body: {
      sku: "PAR-TOM",
      name: "Parity Tomatoes",
      category: "Vegetables",
      unit: "kg",
      price_cents: 9500,
      cost_cents: 6000,
      weighted: true,
      stock_milli: 20000,
      low_stock_milli: 5000,
      reorder_qty_milli: 20000,
      pack_unit: "crate",
      pack_size_milli: 20000,
      active: true,
    },
  });
  assert.equal(prodRes.status, 201);
  const prod = prodRes.data;

  // 5. Supplier + Purchase Order with pack_count=2 (40 kg @ 6600 cents) + Receive
  const supRes = await apiReq(baseUrl, "POST", "/api/v1/suppliers", {
    token,
    body: { code: "SUP-PAR", name: "Parity Farm Coop", contact_name: "Ana", phone: "09171234567" },
  });
  assert.equal(supRes.status, 201);

  const poRes = await apiReq(baseUrl, "POST", "/api/v1/purchase-orders", {
    token,
    body: {
      supplier_id: supRes.data.id,
      po_number: "PO-PAR-001",
      items: [{ product_id: prod.id, pack_count: 2, unit_cost_cents: 6600, lot_code: "LOT-PAR-1", expiry_date: "2027-01-15" }],
    },
  });
  assert.equal(poRes.status, 201);
  assert.equal(poRes.data.items[0].ordered_qty_milli, 40000);
  assert.equal(poRes.data.total_cost_cents, 264000);

  const rcvRes = await apiReq(baseUrl, "POST", `/api/v1/purchase-orders/${poRes.data.id}/receive`, {
    token,
    body: {
      notes: "Parity truck",
      items: [{ po_item_id: poRes.data.items[0].id, received_qty_milli: 40000, unit_cost_cents: 6600, lot_code: "LOT-PAR-1", expiry_date: "2027-01-15" }],
    },
  });
  assert.equal(rcvRes.status, 200);
  assert.equal(rcvRes.data.status, "RECEIVED");
  // Moving avg cost: (20*6000 + 40*6600) / 60 = 384000 / 60 = 6400 cents

  // 6. Order creation with fractional weight 1.335 kg + 10% discount + 12% VAT + idempotency
  const orderPayload = {
    client_request_id: "parity-idem-order-1",
    lane: "Lane 1",
    vehicle_tag: "White Pickup",
    discount_type: "PERCENT",
    discount_value: 1000, // 10.00%
    items: [{ product_id: prod.id, qty_milli: 1335 }],
  };
  const ord1 = await apiReq(baseUrl, "POST", "/api/v1/orders", { token, body: orderPayload });
  assert.equal(ord1.status, 201);

  // Replay exact client_request_id -> must return 200 OK with same order ID (zero duplicates)
  const ordReplay = await apiReq(baseUrl, "POST", "/api/v1/orders", { token, body: orderPayload });
  assert.equal(ordReplay.status, 200);
  assert.equal(ordReplay.data.id, ord1.data.id);
  assert.equal(ordReplay.data.total_cents, ord1.data.total_cents);

  // 7. Public zero-PII Customer Display Queue check
  const disp = await apiReq(baseUrl, "GET", "/api/v1/display/queue?lane=Lane%201");
  assert.equal(disp.status, 200);
  assert.equal(disp.data.orders.length, 1);
  assert.equal("total_cents" in disp.data.orders[0], false, "customer display must never leak financials");
  assert.equal("customer_phone" in disp.data.orders[0], false, "customer display must never leak phone");

  // 8. Optimistic concurrency conflict check (stale expected_version -> 409)
  const packRes = await apiReq(baseUrl, "POST", `/api/v1/orders/${ord1.data.id}/status`, {
    token,
    body: { status: "PACKING", expected_version: ord1.data.version },
  });
  assert.equal(packRes.status, 200);
  assert.equal(packRes.data.version, ord1.data.version + 1);

  const staleRes = await apiReq(baseUrl, "POST", `/api/v1/orders/${ord1.data.id}/status`, {
    token,
    body: { status: "READY", expected_version: ord1.data.version },
  });
  assert.equal(staleRes.status, 409);

  // Complete order via READY -> pay with complete_after_pay
  const readyRes = await apiReq(baseUrl, "POST", `/api/v1/orders/${ord1.data.id}/status`, {
    token,
    body: { status: "READY", expected_version: packRes.data.version },
  });
  assert.equal(readyRes.status, 200);

  const payRes = await apiReq(baseUrl, "POST", `/api/v1/orders/${ord1.data.id}/pay`, {
    token,
    body: {
      expected_version: readyRes.data.version,
      payment_method: "CASH",
      amount_tendered_cents: 20000,
      complete_after_pay: true,
    },
  });
  assert.equal(payRes.status, 200);
  assert.equal(payRes.data.status, "COMPLETED");

  // 9. Spoilage mandatory reason validation + exact cost impact
  const badWaste = await apiReq(baseUrl, "POST", "/api/v1/inventory/adjustments", {
    token,
    body: { product_id: prod.id, adjustment_type: "SPOILAGE", delta_milli: 1500, reason: "" },
  });
  assert.equal(badWaste.status, 400);

  const wasteRes = await apiReq(baseUrl, "POST", "/api/v1/inventory/adjustments", {
    token,
    body: { product_id: prod.id, adjustment_type: "SPOILAGE", delta_milli: 1500, reason: "Bruised harvest" },
  });
  assert.equal(wasteRes.status, 201);

  // 10. Business Report, Valuation & Backups contract
  const bizDate = payRes.data.business_date;
  const bizRes = await apiReq(baseUrl, "GET", `/api/v1/reports/business?from=${bizDate}&to=${bizDate}`, { token });
  assert.equal(bizRes.status, 200);

  const valRes = await apiReq(baseUrl, "GET", "/api/v1/inventory/valuation", { token });
  assert.equal(valRes.status, 200);

  const bkpRes = await apiReq(baseUrl, "GET", "/api/v1/admin/backups", { token });
  assert.equal(bkpRes.status, 200);
  assert.equal(bkpRes.data.sync_ownership, expectedOwnership);

  const hwRes = await apiReq(baseUrl, "GET", "/api/v1/hardware/status", { token });
  assert.equal(hwRes.status, 200);
  const expectedHwMode = expectedOwnership === "local-sqlite-primary" ? "local-direct" : "browser-only";
  assert.equal(hwRes.data.hardware_mode, expectedHwMode, `${expectedOwnership} hardware_mode mismatch`);
  assert.equal(typeof hwRes.data.config?.printer_mode, "string");
  assert.equal(typeof hwRes.data.config?.scale_mode, "string");
  assert.ok(Array.isArray(bkpRes.data.backups));

  return {
    orderTotals: {
      subtotal_cents: ord1.data.subtotal_cents,
      discount_cents: ord1.data.discount_cents,
      tax_cents: ord1.data.tax_cents,
      total_cents: ord1.data.total_cents,
      unit_cost_cents: ord1.data.items[0].unit_cost_cents,
      change_cents: payRes.data.change_cents,
    },
    wastage: {
      delta_milli: wasteRes.data.delta_milli,
      unit_cost_cents: wasteRes.data.unit_cost_cents,
      cost_impact_cents: wasteRes.data.cost_impact_cents,
    },
    businessReport: {
      branch_code: bizRes.data.branch_code,
      completed_orders: bizRes.data.completed_orders,
      net_sales_cents: bizRes.data.net_sales_cents,
      cogs_cents: bizRes.data.cogs_cents,
      gross_profit_cents: bizRes.data.gross_profit_cents,
      margin_bps: bizRes.data.margin_bps,
      wastage_cost_cents: bizRes.data.wastage_cost_cents,
    },
  };
}

try {
  console.log("[1/4] Building Go binary & applying local D1 migrations...");
  execFileSync("go", ["build", "-o", goBin, "./cmd/agry"], { stdio: "inherit" });
  execFileSync("npx", ["wrangler", "d1", "migrations", "apply", "agry-db", "--local", "--persist-to", d1Dir], {
    stdio: "pipe",
  });

  console.log(`[2/4] Starting live Go/SQLite (:${GO_PORT}) and Cloudflare Worker/D1 (:${WORKER_PORT}) servers...`);
  const goProc = spawn(goBin, ["--no-browser", "--listen", `127.0.0.1:${GO_PORT}`, "--db", goDB], {
    stdio: "ignore",
    detached: true,
  });
  procs.push(goProc);

  const workerProc = spawn("npx", ["wrangler", "dev", "--local", "--port", String(WORKER_PORT), "--persist-to", d1Dir], {
    stdio: "ignore",
    detached: true,
  });
  procs.push(workerProc);

  await Promise.all([
    waitForHealth(GO_BASE, "Go/SQLite"),
    waitForHealth(WORKER_BASE, "Cloudflare Worker/D1"),
  ]);

  console.log("[3/4] Running shared API contract suite against Go/SQLite...");
  const goSummary = await runContractAgainstRuntime(GO_BASE, "local-sqlite-primary");

  console.log("[4/4] Running identical API contract suite against Cloudflare Worker/D1...");
  const workerSummary = await runContractAgainstRuntime(WORKER_BASE, "cloudflare-d1-standalone");

  // Cross-runtime byte-for-byte financial & operational parity assertion!
  assert.deepEqual(goSummary, workerSummary, "Go/SQLite and Cloudflare Worker/D1 financial outputs diverged!");
  console.log("DUAL-RUNTIME CONTRACT PARITY PASS:", JSON.stringify(goSummary));
} finally {
  cleanup();
}

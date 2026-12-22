// Worker — Phase 4 Agricultural Inventory Management & Business Reporting (D1 Adapter)
// Mirrors internal/store/procurement.go & internal/interop/csv.go 1:1 with exact
// integer centavo/milli-unit arithmetic and Philippine Standard Time (UTC+8) reporting.

import {
  computeLineTotalCents,
  containsControlChars,
  MAX_BATCH_STOCK_ITEMS,
  MAX_PRICE_CENTS,
  MAX_QTY_MILLI,
  MAX_STOCK_MILLI,
  normalizeActor,
  normalizeSKU,
  sanitizePlainText,
} from "./domain";
import { csvEscape, formatMoneyPlain } from "./interop";
import { getSettings, listProducts } from "./products";
import {
  businessDateUTC,
  BusinessReport,
  HttpError,
  InventoryAdjustment,
  InventoryLot,
  InventoryValuationReport,
  nowUTC,
  ProductProfitRow,
  ProductValuationRow,
  PurchaseOrder,
  PurchaseOrderItem,
  Supplier,
  SupplierPurchaseSummary,
} from "./types";

const ADJ_TYPES = new Set(["SPOILAGE", "WASTAGE", "DAMAGE", "SHRINKAGE", "STOCKTAKE", "CORRECTION"]);
const LOSS_TYPES = new Set(["SPOILAGE", "WASTAGE", "DAMAGE", "SHRINKAGE"]);

function validateOptionalDate(raw: unknown): string {
  const d = String(raw || "").trim();
  if (!d) return "";
  if (!/^\d{4}-\d{2}-\d{2}$/.test(d)) {
    throw new HttpError(400, `date "${d}" must use YYYY-MM-DD`);
  }
  return d;
}

function addDaysYYYYMMDD(baseDate: string, days: number): string {
  const ms = Date.parse(`${baseDate}T00:00:00Z`) + days * 24 * 60 * 60 * 1000;
  return new Date(ms).toISOString().slice(0, 10);
}

// Convert inclusive Philippine (UTC+8) dates into half-open UTC ISO timestamps [start, end)
function phtDateRangeToUTCBounds(fromDate: string, toDate: string): [string, string] {
  const startMs = Date.parse(`${fromDate}T00:00:00+08:00`);
  const endMs = Date.parse(`${toDate}T00:00:00+08:00`) + 24 * 60 * 60 * 1000;
  if (Number.isNaN(startMs) || Number.isNaN(endMs)) {
    return [`${fromDate}T00:00:00Z`, `${toDate}T23:59:59Z`];
  }
  return [
    new Date(startMs).toISOString().replace(/\.\d{3}Z$/, "Z"),
    new Date(endMs).toISOString().replace(/\.\d{3}Z$/, "Z"),
  ];
}

function formatMilliPlain(milli: number): string {
  const sign = milli < 0 ? "-" : "";
  const abs = Math.abs(Math.trunc(milli));
  return `${sign}${Math.floor(abs / 1000)}.${String(abs % 1000).padStart(3, "0")}`;
}

function formatMilliTrim(milli: number): string {
  return formatMilliPlain(milli).replace(/0+$/, "").replace(/\.$/, "");
}

// ============================================================================
// Suppliers
// ============================================================================

export async function listSuppliers(db: D1Database, includeInactive: boolean): Promise<Supplier[]> {
  const sql = includeInactive
    ? "SELECT id, code, name, contact_name, phone, address, notes, active, created_at, updated_at FROM suppliers ORDER BY name ASC;"
    : "SELECT id, code, name, contact_name, phone, address, notes, active, created_at, updated_at FROM suppliers WHERE active = 1 ORDER BY name ASC;";
  const res = await db.prepare(sql).all<Record<string, unknown>>();
  return (res.results || []).map((r) => ({
    id: Number(r.id),
    code: String(r.code),
    name: String(r.name),
    contact_name: String(r.contact_name || ""),
    phone: String(r.phone || ""),
    address: String(r.address || ""),
    notes: String(r.notes || ""),
    active: Number(r.active) !== 0,
    created_at: String(r.created_at),
    updated_at: String(r.updated_at),
  }));
}

export async function createSupplier(db: D1Database, input: Partial<Supplier>): Promise<Supplier> {
  const name = sanitizePlainText(input.name, 100);
  if (!name) throw new HttpError(400, "supplier name is required");
  let code = normalizeSKU(String(input.code || ""));
  const now = nowUTC();
  if (!code) {
    code = `SUP-${now.replace(/[-:TZ]/g, "").slice(2, 14)}`;
  }
  if (code.length > 32 || containsControlChars(code)) {
    throw new HttpError(400, "supplier code must be 1..32 printable characters");
  }
  const contactName = sanitizePlainText(input.contact_name, 80);
  const phone = sanitizePlainText(input.phone, 32);
  const address = sanitizePlainText(input.address, 200);
  const notes = sanitizePlainText(input.notes, 400);

  try {
    const res = await db
      .prepare(
        `INSERT INTO suppliers (code, name, contact_name, phone, address, notes, active, created_at, updated_at)
         VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?);`
      )
      .bind(code, name, contactName, phone, address, notes, now, now)
      .run();
    return {
      id: Number(res.meta.last_row_id),
      code,
      name,
      contact_name: contactName,
      phone,
      address,
      notes,
      active: true,
      created_at: now,
      updated_at: now,
    };
  } catch (err) {
    if (String(err).includes("UNIQUE")) {
      throw new HttpError(409, `supplier code ${code} already exists`);
    }
    throw err;
  }
}

export async function updateSupplier(db: D1Database, id: number, input: Partial<Supplier>): Promise<Supplier> {
  const code = normalizeSKU(String(input.code || ""));
  const name = sanitizePlainText(input.name, 100);
  if (!code || !name) throw new HttpError(400, "supplier code and name are required");
  const contactName = sanitizePlainText(input.contact_name, 80);
  const phone = sanitizePlainText(input.phone, 32);
  const address = sanitizePlainText(input.address, 200);
  const notes = sanitizePlainText(input.notes, 400);
  const active = input.active !== undefined ? Boolean(input.active) : true;
  const now = nowUTC();

  try {
    const res = await db
      .prepare(
        `UPDATE suppliers SET code = ?, name = ?, contact_name = ?, phone = ?, address = ?, notes = ?, active = ?, updated_at = ? WHERE id = ?;`
      )
      .bind(code, name, contactName, phone, address, notes, active ? 1 : 0, now, id)
      .run();
    if (!res.meta.changes) throw new HttpError(404, "supplier not found");
  } catch (err) {
    if (err instanceof HttpError) throw err;
    if (String(err).includes("UNIQUE")) throw new HttpError(409, `supplier code ${code} already exists`);
    throw err;
  }

  const row = await db
    .prepare("SELECT id, code, name, contact_name, phone, address, notes, active, created_at, updated_at FROM suppliers WHERE id = ?;")
    .bind(id)
    .first<Record<string, unknown>>();
  if (!row) throw new HttpError(404, "supplier not found");
  return {
    id: Number(row.id),
    code: String(row.code),
    name: String(row.name),
    contact_name: String(row.contact_name || ""),
    phone: String(row.phone || ""),
    address: String(row.address || ""),
    notes: String(row.notes || ""),
    active: Number(row.active) !== 0,
    created_at: String(row.created_at),
    updated_at: String(row.updated_at),
  };
}

// ============================================================================
// Purchase Orders & Supplier Receiving
// ============================================================================

export async function getPurchaseOrder(db: D1Database, id: number): Promise<PurchaseOrder> {
  const [poRes, itemRes] = await db.batch([
    db
      .prepare(
        `SELECT id, po_number, supplier_id, supplier_name, status, expected_date,
                total_cost_cents, received_cost_cents, notes, created_by, created_at, updated_at, received_at
         FROM purchase_orders WHERE id = ?;`
      )
      .bind(id),
    db
      .prepare(
        `SELECT id, po_id, product_id, sku, product_name, unit, ordered_qty_milli,
                received_qty_milli, unit_cost_cents, line_cost_cents, lot_code, expiry_date
         FROM purchase_order_items WHERE po_id = ? ORDER BY id ASC;`
      )
      .bind(id),
  ]);
  const po = (poRes.results?.[0] as PurchaseOrder | undefined) || null;
  if (!po) throw new HttpError(404, "purchase order not found");
  return {
    ...po,
    id: Number(po.id),
    supplier_id: Number(po.supplier_id),
    total_cost_cents: Number(po.total_cost_cents),
    received_cost_cents: Number(po.received_cost_cents),
    items: ((itemRes.results || []) as PurchaseOrderItem[]).map((it) => ({
      ...it,
      id: Number(it.id),
      po_id: Number(it.po_id),
      product_id: Number(it.product_id),
      ordered_qty_milli: Number(it.ordered_qty_milli),
      received_qty_milli: Number(it.received_qty_milli),
      unit_cost_cents: Number(it.unit_cost_cents),
      line_cost_cents: Number(it.line_cost_cents),
    })),
  };
}

export async function listPurchaseOrders(
  db: D1Database,
  status: string,
  supplierId: number,
  limit: number
): Promise<PurchaseOrder[]> {
  const where: string[] = [];
  const args: unknown[] = [];
  if (status.trim()) {
    where.push("status = ?");
    args.push(status.trim().toUpperCase());
  }
  if (supplierId > 0) {
    where.push("supplier_id = ?");
    args.push(supplierId);
  }
  const safeLimit = limit > 0 && limit <= 200 ? limit : 50;
  let sql = `SELECT id, po_number, supplier_id, supplier_name, status, expected_date,
                    total_cost_cents, received_cost_cents, notes, created_by, created_at, updated_at, received_at
             FROM purchase_orders`;
  if (where.length) sql += " WHERE " + where.join(" AND ");
  sql += ` ORDER BY id DESC LIMIT ${safeLimit};`;

  const res = await db.prepare(sql).bind(...args).all<PurchaseOrder>();
  const pos = (res.results || []).map((po) => ({
    ...po,
    id: Number(po.id),
    supplier_id: Number(po.supplier_id),
    total_cost_cents: Number(po.total_cost_cents),
    received_cost_cents: Number(po.received_cost_cents),
    items: [] as PurchaseOrderItem[],
  }));
  if (!pos.length) return pos;

  const ph = pos.map(() => "?").join(",");
  const iRes = await db
    .prepare(
      `SELECT id, po_id, product_id, sku, product_name, unit, ordered_qty_milli,
              received_qty_milli, unit_cost_cents, line_cost_cents, lot_code, expiry_date
       FROM purchase_order_items WHERE po_id IN (${ph}) ORDER BY id ASC;`
    )
    .bind(...pos.map((p) => p.id))
    .all<PurchaseOrderItem>();

  const byPO = new Map<number, PurchaseOrderItem[]>();
  for (const it of iRes.results || []) {
    const mapped: PurchaseOrderItem = {
      ...it,
      id: Number(it.id),
      po_id: Number(it.po_id),
      product_id: Number(it.product_id),
      ordered_qty_milli: Number(it.ordered_qty_milli),
      received_qty_milli: Number(it.received_qty_milli),
      unit_cost_cents: Number(it.unit_cost_cents),
      line_cost_cents: Number(it.line_cost_cents),
    };
    const arr = byPO.get(mapped.po_id) || [];
    arr.push(mapped);
    byPO.set(mapped.po_id, arr);
  }
  for (const po of pos) {
    po.items = byPO.get(po.id) || [];
  }
  return pos;
}

export async function createPurchaseOrder(
  db: D1Database,
  input: {
    supplier_id?: number;
    po_number?: string;
    expected_date?: string;
    notes?: string;
    created_by?: string;
    items?: {
      product_id: number;
      ordered_qty_milli?: number;
      pack_count?: number;
      unit_cost_cents?: number;
      lot_code?: string;
      expiry_date?: string;
    }[];
  }
): Promise<PurchaseOrder> {
  const supplierId = Math.trunc(Number(input.supplier_id || 0));
  if (supplierId <= 0) throw new HttpError(400, "supplier_id is required");
  const rawItems = Array.isArray(input.items) ? input.items : [];
  if (!rawItems.length || rawItems.length > MAX_BATCH_STOCK_ITEMS) {
    throw new HttpError(400, `purchase order requires 1..${MAX_BATCH_STOCK_ITEMS} items`);
  }
  const expectedDate = validateOptionalDate(input.expected_date);
  const now = nowUTC();
  const poNumber =
    normalizeSKU(String(input.po_number || "")) ||
    `PO-${businessDateUTC().replace(/-/g, "")}-${now.replace(/[-:TZ]/g, "").slice(8, 14)}`;
  const notes = sanitizePlainText(input.notes, 400);
  const createdBy = normalizeActor(input.created_by || "", "manager");

  const sup = await db.prepare("SELECT id, name FROM suppliers WHERE id = ?;").bind(supplierId).first<{ id: number; name: string }>();
  if (!sup) throw new HttpError(404, `supplier ${supplierId} not found`);

  const pids = [...new Set(rawItems.map((it) => Math.trunc(Number(it.product_id))))];
  if (pids.some((id) => !Number.isSafeInteger(id) || id <= 0)) {
    throw new HttpError(400, "invalid product_id");
  }
  const ph = pids.map(() => "?").join(",");
  const pRes = await db
    .prepare(`SELECT id, sku, name, unit, cost_cents, pack_size_milli FROM products WHERE id IN (${ph});`)
    .bind(...pids)
    .all<{ id: number; sku: string; name: string; unit: string; cost_cents: number; pack_size_milli: number }>();
  const pMap = new Map((pRes.results || []).map((p) => [Number(p.id), p]));

  let totalCost = 0;
  const items = rawItems.map((spec) => {
    const pid = Math.trunc(Number(spec.product_id));
    const prod = pMap.get(pid);
    if (!prod) throw new HttpError(404, `product ${pid} not found`);
    let qtyMilli = Math.trunc(Number(spec.ordered_qty_milli || 0));
    const packCount = Math.trunc(Number(spec.pack_count || 0));
    if (qtyMilli <= 0 && packCount > 0 && Number(prod.pack_size_milli) > 0) {
      qtyMilli = packCount * Number(prod.pack_size_milli);
    }
    if (!Number.isSafeInteger(qtyMilli) || qtyMilli <= 0 || qtyMilli > MAX_QTY_MILLI) {
      throw new HttpError(400, "ordered_qty_milli must be > 0 (or provide pack_count when pack_size_milli is set)");
    }
    let unitCost = Math.trunc(Number(spec.unit_cost_cents ?? 0));
    if (!Number.isSafeInteger(unitCost) || unitCost < 0 || unitCost > MAX_PRICE_CENTS) {
      throw new HttpError(400, "unit_cost_cents out of bounds");
    }
    if (unitCost === 0) unitCost = Number(prod.cost_cents || 0);
    const lineCost = computeLineTotalCents(unitCost, qtyMilli);
    const expiryDate = validateOptionalDate(spec.expiry_date);
    totalCost += lineCost;
    return {
      product_id: pid,
      sku: prod.sku,
      product_name: prod.name,
      unit: prod.unit,
      ordered_qty_milli: qtyMilli,
      unit_cost_cents: unitCost,
      line_cost_cents: lineCost,
      lot_code: sanitizePlainText(spec.lot_code, 48),
      expiry_date: expiryDate,
    };
  });

  let poId: number;
  try {
    const res = await db
      .prepare(
        `INSERT INTO purchase_orders (
           po_number, supplier_id, supplier_name, status, expected_date,
           total_cost_cents, received_cost_cents, notes, created_by, created_at, updated_at
         ) VALUES (?, ?, ?, 'ORDERED', ?, ?, 0, ?, ?, ?, ?);`
      )
      .bind(poNumber, supplierId, sup.name, expectedDate, totalCost, notes, createdBy, now, now)
      .run();
    poId = Number(res.meta.last_row_id);
  } catch (err) {
    if (String(err).includes("UNIQUE")) throw new HttpError(409, `po_number ${poNumber} already exists`);
    throw err;
  }

  await db.batch(
    items.map((it) =>
      db
        .prepare(
          `INSERT INTO purchase_order_items (
             po_id, product_id, sku, product_name, unit, ordered_qty_milli,
             received_qty_milli, unit_cost_cents, line_cost_cents, lot_code, expiry_date
           ) VALUES (?, ?, ?, ?, ?, ?, 0, ?, ?, ?, ?);`
        )
        .bind(
          poId,
          it.product_id,
          it.sku,
          it.product_name,
          it.unit,
          it.ordered_qty_milli,
          it.unit_cost_cents,
          it.line_cost_cents,
          it.lot_code,
          it.expiry_date
        )
    )
  );
  return getPurchaseOrder(db, poId);
}

export async function receivePurchaseOrder(
  db: D1Database,
  poId: number,
  input: {
    notes?: string;
    actor?: string;
    items?: {
      po_item_id: number;
      received_qty_milli: number;
      unit_cost_cents?: number;
      lot_code?: string;
      expiry_date?: string;
    }[];
  }
): Promise<PurchaseOrder> {
  const rawItems = Array.isArray(input.items) ? input.items : [];
  if (!rawItems.length) throw new HttpError(400, "at least one received PO line item is required");
  const po = await getPurchaseOrder(db, poId);
  if (po.status === "RECEIVED" || po.status === "CANCELLED") {
    throw new HttpError(400, `cannot receive a ${po.status} purchase order`);
  }
  const actor = normalizeActor(input.actor || "", "manager");
  const notes = sanitizePlainText(input.notes, 400);
  const now = nowUTC();
  const bizDate = businessDateUTC();

  const itemById = new Map(po.items.map((it) => [it.id, it]));
  const prodIds = [...new Set(po.items.map((it) => it.product_id))];
  const ph = prodIds.map(() => "?").join(",");
  const pRes = await db
    .prepare(`SELECT id, stock_milli, cost_cents FROM products WHERE id IN (${ph});`)
    .bind(...prodIds)
    .all<{ id: number; stock_milli: number; cost_cents: number }>();
  const pState = new Map(
    (pRes.results || []).map((p) => [Number(p.id), { stock_milli: Number(p.stock_milli), cost_cents: Number(p.cost_cents || 0) }])
  );

  const bRes = await db
    .prepare(
      `INSERT INTO stock_batches (client_request_id, batch_ref, supplier, notes, actor, item_count, created_at)
       VALUES (NULL, ?, ?, ?, ?, ?, ?);`
    )
    .bind(`PO-${po.po_number}`, po.supplier_name, notes, actor, rawItems.length, now)
    .run();
  const batchId = Number(bRes.meta.last_row_id);

  const stmts: D1PreparedStatement[] = [];
  let deltaReceivedCost = 0;
  const newRecByItem = new Map<number, number>(po.items.map((it) => [it.id, it.received_qty_milli]));

  for (const spec of rawItems) {
    const qty = Math.trunc(Number(spec.received_qty_milli || 0));
    if (!Number.isSafeInteger(qty) || qty <= 0 || qty > MAX_QTY_MILLI) {
      throw new HttpError(400, "received_qty_milli must be > 0");
    }
    const poIt = itemById.get(Math.trunc(Number(spec.po_item_id || 0)));
    if (!poIt) throw new HttpError(404, `po_item_id ${spec.po_item_id} not found on PO ${poId}`);

    let unitCost = Math.trunc(Number(spec.unit_cost_cents ?? 0));
    if (!Number.isSafeInteger(unitCost) || unitCost < 0 || unitCost > MAX_PRICE_CENTS) {
      throw new HttpError(400, "unit_cost_cents out of bounds");
    }
    if (unitCost === 0) unitCost = poIt.unit_cost_cents;

    const lotCode =
      sanitizePlainText(spec.lot_code, 48) ||
      poIt.lot_code ||
      `LOT-${bizDate.replace(/-/g, "").slice(2)}-${poIt.sku}`;
    const expDate = validateOptionalDate(spec.expiry_date) || poIt.expiry_date;

    const st = pState.get(poIt.product_id);
    if (!st) throw new HttpError(404, `product ${poIt.product_id} not found`);
    const beforeMilli = st.stock_milli;
    const afterMilli = beforeMilli + qty;
    if (afterMilli > MAX_STOCK_MILLI) throw new HttpError(400, "resulting stock exceeds maximum limit");

    let nextCost = unitCost;
    if (beforeMilli > 0 && st.cost_cents > 0 && unitCost > 0 && afterMilli > 0) {
      const curVal = BigInt(computeLineTotalCents(st.cost_cents, beforeMilli));
      const rcvVal = BigInt(computeLineTotalCents(unitCost, qty));
      const denom = BigInt(afterMilli);
      nextCost = Number(((curVal + rcvVal) * 1000n + denom / 2n) / denom);
    } else if (unitCost === 0) {
      nextCost = st.cost_cents;
    }
    st.stock_milli = afterMilli;
    st.cost_cents = nextCost;
    newRecByItem.set(poIt.id, (newRecByItem.get(poIt.id) || 0) + qty);

    stmts.push(
      db.prepare("UPDATE products SET stock_milli = ?, cost_cents = ?, updated_at = ? WHERE id = ?;").bind(afterMilli, nextCost, now, poIt.product_id),
      db
        .prepare("UPDATE purchase_order_items SET received_qty_milli = received_qty_milli + ?, unit_cost_cents = ?, lot_code = ?, expiry_date = ? WHERE id = ?;")
        .bind(qty, unitCost, lotCode, expDate, poIt.id),
      db
        .prepare(
          `INSERT INTO inventory_lots (
             product_id, sku, product_name, unit, supplier_id, supplier_name, po_id,
             lot_code, received_qty_milli, remaining_qty_milli, unit_cost_cents,
             received_at, expiry_date, status, notes
           ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'ACTIVE', ?);`
        )
        .bind(poIt.product_id, poIt.sku, poIt.product_name, poIt.unit, po.supplier_id, po.supplier_name, po.id, lotCode, qty, qty, unitCost, now, expDate, notes),
      db
        .prepare(
          `INSERT INTO stock_movements (
             batch_id, product_id, sku, product_name, unit, mode,
             delta_milli, before_milli, after_milli, created_at
           ) VALUES (?, ?, ?, ?, ?, 'ADD', ?, ?, ?, ?);`
        )
        .bind(batchId, poIt.product_id, poIt.sku, poIt.product_name, poIt.unit, qty, beforeMilli, afterMilli, now)
    );
    deltaReceivedCost += computeLineTotalCents(unitCost, qty);
  }

  const allReceived = po.items.every((it) => (newRecByItem.get(it.id) || 0) >= it.ordered_qty_milli);
  const nextStatus = allReceived ? "RECEIVED" : "PARTIAL";
  const receivedAt = allReceived ? now : po.received_at;
  stmts.push(
    db
      .prepare("UPDATE purchase_orders SET status = ?, received_cost_cents = received_cost_cents + ?, received_at = ?, updated_at = ? WHERE id = ?;")
      .bind(nextStatus, deltaReceivedCost, receivedAt, now, poId)
  );
  await db.batch(stmts);
  return getPurchaseOrder(db, poId);
}

export async function cancelPurchaseOrder(db: D1Database, poId: number): Promise<PurchaseOrder> {
  const po = await getPurchaseOrder(db, poId);
  if (po.status === "RECEIVED" || po.status === "PARTIAL") {
    throw new HttpError(400, "cannot cancel a PO with received deliveries");
  }
  await db.prepare("UPDATE purchase_orders SET status = 'CANCELLED', updated_at = ? WHERE id = ?;").bind(nowUTC(), poId).run();
  return getPurchaseOrder(db, poId);
}

// ============================================================================
// Lots, Wastage/Adjustments & Physical Stocktake
// ============================================================================

export async function listInventoryLots(
  db: D1Database,
  productId: number,
  status: string,
  expiringDays: number
): Promise<InventoryLot[]> {
  const where: string[] = [];
  const args: unknown[] = [];
  if (productId > 0) {
    where.push("product_id = ?");
    args.push(productId);
  }
  if (status.trim()) {
    where.push("status = ?");
    args.push(status.trim().toUpperCase());
  }
  if (expiringDays > 0) {
    const cutoff = addDaysYYYYMMDD(businessDateUTC(), expiringDays);
    where.push("expiry_date <> '' AND expiry_date <= ? AND status = 'ACTIVE'");
    args.push(cutoff);
  }
  let sql = `SELECT id, product_id, sku, product_name, unit, supplier_id, supplier_name, po_id,
                    lot_code, received_qty_milli, remaining_qty_milli, unit_cost_cents,
                    received_at, expiry_date, status, notes
             FROM inventory_lots`;
  if (where.length) sql += " WHERE " + where.join(" AND ");
  sql += " ORDER BY CASE WHEN expiry_date = '' THEN '9999-12-31' ELSE expiry_date END ASC, id DESC LIMIT 200;";
  const res = await db.prepare(sql).bind(...args).all<InventoryLot>();
  return (res.results || []).map((l) => ({
    ...l,
    id: Number(l.id),
    product_id: Number(l.product_id),
    supplier_id: Number(l.supplier_id),
    po_id: Number(l.po_id),
    received_qty_milli: Number(l.received_qty_milli),
    remaining_qty_milli: Number(l.remaining_qty_milli),
    unit_cost_cents: Number(l.unit_cost_cents),
  }));
}

export async function recordInventoryAdjustment(
  db: D1Database,
  input: {
    product_id?: number;
    lot_id?: number;
    adjustment_type?: string;
    delta_milli?: number;
    reason?: string;
    actor?: string;
  }
): Promise<InventoryAdjustment> {
  const productId = Math.trunc(Number(input.product_id || 0));
  if (productId <= 0) throw new HttpError(400, "product_id is required");
  const adjType = String(input.adjustment_type || "").trim().toUpperCase();
  if (!ADJ_TYPES.has(adjType)) {
    throw new HttpError(400, `unsupported adjustment_type "${input.adjustment_type || ""}"`);
  }
  let delta = Math.trunc(Number(input.delta_milli || 0));
  if (!Number.isSafeInteger(delta) || delta === 0 || delta < -MAX_QTY_MILLI || delta > MAX_QTY_MILLI) {
    throw new HttpError(400, "delta_milli must be non-zero and within bounds");
  }
  if (LOSS_TYPES.has(adjType) && delta > 0) delta = -delta;
  const reason = sanitizePlainText(input.reason, 240);
  if (!reason) throw new HttpError(400, "mandatory adjustment reason is required");
  const actor = normalizeActor(input.actor || "", "manager");

  const prod = await db
    .prepare("SELECT id, sku, name, unit, stock_milli, cost_cents FROM products WHERE id = ?;")
    .bind(productId)
    .first<{ id: number; sku: string; name: string; unit: string; stock_milli: number; cost_cents: number }>();
  if (!prod) throw new HttpError(404, "product not found");

  const beforeMilli = Number(prod.stock_milli);
  const afterMilli = beforeMilli + delta;
  if (afterMilli < -MAX_STOCK_MILLI || afterMilli > MAX_STOCK_MILLI) {
    throw new HttpError(400, "adjusted stock out of bounds");
  }

  let unitCost = Number(prod.cost_cents || 0);
  const lotId = Math.trunc(Number(input.lot_id || 0));
  let lotCode = "";
  const stmts: D1PreparedStatement[] = [];
  const now = nowUTC();
  const bizDate = businessDateUTC();

  if (lotId > 0) {
    const lot = await db
      .prepare("SELECT product_id, lot_code, remaining_qty_milli, unit_cost_cents FROM inventory_lots WHERE id = ?;")
      .bind(lotId)
      .first<{ product_id: number; lot_code: string; remaining_qty_milli: number; unit_cost_cents: number }>();
    if (!lot) throw new HttpError(404, `lot ${lotId} not found`);
    if (Number(lot.product_id) !== productId) {
      throw new HttpError(400, `lot ${lotId} does not belong to product ${prod.sku}`);
    }
    lotCode = lot.lot_code;
    if (Number(lot.unit_cost_cents) > 0) unitCost = Number(lot.unit_cost_cents);
    const nextLotRem = Math.max(0, Number(lot.remaining_qty_milli) + delta);
    let nextLotStatus = "ACTIVE";
    if (nextLotRem === 0) {
      nextLotStatus = adjType === "SPOILAGE" || adjType === "WASTAGE" || adjType === "DAMAGE" ? "DISPOSED" : "DEPLETED";
    }
    stmts.push(
      db.prepare("UPDATE inventory_lots SET remaining_qty_milli = ?, status = ? WHERE id = ?;").bind(nextLotRem, nextLotStatus, lotId)
    );
  }

  const costAbs = computeLineTotalCents(unitCost, Math.abs(delta));
  const costImpact = delta < 0 ? -costAbs : costAbs;

  stmts.push(db.prepare("UPDATE products SET stock_milli = ?, updated_at = ? WHERE id = ?;").bind(afterMilli, now, productId));
  await db.batch(stmts);

  const ins = await db
    .prepare(
      `INSERT INTO inventory_adjustments (
         business_date, product_id, sku, product_name, unit, lot_id, lot_code,
         adjustment_type, delta_milli, before_milli, after_milli,
         unit_cost_cents, cost_impact_cents, reason, actor, created_at
       ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);`
    )
    .bind(bizDate, productId, prod.sku, prod.name, prod.unit, lotId, lotCode, adjType, delta, beforeMilli, afterMilli, unitCost, costImpact, reason, actor, now)
    .run();

  return {
    id: Number(ins.meta.last_row_id),
    business_date: bizDate,
    product_id: productId,
    sku: prod.sku,
    product_name: prod.name,
    unit: prod.unit,
    lot_id: lotId,
    lot_code: lotCode,
    adjustment_type: adjType,
    delta_milli: delta,
    before_milli: beforeMilli,
    after_milli: afterMilli,
    unit_cost_cents: unitCost,
    cost_impact_cents: costImpact,
    reason,
    actor,
    created_at: now,
  };
}

export async function listInventoryAdjustments(
  db: D1Database,
  fromDate: string,
  toDate: string,
  adjType: string,
  limit: number
): Promise<InventoryAdjustment[]> {
  const where: string[] = [];
  const args: unknown[] = [];
  if (fromDate.trim()) {
    where.push("business_date >= ?");
    args.push(fromDate.trim());
  }
  if (toDate.trim()) {
    where.push("business_date <= ?");
    args.push(toDate.trim());
  }
  if (adjType.trim()) {
    where.push("adjustment_type = ?");
    args.push(adjType.trim().toUpperCase());
  }
  const safeLimit = limit > 0 && limit <= 250 ? limit : 100;
  let sql = `SELECT id, business_date, product_id, sku, product_name, unit, lot_id, lot_code,
                    adjustment_type, delta_milli, before_milli, after_milli,
                    unit_cost_cents, cost_impact_cents, reason, actor, created_at
             FROM inventory_adjustments`;
  if (where.length) sql += " WHERE " + where.join(" AND ");
  sql += ` ORDER BY id DESC LIMIT ${safeLimit};`;
  const res = await db.prepare(sql).bind(...args).all<InventoryAdjustment>();
  return (res.results || []).map((a) => ({
    ...a,
    id: Number(a.id),
    product_id: Number(a.product_id),
    lot_id: Number(a.lot_id),
    delta_milli: Number(a.delta_milli),
    before_milli: Number(a.before_milli),
    after_milli: Number(a.after_milli),
    unit_cost_cents: Number(a.unit_cost_cents),
    cost_impact_cents: Number(a.cost_impact_cents),
  }));
}

export async function commitStocktake(
  db: D1Database,
  input: {
    reason?: string;
    actor?: string;
    items?: { product_id: number; counted_milli: number }[];
  }
): Promise<InventoryAdjustment[]> {
  const reason = sanitizePlainText(input.reason, 240);
  if (!reason) throw new HttpError(400, "stocktake reason/label is required");
  const rawItems = Array.isArray(input.items) ? input.items : [];
  if (!rawItems.length || rawItems.length > MAX_BATCH_STOCK_ITEMS) {
    throw new HttpError(400, `stocktake requires 1..${MAX_BATCH_STOCK_ITEMS} items`);
  }
  const actor = normalizeActor(input.actor || "", "manager");
  const pids = [...new Set(rawItems.map((it) => Math.trunc(Number(it.product_id))))];
  if (pids.some((id) => !Number.isSafeInteger(id) || id <= 0)) {
    throw new HttpError(400, "invalid stocktake product_id");
  }

  const ph = pids.map(() => "?").join(",");
  const pRes = await db
    .prepare(`SELECT id, sku, name, unit, stock_milli, cost_cents FROM products WHERE id IN (${ph});`)
    .bind(...pids)
    .all<{ id: number; sku: string; name: string; unit: string; stock_milli: number; cost_cents: number }>();
  const pMap = new Map((pRes.results || []).map((p) => [Number(p.id), p]));

  const now = nowUTC();
  const bizDate = businessDateUTC();
  const bRes = await db
    .prepare(
      `INSERT INTO stock_batches (client_request_id, batch_ref, supplier, notes, actor, item_count, created_at)
       VALUES (NULL, ?, 'PHYSICAL_STOCKTAKE', ?, ?, ?, ?);`
    )
    .bind(`STK-${bizDate.replace(/-/g, "")}-${now.replace(/[-:TZ]/g, "").slice(8, 14)}`, reason, actor, rawItems.length, now)
    .run();
  const batchId = Number(bRes.meta.last_row_id);

  const stmts: D1PreparedStatement[] = [];
  const results: InventoryAdjustment[] = [];
  for (const line of rawItems) {
    const pid = Math.trunc(Number(line.product_id));
    const counted = Math.trunc(Number(line.counted_milli));
    if (!Number.isSafeInteger(counted) || counted < 0 || counted > MAX_STOCK_MILLI) {
      throw new HttpError(400, "invalid stocktake counted_milli");
    }
    const prod = pMap.get(pid);
    if (!prod) throw new HttpError(404, `product ${pid} not found`);
    const before = Number(prod.stock_milli);
    const delta = counted - before;
    const costCents = Number(prod.cost_cents || 0);
    const costAbs = delta !== 0 ? computeLineTotalCents(costCents, Math.abs(delta)) : 0;
    const costImpact = delta < 0 ? -costAbs : costAbs;

    stmts.push(
      db.prepare("UPDATE products SET stock_milli = ?, updated_at = ? WHERE id = ?;").bind(counted, now, pid),
      db
        .prepare(
          `INSERT INTO stock_movements (batch_id, product_id, sku, product_name, unit, mode, delta_milli, before_milli, after_milli, created_at)
           VALUES (?, ?, ?, ?, ?, 'SET', ?, ?, ?, ?);`
        )
        .bind(batchId, pid, prod.sku, prod.name, prod.unit, delta, before, counted, now),
      db
        .prepare(
          `INSERT INTO inventory_adjustments (
             business_date, product_id, sku, product_name, unit, lot_id, lot_code,
             adjustment_type, delta_milli, before_milli, after_milli,
             unit_cost_cents, cost_impact_cents, reason, actor, created_at
           ) VALUES (?, ?, ?, ?, ?, 0, '', 'STOCKTAKE', ?, ?, ?, ?, ?, ?, ?, ?);`
        )
        .bind(bizDate, pid, prod.sku, prod.name, prod.unit, delta, before, counted, costCents, costImpact, reason, actor, now)
    );
    results.push({
      id: 0,
      business_date: bizDate,
      product_id: pid,
      sku: prod.sku,
      product_name: prod.name,
      unit: prod.unit,
      lot_id: 0,
      lot_code: "",
      adjustment_type: "STOCKTAKE",
      delta_milli: delta,
      before_milli: before,
      after_milli: counted,
      unit_cost_cents: costCents,
      cost_impact_cents: costImpact,
      reason,
      actor,
      created_at: now,
    });
  }
  await db.batch(stmts);
  return results;
}

// ============================================================================
// Inventory Valuation & Philippine-Time Business Reporting
// ============================================================================

export async function inventoryValuationReport(db: D1Database, expiringDays = 7): Promise<InventoryValuationReport> {
  const days = expiringDays > 0 ? expiringDays : 7;
  const today = businessDateUTC();
  const [cfg, products, expLots] = await Promise.all([
    getSettings(db),
    listProducts(db, false),
    listInventoryLots(db, 0, "ACTIVE", days),
  ]);

  let lowStockCount = 0;
  let expiredCount = 0;
  let expiringSoonCount = 0;
  let totalCostVal = 0;
  let totalRetailVal = 0;

  for (const l of expLots) {
    if (l.expiry_date && l.expiry_date < today) expiredCount++;
    else expiringSoonCount++;
  }

  const rows: ProductValuationRow[] = products.map((p) => {
    const costVal = p.stock_milli > 0 ? computeLineTotalCents(p.cost_cents, p.stock_milli) : 0;
    const retailVal = p.stock_milli > 0 ? computeLineTotalCents(p.price_cents, p.stock_milli) : 0;
    const isLow = p.low_stock_milli > 0 && p.stock_milli <= p.low_stock_milli;
    if (isLow) lowStockCount++;
    totalCostVal += costVal;
    totalRetailVal += retailVal;
    return {
      product_id: p.id,
      sku: p.sku,
      name: p.name,
      category: p.category,
      unit: p.unit,
      stock_milli: p.stock_milli,
      low_stock_milli: p.low_stock_milli,
      reorder_qty_milli: p.reorder_qty_milli,
      cost_cents: p.cost_cents,
      price_cents: p.price_cents,
      cost_value_cents: costVal,
      retail_value_cents: retailVal,
      low_stock: isLow,
    };
  });

  return {
    branch_code: cfg.branch_code,
    store_name: cfg.store_name,
    as_of_date: today,
    total_skus: products.length,
    low_stock_count: lowStockCount,
    expiring_soon_count: expiringSoonCount,
    expired_lots_count: expiredCount,
    total_cost_value_cents: totalCostVal,
    total_retail_value_cents: totalRetailVal,
    potential_margin_cents: totalRetailVal - totalCostVal,
    products: rows,
    expiring_lots: expLots,
  };
}

export async function businessReport(db: D1Database, fromRaw: string, toRaw: string): Promise<BusinessReport> {
  const today = businessDateUTC();
  const fromDate = validateOptionalDate(fromRaw) || today;
  const toDate = validateOptionalDate(toRaw) || fromDate;
  const [poStartUTC, poEndUTC] = phtDateRangeToUTCBounds(fromDate, toDate);

  const [cfg, batchRes, wastageAll] = await Promise.all([
    getSettings(db),
    db.batch([
      db
        .prepare(
          `SELECT status, payment_method, subtotal_cents, discount_cents, tax_cents, total_cents
           FROM orders WHERE business_date >= ? AND business_date <= ?;`
        )
        .bind(fromDate, toDate),
      db
        .prepare(
          `SELECT oi.sku, oi.product_name, oi.unit,
                  SUM(oi.qty_milli) AS qty_milli,
                  SUM(oi.line_total_cents) AS rev_cents,
                  SUM((oi.unit_cost_cents * oi.qty_milli + 500) / 1000) AS cogs_cents
           FROM order_items oi
           JOIN orders o ON o.id = oi.order_id
           WHERE o.business_date >= ? AND o.business_date <= ? AND o.status = 'COMPLETED'
           GROUP BY oi.sku, oi.product_name, oi.unit
           ORDER BY rev_cents DESC;`
        )
        .bind(fromDate, toDate),
      db
        .prepare(
          `SELECT COUNT(*) AS cnt, COALESCE(SUM(r.amount_cents), 0) AS amt
           FROM payment_refunds r
           JOIN orders o ON o.id = r.order_id
           WHERE r.status = 'SUCCEEDED' AND o.business_date >= ? AND o.business_date <= ?;`
        )
        .bind(fromDate, toDate),
      db
        .prepare(
          `SELECT supplier_id, supplier_name, COUNT(*) AS po_cnt,
                  COALESCE(SUM(total_cost_cents), 0) AS total_cost_cents,
                  COALESCE(SUM(received_cost_cents), 0) AS received_cost_cents,
                  COALESCE(MAX(received_at), '') AS last_received_at
           FROM purchase_orders
           WHERE status <> 'CANCELLED' AND created_at >= ? AND created_at < ?
           GROUP BY supplier_id, supplier_name
           ORDER BY received_cost_cents DESC, po_cnt DESC;`
        )
        .bind(poStartUTC, poEndUTC),
    ]),
    listInventoryAdjustments(db, fromDate, toDate, "", 100),
  ]);

  const rep: BusinessReport = {
    branch_code: cfg.branch_code,
    store_name: cfg.store_name,
    from_date: fromDate,
    to_date: toDate,
    completed_orders: 0,
    voided_orders: 0,
    cancelled_orders: 0,
    abandoned_orders: 0,
    gross_sales_cents: 0,
    discounts_cents: 0,
    tax_cents: 0,
    net_sales_cents: 0,
    cogs_cents: 0,
    gross_profit_cents: 0,
    margin_bps: 0,
    voided_sales_cents: 0,
    refunded_cents: 0,
    refund_count: 0,
    wastage_count: 0,
    wastage_cost_cents: 0,
    by_payment_method: {},
    product_profit: [],
    supplier_purchases: [],
    recent_wastage: [],
  };

  for (const r of (batchRes[0].results || []) as {
    status: string;
    payment_method: string;
    subtotal_cents: number;
    discount_cents: number;
    tax_cents: number;
    total_cents: number;
  }[]) {
    const sub = Number(r.subtotal_cents);
    const disc = Number(r.discount_cents);
    const tax = Number(r.tax_cents);
    const total = Number(r.total_cents);
    if (r.status === "COMPLETED") {
      rep.completed_orders++;
      rep.gross_sales_cents += sub;
      rep.discounts_cents += disc;
      rep.tax_cents += tax;
      rep.net_sales_cents += total;
      if (r.payment_method) {
        rep.by_payment_method[r.payment_method] = (rep.by_payment_method[r.payment_method] || 0) + total;
      }
    } else if (r.status === "VOIDED") {
      rep.voided_orders++;
      rep.voided_sales_cents += total;
    } else if (r.status === "CANCELLED") {
      rep.cancelled_orders++;
    } else if (r.status === "ABANDONED") {
      rep.abandoned_orders++;
    }
  }

  for (const p of (batchRes[1].results || []) as {
    sku: string;
    product_name: string;
    unit: string;
    qty_milli: number;
    rev_cents: number;
    cogs_cents: number;
  }[]) {
    const rev = Number(p.rev_cents);
    const cogs = Number(p.cogs_cents);
    const profit = rev - cogs;
    const marginBps = rev > 0 ? Math.trunc((profit * 10000 + Math.trunc(rev / 2)) / rev) : 0;
    rep.cogs_cents += cogs;
    rep.product_profit.push({
      sku: p.sku,
      product_name: p.product_name,
      unit: p.unit,
      qty_sold_milli: Number(p.qty_milli),
      revenue_cents: rev,
      cogs_cents: cogs,
      profit_cents: profit,
      margin_bps: marginBps,
    } as ProductProfitRow);
  }
  rep.gross_profit_cents = rep.net_sales_cents - rep.cogs_cents;
  if (rep.net_sales_cents > 0) {
    rep.margin_bps = Math.trunc((rep.gross_profit_cents * 10000 + Math.trunc(rep.net_sales_cents / 2)) / rep.net_sales_cents);
  }

  const refRow = (batchRes[2].results?.[0] as { cnt: number; amt: number } | undefined) || { cnt: 0, amt: 0 };
  rep.refund_count = Number(refRow.cnt || 0);
  rep.refunded_cents = Number(refRow.amt || 0);

  for (const a of wastageAll) {
    if (LOSS_TYPES.has(a.adjustment_type)) {
      rep.wastage_count++;
      rep.wastage_cost_cents += Math.abs(a.cost_impact_cents);
      rep.recent_wastage.push(a);
    }
  }

  rep.supplier_purchases = ((batchRes[3].results || []) as Record<string, unknown>[]).map(
    (s): SupplierPurchaseSummary => ({
      supplier_id: Number(s.supplier_id),
      supplier_name: String(s.supplier_name),
      po_count: Number(s.po_cnt),
      total_cost_cents: Number(s.total_cost_cents),
      received_cost_cents: Number(s.received_cost_cents),
      last_received_at: String(s.last_received_at || ""),
    })
  );

  return rep;
}

// ============================================================================
// Formula-Injection-Safe Excel / LibreOffice CSV Exports (Phase 4)
// ============================================================================

export function exportInventoryValuationCSV(rep: InventoryValuationReport): string {
  const lines = [
    "branch_code,as_of_date,sku,product_name,category,unit,stock_qty,low_stock_threshold,reorder_qty,unit_cost,unit_price,cost_value,retail_value,low_stock",
  ];
  for (const r of rep.products) {
    lines.push(
      [
        csvEscape(rep.branch_code),
        rep.as_of_date,
        csvEscape(r.sku),
        csvEscape(r.name),
        csvEscape(r.category),
        csvEscape(r.unit),
        formatMilliPlain(r.stock_milli),
        formatMilliPlain(r.low_stock_milli),
        formatMilliPlain(r.reorder_qty_milli),
        formatMoneyPlain(r.cost_cents),
        formatMoneyPlain(r.price_cents),
        formatMoneyPlain(r.cost_value_cents),
        formatMoneyPlain(r.retail_value_cents),
        String(r.low_stock),
      ].join(",")
    );
  }
  return lines.join("\r\n") + "\r\n";
}

export function exportWastageCSV(rows: InventoryAdjustment[]): string {
  const lines = [
    "adjustment_id,business_date,adjustment_type,sku,product_name,unit,lot_code,delta_qty,before_qty,after_qty,unit_cost,cost_impact,reason,actor,created_at",
  ];
  for (const a of rows) {
    lines.push(
      [
        String(a.id),
        a.business_date,
        csvEscape(a.adjustment_type),
        csvEscape(a.sku),
        csvEscape(a.product_name),
        csvEscape(a.unit),
        csvEscape(a.lot_code),
        formatMilliPlain(a.delta_milli),
        formatMilliPlain(a.before_milli),
        formatMilliPlain(a.after_milli),
        formatMoneyPlain(a.unit_cost_cents),
        formatMoneyPlain(a.cost_impact_cents),
        csvEscape(a.reason),
        csvEscape(a.actor),
        a.created_at,
      ].join(",")
    );
  }
  return lines.join("\r\n") + "\r\n";
}

export function exportProfitabilityCSV(rep: BusinessReport): string {
  const lines = ["branch_code,from_date,to_date,sku,product_name,unit,qty_sold,revenue,cogs,gross_profit,margin_pct"];
  for (const p of rep.product_profit) {
    lines.push(
      [
        csvEscape(rep.branch_code),
        rep.from_date,
        rep.to_date,
        csvEscape(p.sku),
        csvEscape(p.product_name),
        csvEscape(p.unit),
        formatMilliPlain(p.qty_sold_milli),
        formatMoneyPlain(p.revenue_cents),
        formatMoneyPlain(p.cogs_cents),
        formatMoneyPlain(p.profit_cents),
        formatMoneyPlain(p.margin_bps),
      ].join(",")
    );
  }
  return lines.join("\r\n") + "\r\n";
}

export function exportPurchasesCSV(pos: PurchaseOrder[]): string {
  const lines = [
    "po_id,po_number,supplier_id,supplier_name,status,expected_date,total_cost,received_cost,created_by,created_at,received_at,notes,items_summary",
  ];
  for (const po of pos) {
    const summary = po.items
      .map(
        (it) =>
          `${formatMilliTrim(it.received_qty_milli)}/${formatMilliTrim(it.ordered_qty_milli)} ${it.unit} ${it.product_name} @${formatMoneyPlain(it.unit_cost_cents)}`
      )
      .join("; ");
    lines.push(
      [
        String(po.id),
        csvEscape(po.po_number),
        String(po.supplier_id),
        csvEscape(po.supplier_name),
        csvEscape(po.status),
        po.expected_date,
        formatMoneyPlain(po.total_cost_cents),
        formatMoneyPlain(po.received_cost_cents),
        csvEscape(po.created_by),
        po.created_at,
        po.received_at,
        csvEscape(po.notes),
        csvEscape(summary),
      ].join(",")
    );
  }
  return lines.join("\r\n") + "\r\n";
}

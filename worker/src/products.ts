// Worker — D1 Settings, Product Catalog CRUD & Atomic Batch Stock Acceptance

import {
  containsControlChars,
  defaultSettings,
  MAX_BATCH_STOCK_ITEMS,
  MAX_PRICE_CENTS,
  MAX_QTY_MILLI,
  MAX_STOCK_MILLI,
  MAX_TAX_RATE_BPS,
  normalizeActor,
  normalizeReceiptTemplate,
  normalizeSKU,
  sanitizePlainText,
} from "./domain";
import {
  HttpError,
  nowUTC,
  Product,
  Settings,
  StockMovement,
  StockReceiveInput,
  StockReceiveResult,
} from "./types";

interface ProductRow {
  id: number;
  sku: string;
  name: string;
  category: string;
  unit: string;
  price_cents: number;
  cost_cents: number;
  weighted: number;
  stock_milli: number;
  hold_milli: number;
  low_stock_milli: number;
  reorder_qty_milli: number;
  pack_unit: string;
  pack_size_milli: number;
  active: number;
  updated_at: string;
}

const PRODUCT_SELECT_COLS =
  "id, sku, name, category, unit, price_cents, cost_cents, weighted, stock_milli, hold_milli, low_stock_milli, reorder_qty_milli, pack_unit, pack_size_milli, active, updated_at";

function mapProduct(r: ProductRow): Product {
  return {
    id: Number(r.id),
    sku: r.sku,
    name: r.name,
    category: r.category,
    unit: r.unit,
    price_cents: Number(r.price_cents),
    cost_cents: Number(r.cost_cents || 0),
    weighted: Number(r.weighted) !== 0,
    stock_milli: Number(r.stock_milli),
    hold_milli: Number(r.hold_milli || 0),
    low_stock_milli: Number(r.low_stock_milli),
    reorder_qty_milli: Number(r.reorder_qty_milli || 0),
    pack_unit: r.pack_unit || "",
    pack_size_milli: Number(r.pack_size_milli || 0),
    active: Number(r.active) !== 0,
    updated_at: r.updated_at,
  };
}

export async function getSettings(db: D1Database): Promise<Settings> {
  const cfg = defaultSettings();
  const res = await db.prepare("SELECT key, value FROM settings;").all<{ key: string; value: string }>();

  for (const row of res.results || []) {
    const k = row.key;
    const v = row.value;
    switch (k) {
      case "branch_code":
        if (v.trim()) cfg.branch_code = v.trim();
        break;
      case "store_name":
        if (v.trim()) cfg.store_name = v;
        break;
      case "store_address":
        cfg.store_address = v;
        break;
      case "currency_code":
        if (v.trim()) cfg.currency_code = v;
        break;
      case "currency_symbol":
        if (v.trim()) cfg.currency_symbol = v;
        break;
      case "tax_rate_bps": {
        const n = parseInt(v, 10);
        if (Number.isInteger(n) && n >= 0 && n <= MAX_TAX_RATE_BPS) cfg.tax_rate_bps = n;
        break;
      }
      case "sla_warn_sec": {
        const n = parseInt(v, 10);
        if (Number.isInteger(n) && n >= 30) cfg.sla_warn_sec = n;
        break;
      }
      case "sla_crit_sec": {
        const n = parseInt(v, 10);
        if (Number.isInteger(n) && n >= 60) cfg.sla_crit_sec = n;
        break;
      }
      case "receipt_footer":
        cfg.receipt_footer = v;
        break;
      case "receipt_template":
        try {
          const parsed = JSON.parse(v);
          if (parsed && typeof parsed === "object") {
            cfg.receipt_template = normalizeReceiptTemplate(parsed);
          }
        } catch {}
        break;
      case "lanes":
        try {
          const parsed = JSON.parse(v);
          if (Array.isArray(parsed) && parsed.length > 0) cfg.lanes = parsed.map(String);
        } catch {}
        break;
      case "preorders_enabled":
        cfg.preorders_enabled = v === "true" || v === "1";
        break;
      case "pickup_slots":
        try {
          const parsed = JSON.parse(v);
          if (Array.isArray(parsed) && parsed.length > 0) cfg.pickup_slots = parsed.map(String);
        } catch {}
        break;
    }
  }
  return cfg;
}

export async function updateSettings(db: D1Database, input: Partial<Settings>): Promise<Settings> {
  const existing = await getSettings(db);
  const base = defaultSettings();
  const branchCode = sanitizePlainText(input.branch_code, 32).toUpperCase() || "MAIN";
  const storeName = sanitizePlainText(input.store_name, 100);
  if (!storeName) throw new HttpError(400, "store_name is required");

  const taxRateBps = Math.trunc(Number(input.tax_rate_bps) || 0);
  if (taxRateBps < 0 || taxRateBps > MAX_TAX_RATE_BPS) {
    throw new HttpError(400, `tax_rate_bps must be between 0 and ${MAX_TAX_RATE_BPS}`);
  }
  let slaWarn = Math.trunc(Number(input.sla_warn_sec) || 180);
  if (slaWarn < 30) slaWarn = 180;
  let slaCrit = Math.trunc(Number(input.sla_crit_sec) || 360);
  if (slaCrit <= slaWarn) slaCrit = slaWarn + 120;

  const lanes = Array.isArray(input.lanes)
    ? input.lanes.map((s) => sanitizePlainText(s, 32)).filter(Boolean)
    : [];
  const slots = Array.isArray(input.pickup_slots)
    ? input.pickup_slots.map((s) => sanitizePlainText(s, 48)).filter(Boolean)
    : [];

  const receiptTpl = input.receipt_template
    ? normalizeReceiptTemplate(input.receipt_template)
    : normalizeReceiptTemplate(existing.receipt_template);

  const updated: Settings = {
    branch_code: branchCode,
    store_name: storeName,
    store_address: sanitizePlainText(input.store_address, 160),
    currency_code: sanitizePlainText(input.currency_code, 8).toUpperCase() || "PHP",
    currency_symbol: sanitizePlainText(input.currency_symbol, 8) || "₱",
    tax_rate_bps: taxRateBps,
    sla_warn_sec: slaWarn,
    sla_crit_sec: slaCrit,
    receipt_footer: sanitizePlainText(input.receipt_footer, 240),
    receipt_template: receiptTpl,
    lanes: lanes.length ? lanes : base.lanes,
    preorders_enabled: input.preorders_enabled !== undefined ? Boolean(input.preorders_enabled) : true,
    pickup_slots: slots.length ? slots : base.pickup_slots,
  };

  const pairs: [string, string][] = [
    ["branch_code", updated.branch_code],
    ["store_name", updated.store_name],
    ["store_address", updated.store_address],
    ["currency_code", updated.currency_code],
    ["currency_symbol", updated.currency_symbol],
    ["tax_rate_bps", String(updated.tax_rate_bps)],
    ["sla_warn_sec", String(updated.sla_warn_sec)],
    ["sla_crit_sec", String(updated.sla_crit_sec)],
    ["receipt_footer", updated.receipt_footer],
    ["receipt_template", JSON.stringify(updated.receipt_template)],
    ["lanes", JSON.stringify(updated.lanes)],
    ["preorders_enabled", String(updated.preorders_enabled)],
    ["pickup_slots", JSON.stringify(updated.pickup_slots)],
  ];

  await db.batch(
    pairs.map(([k, v]) =>
      db
        .prepare("INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value;")
        .bind(k, v)
    )
  );
  return updated;
}

export function sanitizeProductInput(raw: Partial<Product>): Omit<Product, "id" | "updated_at"> {
  const sku = normalizeSKU(String(raw.sku || ""));
  const name = sanitizePlainText(raw.name, 100);
  const category = sanitizePlainText(raw.category, 60) || "Produce";
  const unit = sanitizePlainText(raw.unit, 24).toLowerCase() || "kg";
  const priceCents = Math.trunc(Number(raw.price_cents ?? 0));
  let costCents = Math.trunc(Number(raw.cost_cents ?? 0));
  const stockMilli = Math.trunc(Number(raw.stock_milli ?? 0));
  let holdMilli = Math.trunc(Number(raw.hold_milli ?? 0));
  let lowStockMilli = Math.trunc(Number(raw.low_stock_milli ?? 5000));
  let reorderQtyMilli = Math.trunc(Number(raw.reorder_qty_milli ?? 0));
  const packUnit = sanitizePlainText(raw.pack_unit, 24).toLowerCase();
  let packSizeMilli = Math.trunc(Number(raw.pack_size_milli ?? 0));

  if (!sku || sku.length > 32 || containsControlChars(sku)) {
    throw new HttpError(400, "SKU must be 1..32 printable characters");
  }
  if (!name || name.length > 100) {
    throw new HttpError(400, "product name must be 1..100 characters");
  }
  if (!Number.isSafeInteger(priceCents) || priceCents < 0 || priceCents > MAX_PRICE_CENTS) {
    throw new HttpError(400, "price_cents out of bounds");
  }
  if (!Number.isSafeInteger(costCents) || costCents < 0 || costCents > MAX_PRICE_CENTS) {
    costCents = 0;
  }
  if (!Number.isSafeInteger(stockMilli) || stockMilli < -MAX_STOCK_MILLI || stockMilli > MAX_STOCK_MILLI) {
    throw new HttpError(400, "stock_milli out of bounds");
  }
  if (!Number.isSafeInteger(holdMilli) || holdMilli < 0 || holdMilli > MAX_STOCK_MILLI) {
    holdMilli = 0;
  }
  if (!Number.isSafeInteger(lowStockMilli) || lowStockMilli < 0 || lowStockMilli > MAX_STOCK_MILLI) {
    lowStockMilli = 0;
  }
  if (!Number.isSafeInteger(reorderQtyMilli) || reorderQtyMilli < 0 || reorderQtyMilli > MAX_STOCK_MILLI) {
    reorderQtyMilli = 0;
  }
  if (!Number.isSafeInteger(packSizeMilli) || packSizeMilli < 0 || packSizeMilli > MAX_STOCK_MILLI) {
    packSizeMilli = 0;
  }

  return {
    sku,
    name,
    category,
    unit,
    price_cents: priceCents,
    cost_cents: costCents,
    weighted: Boolean(raw.weighted),
    stock_milli: stockMilli,
    hold_milli: holdMilli,
    low_stock_milli: lowStockMilli,
    reorder_qty_milli: reorderQtyMilli,
    pack_unit: packUnit,
    pack_size_milli: packSizeMilli,
    active: raw.active !== undefined ? Boolean(raw.active) : true,
  };
}

export async function listProducts(db: D1Database, includeInactive: boolean): Promise<Product[]> {
  const sql = includeInactive
    ? `SELECT ${PRODUCT_SELECT_COLS} FROM products ORDER BY category ASC, name ASC;`
    : `SELECT ${PRODUCT_SELECT_COLS} FROM products WHERE active = 1 ORDER BY category ASC, name ASC;`;
  const res = await db.prepare(sql).all<ProductRow>();
  return (res.results || []).map(mapProduct);
}

export async function createProduct(db: D1Database, input: Partial<Product>): Promise<Product> {
  const p = sanitizeProductInput(input);
  const now = nowUTC();
  try {
    const res = await db
      .prepare(
        `INSERT INTO products (sku, name, category, unit, price_cents, cost_cents, weighted, stock_milli, hold_milli, low_stock_milli, reorder_qty_milli, pack_unit, pack_size_milli, active, updated_at)
         VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);`
      )
      .bind(
        p.sku,
        p.name,
        p.category,
        p.unit,
        p.price_cents,
        p.cost_cents,
        p.weighted ? 1 : 0,
        p.stock_milli,
        p.hold_milli,
        p.low_stock_milli,
        p.reorder_qty_milli,
        p.pack_unit,
        p.pack_size_milli,
        p.active ? 1 : 0,
        now
      )
      .run();
    const id = Number(res.meta.last_row_id);
    return { id, ...p, updated_at: now };
  } catch (err) {
    const msg = String(err);
    if (msg.includes("UNIQUE") || msg.includes("constraint")) {
      throw new HttpError(409, `product SKU already exists: ${p.sku}`);
    }
    throw err;
  }
}

export async function updateProduct(db: D1Database, id: number, input: Partial<Product>): Promise<Product> {
  const p = sanitizeProductInput(input);
  const now = nowUTC();
  try {
    const res = await db
      .prepare(
        `UPDATE products
         SET sku = ?, name = ?, category = ?, unit = ?, price_cents = ?, cost_cents = ?, weighted = ?,
             stock_milli = ?, hold_milli = ?, low_stock_milli = ?, reorder_qty_milli = ?, pack_unit = ?, pack_size_milli = ?,
             active = ?, updated_at = ?
         WHERE id = ?;`
      )
      .bind(
        p.sku,
        p.name,
        p.category,
        p.unit,
        p.price_cents,
        p.cost_cents,
        p.weighted ? 1 : 0,
        p.stock_milli,
        p.hold_milli,
        p.low_stock_milli,
        p.reorder_qty_milli,
        p.pack_unit,
        p.pack_size_milli,
        p.active ? 1 : 0,
        now,
        id
      )
      .run();
    if (!res.meta.changes) {
      throw new HttpError(404, "record not found");
    }
    return { id, ...p, updated_at: now };
  } catch (err) {
    if (err instanceof HttpError) throw err;
    const msg = String(err);
    if (msg.includes("UNIQUE") || msg.includes("constraint")) {
      throw new HttpError(409, `product SKU already exists: ${p.sku}`);
    }
    throw err;
  }
}

export async function setProductStockHold(
  db: D1Database,
  id: number,
  holdMilliRaw: unknown,
  reasonRaw: unknown,
  actorRaw: unknown
): Promise<Product> {
  const holdMilli = Math.trunc(Number(holdMilliRaw));
  if (!Number.isSafeInteger(holdMilli) || holdMilli < 0 || holdMilli > MAX_STOCK_MILLI) {
    throw new HttpError(400, "hold_milli out of bounds");
  }
  const reason = sanitizePlainText(reasonRaw, 200);
  if (!reason) {
    throw new HttpError(400, "reason is required to change stock hold");
  }
  const actor = normalizeActor(actorRaw, "admin");

  const row = await db
    .prepare(`SELECT ${PRODUCT_SELECT_COLS} FROM products WHERE id = ?;`)
    .bind(id)
    .first<ProductRow>();
  if (!row) {
    throw new HttpError(404, "record not found");
  }
  const prod = mapProduct(row);
  if (holdMilli > 0 && prod.stock_milli >= 0 && holdMilli > prod.stock_milli) {
    throw new HttpError(
      400,
      `hold quantity (${(holdMilli / 1000).toFixed(3)} ${prod.unit}) cannot exceed system stock (${(prod.stock_milli / 1000).toFixed(3)} ${prod.unit})`
    );
  }
  const now = nowUTC();
  const actionLabel =
    holdMilli === 0
      ? `STOCK HOLD RELEASED (was ${(prod.hold_milli / 1000).toFixed(3)} ${prod.unit}): ${reason}`
      : `STOCK HOLD (${(prod.hold_milli / 1000).toFixed(3)} -> ${(holdMilli / 1000).toFixed(3)} ${prod.unit}): ${reason}`;

  const bRes = await db
    .prepare(
      `INSERT INTO stock_batches (batch_ref, supplier, notes, actor, item_count, created_at)
       VALUES ('HOLD', '', ?, ?, 1, ?);`
    )
    .bind(actionLabel, actor, now)
    .run();
  const batchId = Number(bRes.meta.last_row_id);

  await db.batch([
    db.prepare("UPDATE products SET hold_milli = ?, updated_at = ? WHERE id = ?;").bind(holdMilli, now, prod.id),
    db
      .prepare(
        `INSERT INTO stock_movements (
           batch_id, product_id, sku, product_name, unit, mode,
           delta_milli, before_milli, after_milli, created_at
         ) VALUES (?, ?, ?, ?, ?, 'HOLD', ?, ?, ?, ?);`
      )
      .bind(batchId, prod.id, prod.sku, prod.name, prod.unit, holdMilli - prod.hold_milli, prod.hold_milli, holdMilli, now),
  ]);
  return { ...prod, hold_milli: holdMilli, updated_at: now };
}

export async function deleteProduct(
  db: D1Database,
  id: number
): Promise<{ product_id: number; deleted: boolean; archived: boolean; message: string }> {
  const prod = await db
    .prepare("SELECT sku, name FROM products WHERE id = ?;")
    .bind(id)
    .first<{ sku: string; name: string }>();
  if (!prod) throw new HttpError(404, "record not found");

  const [orderRefs, stockRefs, poRefs, lotRefs, adjRefs] = await db.batch([
    db.prepare("SELECT COUNT(*) AS cnt FROM order_items WHERE product_id = ?;").bind(id),
    db.prepare("SELECT COUNT(*) AS cnt FROM stock_movements WHERE product_id = ?;").bind(id),
    db.prepare("SELECT COUNT(*) AS cnt FROM purchase_order_items WHERE product_id = ?;").bind(id),
    db.prepare("SELECT COUNT(*) AS cnt FROM inventory_lots WHERE product_id = ?;").bind(id),
    db.prepare("SELECT COUNT(*) AS cnt FROM inventory_adjustments WHERE product_id = ?;").bind(id),
  ]);
  const totalRefs =
    Number((orderRefs.results?.[0] as { cnt: number } | undefined)?.cnt || 0) +
    Number((stockRefs.results?.[0] as { cnt: number } | undefined)?.cnt || 0) +
    Number((poRefs.results?.[0] as { cnt: number } | undefined)?.cnt || 0) +
    Number((lotRefs.results?.[0] as { cnt: number } | undefined)?.cnt || 0) +
    Number((adjRefs.results?.[0] as { cnt: number } | undefined)?.cnt || 0);

  if (totalRefs === 0) {
    await db.prepare("DELETE FROM products WHERE id = ?;").bind(id).run();
    return {
      product_id: id,
      deleted: true,
      archived: false,
      message: `Removed ${prod.name} (${prod.sku}) from catalog.`,
    };
  }

  await db
    .prepare("UPDATE products SET active = 0, updated_at = ? WHERE id = ?;")
    .bind(nowUTC(), id)
    .run();
  return {
    product_id: id,
    deleted: false,
    archived: true,
    message: `Archived ${prod.name} (${prod.sku}): hidden from POS & Preorder while preserving ${totalRefs} historical record(s).`,
  };
}

export async function upsertProductsBulk(db: D1Database, items: Partial<Product>[]): Promise<number> {
  if (!items.length) throw new HttpError(400, "no products to import");
  const now = nowUTC();
  const stmts = items.map((raw, i) => {
    try {
      const p = sanitizeProductInput(raw);
      return db
        .prepare(
          `INSERT INTO products (sku, name, category, unit, price_cents, cost_cents, weighted, stock_milli, low_stock_milli, reorder_qty_milli, pack_unit, pack_size_milli, active, updated_at)
           VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
           ON CONFLICT(sku) DO UPDATE SET
             name = excluded.name,
             category = excluded.category,
             unit = excluded.unit,
             price_cents = excluded.price_cents,
             weighted = excluded.weighted,
             stock_milli = excluded.stock_milli,
             low_stock_milli = excluded.low_stock_milli,
             active = excluded.active,
             updated_at = excluded.updated_at;`
        )
        .bind(
          p.sku,
          p.name,
          p.category,
          p.unit,
          p.price_cents,
          p.cost_cents,
          p.weighted ? 1 : 0,
          p.stock_milli,
          p.low_stock_milli,
          p.reorder_qty_milli,
          p.pack_unit,
          p.pack_size_milli,
          p.active ? 1 : 0,
          now
        );
    } catch (err) {
      throw new HttpError(400, `row ${i + 1}: ${err instanceof Error ? err.message : String(err)}`);
    }
  });
  await db.batch(stmts);
  return stmts.length;
}

export async function receiveStockBatch(
  db: D1Database,
  input: StockReceiveInput,
  actorFallback: string
): Promise<{ result: StockReceiveResult; created: boolean }> {
  const reqId = String(input.client_request_id || "").trim();
  if (reqId) {
    const existing = await getStockBatchByRequestId(db, reqId);
    if (existing) return { result: existing, created: false };
  }

  const rawItems = Array.isArray(input.items) ? input.items : [];
  if (!rawItems.length || rawItems.length > MAX_BATCH_STOCK_ITEMS) {
    throw new HttpError(400, `stock batch requires 1..${MAX_BATCH_STOCK_ITEMS} items`);
  }

  const now = nowUTC();
  const batchRef =
    sanitizePlainText(input.batch_ref, 48) ||
    `RCV-${now.replace(/[-:T]/g, "").slice(0, 14)}`;
  const supplier = sanitizePlainText(input.supplier, 100);
  const notes = sanitizePlainText(input.notes, 400);
  const actor = normalizeActor(input.actor, actorFallback);

  const seen = new Set<number>();
  const validated = rawItems.map((it, idx) => {
    const pid = Math.trunc(Number(it.product_id));
    if (!Number.isSafeInteger(pid) || pid <= 0) {
      throw new HttpError(400, `item ${idx + 1} has invalid product_id`);
    }
    if (seen.has(pid)) {
      throw new HttpError(400, `duplicate product_id ${pid} in the same stock batch`);
    }
    seen.add(pid);

    const mode = String(it.mode || "ADD").trim().toUpperCase() || "ADD";
    const qty = Math.trunc(Number(it.qty_milli));
    if (mode === "ADD") {
      if (!Number.isSafeInteger(qty) || qty <= 0 || qty > MAX_QTY_MILLI) {
        throw new HttpError(400, `received quantity for product ${pid} must be > 0`);
      }
    } else if (mode === "SET") {
      if (!Number.isSafeInteger(qty) || qty < 0 || qty > MAX_STOCK_MILLI) {
        throw new HttpError(400, `exact stock count for product ${pid} out of bounds`);
      }
    } else {
      throw new HttpError(400, `unsupported stock mode "${mode}" (use ADD or SET)`);
    }
    return { product_id: pid, mode, qty_milli: qty };
  });

  // Load all referenced products in one query
  const placeholders = validated.map(() => "?").join(",");
  const prodRes = await db
    .prepare(`SELECT id, sku, name, unit, stock_milli FROM products WHERE id IN (${placeholders});`)
    .bind(...validated.map((v) => v.product_id))
    .all<{ id: number; sku: string; name: string; unit: string; stock_milli: number }>();

  const prodMap = new Map<number, { sku: string; name: string; unit: string; stock_milli: number }>();
  for (const r of prodRes.results || []) {
    prodMap.set(Number(r.id), {
      sku: r.sku,
      name: r.name,
      unit: r.unit,
      stock_milli: Number(r.stock_milli),
    });
  }

  const computed = validated.map((v) => {
    const prod = prodMap.get(v.product_id);
    if (!prod) throw new HttpError(404, `product ${v.product_id} not found`);
    const before = prod.stock_milli;
    const after = v.mode === "ADD" ? before + v.qty_milli : v.qty_milli;
    const delta = v.mode === "ADD" ? v.qty_milli : after - before;
    if (after < 0 || after > MAX_STOCK_MILLI) {
      throw new HttpError(400, `resulting stock for ${prod.sku} out of valid range`);
    }
    return { ...v, ...prod, before, after, delta };
  });

  // Insert batch header first (idempotent via UNIQUE client_request_id)
  let batchId: number;
  try {
    const bRes = await db
      .prepare(
        `INSERT INTO stock_batches (client_request_id, batch_ref, supplier, notes, actor, item_count, created_at)
         VALUES (?, ?, ?, ?, ?, ?, ?);`
      )
      .bind(reqId || null, batchRef, supplier, notes, actor, computed.length, now)
      .run();
    batchId = Number(bRes.meta.last_row_id);
  } catch (err) {
    if (reqId) {
      const existing = await getStockBatchByRequestId(db, reqId);
      if (existing) return { result: existing, created: false };
    }
    throw err;
  }

  // Atomically update all products and append stock_movements in one D1 batch transaction
  const stmts: D1PreparedStatement[] = [];
  for (const item of computed) {
    stmts.push(
      db
        .prepare("UPDATE products SET stock_milli = ?, updated_at = ? WHERE id = ?;")
        .bind(item.after, now, item.product_id)
    );
    stmts.push(
      db
        .prepare(
          `INSERT INTO stock_movements (
             batch_id, product_id, sku, product_name, unit, mode,
             delta_milli, before_milli, after_milli, created_at
           ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?);`
        )
        .bind(
          batchId,
          item.product_id,
          item.sku,
          item.name,
          item.unit,
          item.mode,
          item.delta,
          item.before,
          item.after,
          now
        )
    );
  }
  await db.batch(stmts);

  const finalBatch = await getStockBatch(db, batchId);
  return { result: finalBatch, created: true };
}

export async function listStockMovements(db: D1Database, limit: number): Promise<StockMovement[]> {
  const safeLimit = limit > 0 && limit <= 200 ? limit : 50;
  const res = await db
    .prepare(
      `SELECT m.id, m.batch_id, b.batch_ref, b.supplier, b.notes, b.actor,
              m.product_id, m.sku, m.product_name, m.unit, m.mode,
              m.delta_milli, m.before_milli, m.after_milli, m.created_at
       FROM stock_movements m
       JOIN stock_batches b ON b.id = m.batch_id
       ORDER BY m.id DESC
       LIMIT ?;`
    )
    .bind(safeLimit)
    .all<StockMovement>();
  return res.results || [];
}

async function getStockBatchByRequestId(db: D1Database, reqId: string): Promise<StockReceiveResult | null> {
  const row = await db
    .prepare("SELECT id FROM stock_batches WHERE client_request_id = ?;")
    .bind(reqId)
    .first<{ id: number }>();
  if (!row) return null;
  return getStockBatch(db, Number(row.id));
}

async function getStockBatch(db: D1Database, batchId: number): Promise<StockReceiveResult> {
  const head = await db
    .prepare("SELECT id, batch_ref, supplier, notes, actor, item_count, created_at FROM stock_batches WHERE id = ?;")
    .bind(batchId)
    .first<{
      id: number;
      batch_ref: string;
      supplier: string;
      notes: string;
      actor: string;
      item_count: number;
      created_at: string;
    }>();
  if (!head) throw new HttpError(404, "stock batch not found");

  const mRes = await db
    .prepare(
      `SELECT id, batch_id, product_id, sku, product_name, unit, mode,
              delta_milli, before_milli, after_milli, created_at
       FROM stock_movements WHERE batch_id = ? ORDER BY id ASC;`
    )
    .bind(batchId)
    .all<Omit<StockMovement, "batch_ref" | "supplier" | "notes" | "actor">>();

  return {
    batch_id: Number(head.id),
    batch_ref: head.batch_ref,
    supplier: head.supplier,
    notes: head.notes,
    actor: head.actor,
    item_count: Number(head.item_count),
    created_at: head.created_at,
    movements: (mRes.results || []).map((m) => ({
      ...m,
      batch_ref: head.batch_ref,
      supplier: head.supplier,
      notes: head.notes,
      actor: head.actor,
    })),
  };
}

// Worker — D1 Drive-Thru Orders, Android Preorders & Daily Z-Report
// Eliminates N+1 queries (hydrates order_items in 1 IN(...) query) for Cloudflare D1
// free-tier efficiency and uses atomic D1 batch writes + optimistic version locking.

import { constantTimeEqualStrings } from "./auth";
import {
  canTransition,
  computeLineTotalCents,
  computeOrderTotals,
  MAX_ITEMS_PER_ORDER,
  MAX_QTY_MILLI,
  normalizeActor,
  sanitizePlainText,
  validatePaymentMethod,
} from "./domain";
import { getSettings } from "./products";
import { AuditEvent, businessDateUTC, HttpError, nowUTC, Order, OrderItem } from "./types";

interface OrderRow {
  id: number;
  queue_number: string;
  business_date: string;
  client_request_id: string | null;
  source: string;
  customer_name: string;
  customer_phone: string;
  pickup_slot: string;
  claim_code: string;
  tracker_token: string;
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
  assigned_packer: string;
  assigned_at: string;
  pickup_verified_by: string;
  pickup_verified_at: string;
  pickup_verification_method: string;
  abandoned_at: string;
  exception_type: string;
  version: number;
  created_at: string;
  updated_at: string;
  packing_at: string;
  ready_at: string;
  completed_at: string;
}

interface OrderItemRow {
  id: number;
  order_id: number;
  product_id: number;
  sku: string;
  product_name: string;
  unit: string;
  weighted: number;
  unit_price_cents: number;
  unit_cost_cents: number;
  ordered_qty_milli: number;
  qty_milli: number;
  weight_verified: number;
  line_total_cents: number;
  notes: string;
}

const ORDER_SELECT_BASE = `
  SELECT id, queue_number, business_date, COALESCE(client_request_id, '') AS client_request_id,
         source, customer_name, customer_phone, pickup_slot, claim_code, tracker_token,
         lane, vehicle_tag, notes,
         status, payment_status, payment_method, payment_ref,
         subtotal_cents, discount_type, discount_value, discount_cents,
         tax_rate_bps, tax_cents, total_cents, amount_tendered_cents, change_cents,
         void_reason, assigned_packer, assigned_at,
         pickup_verified_by, pickup_verified_at, pickup_verification_method,
         abandoned_at, exception_type,
         version, created_at, updated_at, packing_at, ready_at, completed_at
  FROM orders
`;

function mapOrder(r: OrderRow, items: OrderItem[] = [], includeToken = false): Order {
  const o: Order = {
    id: Number(r.id),
    queue_number: r.queue_number,
    business_date: r.business_date,
    client_request_id: r.client_request_id || "",
    source: r.source,
    customer_name: r.customer_name,
    customer_phone: r.customer_phone,
    pickup_slot: r.pickup_slot,
    claim_code: r.claim_code,
    lane: r.lane,
    vehicle_tag: r.vehicle_tag,
    notes: r.notes,
    status: r.status,
    payment_status: r.payment_status,
    payment_method: r.payment_method,
    payment_ref: r.payment_ref,
    subtotal_cents: Number(r.subtotal_cents),
    discount_type: r.discount_type,
    discount_value: Number(r.discount_value),
    discount_cents: Number(r.discount_cents),
    tax_rate_bps: Number(r.tax_rate_bps),
    tax_cents: Number(r.tax_cents),
    total_cents: Number(r.total_cents),
    amount_tendered_cents: Number(r.amount_tendered_cents),
    change_cents: Number(r.change_cents),
    void_reason: r.void_reason,
    ...(r.assigned_packer ? { assigned_packer: r.assigned_packer } : {}),
    ...(r.assigned_at ? { assigned_at: r.assigned_at } : {}),
    ...(r.pickup_verified_by ? { pickup_verified_by: r.pickup_verified_by } : {}),
    ...(r.pickup_verified_at ? { pickup_verified_at: r.pickup_verified_at } : {}),
    ...(r.pickup_verification_method ? { pickup_verification_method: r.pickup_verification_method } : {}),
    ...(r.abandoned_at ? { abandoned_at: r.abandoned_at } : {}),
    ...(r.exception_type ? { exception_type: r.exception_type } : {}),
    version: Number(r.version),
    created_at: r.created_at,
    updated_at: r.updated_at,
    packing_at: r.packing_at,
    ready_at: r.ready_at,
    completed_at: r.completed_at,
    items,
  };
  if (includeToken) o.tracker_token = r.tracker_token;
  return o;
}

function mapOrderItem(r: OrderItemRow): OrderItem {
  const qty = Number(r.qty_milli);
  const ordered = Number(r.ordered_qty_milli) || qty;
  return {
    id: Number(r.id),
    order_id: Number(r.order_id),
    product_id: Number(r.product_id),
    sku: r.sku,
    product_name: r.product_name,
    unit: r.unit,
    weighted: Number(r.weighted) !== 0,
    unit_price_cents: Number(r.unit_price_cents),
    unit_cost_cents: Number(r.unit_cost_cents || 0),
    ordered_qty_milli: ordered,
    qty_milli: qty,
    weight_verified: Number(r.weight_verified) !== 0,
    line_total_cents: Number(r.line_total_cents),
    notes: r.notes,
  };
}

async function allocateQueueNumber(db: D1Database, bizDate: string): Promise<string> {
  const row = await db
    .prepare(
      `INSERT INTO daily_counters (business_date, last_seq) VALUES (?, 1)
       ON CONFLICT(business_date) DO UPDATE SET last_seq = last_seq + 1
       RETURNING last_seq;`
    )
    .bind(bizDate)
    .first<{ last_seq: number }>();
  const seq = Number(row?.last_seq || 1);
  return `A-${String(seq).padStart(3, "0")}`;
}

function generateClaimCode(): string {
  const alphabet = "23456789ABCDEFGHJKLMNPQRSTUVWXYZ";
  const bytes = new Uint8Array(4);
  crypto.getRandomValues(bytes);
  let suffix = "";
  for (let i = 0; i < 4; i++) {
    suffix += alphabet[bytes[i] % alphabet.length];
  }
  return `AG-${suffix}`;
}

function generateTrackerToken(): string {
  const bytes = new Uint8Array(16);
  crypto.getRandomValues(bytes);
  return Array.from(bytes, (b) => b.toString(16).padStart(2, "0")).join("");
}

export async function getOrder(db: D1Database, id: number, includeToken = false): Promise<Order> {
  const [ordRes, itemRes] = await db.batch([
    db.prepare(`${ORDER_SELECT_BASE} WHERE id = ?;`).bind(id),
    db
      .prepare(
        `SELECT id, order_id, product_id, sku, product_name, unit, weighted,
                unit_price_cents, unit_cost_cents, ordered_qty_milli, qty_milli, weight_verified, line_total_cents, notes
         FROM order_items WHERE order_id = ? ORDER BY id ASC;`
      )
      .bind(id),
  ]);
  const row = (ordRes.results?.[0] as OrderRow | undefined) || null;
  if (!row) throw new HttpError(404, "record not found");
  const items = ((itemRes.results || []) as OrderItemRow[]).map(mapOrderItem);
  return mapOrder(row, items, includeToken);
}

async function getOrderByRequestId(db: D1Database, reqId: string, includeToken = false): Promise<Order | null> {
  const row = await db
    .prepare("SELECT id FROM orders WHERE client_request_id = ?;")
    .bind(reqId)
    .first<{ id: number }>();
  if (!row) return null;
  return getOrder(db, Number(row.id), includeToken);
}

export async function listOrders(
  db: D1Database,
  filter: { businessDate?: string; activeOnly?: boolean; status?: string; lane?: string; query?: string; limit?: number }
): Promise<Order[]> {
  const where: string[] = [];
  const args: unknown[] = [];

  if (filter.businessDate) {
    where.push("business_date = ?");
    args.push(filter.businessDate);
  }
  if (filter.activeOnly) {
    where.push("status IN ('QUEUED', 'PACKING', 'READY')");
  } else if (filter.status) {
    where.push("status = ?");
    args.push(filter.status.toUpperCase());
  }
  if (filter.lane && filter.lane.trim()) {
    where.push("lane = ?");
    args.push(filter.lane.trim());
  }
  if (filter.query && filter.query.trim()) {
    const like = `%${filter.query.trim().toLowerCase()}%`;
    where.push("(LOWER(queue_number) LIKE ? OR LOWER(vehicle_tag) LIKE ? OR LOWER(claim_code) LIKE ? OR LOWER(customer_name) LIKE ?)");
    args.push(like, like, like, like);
  }

  let sql = ORDER_SELECT_BASE;
  if (where.length) sql += " WHERE " + where.join(" AND ");
  sql += filter.activeOnly ? " ORDER BY id ASC" : " ORDER BY id DESC";
  const limit = filter.limit && filter.limit > 0 && filter.limit <= 500 ? filter.limit : 200;
  sql += ` LIMIT ${limit};`;

  const res = await db.prepare(sql).bind(...args).all<OrderRow>();
  const rows = res.results || [];
  if (!rows.length) return [];

  // Single query to hydrate all order_items (eliminates N+1 D1 row-read overhead)
  const ids = rows.map((r) => Number(r.id));
  const ph = ids.map(() => "?").join(",");
  const itemsRes = await db
    .prepare(
      `SELECT id, order_id, product_id, sku, product_name, unit, weighted,
              unit_price_cents, unit_cost_cents, ordered_qty_milli, qty_milli, weight_verified, line_total_cents, notes
       FROM order_items WHERE order_id IN (${ph}) ORDER BY id ASC;`
    )
    .bind(...ids)
    .all<OrderItemRow>();

  const byOrder = new Map<number, OrderItem[]>();
  for (const r of itemsRes.results || []) {
    const it = mapOrderItem(r);
    const list = byOrder.get(it.order_id);
    if (list) list.push(it);
    else byOrder.set(it.order_id, [it]);
  }

  return rows.map((r) => mapOrder(r, byOrder.get(Number(r.id)) || []));
}

export async function createOrder(
  db: D1Database,
  input: {
    client_request_id?: string;
    lane?: string;
    vehicle_tag?: string;
    notes?: string;
    discount_type?: string;
    discount_value?: number;
    pay_now?: boolean;
    complete_immediately?: boolean;
    payment_method?: string;
    payment_ref?: string;
    amount_tendered_cents?: number;
    actor?: string;
    items: { product_id: number; qty_milli: number; notes?: string }[];
  }
): Promise<{ order: Order; created: boolean }> {
  const reqId = String(input.client_request_id || "").trim();
  if (reqId) {
    const existing = await getOrderByRequestId(db, reqId);
    if (existing) return { order: existing, created: false };
  }

  const rawItems = Array.isArray(input.items) ? input.items : [];
  if (!rawItems.length || rawItems.length > MAX_ITEMS_PER_ORDER) {
    throw new HttpError(400, `order requires 1..${MAX_ITEMS_PER_ORDER} items`);
  }

  const lane = sanitizePlainText(input.lane, 32) || "Lane 1";
  const vehicleTag = sanitizePlainText(input.vehicle_tag, 80);
  const notes = sanitizePlainText(input.notes, 400);
  const actor = normalizeActor(input.actor, "order-window");
  const settings = await getSettings(db);

  // Fetch all referenced products in one D1 query
  const uniqueIds = [...new Set(rawItems.map((it) => Math.trunc(Number(it.product_id))))];
  if (uniqueIds.some((id) => !Number.isSafeInteger(id) || id <= 0)) {
    throw new HttpError(400, "invalid product_id");
  }
  const ph = uniqueIds.map(() => "?").join(",");
  const prodRes = await db
    .prepare(`SELECT id, sku, name, unit, price_cents, cost_cents, weighted, stock_milli, hold_milli, active FROM products WHERE id IN (${ph});`)
    .bind(...uniqueIds)
    .all<{
      id: number;
      sku: string;
      name: string;
      unit: string;
      price_cents: number;
      cost_cents: number;
      weighted: number;
      stock_milli: number;
      hold_milli: number;
      active: number;
    }>();

  const prodMap = new Map(
    (prodRes.results || []).map((r) => [Number(r.id), r])
  );

  const cumulativeQtyByProd = new Map<number, number>();
  const items: Omit<OrderItem, "id" | "order_id">[] = rawItems.map((spec) => {
    const pid = Math.trunc(Number(spec.product_id));
    const qtyMilli = Math.trunc(Number(spec.qty_milli));
    const prod = prodMap.get(pid);
    if (!prod) throw new HttpError(404, `product ${pid} not found`);
    if (Number(prod.active) === 0) throw new HttpError(400, `product ${prod.sku} is inactive`);
    const nextTotalQty = (cumulativeQtyByProd.get(pid) || 0) + qtyMilli;
    cumulativeQtyByProd.set(pid, nextTotalQty);
    const holdMilli = Number(prod.hold_milli || 0);
    if (holdMilli > 0) {
      const avail = Math.max(0, Number(prod.stock_milli) - holdMilli);
      if (nextTotalQty > avail) {
        throw new HttpError(
          400,
          `${prod.name} has only ${(avail / 1000).toFixed(3)} ${prod.unit} available (${(holdMilli / 1000).toFixed(3)} ${prod.unit} on hold)`
        );
      }
    }

    const unitPrice = Number(prod.price_cents);
    const unitCost = Number(prod.cost_cents || 0);
    const lineTotal = computeLineTotalCents(unitPrice, qtyMilli);
    const isWeighted = Number(prod.weighted) !== 0;
    return {
      product_id: pid,
      sku: prod.sku,
      product_name: prod.name,
      unit: prod.unit,
      weighted: isWeighted,
      unit_price_cents: unitPrice,
      unit_cost_cents: unitCost,
      ordered_qty_milli: qtyMilli,
      qty_milli: qtyMilli,
      weight_verified: !isWeighted,
      line_total_cents: lineTotal,
      notes: sanitizePlainText(spec.notes, 120),
    };
  });

  const discountType = String(input.discount_type || "NONE").trim().toUpperCase() || "NONE";
  const discountValue = Math.trunc(Number(input.discount_value) || 0);
  const totals = computeOrderTotals(items, discountType, discountValue, settings.tax_rate_bps);

  let status = "QUEUED";
  let payStatus = "UNPAID";
  let payMethod = "";
  let payRef = "";
  let tendered = 0;
  let change = 0;
  let completedAt = "";
  const now = nowUTC();

  if (input.pay_now) {
    payMethod = validatePaymentMethod(String(input.payment_method || ""));
    payRef = sanitizePlainText(input.payment_ref, 80);
    tendered = Math.trunc(Number(input.amount_tendered_cents) || 0);
    if (payMethod !== "CASH" && tendered === 0) tendered = totals.total_cents;
    if (tendered < totals.total_cents) {
      throw new HttpError(400, "amount tendered is less than order total");
    }
    change = tendered - totals.total_cents;
    payStatus = "PAID";
    if (input.complete_immediately) {
      status = "COMPLETED";
      completedAt = now;
    }
  } else if (input.complete_immediately) {
    throw new HttpError(400, "order must be paid before completion");
  }

  const bizDate = businessDateUTC();
  const queueNumber = await allocateQueueNumber(db, bizDate);

  let orderId: number;
  try {
    const ins = await db
      .prepare(
        `INSERT INTO orders (
           queue_number, business_date, client_request_id, source,
           lane, vehicle_tag, notes, status, payment_status, payment_method, payment_ref,
           subtotal_cents, discount_type, discount_value, discount_cents,
           tax_rate_bps, tax_cents, total_cents, amount_tendered_cents, change_cents,
           void_reason, version, created_at, updated_at, packing_at, ready_at, completed_at
         ) VALUES (?, ?, ?, 'ONSITE', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', 1, ?, ?, '', '', ?);`
      )
      .bind(
        queueNumber,
        bizDate,
        reqId || null,
        lane,
        vehicleTag,
        notes,
        status,
        payStatus,
        payMethod,
        payRef,
        totals.subtotal_cents,
        discountType,
        discountValue,
        totals.discount_cents,
        settings.tax_rate_bps,
        totals.tax_cents,
        totals.total_cents,
        tendered,
        change,
        now,
        now,
        completedAt
      )
      .run();
    orderId = Number(ins.meta.last_row_id);
  } catch (err) {
    if (reqId) {
      const existing = await getOrderByRequestId(db, reqId);
      if (existing) return { order: existing, created: false };
    }
    throw err;
  }

  const batchStmts: D1PreparedStatement[] = [];
  for (const it of items) {
    batchStmts.push(
      db
        .prepare("UPDATE products SET stock_milli = stock_milli - ?, updated_at = ? WHERE id = ?;")
        .bind(it.qty_milli, now, it.product_id)
    );
    batchStmts.push(
      db
        .prepare(
          `INSERT INTO order_items (
             order_id, product_id, sku, product_name, unit, weighted, unit_price_cents, unit_cost_cents,
             ordered_qty_milli, qty_milli, weight_verified, line_total_cents, notes
           ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);`
        )
        .bind(
          orderId,
          it.product_id,
          it.sku,
          it.product_name,
          it.unit,
          it.weighted ? 1 : 0,
          it.unit_price_cents,
          it.unit_cost_cents,
          it.ordered_qty_milli,
          it.qty_milli,
          it.weight_verified ? 1 : 0,
          it.line_total_cents,
          it.notes
        )
    );
  }
  if (payStatus === "PAID") {
    batchStmts.push(
      db
        .prepare(
          `INSERT OR IGNORE INTO payment_transactions (
             order_id, business_date, idempotency_key, provider, payment_method, status,
             amount_cents, refunded_cents, currency, amount_tendered_cents, change_cents,
             provider_reference, paid_at, created_by, created_at, updated_at
           ) VALUES (?, ?, ?, ?, ?, 'PAID', ?, 0, ?, ?, ?, ?, ?, ?, ?, ?);`
        )
        .bind(
          orderId,
          bizDate,
          `order-paynow-${orderId}`,
          payMethod === "CASH" || payMethod === "VOUCHER" ? "cash" : "counter",
          payMethod,
          totals.total_cents,
          settings.currency_code || "PHP",
          tendered,
          change,
          payRef || `COUNTER-${orderId}`,
          now,
          actor,
          now,
          now
        )
    );
  }
  const detail = `lane=${lane} items=${items.length} total_cents=${totals.total_cents} pay=${payStatus}`;
  batchStmts.push(
    db
      .prepare("INSERT INTO audit_events (order_id, action, actor, detail, created_at) VALUES (?, 'ORDER_CREATED', ?, ?, ?);")
      .bind(orderId, actor, detail, now)
  );
  try {
    await db.batch(batchStmts);
  } catch (err) {
    // Compensating cleanup prevents orphan header rows without items on D1 failure.
    await db.prepare("DELETE FROM orders WHERE id = ?;").bind(orderId).run().catch(() => {});
    throw err;
  }

  return { order: await getOrder(db, orderId), created: true };
}

export async function transitionOrderStatus(
  db: D1Database,
  id: number,
  target: string,
  expectedVersion: number,
  actor: string,
  reason: string
): Promise<Order> {
  const ord = await getOrder(db, id);
  const to = String(target || "").trim().toUpperCase();
  if (expectedVersion > 0 && ord.version !== expectedVersion) {
    throw new HttpError(409, "version conflict: record was modified by another station");
  }
  if (!canTransition(ord.status, to)) {
    throw new HttpError(400, `invalid order state transition: ${ord.status} -> ${to}`);
  }
  if (to === "COMPLETED" && ord.payment_status !== "PAID") {
    throw new HttpError(400, "order must be paid before completion");
  }

  const now = nowUTC();
  const packingAt = to === "PACKING" && !ord.packing_at ? now : ord.packing_at;
  const readyAt = to === "READY" && !ord.ready_at ? now : ord.ready_at;
  const completedAt = to === "COMPLETED" ? now : ord.completed_at;
  const voidReason = to === "CANCELLED" || to === "ABANDONED" ? sanitizePlainText(reason, 240) : ord.void_reason;
  const assignedPacker = to === "PACKING" && !ord.assigned_packer && actor.trim() ? sanitizePlainText(actor, 48) : (ord.assigned_packer || "");
  const assignedAt = to === "PACKING" && !ord.assigned_packer && actor.trim() ? now : (ord.assigned_at || "");
  const abandonedAt = to === "ABANDONED" ? now : (ord.abandoned_at || "");
  const exceptionType = to === "ABANDONED" ? (ord.exception_type || "ABANDONED") : (ord.exception_type || "");

  const upd = await db
    .prepare(
      `UPDATE orders
       SET status = ?, packing_at = ?, ready_at = ?, completed_at = ?, void_reason = ?,
           assigned_packer = ?, assigned_at = ?, abandoned_at = ?, exception_type = ?,
           version = version + 1, updated_at = ?
       WHERE id = ? AND version = ?;`
    )
    .bind(to, packingAt, readyAt, completedAt, voidReason, assignedPacker, assignedAt, abandonedAt, exceptionType, now, ord.id, ord.version)
    .run();
  if (!upd.meta.changes) {
    throw new HttpError(409, "version conflict: record was modified by another station");
  }

  const postStmts: D1PreparedStatement[] = [];
  if (to === "CANCELLED" || to === "ABANDONED") {
    for (const it of ord.items) {
      postStmts.push(
        db
          .prepare("UPDATE products SET stock_milli = stock_milli + ?, updated_at = ? WHERE id = ?;")
          .bind(it.qty_milli, now, it.product_id)
      );
    }
  }
  let detail = `${ord.status} -> ${to}`;
  if (voidReason) detail += ` reason=${voidReason}`;
  postStmts.push(
    db
      .prepare("INSERT INTO audit_events (order_id, action, actor, detail, created_at) VALUES (?, 'STATUS_CHANGED', ?, ?, ?);")
      .bind(ord.id, normalizeActor(actor, "station"), detail, now)
  );
  await db.batch(postStmts);
  return getOrder(db, ord.id);
}

export async function updateOrderItemWeight(
  db: D1Database,
  orderId: number,
  itemId: number,
  newQtyMilli: number,
  expectedVersion: number,
  actor: string
): Promise<Order> {
  const qty = Math.trunc(Number(newQtyMilli));
  if (!Number.isSafeInteger(qty) || qty <= 0 || qty > MAX_QTY_MILLI) {
    throw new HttpError(400, "weight/quantity must be > 0");
  }

  const ord = await getOrder(db, orderId);
  if (expectedVersion > 0 && ord.version !== expectedVersion) {
    throw new HttpError(409, "version conflict: record was modified by another station");
  }
  if (ord.status !== "QUEUED" && ord.status !== "PACKING") {
    throw new HttpError(400, "weights can only be adjusted while QUEUED or PACKING");
  }

  const idx = ord.items.findIndex((it) => it.id === itemId);
  if (idx < 0) throw new HttpError(404, "order item not found");

  const oldQty = ord.items[idx].qty_milli;
  const newLineTotal = computeLineTotalCents(ord.items[idx].unit_price_cents, qty);
  const nextItems = ord.items.map((it, i) =>
    i === idx ? { ...it, qty_milli: qty, line_total_cents: newLineTotal } : it
  );
  const totals = computeOrderTotals(nextItems, ord.discount_type, ord.discount_value, ord.tax_rate_bps);

  let newChange = ord.change_cents;
  if (ord.payment_status === "PAID") {
    if (totals.total_cents > ord.amount_tendered_cents) {
      throw new HttpError(400, "adjusted weight total exceeds prepaid tender; void or adjust order");
    }
    newChange = ord.amount_tendered_cents - totals.total_cents;
  }

  const now = nowUTC();
  const upd = await db
    .prepare(
      `UPDATE orders
       SET subtotal_cents = ?, discount_cents = ?, tax_cents = ?, total_cents = ?,
           change_cents = ?, version = version + 1, updated_at = ?
       WHERE id = ? AND version = ?;`
    )
    .bind(
      totals.subtotal_cents,
      totals.discount_cents,
      totals.tax_cents,
      totals.total_cents,
      newChange,
      now,
      ord.id,
      ord.version
    )
    .run();
  if (!upd.meta.changes) {
    throw new HttpError(409, "version conflict: record was modified by another station");
  }

  const delta = qty - oldQty;
  const stmts: D1PreparedStatement[] = [
    db
      .prepare("UPDATE order_items SET qty_milli = ?, line_total_cents = ?, weight_verified = 1 WHERE id = ? AND order_id = ?;")
      .bind(qty, newLineTotal, itemId, orderId),
  ];
  if (delta !== 0) {
    stmts.push(
      db
        .prepare("UPDATE products SET stock_milli = stock_milli - ?, updated_at = ? WHERE id = ?;")
        .bind(delta, now, ord.items[idx].product_id)
    );
  }
  const detail = `item=${ord.items[idx].sku} qty_milli ${oldQty} -> ${qty} total_cents=${totals.total_cents}`;
  stmts.push(
    db
      .prepare("INSERT INTO audit_events (order_id, action, actor, detail, created_at) VALUES (?, 'WEIGHT_ADJUSTED', ?, ?, ?);")
      .bind(ord.id, normalizeActor(actor, "packing-bay"), detail, now)
  );
  await db.batch(stmts);
  return getOrder(db, ord.id);
}

export async function payOrder(
  db: D1Database,
  id: number,
  input: {
    expected_version?: number;
    payment_method: string;
    payment_ref?: string;
    amount_tendered_cents?: number;
    complete_after_pay?: boolean;
    actor?: string;
  }
): Promise<Order> {
  const method = validatePaymentMethod(input.payment_method);
  const ord = await getOrder(db, id);
  const expectedVer = Math.trunc(Number(input.expected_version) || 0);
  if (expectedVer > 0 && ord.version !== expectedVer) {
    throw new HttpError(409, "version conflict: record was modified by another station");
  }
  if (ord.status === "CANCELLED" || ord.status === "VOIDED" || ord.status === "ABANDONED") {
    throw new HttpError(400, `cannot settle ${ord.status} order`);
  }

  let tendered = Math.trunc(Number(input.amount_tendered_cents) || 0);
  if (method !== "CASH" && tendered === 0) tendered = ord.total_cents;
  if (tendered < ord.total_cents) {
    throw new HttpError(400, "amount tendered is less than order total");
  }
  const change = tendered - ord.total_cents;
  const now = nowUTC();
  const nextStatus = input.complete_after_pay ? "COMPLETED" : ord.status;
  const completedAt = input.complete_after_pay ? now : ord.completed_at;
  const payRef = sanitizePlainText(input.payment_ref, 80);
  const actorName = normalizeActor(input.actor, "pickup-window");

  const upd = await db
    .prepare(
      `UPDATE orders
       SET status = ?, payment_status = 'PAID', payment_method = ?, payment_ref = ?,
           amount_tendered_cents = ?, change_cents = ?, completed_at = ?,
           version = version + 1, updated_at = ?
       WHERE id = ? AND version = ?;`
    )
    .bind(nextStatus, method, payRef, tendered, change, completedAt, now, ord.id, ord.version)
    .run();
  if (!upd.meta.changes) {
    throw new HttpError(409, "version conflict: record was modified by another station");
  }

  const detail = `method=${method} tendered=${tendered} change=${change} status=${nextStatus}`;
  await db.batch([
    db
      .prepare(
        `INSERT OR IGNORE INTO payment_transactions (
           order_id, business_date, idempotency_key, provider, payment_method, status,
           amount_cents, refunded_cents, currency, amount_tendered_cents, change_cents,
           provider_reference, paid_at, created_by, created_at, updated_at
         ) VALUES (?, ?, ?, ?, ?, 'PAID', ?, 0, 'PHP', ?, ?, ?, ?, ?, ?, ?);`
      )
      .bind(
        ord.id,
        ord.business_date,
        `order-pay-${ord.id}-v${ord.version}`,
        method === "CASH" || method === "VOUCHER" ? "cash" : "counter",
        method,
        ord.total_cents,
        tendered,
        change,
        payRef || `COUNTER-${ord.id}`,
        now,
        actorName,
        now,
        now
      ),
    db
      .prepare("INSERT INTO audit_events (order_id, action, actor, detail, created_at) VALUES (?, 'PAYMENT_SETTLED', ?, ?, ?);")
      .bind(ord.id, actorName, detail, now),
  ]);
  return getOrder(db, ord.id);
}

export async function voidOrder(
  db: D1Database,
  id: number,
  expectedVersion: number,
  reason: string,
  actor: string
): Promise<Order> {
  const cleanReason = sanitizePlainText(reason, 240);
  if (!cleanReason) throw new HttpError(400, "void reason is required");

  const ord = await getOrder(db, id);
  if (expectedVersion > 0 && ord.version !== expectedVersion) {
    throw new HttpError(409, "version conflict: record was modified by another station");
  }
  if (ord.status === "CANCELLED" || ord.status === "VOIDED") {
    throw new HttpError(400, `order is already ${ord.status}`);
  }
  const nextStatus = ord.status === "COMPLETED" ? "VOIDED" : "CANCELLED";
  const nextPayStatus = ord.payment_status === "PAID" ? "REFUNDED" : ord.payment_status;
  const now = nowUTC();

  const upd = await db
    .prepare(
      `UPDATE orders
       SET status = ?, payment_status = ?, void_reason = ?,
           version = version + 1, updated_at = ?
       WHERE id = ? AND version = ?;`
    )
    .bind(nextStatus, nextPayStatus, cleanReason, now, ord.id, ord.version)
    .run();
  if (!upd.meta.changes) {
    throw new HttpError(409, "version conflict: record was modified by another station");
  }

  const stmts: D1PreparedStatement[] = [];
  for (const it of ord.items) {
    stmts.push(
      db
        .prepare("UPDATE products SET stock_milli = stock_milli + ?, updated_at = ? WHERE id = ?;")
        .bind(it.qty_milli, now, it.product_id)
    );
  }
  stmts.push(
    db
      .prepare("INSERT INTO audit_events (order_id, action, actor, detail, created_at) VALUES (?, ?, ?, ?, ?);")
      .bind(ord.id, `ORDER_${nextStatus}`, normalizeActor(actor, "supervisor"), cleanReason, now)
  );
  await db.batch(stmts);
  return getOrder(db, ord.id);
}

export async function listAudit(db: D1Database, orderId: number): Promise<AuditEvent[]> {
  const res = await db
    .prepare("SELECT id, order_id, action, actor, detail, created_at FROM audit_events WHERE order_id = ? ORDER BY id ASC;")
    .bind(orderId)
    .all<AuditEvent>();
  return res.results || [];
}

export async function dailyReport(db: D1Database, dateStr: string) {
  const bizDate = dateStr || businessDateUTC();
  const [ordRes, topRes] = await db.batch([
    db
      .prepare(
        `SELECT status, payment_status, payment_method, subtotal_cents, discount_cents, tax_cents, total_cents
         FROM orders WHERE business_date = ?;`
      )
      .bind(bizDate),
    db
      .prepare(
        `SELECT oi.sku, oi.product_name, oi.unit, SUM(oi.qty_milli) AS qty_milli, SUM(oi.line_total_cents) AS revenue_cents
         FROM order_items oi
         JOIN orders o ON o.id = oi.order_id
         WHERE o.business_date = ? AND o.status = 'COMPLETED'
         GROUP BY oi.sku, oi.product_name, oi.unit
         ORDER BY revenue_cents DESC
         LIMIT 15;`
      )
      .bind(bizDate),
  ]);

  const rep = {
    business_date: bizDate,
    total_orders: 0,
    completed_orders: 0,
    active_orders: 0,
    cancelled_orders: 0,
    voided_orders: 0,
    abandoned_orders: 0,
    gross_sales_cents: 0,
    discounts_cents: 0,
    tax_cents: 0,
    net_sales_cents: 0,
    voided_sales_cents: 0,
    by_payment_method: {} as Record<string, number>,
    top_products: (topRes.results || []) as {
      sku: string;
      product_name: string;
      unit: string;
      qty_milli: number;
      revenue_cents: number;
    }[],
  };

  for (const r of (ordRes.results || []) as {
    status: string;
    payment_status: string;
    payment_method: string;
    subtotal_cents: number;
    discount_cents: number;
    tax_cents: number;
    total_cents: number;
  }[]) {
    rep.total_orders++;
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
    } else if (r.status === "QUEUED" || r.status === "PACKING" || r.status === "READY") {
      rep.active_orders++;
      if (r.payment_status === "PAID" && r.payment_method) {
        rep.by_payment_method[r.payment_method] = (rep.by_payment_method[r.payment_method] || 0) + total;
      }
    } else if (r.status === "CANCELLED") {
      rep.cancelled_orders++;
    } else if (r.status === "VOIDED") {
      rep.voided_orders++;
      rep.voided_sales_cents += total;
    } else if (r.status === "ABANDONED") {
      rep.abandoned_orders++;
    }
  }
  return rep;
}

// ==========================================================================
// Android Customer Preorder — Least-Privilege Creation & Token Tracking
// ==========================================================================
function toPreorderTrackView(o: Order, includeToken: boolean) {
  return {
    id: o.id,
    queue_number: o.queue_number,
    claim_code: o.claim_code,
    ...(includeToken && o.tracker_token ? { tracker_token: o.tracker_token } : {}),
    customer_name: o.customer_name,
    vehicle_tag: o.vehicle_tag,
    pickup_slot: o.pickup_slot,
    status: o.status,
    payment_status: o.payment_status,
    payment_method: o.payment_method,
    subtotal_cents: o.subtotal_cents,
    discount_cents: o.discount_cents,
    tax_cents: o.tax_cents,
    total_cents: o.total_cents,
    ...(o.void_reason ? { void_reason: o.void_reason } : {}),
    created_at: o.created_at,
    updated_at: o.updated_at,
    items: o.items,
  };
}

export async function createPreorder(
  db: D1Database,
  input: {
    client_request_id?: string;
    customer_name?: string;
    customer_phone?: string;
    vehicle_tag?: string;
    pickup_slot?: string;
    payment_preferred?: string;
    notes?: string;
    items: { product_id: number; qty_milli: number; notes?: string }[];
  }
) {
  const settings = await getSettings(db);
  if (!settings.preorders_enabled) {
    throw new HttpError(503, "customer preorders are currently disabled");
  }

  const reqId = String(input.client_request_id || "").trim();
  if (reqId) {
    const existing = await getOrderByRequestId(db, reqId, true);
    if (existing) return { view: toPreorderTrackView(existing, true), created: false };
  }

  const customerName = sanitizePlainText(input.customer_name, 80);
  if (!customerName) throw new HttpError(400, "customer_name is required");
  const rawItems = Array.isArray(input.items) ? input.items : [];
  if (!rawItems.length || rawItems.length > 50) {
    throw new HttpError(400, "preorder requires 1..50 items");
  }

  const customerPhone = sanitizePlainText(input.customer_phone, 32);
  const vehicleTag = sanitizePlainText(input.vehicle_tag, 80);
  const notes = sanitizePlainText(input.notes, 400);
  const pickupSlot =
    sanitizePlainText(input.pickup_slot, 48) || settings.pickup_slots[0] || "ASAP";

  let payPref = "CASH";
  try {
    if (input.payment_preferred) payPref = validatePaymentMethod(input.payment_preferred);
  } catch {
    payPref = "CASH";
  }

  const uniqueIds = [...new Set(rawItems.map((it) => Math.trunc(Number(it.product_id))))];
  if (uniqueIds.some((id) => !Number.isSafeInteger(id) || id <= 0)) {
    throw new HttpError(400, "invalid product_id");
  }
  const ph = uniqueIds.map(() => "?").join(",");
  const prodRes = await db
    .prepare(`SELECT id, sku, name, unit, price_cents, cost_cents, weighted, stock_milli, hold_milli, active FROM products WHERE id IN (${ph});`)
    .bind(...uniqueIds)
    .all<{
      id: number;
      sku: string;
      name: string;
      unit: string;
      price_cents: number;
      cost_cents: number;
      weighted: number;
      stock_milli: number;
      hold_milli: number;
      active: number;
    }>();

  const prodMap = new Map((prodRes.results || []).map((r) => [Number(r.id), r]));
  const cumulativePreQty = new Map<number, number>();
  const items = rawItems.map((spec) => {
    const pid = Math.trunc(Number(spec.product_id));
    const qtyMilli = Math.trunc(Number(spec.qty_milli));
    const prod = prodMap.get(pid);
    if (!prod) throw new HttpError(404, `product ${pid} not found`);
    if (Number(prod.active) === 0) throw new HttpError(400, `${prod.name} is unavailable`);
    const nextTotalQty = (cumulativePreQty.get(pid) || 0) + qtyMilli;
    cumulativePreQty.set(pid, nextTotalQty);
    const avail = Number(prod.stock_milli) - Number(prod.hold_milli || 0);
    if (avail < nextTotalQty) {
      throw new HttpError(409, `item is currently out of stock: ${prod.name}`);
    }
    const lineTotal = computeLineTotalCents(Number(prod.price_cents), qtyMilli);
    return {
      product_id: pid,
      sku: prod.sku,
      product_name: prod.name,
      unit: prod.unit,
      weighted: Number(prod.weighted) !== 0,
      unit_price_cents: Number(prod.price_cents),
      unit_cost_cents: Number(prod.cost_cents || 0),
      qty_milli: qtyMilli,
      line_total_cents: lineTotal,
      notes: sanitizePlainText(spec.notes, 120),
    };
  });

  const now = nowUTC();
  // Atomic oversell guard: deduct stock with `(stock_milli - hold_milli) >= qty_milli`; roll back if any fails
  const reserved: { product_id: number; qty_milli: number }[] = [];
  for (const it of items) {
    const dec = await db
      .prepare("UPDATE products SET stock_milli = stock_milli - ?, updated_at = ? WHERE id = ? AND active = 1 AND (stock_milli - hold_milli) >= ?;")
      .bind(it.qty_milli, now, it.product_id, it.qty_milli)
      .run();
    if (!dec.meta.changes) {
      if (reserved.length) {
        await db.batch(
          reserved.map((r) =>
            db
              .prepare("UPDATE products SET stock_milli = stock_milli + ?, updated_at = ? WHERE id = ?;")
              .bind(r.qty_milli, now, r.product_id)
          )
        );
      }
      throw new HttpError(409, `item is currently out of stock: ${it.product_name}`);
    }
    reserved.push({ product_id: it.product_id, qty_milli: it.qty_milli });
  }

  const totals = computeOrderTotals(items, "NONE", 0, settings.tax_rate_bps);
  const bizDate = businessDateUTC();
  const queueNumber = await allocateQueueNumber(db, bizDate);
  const claimCode = generateClaimCode();
  const trackerToken = generateTrackerToken();

  let orderId: number;
  try {
    const ins = await db
      .prepare(
        `INSERT INTO orders (
           queue_number, business_date, client_request_id,
           source, customer_name, customer_phone, pickup_slot, claim_code, tracker_token,
           lane, vehicle_tag, notes,
           status, payment_status, payment_method, payment_ref,
           subtotal_cents, discount_type, discount_value, discount_cents,
           tax_rate_bps, tax_cents, total_cents, amount_tendered_cents, change_cents,
           void_reason, version, created_at, updated_at, packing_at, ready_at, completed_at
         ) VALUES (?, ?, ?, 'PREORDER', ?, ?, ?, ?, ?, 'Preorder', ?, ?, 'PREORDER', 'UNPAID', ?, '', ?, 'NONE', 0, 0, ?, ?, ?, 0, 0, '', 1, ?, ?, '', '', '');`
      )
      .bind(
        queueNumber,
        bizDate,
        reqId || null,
        customerName,
        customerPhone,
        pickupSlot,
        claimCode,
        trackerToken,
        vehicleTag,
        notes,
        payPref,
        totals.subtotal_cents,
        settings.tax_rate_bps,
        totals.tax_cents,
        totals.total_cents,
        now,
        now
      )
      .run();
    orderId = Number(ins.meta.last_row_id);
  } catch (err) {
    // Restore reserved stock on failure or duplicate idempotent replay
    await db.batch(
      reserved.map((r) =>
        db
          .prepare("UPDATE products SET stock_milli = stock_milli + ?, updated_at = ? WHERE id = ?;")
          .bind(r.qty_milli, now, r.product_id)
      )
    );
    if (reqId) {
      const existing = await getOrderByRequestId(db, reqId, true);
      if (existing) return { view: toPreorderTrackView(existing, true), created: false };
    }
    throw err;
  }

  const detail = `claim=${claimCode} customer=${customerName} slot=${pickupSlot} pref=${payPref} total_cents=${totals.total_cents}`;
  try {
    await db.batch([
      ...items.map((it) =>
        db
          .prepare(
            `INSERT INTO order_items (
               order_id, product_id, sku, product_name, unit, weighted, unit_price_cents, unit_cost_cents,
               ordered_qty_milli, qty_milli, weight_verified, line_total_cents, notes
             ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);`
          )
          .bind(
            orderId,
            it.product_id,
            it.sku,
            it.product_name,
            it.unit,
            it.weighted ? 1 : 0,
            it.unit_price_cents,
            it.unit_cost_cents,
            it.qty_milli,
            it.qty_milli,
            it.weighted ? 0 : 1,
            it.line_total_cents,
            it.notes
          )
      ),
      db
        .prepare("INSERT INTO audit_events (order_id, action, actor, detail, created_at) VALUES (?, 'PREORDER_RECEIVED', 'android-customer', ?, ?);")
        .bind(orderId, detail, now),
    ]);
  } catch (err) {
    await db
      .batch([
        db.prepare("DELETE FROM orders WHERE id = ?;").bind(orderId),
        ...reserved.map((r) =>
          db
            .prepare("UPDATE products SET stock_milli = stock_milli + ?, updated_at = ? WHERE id = ?;")
            .bind(r.qty_milli, now, r.product_id)
        ),
      ])
      .catch(() => {});
    throw err;
  }

  const saved = await getOrder(db, orderId, true);
  return { view: toPreorderTrackView(saved, true), created: true };
}

export async function getPreorderByToken(db: D1Database, orderId: number, token: string) {
  const clean = String(token || "").trim();
  if (!clean) throw new HttpError(403, "invalid or missing order tracker token");
  const ord = await getOrder(db, orderId, true);
  if (!ord.tracker_token || !constantTimeEqualStrings(clean, ord.tracker_token)) {
    throw new HttpError(403, "invalid or missing order tracker token");
  }
  return toPreorderTrackView(ord, false);
}

const DEFAULT_PAYMENT_QR_IMAGE = "/assets/gcash-qr-default.jpg";
const MAX_PAYMENT_QR_DATA_LEN = 650000;

export interface PaymentQRConfig {
  enabled: boolean;
  provider_label: string;
  account_name: string;
  mobile_mask: string;
  instructions: string;
  test_payment_enabled: boolean;
  custom_qr_data_url?: string;
  image_url: string;
  default_image_url: string;
  has_custom_image: boolean;
  updated_at: string;
}

export async function getPaymentQRConfig(db: D1Database): Promise<PaymentQRConfig> {
  const cfg = {
    enabled: true,
    provider_label: "GCash / InstaPay QR Ph",
    account_name: "MA***U D.",
    mobile_mask: "+63 945 889 ••••",
    instructions:
      "Scan with GCash, Maya, or any InstaPay app and enter the exact Order Total. Enter your GCash Ref # below, or tap Test Payment when demo mode is enabled.",
    test_payment_enabled: true,
    custom_qr_data_url: "",
    updated_at: "",
  };
  const rows = await db
    .prepare("SELECT key, value FROM settings WHERE key LIKE 'pay_qr_%';")
    .all<{ key: string; value: string }>();
  for (const r of rows.results || []) {
    switch (r.key) {
      case "pay_qr_enabled":
        cfg.enabled = r.value === "1" || r.value.toLowerCase() === "true";
        break;
      case "pay_qr_provider_label":
        if (r.value.trim()) cfg.provider_label = r.value;
        break;
      case "pay_qr_account_name":
        cfg.account_name = r.value;
        break;
      case "pay_qr_mobile_mask":
        cfg.mobile_mask = r.value;
        break;
      case "pay_qr_instructions":
        cfg.instructions = r.value;
        break;
      case "pay_qr_test_enabled":
        cfg.test_payment_enabled = r.value === "1" || r.value.toLowerCase() === "true";
        break;
      case "pay_qr_custom_data_url":
        cfg.custom_qr_data_url = r.value;
        break;
      case "pay_qr_updated_at":
        cfg.updated_at = r.value;
        break;
    }
  }
  const custom = cfg.custom_qr_data_url.trim();
  return {
    enabled: cfg.enabled,
    provider_label: cfg.provider_label,
    account_name: cfg.account_name,
    mobile_mask: cfg.mobile_mask,
    instructions: cfg.instructions,
    test_payment_enabled: cfg.test_payment_enabled,
    image_url: custom || DEFAULT_PAYMENT_QR_IMAGE,
    default_image_url: DEFAULT_PAYMENT_QR_IMAGE,
    has_custom_image: Boolean(custom),
    updated_at: cfg.updated_at,
  };
}

export async function savePaymentQRConfig(
  db: D1Database,
  inCfg: {
    enabled?: boolean;
    provider_label?: string;
    account_name?: string;
    mobile_mask?: string;
    instructions?: string;
    test_payment_enabled?: boolean;
    custom_qr_data_url?: string;
    clear_custom_image?: boolean;
  }
): Promise<PaymentQRConfig> {
  const prev = await getPaymentQRConfig(db);
  const provider_label = String(inCfg.provider_label ?? prev.provider_label).trim().slice(0, 64) || "GCash / InstaPay QR Ph";
  const account_name = String(inCfg.account_name ?? prev.account_name).trim().slice(0, 64);
  const mobile_mask = String(inCfg.mobile_mask ?? prev.mobile_mask).trim().slice(0, 48);
  const instructions = String(inCfg.instructions ?? prev.instructions).trim().slice(0, 320);
  const enabled = inCfg.enabled !== undefined ? Boolean(inCfg.enabled) : prev.enabled;
  const test_payment_enabled =
    inCfg.test_payment_enabled !== undefined ? Boolean(inCfg.test_payment_enabled) : prev.test_payment_enabled;

  let custom = "";
  if (!inCfg.clear_custom_image) {
    const incoming = String(inCfg.custom_qr_data_url || "").trim();
    if (incoming) {
      if (incoming.length > MAX_PAYMENT_QR_DATA_LEN) {
        throw new HttpError(400, "uploaded QR image is too large (max ~450 KB)");
      }
      const valid =
        incoming.startsWith("data:image/png;base64,") ||
        incoming.startsWith("data:image/jpeg;base64,") ||
        incoming.startsWith("data:image/webp;base64,");
      if (!valid) {
        throw new HttpError(400, "custom QR image must be a base64 PNG, JPEG, or WebP data URL");
      }
      custom = incoming;
    } else if (prev.has_custom_image) {
      custom = prev.image_url;
    }
  }

  const now = nowUTC();
  const pairs: Array<[string, string]> = [
    ["pay_qr_enabled", String(enabled)],
    ["pay_qr_provider_label", provider_label],
    ["pay_qr_account_name", account_name],
    ["pay_qr_mobile_mask", mobile_mask],
    ["pay_qr_instructions", instructions],
    ["pay_qr_test_enabled", String(test_payment_enabled)],
    ["pay_qr_custom_data_url", custom],
    ["pay_qr_updated_at", now],
  ];
  await db.batch(
    pairs.map(([k, v]) =>
      db
        .prepare("INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value;")
        .bind(k, v)
    )
  );
  return getPaymentQRConfig(db);
}

export async function resetPaymentQRImage(db: D1Database): Promise<PaymentQRConfig> {
  return savePaymentQRConfig(db, { clear_custom_image: true });
}

export async function markPreorderTestPaid(
  db: D1Database,
  orderId: number,
  token: string,
  refNote?: string
) {
  const qrCfg = await getPaymentQRConfig(db);
  if (!qrCfg.test_payment_enabled) {
    throw new HttpError(403, "test payment mode is disabled in GCash QR settings");
  }
  const clean = String(token || "").trim();
  if (!clean) throw new HttpError(403, "invalid or missing order tracker token");
  const ord = await getOrder(db, orderId, true);
  if (!ord.tracker_token || !constantTimeEqualStrings(clean, ord.tracker_token)) {
    throw new HttpError(403, "invalid or missing order tracker token");
  }
  if (ord.status === "CANCELLED" || ord.status === "VOIDED") {
    throw new HttpError(409, "cannot pay a cancelled or voided order");
  }
  if (ord.payment_status === "PAID") {
    return toPreorderTrackView(ord, false);
  }
  let cleanRef = String(refNote || "").trim().slice(0, 48);
  if (!cleanRef || !cleanRef.toUpperCase().startsWith("TEST-")) {
    cleanRef = `TEST-GCASH-${Date.now().toString().slice(-6)}`;
  }
  const now = nowUTC();
  const upd = await db
    .prepare(
      `UPDATE orders
       SET payment_status = 'PAID', payment_method = 'GCASH', payment_ref = ?,
           amount_tendered_cents = total_cents, change_cents = 0,
           version = version + 1, updated_at = ?
       WHERE id = ? AND version = ?;`
    )
    .bind(cleanRef, now, ord.id, ord.version)
    .run();
  if ((upd.meta?.changes || 0) === 0) {
    throw new HttpError(409, "order was modified by another station");
  }
  await db
    .prepare("INSERT INTO audit_events (order_id, action, actor, detail, created_at) VALUES (?, ?, ?, ?, ?);")
    .bind(ord.id, "PREORDER_TEST_PAID", "online-test-pay", `method=GCASH ref=${cleanRef} amount_cents=${ord.total_cents} (SANDBOX TEST PAYMENT)`, now)
    .run();
  const saved = await getOrder(db, ord.id, true);
  return toPreorderTrackView(saved, false);
}

// ==========================================================================
// Customizable Launch Splash Screen (Ads, Notifications & Reminders)
// ==========================================================================
export interface SplashConfig {
  enabled: boolean;
  badge: string;
  title: string;
  subtitle: string;
  notification_text: string;
  reminders: string[];
  cta_label: string;
  duration_sec: number;
  show_on_online: boolean;
  show_on_kiosk: boolean;
  show_on_staff: boolean;
  image_url: string;
  has_custom_image: boolean;
  updated_at: string;
}

const DEFAULT_SPLASH_REMINDERS = [
  "Keep your Pickup Code (AG-XXXX) ready at the Drive-Thru Window",
  "Weighted produce & meat (kg) adjust to exact packed scale weight",
  "Tap Open GCash App to save our QR to Gallery & copy exact order total",
];

export async function getSplashConfig(db: D1Database): Promise<SplashConfig> {
  const cfg = {
    enabled: true,
    badge: "FRESH HARVEST PROMO",
    title: "Welcome to Agri Drive Thru!",
    subtitle: "Fresh farm produce, Benguet veggies, rice & quality meat — packed fast for your drive-thru pickup.",
    notification_text: "Same-day Drive-Thru Pickup open daily · Pay via GCash QR or Cash at Window",
    reminders: [...DEFAULT_SPLASH_REMINDERS],
    cta_label: "Start Ordering →",
    duration_sec: 5,
    show_on_online: true,
    show_on_kiosk: true,
    show_on_staff: true,
    custom_image: "",
    updated_at: "",
  };
  const rows = await db
    .prepare("SELECT key, value FROM settings WHERE key LIKE 'splash_%';")
    .all<{ key: string; value: string }>();
  for (const r of rows.results || []) {
    switch (r.key) {
      case "splash_enabled":
        cfg.enabled = r.value === "1" || r.value.toLowerCase() === "true";
        break;
      case "splash_badge":
        if (r.value.trim()) cfg.badge = r.value;
        break;
      case "splash_title":
        if (r.value.trim()) cfg.title = r.value;
        break;
      case "splash_subtitle":
        cfg.subtitle = r.value;
        break;
      case "splash_notification":
        cfg.notification_text = r.value;
        break;
      case "splash_reminders_json":
        try {
          const parsed = JSON.parse(r.value);
          if (Array.isArray(parsed)) cfg.reminders = parsed.map((x) => String(x || "").trim()).filter(Boolean).slice(0, 6);
        } catch {}
        break;
      case "splash_cta_label":
        if (r.value.trim()) cfg.cta_label = r.value;
        break;
      case "splash_duration_sec": {
        const n = parseInt(r.value, 10);
        if (Number.isFinite(n) && n > 0) cfg.duration_sec = Math.max(2, Math.min(20, n));
        break;
      }
      case "splash_show_online":
        cfg.show_on_online = r.value === "1" || r.value.toLowerCase() === "true";
        break;
      case "splash_show_kiosk":
        cfg.show_on_kiosk = r.value === "1" || r.value.toLowerCase() === "true";
        break;
      case "splash_show_staff":
        cfg.show_on_staff = r.value === "1" || r.value.toLowerCase() === "true";
        break;
      case "splash_custom_image":
        cfg.custom_image = r.value;
        break;
      case "splash_updated_at":
        cfg.updated_at = r.value;
        break;
    }
  }
  const custom = cfg.custom_image.trim();
  return {
    enabled: cfg.enabled,
    badge: cfg.badge,
    title: cfg.title,
    subtitle: cfg.subtitle,
    notification_text: cfg.notification_text,
    reminders: cfg.reminders,
    cta_label: cfg.cta_label,
    duration_sec: cfg.duration_sec,
    show_on_online: cfg.show_on_online,
    show_on_kiosk: cfg.show_on_kiosk,
    show_on_staff: cfg.show_on_staff,
    image_url: custom,
    has_custom_image: Boolean(custom),
    updated_at: cfg.updated_at,
  };
}

export async function saveSplashConfig(
  db: D1Database,
  inCfg: {
    enabled?: boolean;
    badge?: string;
    title?: string;
    subtitle?: string;
    notification_text?: string;
    reminders?: string[];
    cta_label?: string;
    duration_sec?: number;
    show_on_online?: boolean;
    show_on_kiosk?: boolean;
    show_on_staff?: boolean;
    custom_image_data_url?: string;
    clear_custom_image?: boolean;
  }
): Promise<SplashConfig> {
  const prev = await getSplashConfig(db);
  const enabled = inCfg.enabled !== undefined ? Boolean(inCfg.enabled) : prev.enabled;
  const badge = String(inCfg.badge ?? prev.badge).trim().slice(0, 36) || "ANNOUNCEMENT";
  const title = String(inCfg.title ?? prev.title).trim().slice(0, 90) || "Welcome to Agri Drive Thru!";
  const subtitle = String(inCfg.subtitle ?? prev.subtitle).trim().slice(0, 240);
  const notification_text = String(inCfg.notification_text ?? prev.notification_text).trim().slice(0, 180);
  const cta_label = String(inCfg.cta_label ?? prev.cta_label).trim().slice(0, 32) || "Continue →";
  const duration_sec = Math.max(2, Math.min(20, Math.round(Number(inCfg.duration_sec ?? prev.duration_sec) || 5)));
  const show_on_online = inCfg.show_on_online !== undefined ? Boolean(inCfg.show_on_online) : prev.show_on_online;
  const show_on_kiosk = inCfg.show_on_kiosk !== undefined ? Boolean(inCfg.show_on_kiosk) : prev.show_on_kiosk;
  const show_on_staff = inCfg.show_on_staff !== undefined ? Boolean(inCfg.show_on_staff) : prev.show_on_staff;
  const reminders = Array.isArray(inCfg.reminders)
    ? inCfg.reminders.map((r) => String(r || "").trim().slice(0, 140)).filter(Boolean).slice(0, 6)
    : prev.reminders;

  let custom = "";
  if (!inCfg.clear_custom_image) {
    const incoming = String(inCfg.custom_image_data_url || "").trim();
    if (incoming) {
      if (incoming.length > MAX_PAYMENT_QR_DATA_LEN) {
        throw new HttpError(400, "uploaded splash banner image is too large (max ~450 KB)");
      }
      const valid =
        incoming.startsWith("data:image/png;base64,") ||
        incoming.startsWith("data:image/jpeg;base64,") ||
        incoming.startsWith("data:image/webp;base64,");
      if (!valid) {
        throw new HttpError(400, "splash banner image must be PNG, JPEG, or WebP data URL");
      }
      custom = incoming;
    } else if (prev.has_custom_image) {
      custom = prev.image_url;
    }
  }

  const now = nowUTC();
  const pairs: Array<[string, string]> = [
    ["splash_enabled", String(enabled)],
    ["splash_badge", badge],
    ["splash_title", title],
    ["splash_subtitle", subtitle],
    ["splash_notification", notification_text],
    ["splash_reminders_json", JSON.stringify(reminders)],
    ["splash_cta_label", cta_label],
    ["splash_duration_sec", String(duration_sec)],
    ["splash_show_online", String(show_on_online)],
    ["splash_show_kiosk", String(show_on_kiosk)],
    ["splash_show_staff", String(show_on_staff)],
    ["splash_custom_image", custom],
    ["splash_updated_at", now],
  ];
  await db.batch(
    pairs.map(([k, v]) =>
      db
        .prepare("INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value;")
        .bind(k, v)
    )
  );
  return getSplashConfig(db);
}

export async function resetSplashConfig(db: D1Database): Promise<SplashConfig> {
  return saveSplashConfig(db, {
    enabled: true,
    badge: "FRESH HARVEST PROMO",
    title: "Welcome to Agri Drive Thru!",
    subtitle: "Fresh farm produce, Benguet veggies, rice & quality meat — packed fast for your drive-thru pickup.",
    notification_text: "Same-day Drive-Thru Pickup open daily · Pay via GCash QR or Cash at Window",
    reminders: [...DEFAULT_SPLASH_REMINDERS],
    cta_label: "Start Ordering →",
    duration_sec: 5,
    show_on_online: true,
    show_on_kiosk: true,
    show_on_staff: true,
    clear_custom_image: true,
  });
}

// Least-privilege customer queue display projection (zero PII / financials)
export async function listDisplayQueue(db: D1Database) {
  const res = await db
    .prepare(
      `SELECT queue_number, lane, vehicle_tag, status, updated_at
       FROM orders
       WHERE status IN ('QUEUED', 'PACKING', 'READY')
       ORDER BY id ASC
       LIMIT 60;`
    )
    .all<{
      queue_number: string;
      lane: string;
      vehicle_tag: string;
      status: string;
      updated_at: string;
    }>();
  return (res.results || []).map((r) => ({
    queue_number: r.queue_number,
    lane: r.lane,
    vehicle_tag: r.vehicle_tag,
    status: r.status,
    updated_at: r.updated_at,
  }));
}

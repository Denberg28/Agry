// Worker — Phase 3 Drive-Through Operations & Cashier Shift Cash Drawer Reconciliation
// Full parity with internal/store/operations.go and internal/api/operations.go.

import {
  canTransition,
  computeOrderControlCode,
  formatSINumber,
  MAX_PRICE_CENTS,
  normalizeActor,
  normalizeReceiptTemplate,
  sanitizePlainText,
} from "./domain";
import { csvEscape as csvCell, formatMoneyPlain as formatCentsPlain } from "./interop";
import { getOrder } from "./orders";
import { getSettings } from "./products";
import {
  businessDateUTC,
  CashDrawerMovement,
  CashierShift,
  HttpError,
  nowUTC,
  Order,
} from "./types";

interface ShiftRow {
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
  closed_at: string;
  closed_by: string;
}

const SHIFT_SELECT_BASE = `
  SELECT id, business_date, station_name, lane, cashier_user_id, cashier_username, status,
         opening_float_cents, cash_sales_cents, cash_refunds_cents, non_cash_sales_cents,
         paid_in_cents, paid_out_cents, cash_drop_cents,
         expected_cash_cents, counted_cash_cents, variance_cents, order_count,
         opening_notes, closing_notes, opened_at, closed_at, closed_by
  FROM cashier_shifts
`;

function mapShift(r: ShiftRow, movements: CashDrawerMovement[] = []): CashierShift {
  return {
    id: Number(r.id),
    business_date: r.business_date,
    station_name: r.station_name,
    lane: r.lane,
    cashier_user_id: Number(r.cashier_user_id),
    cashier_username: r.cashier_username,
    status: r.status,
    opening_float_cents: Number(r.opening_float_cents),
    cash_sales_cents: Number(r.cash_sales_cents),
    cash_refunds_cents: Number(r.cash_refunds_cents),
    non_cash_sales_cents: Number(r.non_cash_sales_cents),
    paid_in_cents: Number(r.paid_in_cents),
    paid_out_cents: Number(r.paid_out_cents),
    cash_drop_cents: Number(r.cash_drop_cents),
    expected_cash_cents: Number(r.expected_cash_cents),
    counted_cash_cents: Number(r.counted_cash_cents),
    variance_cents: Number(r.variance_cents),
    order_count: Number(r.order_count),
    opening_notes: r.opening_notes,
    closing_notes: r.closing_notes,
    opened_at: r.opened_at,
    closed_at: r.closed_at || undefined,
    closed_by: r.closed_by || undefined,
    movements,
  };
}

export async function assignOrder(
  db: D1Database,
  orderId: number,
  input: {
    expected_version?: number;
    assigned_packer?: string;
    clear_packer?: boolean;
    lane?: string;
    vehicle_tag?: string;
    actor?: string;
  }
): Promise<Order> {
  const ord = await getOrder(db, orderId);
  const expectedVer = Math.trunc(Number(input.expected_version) || 0);
  if (expectedVer > 0 && ord.version !== expectedVer) {
    throw new HttpError(409, "version conflict: record was modified by another station");
  }
  if (!["PREORDER", "QUEUED", "PACKING", "READY"].includes(ord.status)) {
    throw new HttpError(400, `cannot assign a ${ord.status} order`);
  }

  const now = nowUTC();
  let nextPacker = ord.assigned_packer || "";
  let nextAssignedAt = ord.assigned_at || "";
  let nextLane = ord.lane;
  let nextVehicle = ord.vehicle_tag;
  const changes: string[] = [];

  if (input.clear_packer) {
    if (nextPacker) changes.push(`packer=${nextPacker}->unassigned`);
    nextPacker = "";
    nextAssignedAt = "";
  } else {
    const p = sanitizePlainText(input.assigned_packer, 48);
    if (p && p !== nextPacker) {
      changes.push(`packer=${nextPacker || "-"}->${p}`);
      nextPacker = p;
      nextAssignedAt = now;
    }
  }

  const l = sanitizePlainText(input.lane, 48);
  if (l && l !== nextLane) {
    changes.push(`lane=${nextLane}->${l}`);
    nextLane = l;
  }

  const v = sanitizePlainText(input.vehicle_tag, 80);
  if (v && v !== nextVehicle) {
    changes.push(`vehicle=${nextVehicle || "-"}->${v}`);
    nextVehicle = v;
  }

  if (!changes.length) return ord;

  const upd = await db
    .prepare(
      `UPDATE orders
       SET assigned_packer = ?, assigned_at = ?, lane = ?, vehicle_tag = ?,
           version = version + 1, updated_at = ?
       WHERE id = ? AND version = ?;`
    )
    .bind(nextPacker, nextAssignedAt, nextLane, nextVehicle, now, ord.id, ord.version)
    .run();
  if (!upd.meta.changes) {
    throw new HttpError(409, "version conflict: record was modified by another station");
  }

  await db
    .prepare("INSERT INTO audit_events (order_id, action, actor, detail, created_at) VALUES (?, 'ORDER_ASSIGNED', ?, ?, ?);")
    .bind(ord.id, normalizeActor(input.actor, "station"), changes.join(" "), now)
    .run();
  return getOrder(db, ord.id);
}

export async function recallOrder(
  db: D1Database,
  orderId: number,
  input: {
    expected_version?: number;
    target_status?: string;
    lane?: string;
    assigned_packer?: string;
    reason?: string;
    actor?: string;
  }
): Promise<Order> {
  const reason = sanitizePlainText(input.reason, 240);
  if (!reason) throw new HttpError(400, "recall reason is required");
  const target = String(input.target_status || "PACKING").trim().toUpperCase();
  if (target !== "PACKING" && target !== "QUEUED") {
    throw new HttpError(400, "recall target must be PACKING or QUEUED");
  }

  const ord = await getOrder(db, orderId);
  const expectedVer = Math.trunc(Number(input.expected_version) || 0);
  if (expectedVer > 0 && ord.version !== expectedVer) {
    throw new HttpError(409, "version conflict: record was modified by another station");
  }
  if (!canTransition(ord.status, target)) {
    throw new HttpError(400, `cannot recall order from ${ord.status} to ${target}`);
  }

  const now = nowUTC();
  const nextLane = sanitizePlainText(input.lane, 48) || ord.lane;
  const p = sanitizePlainText(input.assigned_packer, 48);
  const nextPacker = p || ord.assigned_packer || "";
  const nextAssignedAt = p ? now : ord.assigned_at || "";

  const upd = await db
    .prepare(
      `UPDATE orders
       SET status = ?, lane = ?, assigned_packer = ?, assigned_at = ?, ready_at = '',
           version = version + 1, updated_at = ?
       WHERE id = ? AND version = ?;`
    )
    .bind(target, nextLane, nextPacker, nextAssignedAt, now, ord.id, ord.version)
    .run();
  if (!upd.meta.changes) {
    throw new HttpError(409, "version conflict: record was modified by another station");
  }

  const detail = `${ord.status} -> ${target} lane=${nextLane} packer=${nextPacker || "-"} reason=${reason}`;
  await db
    .prepare("INSERT INTO audit_events (order_id, action, actor, detail, created_at) VALUES (?, 'ORDER_RECALLED', ?, ?, ?);")
    .bind(ord.id, normalizeActor(input.actor, "station"), detail, now)
    .run();
  return getOrder(db, ord.id);
}

export async function verifyOrderPickup(
  db: D1Database,
  orderId: number,
  input: {
    expected_version?: number;
    method?: string;
    code?: string;
    complete_order?: boolean;
    actor?: string;
  }
): Promise<Order> {
  const method = String(input.method || "ORDER_NO").trim().toUpperCase();
  if (!["CLAIM_CODE", "VEHICLE_TAG", "ORDER_NO", "BARCODE"].includes(method)) {
    throw new HttpError(400, `unsupported verification method "${input.method}"`);
  }
  const code = String(input.code || "").trim();

  const ord = await getOrder(db, orderId);
  const expectedVer = Math.trunc(Number(input.expected_version) || 0);
  if (expectedVer > 0 && ord.version !== expectedVer) {
    throw new HttpError(409, "version conflict: record was modified by another station");
  }
  if (!["QUEUED", "PACKING", "READY"].includes(ord.status)) {
    throw new HttpError(400, `cannot verify pickup for ${ord.status} order`);
  }

  if (method === "CLAIM_CODE") {
    if (!ord.claim_code) {
      throw new HttpError(400, `order ${ord.queue_number} has no claim code; verify by ORDER_NO or VEHICLE_TAG`);
    }
    if (code.toUpperCase() !== ord.claim_code.toUpperCase()) {
      throw new HttpError(400, "pickup verification failed: claim code does not match");
    }
  } else if (method === "VEHICLE_TAG") {
    if (!code) throw new HttpError(400, "vehicle tag confirmation is required");
    if (
      ord.vehicle_tag &&
      !ord.vehicle_tag.toLowerCase().includes(code.toLowerCase()) &&
      !code.toLowerCase().includes(ord.vehicle_tag.toLowerCase())
    ) {
      throw new HttpError(400, `pickup verification failed: vehicle tag does not match "${ord.vehicle_tag}"`);
    }
  } else if (method === "BARCODE") {
    if (!code) throw new HttpError(400, "scanned receipt barcode is required");
    const cfg = await getSettings(db);
    const tpl = normalizeReceiptTemplate(cfg.receipt_template);
    const expectedCtrl = computeOrderControlCode(ord, tpl).toUpperCase();
    const expectedSI = formatSINumber(ord.id, tpl).toUpperCase();
    const stripped = code.replace(/^[* ]+|[* ]+$/g, "").toUpperCase();
    if (stripped !== expectedCtrl && stripped !== expectedSI && stripped !== ord.queue_number.toUpperCase()) {
      throw new HttpError(400, `pickup verification failed: receipt control barcode does not match ${ord.queue_number}`);
    }
  } else if (code && code.toUpperCase() !== ord.queue_number.toUpperCase()) {
    throw new HttpError(400, `pickup verification failed: queue number does not match ${ord.queue_number}`);
  }

  const now = nowUTC();
  const actor = normalizeActor(input.actor, "pickup-window");
  let nextStatus = ord.status;
  let completedAt = ord.completed_at;
  if (input.complete_order) {
    if (ord.payment_status !== "PAID") {
      throw new HttpError(400, "order must be paid before completion");
    }
    if (ord.status !== "READY" && ord.status !== "QUEUED") {
      throw new HttpError(400, `order must be READY before completing handoff (currently ${ord.status})`);
    }
    nextStatus = "COMPLETED";
    completedAt = now;
  }

  const upd = await db
    .prepare(
      `UPDATE orders
       SET status = ?, completed_at = ?,
           pickup_verified_by = ?, pickup_verified_at = ?, pickup_verification_method = ?,
           version = version + 1, updated_at = ?
       WHERE id = ? AND version = ?;`
    )
    .bind(nextStatus, completedAt, actor, now, method, now, ord.id, ord.version)
    .run();
  if (!upd.meta.changes) {
    throw new HttpError(409, "version conflict: record was modified by another station");
  }

  await db
    .prepare("INSERT INTO audit_events (order_id, action, actor, detail, created_at) VALUES (?, 'PICKUP_VERIFIED', ?, ?, ?);")
    .bind(ord.id, actor, `method=${method} status=${nextStatus}`, now)
    .run();
  return getOrder(db, ord.id);
}

export async function abandonOrder(
  db: D1Database,
  orderId: number,
  input: {
    expected_version?: number;
    exception_type?: string;
    reason?: string;
    restore_stock?: boolean;
    actor?: string;
  }
): Promise<Order> {
  const reason = sanitizePlainText(input.reason, 240);
  if (!reason) throw new HttpError(400, "reason is required to mark an order abandoned");
  const excType = String(input.exception_type || "ABANDONED").trim().toUpperCase();
  if (!["ABANDONED", "NO_SHOW", "INCOMPLETE"].includes(excType)) {
    throw new HttpError(400, `unsupported exception_type "${input.exception_type}"`);
  }
  const restoreStock = input.restore_stock !== false;

  const ord = await getOrder(db, orderId);
  const expectedVer = Math.trunc(Number(input.expected_version) || 0);
  if (expectedVer > 0 && ord.version !== expectedVer) {
    throw new HttpError(409, "version conflict: record was modified by another station");
  }
  if (!canTransition(ord.status, "ABANDONED")) {
    throw new HttpError(400, `cannot mark ${ord.status} order abandoned`);
  }

  const now = nowUTC();
  const upd = await db
    .prepare(
      `UPDATE orders
       SET status = 'ABANDONED', exception_type = ?, void_reason = ?, abandoned_at = ?,
           version = version + 1, updated_at = ?
       WHERE id = ? AND version = ?;`
    )
    .bind(excType, reason, now, now, ord.id, ord.version)
    .run();
  if (!upd.meta.changes) {
    throw new HttpError(409, "version conflict: record was modified by another station");
  }

  const stmts: D1PreparedStatement[] = [];
  if (restoreStock) {
    for (const it of ord.items) {
      stmts.push(
        db
          .prepare("UPDATE products SET stock_milli = stock_milli + ?, updated_at = ? WHERE id = ?;")
          .bind(it.qty_milli, now, it.product_id)
      );
    }
  }
  stmts.push(
    db
      .prepare("INSERT INTO audit_events (order_id, action, actor, detail, created_at) VALUES (?, 'ORDER_ABANDONED', ?, ?, ?);")
      .bind(ord.id, normalizeActor(input.actor, "supervisor"), `type=${excType} restore_stock=${restoreStock} reason=${reason}`, now)
  );
  await db.batch(stmts);
  return getOrder(db, ord.id);
}

// ============================================================================
// Cashier Shift Management & Cash Drawer Reconciliation
// ============================================================================

async function computeShiftMetrics(db: D1Database, sh: CashierShift, endTime: string): Promise<CashierShift> {
  const [salesRes, refundRes, movRes] = await db.batch([
    db
      .prepare(
        `SELECT
           COALESCE(SUM(CASE WHEN payment_method = 'CASH' THEN amount_cents ELSE 0 END), 0) AS cash_sales,
           COALESCE(SUM(CASE WHEN payment_method <> 'CASH' THEN amount_cents ELSE 0 END), 0) AS non_cash_sales,
           COUNT(DISTINCT order_id) AS order_cnt
         FROM payment_transactions
         WHERE status IN ('PAID', 'PARTIALLY_REFUNDED', 'REFUNDED')
           AND paid_at >= ? AND paid_at <= ?
           AND (created_by = ? OR created_by IN ('order-window', 'pickup-window', 'cashier', 'station'));`
      )
      .bind(sh.opened_at, endTime, sh.cashier_username),
    db
      .prepare(
        `SELECT COALESCE(SUM(r.amount_cents), 0) AS cash_refunds
         FROM payment_refunds r
         JOIN payment_transactions pt ON pt.id = r.payment_id
         WHERE r.status = 'SUCCEEDED'
           AND pt.payment_method = 'CASH'
           AND r.created_at >= ? AND r.created_at <= ?;`
      )
      .bind(sh.opened_at, endTime),
    db
      .prepare(
        `SELECT
           COALESCE(SUM(CASE WHEN movement_type = 'PAID_IN' THEN amount_cents ELSE 0 END), 0) AS paid_in,
           COALESCE(SUM(CASE WHEN movement_type = 'PAID_OUT' THEN amount_cents ELSE 0 END), 0) AS paid_out,
           COALESCE(SUM(CASE WHEN movement_type = 'CASH_DROP' THEN amount_cents ELSE 0 END), 0) AS cash_drop
         FROM cash_drawer_movements WHERE shift_id = ?;`
      )
      .bind(sh.id),
  ]);

  const sRow = (salesRes.results?.[0] as { cash_sales: number; non_cash_sales: number; order_cnt: number } | undefined) || {
    cash_sales: 0,
    non_cash_sales: 0,
    order_cnt: 0,
  };
  const rRow = (refundRes.results?.[0] as { cash_refunds: number } | undefined) || { cash_refunds: 0 };
  const mRow = (movRes.results?.[0] as { paid_in: number; paid_out: number; cash_drop: number } | undefined) || {
    paid_in: 0,
    paid_out: 0,
    cash_drop: 0,
  };

  sh.cash_sales_cents = Number(sRow.cash_sales || 0);
  sh.non_cash_sales_cents = Number(sRow.non_cash_sales || 0);
  sh.order_count = Number(sRow.order_cnt || 0);
  sh.cash_refunds_cents = Number(rRow.cash_refunds || 0);
  sh.paid_in_cents = Number(mRow.paid_in || 0);
  sh.paid_out_cents = Number(mRow.paid_out || 0);
  sh.cash_drop_cents = Number(mRow.cash_drop || 0);
  sh.expected_cash_cents =
    sh.opening_float_cents +
    sh.cash_sales_cents -
    sh.cash_refunds_cents +
    sh.paid_in_cents -
    sh.paid_out_cents -
    sh.cash_drop_cents;
  return sh;
}

async function listShiftMovements(db: D1Database, shiftId: number): Promise<CashDrawerMovement[]> {
  const res = await db
    .prepare(
      `SELECT id, shift_id, movement_type, amount_cents, reason, actor, created_at
       FROM cash_drawer_movements WHERE shift_id = ? ORDER BY id DESC;`
    )
    .bind(shiftId)
    .all<CashDrawerMovement>();
  return (res.results || []).map((m) => ({
    id: Number(m.id),
    shift_id: Number(m.shift_id),
    movement_type: m.movement_type,
    amount_cents: Number(m.amount_cents),
    reason: m.reason,
    actor: m.actor,
    created_at: m.created_at,
  }));
}

export async function getCashierShift(db: D1Database, shiftId: number): Promise<CashierShift> {
  const row = await db.prepare(`${SHIFT_SELECT_BASE} WHERE id = ?;`).bind(shiftId).first<ShiftRow>();
  if (!row) throw new HttpError(404, "cashier shift not found");
  const movs = await listShiftMovements(db, shiftId);
  const sh = mapShift(row, movs);
  if (sh.status === "OPEN") {
    await computeShiftMetrics(db, sh, nowUTC());
  }
  return sh;
}

export async function getOpenShiftForCashier(db: D1Database, username: string): Promise<CashierShift | null> {
  const u = username.trim();
  const row = u
    ? await db
        .prepare(`${SHIFT_SELECT_BASE} WHERE cashier_username = ? AND status = 'OPEN' ORDER BY id DESC LIMIT 1;`)
        .bind(u)
        .first<ShiftRow>()
    : await db
        .prepare(`${SHIFT_SELECT_BASE} WHERE status = 'OPEN' ORDER BY id DESC LIMIT 1;`)
        .first<ShiftRow>();
  if (!row) return null;
  const movs = await listShiftMovements(db, Number(row.id));
  const sh = mapShift(row, movs);
  await computeShiftMetrics(db, sh, nowUTC());
  return sh;
}

export async function listCashierShifts(
  db: D1Database,
  date: string,
  status: string,
  limit = 50
): Promise<CashierShift[]> {
  const where: string[] = [];
  const args: unknown[] = [];
  if (date.trim()) {
    where.push("business_date = ?");
    args.push(date.trim());
  }
  if (status.trim()) {
    where.push("status = ?");
    args.push(status.trim().toUpperCase());
  }
  let sql = SHIFT_SELECT_BASE;
  if (where.length) sql += " WHERE " + where.join(" AND ");
  const lim = limit > 0 && limit <= 200 ? limit : 50;
  sql += ` ORDER BY id DESC LIMIT ${lim};`;

  const res = await db.prepare(sql).bind(...args).all<ShiftRow>();
  const rows = res.results || [];
  const out: CashierShift[] = [];
  for (const r of rows) {
    const movs = await listShiftMovements(db, Number(r.id));
    const sh = mapShift(r, movs);
    if (sh.status === "OPEN") {
      await computeShiftMetrics(db, sh, nowUTC());
    }
    out.push(sh);
  }
  return out;
}

export async function openCashierShift(
  db: D1Database,
  input: {
    station_name?: string;
    lane?: string;
    opening_float_cents?: number;
    opening_notes?: string;
    cashier_user_id?: number;
    cashier_username: string;
  }
): Promise<CashierShift> {
  const cashier = normalizeActor(input.cashier_username, "");
  if (!cashier) throw new HttpError(400, "cashier_username is required");
  const floatCents = Math.trunc(Number(input.opening_float_cents) || 0);
  if (!Number.isSafeInteger(floatCents) || floatCents < 0 || floatCents > MAX_PRICE_CENTS) {
    throw new HttpError(400, "opening_float_cents must be >= 0");
  }
  const existing = await db
    .prepare("SELECT id FROM cashier_shifts WHERE cashier_username = ? AND status = 'OPEN' LIMIT 1;")
    .bind(cashier)
    .first<{ id: number }>();
  if (existing) {
    throw new HttpError(409, "cashier already has an open shift");
  }

  const station = sanitizePlainText(input.station_name, 64) || "Window 1";
  const lane = sanitizePlainText(input.lane, 48) || "Lane 1";
  const notes = sanitizePlainText(input.opening_notes, 400);
  const now = nowUTC();
  const bizDate = businessDateUTC();

  const ins = await db
    .prepare(
      `INSERT INTO cashier_shifts (
         business_date, station_name, lane, cashier_user_id, cashier_username, status,
         opening_float_cents, expected_cash_cents, opening_notes, opened_at
       ) VALUES (?, ?, ?, ?, ?, 'OPEN', ?, ?, ?, ?);`
    )
    .bind(bizDate, station, lane, Number(input.cashier_user_id || 0), cashier, floatCents, floatCents, notes, now)
    .run();
  return getCashierShift(db, Number(ins.meta.last_row_id));
}

export async function recordCashDrawerMovement(
  db: D1Database,
  shiftId: number,
  input: { movement_type?: string; amount_cents?: number; reason?: string; actor?: string }
): Promise<CashierShift> {
  const mType = String(input.movement_type || "").trim().toUpperCase();
  if (!["PAID_IN", "PAID_OUT", "CASH_DROP"].includes(mType)) {
    throw new HttpError(400, "movement_type must be PAID_IN, PAID_OUT, or CASH_DROP");
  }
  const amount = Math.trunc(Number(input.amount_cents) || 0);
  if (!Number.isSafeInteger(amount) || amount <= 0 || amount > MAX_PRICE_CENTS) {
    throw new HttpError(400, "amount_cents must be > 0");
  }
  const reason = sanitizePlainText(input.reason, 240);
  if (!reason) throw new HttpError(400, "movement reason is required");

  const sh = await getCashierShift(db, shiftId);
  if (sh.status !== "OPEN") {
    throw new HttpError(409, "cashier shift is already closed");
  }

  await db
    .prepare(
      `INSERT INTO cash_drawer_movements (shift_id, movement_type, amount_cents, reason, actor, created_at)
       VALUES (?, ?, ?, ?, ?, ?);`
    )
    .bind(shiftId, mType, amount, reason, normalizeActor(input.actor, "cashier"), nowUTC())
    .run();
  return getCashierShift(db, shiftId);
}

export async function closeCashierShift(
  db: D1Database,
  shiftId: number,
  input: { counted_cash_cents?: number; closing_notes?: string; closed_by?: string }
): Promise<CashierShift> {
  const counted = Math.trunc(Number(input.counted_cash_cents) || 0);
  if (!Number.isSafeInteger(counted) || counted < 0 || counted > MAX_PRICE_CENTS) {
    throw new HttpError(400, "counted_cash_cents must be >= 0");
  }
  const sh = await getCashierShift(db, shiftId);
  if (sh.status !== "OPEN") {
    throw new HttpError(409, "cashier shift is already closed");
  }

  const now = nowUTC();
  await computeShiftMetrics(db, sh, now);
  const variance = counted - sh.expected_cash_cents;
  const notes = sanitizePlainText(input.closing_notes, 400);
  const closedBy = normalizeActor(input.closed_by, "cashier");

  const upd = await db
    .prepare(
      `UPDATE cashier_shifts
       SET status = 'CLOSED',
           cash_sales_cents = ?, cash_refunds_cents = ?, non_cash_sales_cents = ?,
           paid_in_cents = ?, paid_out_cents = ?, cash_drop_cents = ?,
           expected_cash_cents = ?, counted_cash_cents = ?, variance_cents = ?,
           order_count = ?, closing_notes = ?, closed_at = ?, closed_by = ?
       WHERE id = ? AND status = 'OPEN';`
    )
    .bind(
      sh.cash_sales_cents,
      sh.cash_refunds_cents,
      sh.non_cash_sales_cents,
      sh.paid_in_cents,
      sh.paid_out_cents,
      sh.cash_drop_cents,
      sh.expected_cash_cents,
      counted,
      variance,
      sh.order_count,
      notes,
      now,
      closedBy,
      shiftId
    )
    .run();
  if (!upd.meta.changes) {
    throw new HttpError(409, "cashier shift is already closed");
  }
  return getCashierShift(db, shiftId);
}

export function exportShiftsCSV(shifts: CashierShift[]): string {
  const header = [
    "shift_id",
    "business_date",
    "station_name",
    "lane",
    "cashier_username",
    "status",
    "opening_float",
    "cash_sales",
    "cash_refunds",
    "non_cash_sales",
    "paid_in",
    "paid_out",
    "cash_drop",
    "expected_cash",
    "counted_cash",
    "variance",
    "order_count",
    "opened_at",
    "closed_at",
    "closed_by",
    "opening_notes",
    "closing_notes",
  ];
  const lines = [header.join(",")];
  for (const sh of shifts) {
    lines.push(
      [
        String(sh.id),
        sh.business_date,
        csvCell(sh.station_name),
        csvCell(sh.lane),
        csvCell(sh.cashier_username),
        sh.status,
        formatCentsPlain(sh.opening_float_cents),
        formatCentsPlain(sh.cash_sales_cents),
        formatCentsPlain(sh.cash_refunds_cents),
        formatCentsPlain(sh.non_cash_sales_cents),
        formatCentsPlain(sh.paid_in_cents),
        formatCentsPlain(sh.paid_out_cents),
        formatCentsPlain(sh.cash_drop_cents),
        formatCentsPlain(sh.expected_cash_cents),
        formatCentsPlain(sh.counted_cash_cents),
        formatCentsPlain(sh.variance_cents),
        String(sh.order_count),
        sh.opened_at,
        sh.closed_at || "",
        csvCell(sh.closed_by || ""),
        csvCell(sh.opening_notes),
        csvCell(sh.closing_notes),
      ].join(",")
    );
  }
  return lines.join("\r\n") + "\r\n";
}

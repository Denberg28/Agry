// Worker — Provider-Independent Payment Sessions, Signed Webhooks, Refunds & Reconciliation
// Exact API contract parity with internal/payments/* + internal/store/payments.go + internal/api/payments.go.

import { constantTimeEqualStrings, logSystemAudit } from "./auth";
import { normalizeActor, sanitizePlainText, validatePaymentMethod } from "./domain";
import { generateQRSVG } from "./interop";
import { getOrder, getPaymentQRConfig, getPreorderByToken } from "./orders";
import { getSettings } from "./products";
import { businessDateUTC, Env, HttpError, nowUTC } from "./types";

export interface PaymentTransaction {
  id: number;
  order_id: number;
  queue_number?: string;
  business_date: string;
  idempotency_key: string;
  provider: string;
  payment_method: string;
  status: string;
  amount_cents: number;
  refunded_cents: number;
  currency: string;
  amount_tendered_cents: number;
  change_cents: number;
  provider_session_id?: string;
  provider_payment_id?: string;
  provider_reference?: string;
  checkout_url?: string;
  qr_payload?: string;
  failure_reason?: string;
  expires_at?: string;
  paid_at?: string;
  created_by: string;
  created_at: string;
  updated_at: string;
  refunds?: PaymentRefund[];
}

export interface PaymentRefund {
  id: number;
  payment_id: number;
  order_id: number;
  idempotency_key: string;
  provider: string;
  provider_refund_id?: string;
  amount_cents: number;
  reason: string;
  status: string;
  actor: string;
  created_at: string;
  updated_at: string;
}

export interface ProviderCapabilities {
  name: string;
  display_name: string;
  online: boolean;
  sandbox: boolean;
  configured: boolean;
  available: boolean;
  status_message: string;
  supported_methods: string[];
  supports_qr: boolean;
  supports_refunds: boolean;
  supports_webhooks: boolean;
}

const encoder = new TextEncoder();

function randomHex(nBytes: number): string {
  const b = new Uint8Array(nBytes);
  crypto.getRandomValues(b);
  return Array.from(b, (x) => x.toString(16).padStart(2, "0")).join("");
}

async function hmacSha256Hex(secret: string, message: string): Promise<string> {
  const key = await crypto.subtle.importKey(
    "raw",
    encoder.encode(secret),
    { name: "HMAC", hash: "SHA-256" },
    false,
    ["sign"]
  );
  const sig = await crypto.subtle.sign("HMAC", key, encoder.encode(message));
  return Array.from(new Uint8Array(sig), (x) => x.toString(16).padStart(2, "0")).join("");
}

async function sha256Hex(raw: string): Promise<string> {
  const buf = await crypto.subtle.digest("SHA-256", encoder.encode(raw));
  return Array.from(new Uint8Array(buf), (x) => x.toString(16).padStart(2, "0")).join("");
}

function getSandboxSecret(env: Env): string {
  return (env.AGRY_SANDBOX_WEBHOOK_SECRET || "").trim() || (env.AGRY_SESSION_SECRET || "").trim() || "agry-edge-sandbox-secret";
}

export async function getOfflineMode(env: Env): Promise<boolean> {
  const row = await env.DB.prepare("SELECT value FROM settings WHERE key = 'payment_offline_mode';").first<{ value: string }>();
  if (row) return row.value === "true";
  return (env.AGRY_OFFLINE_MODE || "").trim().toLowerCase() === "true";
}

export async function setOfflineMode(env: Env, offline: boolean): Promise<void> {
  await env.DB.prepare(
    "INSERT INTO settings (key, value) VALUES ('payment_offline_mode', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value;"
  )
    .bind(offline ? "true" : "false")
    .run();
}

export async function listPaymentProviders(env: Env): Promise<{ offline_mode: boolean; providers: ProviderCapabilities[] }> {
  const offline = await getOfflineMode(env);
  const hasPM = Boolean((env.AGRY_PAYMONGO_SECRET_KEY || "").trim());
  const hasMaya = Boolean((env.AGRY_MAYA_PUBLIC_KEY || "").trim() && (env.AGRY_MAYA_SECRET_KEY || "").trim());
  const hasXendit = Boolean((env.AGRY_XENDIT_SECRET_KEY || "").trim());
  const hasLive = hasPM || hasMaya || hasXendit;
  const sbxFlag = (env.AGRY_PAYMENT_SANDBOX || "").trim().toLowerCase();
  const enableSandbox = sbxFlag ? sbxFlag === "true" || sbxFlag === "1" : !hasLive;

  const providers: ProviderCapabilities[] = [
    {
      name: "cash",
      display_name: "Cash / Counter (Offline)",
      online: false,
      sandbox: false,
      configured: true,
      available: true,
      status_message: "Always available offline",
      supported_methods: ["CASH", "VOUCHER"],
      supports_qr: false,
      supports_refunds: true,
      supports_webhooks: false,
    },
    {
      name: "paymongo",
      display_name: "PayMongo (QR Ph / GCash / Card)",
      online: true,
      sandbox: (env.AGRY_PAYMONGO_SECRET_KEY || "").startsWith("sk_test_"),
      configured: hasPM,
      available: hasPM && !offline,
      status_message: !hasPM ? "Not configured (set AGRY_PAYMONGO_SECRET_KEY)" : offline ? "Disabled while offline mode is active" : "Ready",
      supported_methods: ["QRPH", "GCASH", "CARD", "EWALLET"],
      supports_qr: true,
      supports_refunds: true,
      supports_webhooks: Boolean((env.AGRY_PAYMONGO_WEBHOOK_SECRET || "").trim()),
    },
    {
      name: "maya",
      display_name: "Maya (QR Ph / E-Wallet / Card)",
      online: true,
      sandbox: true,
      configured: hasMaya,
      available: hasMaya && !offline,
      status_message: !hasMaya ? "Not configured (set AGRY_MAYA_PUBLIC_KEY & AGRY_MAYA_SECRET_KEY)" : offline ? "Disabled while offline mode is active" : "Ready",
      supported_methods: ["QRPH", "EWALLET", "CARD"],
      supports_qr: true,
      supports_refunds: true,
      supports_webhooks: Boolean((env.AGRY_MAYA_WEBHOOK_SECRET || "").trim()),
    },
    {
      name: "xendit",
      display_name: "Xendit (QR Ph / GCash / Card)",
      online: true,
      sandbox: (env.AGRY_XENDIT_SECRET_KEY || "").startsWith("xnd_development_"),
      configured: hasXendit,
      available: hasXendit && !offline,
      status_message: !hasXendit ? "Not configured (set AGRY_XENDIT_SECRET_KEY)" : offline ? "Disabled while offline mode is active" : "Ready",
      supported_methods: ["QRPH", "GCASH", "CARD", "EWALLET"],
      supports_qr: true,
      supports_refunds: true,
      supports_webhooks: Boolean((env.AGRY_XENDIT_CALLBACK_TOKEN || "").trim()),
    },
  ];
  if (enableSandbox) {
    providers.push({
      name: "sandbox",
      display_name: "Agry Payment Sandbox (QR Ph / GCash / Card)",
      online: true,
      sandbox: true,
      configured: true,
      available: !offline,
      status_message: offline ? "Disabled while offline mode is active" : "Sandbox simulator active (signed webhooks + dynamic QR)",
      supported_methods: ["QRPH", "GCASH", "CARD", "EWALLET"],
      supports_qr: true,
      supports_refunds: true,
      supports_webhooks: true,
    });
  }
  return { offline_mode: offline, providers };
}

const PAY_SELECT = `
  SELECT pt.id, pt.order_id, COALESCE(o.queue_number, '') AS queue_number,
         pt.business_date, pt.idempotency_key, pt.provider, pt.payment_method,
         pt.status, pt.amount_cents, pt.refunded_cents, pt.currency,
         pt.amount_tendered_cents, pt.change_cents,
         pt.provider_session_id, pt.provider_payment_id, pt.provider_reference,
         pt.checkout_url, pt.qr_payload, pt.failure_reason,
         pt.expires_at, pt.paid_at, pt.created_by, pt.created_at, pt.updated_at
  FROM payment_transactions pt
  LEFT JOIN orders o ON o.id = pt.order_id
`;

function mapPayment(r: Record<string, unknown>, refunds?: PaymentRefund[]): PaymentTransaction {
  return {
    id: Number(r.id),
    order_id: Number(r.order_id),
    queue_number: String(r.queue_number || ""),
    business_date: String(r.business_date || ""),
    idempotency_key: String(r.idempotency_key || ""),
    provider: String(r.provider || ""),
    payment_method: String(r.payment_method || ""),
    status: String(r.status || ""),
    amount_cents: Number(r.amount_cents || 0),
    refunded_cents: Number(r.refunded_cents || 0),
    currency: String(r.currency || "PHP"),
    amount_tendered_cents: Number(r.amount_tendered_cents || 0),
    change_cents: Number(r.change_cents || 0),
    ...(r.provider_session_id ? { provider_session_id: String(r.provider_session_id) } : {}),
    ...(r.provider_payment_id ? { provider_payment_id: String(r.provider_payment_id) } : {}),
    ...(r.provider_reference ? { provider_reference: String(r.provider_reference) } : {}),
    ...(r.checkout_url ? { checkout_url: String(r.checkout_url) } : {}),
    ...(r.qr_payload ? { qr_payload: String(r.qr_payload) } : {}),
    ...(r.failure_reason ? { failure_reason: String(r.failure_reason) } : {}),
    ...(r.expires_at ? { expires_at: String(r.expires_at) } : {}),
    ...(r.paid_at ? { paid_at: String(r.paid_at) } : {}),
    created_by: String(r.created_by || ""),
    created_at: String(r.created_at || ""),
    updated_at: String(r.updated_at || ""),
    ...(refunds && refunds.length ? { refunds } : {}),
  };
}

export async function getPaymentTransaction(db: D1Database, id: number): Promise<PaymentTransaction> {
  const row = await db.prepare(`${PAY_SELECT} WHERE pt.id = ?;`).bind(id).first<Record<string, unknown>>();
  if (!row) throw new HttpError(404, "payment transaction not found");
  const refs = await db
    .prepare("SELECT * FROM payment_refunds WHERE payment_id = ? ORDER BY id DESC;")
    .bind(id)
    .all<PaymentRefund>();
  return mapPayment(row, refs.results || []);
}

export async function listOrderPayments(db: D1Database, orderId: number): Promise<PaymentTransaction[]> {
  const res = await db.prepare(`${PAY_SELECT} WHERE pt.order_id = ? ORDER BY pt.id DESC;`).bind(orderId).all<Record<string, unknown>>();
  return (res.results || []).map((r) => mapPayment(r));
}

export async function createPaymentSession(
  env: Env,
  orderId: number,
  input: {
    client_request_id?: string;
    expected_version?: number;
    provider?: string;
    payment_method?: string;
    amount_tendered_cents?: number;
    complete_after_pay?: boolean;
    expiry_seconds?: number;
  },
  actorName: string
): Promise<{ payment: PaymentTransaction; order: unknown; created: boolean }> {
  const method = validatePaymentMethod(String(input.payment_method || ""));
  const idemKey = String(input.client_request_id || "").trim() || `pay-${orderId}-${Date.now()}-${randomHex(4)}`;

  const existing = await env.DB.prepare(`${PAY_SELECT} WHERE pt.idempotency_key = ?;`).bind(idemKey).first<Record<string, unknown>>();
  if (existing) {
    const p = await getPaymentTransaction(env.DB, Number(existing.id));
    const o = await getOrder(env.DB, p.order_id);
    return { payment: p, order: o, created: false };
  }

  const ord = await getOrder(env.DB, orderId);
  if (input.expected_version && input.expected_version > 0 && ord.version !== input.expected_version) {
    throw new HttpError(409, "version conflict: record was modified by another station");
  }
  if (ord.status === "CANCELLED" || ord.status === "VOIDED") {
    throw new HttpError(400, `cannot pay a ${ord.status} order`);
  }
  if (ord.payment_status === "PAID") {
    throw new HttpError(409, "order or payment is already settled");
  }

  const { offline_mode, providers } = await listPaymentProviders(env);
  const requestedProv = String(input.provider || "").trim().toLowerCase();
  let chosen: ProviderCapabilities | undefined;
  if (requestedProv) {
    chosen = providers.find((p) => p.name === requestedProv);
    if (!chosen) throw new HttpError(400, `unknown payment provider "${requestedProv}"`);
    if (!chosen.available) throw new HttpError(503, `${chosen.display_name} (${chosen.status_message})`);
    if (!chosen.supported_methods.includes(method)) {
      throw new HttpError(400, `provider ${chosen.name} does not support ${method}`);
    }
  } else if (method === "CASH" || method === "VOUCHER") {
    chosen = providers.find((p) => p.name === "cash");
  } else {
    chosen = providers.find((p) => p.online && p.available && p.supported_methods.includes(method));
  }
  if (!chosen) {
    throw new HttpError(
      503,
      offline_mode
        ? `offline mode active — online methods (${method}) are disabled; accept CASH instead`
        : `no configured online gateway available for ${method}`
    );
  }

  const settings = await getSettings(env.DB);
  const currency = settings.currency_code || "PHP";
  const now = nowUTC();
  const ttlSec = Math.min(Math.max(Math.trunc(Number(input.expiry_seconds) || 600), 60), 3600);
  const expStr = new Date(Date.now() + ttlSec * 1000).toISOString().replace(/\.\d{3}Z$/, "Z");

  let status = "AWAITING_PAYMENT";
  let sessId = "";
  let payId = "";
  let ref = "";
  let checkoutUrl = "";
  let qrPayload = "";
  let paidAt = "";
  let tendered = 0;
  let change = 0;

  if (chosen.name === "cash") {
    tendered = Math.trunc(Number(input.amount_tendered_cents) || 0);
    if (method !== "CASH" && tendered === 0) tendered = ord.total_cents;
    if (tendered < ord.total_cents) throw new HttpError(400, "amount tendered is less than order total");
    change = tendered - ord.total_cents;
    status = "PAID";
    ref = `CASH-${ord.id}-${Math.floor(Date.now() / 1000)}`;
    sessId = ref;
    payId = ref;
    paidAt = now;
  } else if (chosen.name === "sandbox") {
    const tok = randomHex(8);
    sessId = `sbx_sess_${tok}`;
    ref = `AGRY-SBX-${method}-${tok.slice(0, 8).toUpperCase()}`;
    checkoutUrl = `agry-sandbox://checkout/${sessId}`;
    qrPayload = `AGRY-QRPH|v=1|prov=sandbox|method=${method}|ref=${ref}|order=${ord.queue_number}|amt=${ord.total_cents}|cur=${currency}|exp=${Math.floor(Date.now() / 1000) + ttlSec}`;
  } else {
    throw new HttpError(503, `live ${chosen.name} HTTP checkout calls run on the authoritative local Go server or configured webhook bridge`);
  }

  const ins = await env.DB.prepare(
    `INSERT INTO payment_transactions (
       order_id, business_date, idempotency_key, provider, payment_method, status,
       amount_cents, refunded_cents, currency, amount_tendered_cents, change_cents,
       provider_session_id, provider_payment_id, provider_reference,
       checkout_url, qr_payload, failure_reason, expires_at, paid_at,
       created_by, created_at, updated_at
     ) VALUES (?, ?, ?, ?, ?, ?, ?, 0, ?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?, ?, ?, ?);`
  )
    .bind(
      ord.id, ord.business_date, idemKey, chosen.name, method, status,
      ord.total_cents, currency, tendered, change,
      sessId, payId, ref, checkoutUrl, qrPayload, chosen.name === "cash" ? "" : expStr, paidAt,
      normalizeActor(actorName, "cashier"), now, now
    )
    .run();
  const newPayId = Number(ins.meta.last_row_id);

  let nextOrdStatus = ord.status;
  let completedAt = ord.completed_at;
  const nextPayStatus = status === "PAID" ? "PAID" : "PENDING";
  if (status === "PAID" && input.complete_after_pay && (ord.status === "READY" || ord.status === "QUEUED")) {
    nextOrdStatus = "COMPLETED";
    completedAt = now;
  }

  await env.DB.batch([
    env.DB.prepare(
      "UPDATE payment_transactions SET status = 'CANCELLED', failure_reason = 'superseded', updated_at = ? WHERE order_id = ? AND id != ? AND status IN ('PENDING', 'AWAITING_PAYMENT');"
    ).bind(now, ord.id, newPayId),
    env.DB.prepare(
      `UPDATE orders
       SET status = ?, payment_status = ?, payment_method = ?, payment_ref = ?,
           amount_tendered_cents = ?, change_cents = ?, completed_at = ?,
           version = version + 1, updated_at = ?
       WHERE id = ?;`
    ).bind(
      nextOrdStatus, nextPayStatus, method, ref,
      status === "PAID" ? tendered : ord.amount_tendered_cents,
      status === "PAID" ? change : ord.change_cents,
      completedAt, now, ord.id
    ),
    env.DB.prepare("INSERT INTO audit_events (order_id, action, actor, detail, created_at) VALUES (?, ?, ?, ?, ?);").bind(
      ord.id,
      status === "PAID" ? "ORDER_PAID" : "PAYMENT_SESSION_CREATED",
      normalizeActor(actorName, "cashier"),
      `payment_id=${newPayId} provider=${chosen.name} method=${method} status=${status} ref=${ref}`,
      now
    ),
  ]);

  return {
    payment: await getPaymentTransaction(env.DB, newPayId),
    order: await getOrder(env.DB, ord.id),
    created: true,
  };
}

export async function applyPaymentOutcome(
  db: D1Database,
  paymentId: number,
  targetStatus: string,
  providerPaymentId: string,
  failureReason: string,
  actor: string,
  completeAfterPay = false
): Promise<{ payment: PaymentTransaction; order: unknown }> {
  const tx = await getPaymentTransaction(db, paymentId);
  const ord = await getOrder(db, tx.order_id);
  const now = nowUTC();

  if (["PAID", "REFUNDED", "PARTIALLY_REFUNDED"].includes(tx.status) && targetStatus !== "PAID") {
    return { payment: tx, order: ord };
  }

  const nextPayId = providerPaymentId || tx.provider_payment_id || "";
  const paidAt = targetStatus === "PAID" ? tx.paid_at || now : tx.paid_at || "";
  const tendered = targetStatus === "PAID" ? tx.amount_tendered_cents || tx.amount_cents : tx.amount_tendered_cents;

  const stmts: D1PreparedStatement[] = [
    db
      .prepare(
        `UPDATE payment_transactions
         SET status = ?, provider_payment_id = ?, amount_tendered_cents = ?,
             failure_reason = ?, paid_at = ?, updated_at = ?
         WHERE id = ?;`
      )
      .bind(targetStatus, nextPayId, tendered, sanitizePlainText(failureReason, 240), paidAt, now, tx.id),
  ];

  if (targetStatus === "PAID") {
    let nextOrdStatus = ord.status;
    let completedAt = ord.completed_at;
    if (completeAfterPay && (ord.status === "READY" || ord.status === "QUEUED")) {
      nextOrdStatus = "COMPLETED";
      completedAt = now;
    }
    const change = Math.max(0, tendered - ord.total_cents);
    stmts.push(
      db
        .prepare(
          `UPDATE orders
           SET status = ?, payment_status = 'PAID', payment_method = ?, payment_ref = ?,
               amount_tendered_cents = ?, change_cents = ?, completed_at = ?,
               version = version + 1, updated_at = ?
           WHERE id = ?;`
        )
        .bind(nextOrdStatus, tx.payment_method, tx.provider_reference || "", tendered, change, completedAt, now, ord.id),
      db
        .prepare("INSERT INTO audit_events (order_id, action, actor, detail, created_at) VALUES (?, 'ORDER_PAID', ?, ?, ?);")
        .bind(ord.id, normalizeActor(actor, "payment-gateway"), `payment_id=${tx.id} provider=${tx.provider} verified_paid=true`, now)
    );
  } else if (["FAILED", "EXPIRED", "CANCELLED"].includes(targetStatus)) {
    if (ord.payment_status !== "PAID" && ord.payment_status !== "VOIDED") {
      stmts.push(
        db
          .prepare("UPDATE orders SET payment_status = 'UNPAID', version = version + 1, updated_at = ? WHERE id = ?;")
          .bind(now, ord.id)
      );
    }
    stmts.push(
      db
        .prepare("INSERT INTO audit_events (order_id, action, actor, detail, created_at) VALUES (?, ?, ?, ?, ?);")
        .bind(ord.id, `PAYMENT_${targetStatus}`, normalizeActor(actor, "payment-gateway"), `payment_id=${tx.id} reason=${sanitizePlainText(failureReason, 160)}`, now)
    );
  }
  await db.batch(stmts);
  return {
    payment: await getPaymentTransaction(db, tx.id),
    order: await getOrder(db, ord.id),
  };
}

export async function handleSandboxWebhookOrSimulate(
  env: Env,
  provider: string,
  headers: Headers,
  rawBody: string,
  ip: string
): Promise<{ received: boolean; duplicate: boolean; event_id: string; updated_order_id: number }> {
  const p = provider.toLowerCase();
  if (p !== "sandbox" && p !== "paymongo" && p !== "maya" && p !== "xendit") {
    throw new HttpError(404, "unknown payment provider");
  }

  let eventId = "";
  let eventType = "";
  let sessId = "";
  let payId = "";
  let ref = "";
  let status = "PENDING";
  let reason = "";

  if (p === "sandbox") {
    const sigHdr = (headers.get("X-Agry-Sandbox-Signature") || "").trim();
    const parts = Object.fromEntries(sigHdr.split(",").map((kv) => kv.trim().split("=")));
    if (!parts.t || !parts.v1) throw new HttpError(401, "invalid webhook signature");
    const ts = parseInt(parts.t, 10);
    if (!Number.isFinite(ts) || Math.abs(Date.now() / 1000 - ts) > 300) {
      throw new HttpError(401, "webhook signature timestamp outside replay window");
    }
    const expected = await hmacSha256Hex(getSandboxSecret(env), `${parts.t}.${rawBody}`);
    if (!constantTimeEqualStrings(parts.v1.toLowerCase(), expected.toLowerCase())) {
      await logSystemAudit(env.DB, {
        actor_username: "webhook:sandbox",
        action: "WEBHOOK_SIGNATURE_INVALID",
        target_type: "payment_webhook",
        target_id: p,
        detail: "sandbox HMAC mismatch",
        ip_addr: ip,
      });
      throw new HttpError(401, "invalid webhook signature");
    }
    const body = JSON.parse(rawBody) as Record<string, unknown>;
    eventId = String(body.event_id || "");
    eventType = String(body.event_type || "");
    sessId = String(body.provider_session_id || "");
    payId = String(body.provider_payment_id || "");
    ref = String(body.provider_reference || "");
    status = String(body.status || "PENDING").toUpperCase();
    reason = String(body.failure_reason || "");
  } else if (p === "paymongo") {
    const secret = (env.AGRY_PAYMONGO_WEBHOOK_SECRET || "").trim();
    if (!secret) throw new HttpError(401, "PayMongo webhook secret not configured");
    const sigHdr = (headers.get("Paymongo-Signature") || "").trim();
    if (!sigHdr) throw new HttpError(401, "missing Paymongo-Signature header");

    let tsStr = "";
    let teSig = "";
    let liSig = "";
    for (const part of sigHdr.split(",")) {
      const eq = part.indexOf("=");
      if (eq < 0) continue;
      const k = part.slice(0, eq).trim();
      const v = part.slice(eq + 1).trim();
      if (k === "t") tsStr = v;
      else if (k === "te") teSig = v;
      else if (k === "li") liSig = v;
    }
    const ts = parseInt(tsStr, 10);
    if (!tsStr || (!teSig && !liSig) || !Number.isFinite(ts) || Math.abs(Date.now() / 1000 - ts) > 300) {
      throw new HttpError(401, "invalid or expired Paymongo-Signature header");
    }
    const expected = await hmacSha256Hex(secret, `${tsStr}.${rawBody}`);
    const matchedSig =
      (liSig && constantTimeEqualStrings(liSig.toLowerCase(), expected.toLowerCase())) ||
      (teSig && constantTimeEqualStrings(teSig.toLowerCase(), expected.toLowerCase()));
    if (!matchedSig) {
      await logSystemAudit(env.DB, {
        actor_username: "webhook:paymongo",
        action: "WEBHOOK_SIGNATURE_INVALID",
        target_type: "payment_webhook",
        target_id: p,
        detail: "PayMongo HMAC mismatch",
        ip_addr: ip,
      });
      throw new HttpError(401, "PayMongo HMAC signature mismatch");
    }
    const envPayload = JSON.parse(rawBody) as {
      data?: {
        id?: string;
        attributes?: {
          type?: string;
          data?: {
            id?: string;
            attributes?: {
              reference_number?: string;
              payments?: Array<{ id?: string }>;
            };
          };
        };
      };
    };
    eventId = String(envPayload?.data?.id || "").trim();
    eventType = String(envPayload?.data?.attributes?.type || "").trim().toLowerCase();
    sessId = String(envPayload?.data?.attributes?.data?.id || "").trim();
    ref = String(envPayload?.data?.attributes?.data?.attributes?.reference_number || "").trim();
    payId = String(envPayload?.data?.attributes?.data?.attributes?.payments?.[0]?.id || sessId).trim();
    if (eventType === "checkout_session.payment.paid" || eventType === "payment.paid") status = "PAID";
    else if (eventType === "payment.failed") status = "FAILED";
    else if (eventType === "checkout_session.expired") status = "EXPIRED";
    else status = "PENDING";
  } else if (p === "maya") {
    const secret = (env.AGRY_MAYA_WEBHOOK_SECRET || "").trim();
    if (!secret) throw new HttpError(401, "Maya webhook secret not configured");
    const sig = (headers.get("X-Maya-Signature") || headers.get("Maya-Signature") || "").trim();
    if (!sig) throw new HttpError(401, "missing X-Maya-Signature header");
    const expected = await hmacSha256Hex(secret, rawBody);
    if (!constantTimeEqualStrings(sig.toLowerCase(), expected.toLowerCase())) {
      await logSystemAudit(env.DB, {
        actor_username: "webhook:maya",
        action: "WEBHOOK_SIGNATURE_INVALID",
        target_type: "payment_webhook",
        target_id: p,
        detail: "Maya HMAC mismatch",
        ip_addr: ip,
      });
      throw new HttpError(401, "Maya webhook signature mismatch");
    }
    const body = JSON.parse(rawBody) as {
      id?: string;
      checkoutId?: string;
      requestReferenceNumber?: string;
      status?: string;
      isPaid?: boolean;
    };
    const bodyId = String(body.id || "").trim();
    const st = String(body.status || "").trim().toUpperCase();
    if (!bodyId) throw new HttpError(400, "invalid Maya webhook JSON");
    eventId = `${bodyId}:${st}`;
    eventType = st;
    sessId = String(body.checkoutId || bodyId).trim();
    payId = bodyId;
    ref = String(body.requestReferenceNumber || "").trim();
    if (body.isPaid || st === "PAYMENT_SUCCESS" || st === "COMPLETED" || st === "PAID") status = "PAID";
    else if (st === "PAYMENT_EXPIRED" || st === "EXPIRED") status = "EXPIRED";
    else if (st === "PAYMENT_FAILED" || st === "FAILED" || st === "CANCELLED") status = "FAILED";
    else status = "PENDING";
  } else if (p === "xendit") {
    const expected = (env.AGRY_XENDIT_CALLBACK_TOKEN || "").trim();
    const got = (headers.get("X-Callback-Token") || "").trim();
    if (!expected || !constantTimeEqualStrings(got, expected)) {
      throw new HttpError(401, "invalid X-Callback-Token");
    }
    const body = JSON.parse(rawBody) as Record<string, unknown>;
    sessId = String(body.id || "");
    payId = String(body.payment_id || sessId);
    ref = String(body.external_id || "");
    const st = String(body.status || "").toUpperCase();
    eventId = `${sessId}:${st}`;
    eventType = `invoice.${st.toLowerCase()}`;
    status = st === "PAID" || st === "SETTLED" ? "PAID" : st === "EXPIRED" ? "EXPIRED" : st === "FAILED" ? "FAILED" : "PENDING";
  } else {
    throw new HttpError(404, "unknown payment provider");
  }

  if (!eventId) throw new HttpError(400, "webhook missing event_id");

  const existing = await env.DB.prepare(
    "SELECT id, order_id FROM payment_webhook_events WHERE provider = ? AND provider_event_id = ?;"
  )
    .bind(p, eventId)
    .first<{ id: number; order_id: number }>();
  if (existing) {
    return { received: true, duplicate: true, event_id: eventId, updated_order_id: 0 };
  }

  let matched = sessId
    ? await env.DB.prepare("SELECT id, order_id FROM payment_transactions WHERE provider = ? AND provider_session_id = ? ORDER BY id DESC LIMIT 1;")
        .bind(p, sessId)
        .first<{ id: number; order_id: number }>()
    : null;
  if (!matched && ref) {
    matched = await env.DB.prepare("SELECT id, order_id FROM payment_transactions WHERE provider = ? AND provider_reference = ? ORDER BY id DESC LIMIT 1;")
      .bind(p, ref)
      .first<{ id: number; order_id: number }>();
  }

  let updatedOrderId = 0;
  let procStatus = "IGNORED";
  if (matched && ["PAID", "FAILED", "EXPIRED", "CANCELLED"].includes(status)) {
    await applyPaymentOutcome(env.DB, Number(matched.id), status, payId, reason, `webhook:${p}`, false);
    updatedOrderId = Number(matched.order_id);
    procStatus = "PROCESSED";
  }

  const now = nowUTC();
  const hash = await sha256Hex(rawBody);
  await env.DB.prepare(
    `INSERT OR IGNORE INTO payment_webhook_events (
       provider, provider_event_id, event_type, signature_valid,
       payment_id, order_id, payload_sha256, processed_status, detail, received_at, processed_at
     ) VALUES (?, ?, ?, 1, ?, ?, ?, ?, ?, ?, ?);`
  )
    .bind(p, eventId, eventType, matched ? Number(matched.id) : 0, updatedOrderId, hash, procStatus, `status=${status}`, now, now)
    .run();

  return { received: true, duplicate: false, event_id: eventId, updated_order_id: updatedOrderId };
}

export async function simulateSandboxPayment(
  env: Env,
  paymentId: number,
  outcome: string,
  reason: string,
  ip: string
) {
  if (await getOfflineMode(env)) {
    throw new HttpError(503, "sandbox simulator disabled while offline mode is active");
  }
  const tx = await getPaymentTransaction(env.DB, paymentId);
  if (tx.provider !== "sandbox") throw new HttpError(400, "only sandbox transactions can be simulated");
  const target = outcome.trim().toUpperCase();
  if (!["PAID", "FAILED", "EXPIRED"].includes(target)) {
    throw new HttpError(400, "outcome must be PAID, FAILED, or EXPIRED");
  }

  const now = nowUTC();
  const payload = JSON.stringify({
    event_id: `sbx_evt_${randomHex(8)}`,
    event_type: `payment.${target.toLowerCase()}`,
    provider_session_id: tx.provider_session_id,
    provider_payment_id: target === "PAID" ? `sbx_pay_${randomHex(6)}` : "",
    provider_reference: tx.provider_reference,
    status: target,
    amount_cents: tx.amount_cents,
    failure_reason: reason,
    paid_at: target === "PAID" ? now : "",
  });
  const ts = String(Math.floor(Date.now() / 1000));
  const sig = await hmacSha256Hex(getSandboxSecret(env), `${ts}.${payload}`);
  const hdrs = new Headers({ "X-Agry-Sandbox-Signature": `t=${ts},v1=${sig}` });

  const wh = await handleSandboxWebhookOrSimulate(env, "sandbox", hdrs, payload, ip);
  return {
    simulated: true,
    duplicate: wh.duplicate,
    payment: await getPaymentTransaction(env.DB, tx.id),
    order: await getOrder(env.DB, tx.order_id),
  };
}

export async function refundPayment(
  env: Env,
  paymentId: number,
  input: { client_request_id?: string; amount_cents?: number; reason?: string },
  actorName: string
) {
  const reason = sanitizePlainText(input.reason, 240);
  if (!reason) throw new HttpError(400, "refund reason is required");
  const tx = await getPaymentTransaction(env.DB, paymentId);
  if (tx.status !== "PAID" && tx.status !== "PARTIALLY_REFUNDED") {
    throw new HttpError(400, `only PAID transactions can be refunded (got ${tx.status})`);
  }
  const remaining = tx.amount_cents - tx.refunded_cents;
  const amount = input.amount_cents && input.amount_cents > 0 ? Math.trunc(input.amount_cents) : remaining;
  if (amount <= 0 || amount > remaining) {
    throw new HttpError(400, `refund amount ${amount} exceeds remaining refundable balance ${remaining}`);
  }
  const idemKey = String(input.client_request_id || "").trim() || `ref-${tx.id}-${Date.now()}-${randomHex(4)}`;
  const existing = await env.DB.prepare("SELECT * FROM payment_refunds WHERE idempotency_key = ?;").bind(idemKey).first<PaymentRefund>();
  if (existing) {
    return { refund: existing, payment: await getPaymentTransaction(env.DB, tx.id), order: await getOrder(env.DB, tx.order_id), created: false };
  }

  const now = nowUTC();
  const providerRef = `${tx.provider.toUpperCase()}-REF-${randomHex(6)}`;
  const ins = await env.DB.prepare(
    `INSERT INTO payment_refunds (
       payment_id, order_id, idempotency_key, provider, provider_refund_id,
       amount_cents, reason, status, actor, created_at, updated_at
     ) VALUES (?, ?, ?, ?, ?, ?, ?, 'SUCCEEDED', ?, ?, ?);`
  )
    .bind(tx.id, tx.order_id, idemKey, tx.provider, providerRef, amount, reason, actorName, now, now)
    .run();

  const newRefunded = tx.refunded_cents + amount;
  const nextStatus = newRefunded >= tx.amount_cents ? "REFUNDED" : "PARTIALLY_REFUNDED";
  await env.DB.batch([
    env.DB.prepare("UPDATE payment_transactions SET refunded_cents = ?, status = ?, updated_at = ? WHERE id = ?;").bind(newRefunded, nextStatus, now, tx.id),
    env.DB.prepare("UPDATE orders SET payment_status = ?, version = version + 1, updated_at = ? WHERE id = ?;").bind(nextStatus, now, tx.order_id),
    env.DB.prepare("INSERT INTO audit_events (order_id, action, actor, detail, created_at) VALUES (?, 'PAYMENT_REFUNDED', ?, ?, ?);").bind(
      tx.order_id, actorName, `payment_id=${tx.id} amount_cents=${amount} reason=${reason}`, now
    ),
  ]);

  return {
    refund: {
      id: Number(ins.meta.last_row_id),
      payment_id: tx.id,
      order_id: tx.order_id,
      idempotency_key: idemKey,
      provider: tx.provider,
      provider_refund_id: providerRef,
      amount_cents: amount,
      reason,
      status: "SUCCEEDED",
      actor: actorName,
      created_at: now,
      updated_at: now,
    },
    payment: await getPaymentTransaction(env.DB, tx.id),
    order: await getOrder(env.DB, tx.order_id),
    created: true,
  };
}

export async function paymentReconciliation(db: D1Database, date: string) {
  const bizDate = date || businessDateUTC();
  const res = await db.prepare(`${PAY_SELECT} WHERE pt.business_date = ? ORDER BY pt.id DESC;`).bind(bizDate).all<Record<string, unknown>>();
  const txs = (res.results || []).map((r) => mapPayment(r));

  let paidCount = 0;
  let pendingCount = 0;
  let failedCount = 0;
  let expiredCount = 0;
  let gross = 0;
  let refunded = 0;

  const grouped = new Map<
    string,
    {
      provider: string;
      payment_method: string;
      paid_count: number;
      pending_count: number;
      failed_count: number;
      expired_count: number;
      gross_paid_cents: number;
      refunded_cents: number;
      net_settled_cents: number;
    }
  >();

  for (const t of txs) {
    const k = `${t.provider}|${t.payment_method}`;
    let g = grouped.get(k);
    if (!g) {
      g = {
        provider: t.provider,
        payment_method: t.payment_method,
        paid_count: 0,
        pending_count: 0,
        failed_count: 0,
        expired_count: 0,
        gross_paid_cents: 0,
        refunded_cents: 0,
        net_settled_cents: 0,
      };
      grouped.set(k, g);
    }
    if (["PAID", "PARTIALLY_REFUNDED", "REFUNDED"].includes(t.status)) {
      paidCount++;
      gross += t.amount_cents;
      refunded += t.refunded_cents;
      g.paid_count++;
      g.gross_paid_cents += t.amount_cents;
      g.refunded_cents += t.refunded_cents;
    } else if (["PENDING", "AWAITING_PAYMENT"].includes(t.status)) {
      pendingCount++;
      g.pending_count++;
    } else if (["FAILED", "CANCELLED"].includes(t.status)) {
      failedCount++;
      g.failed_count++;
    } else if (t.status === "EXPIRED") {
      expiredCount++;
      g.expired_count++;
    }
  }

  const byPM = [...grouped.values()].map((g) => ({
    ...g,
    net_settled_cents: g.gross_paid_cents - g.refunded_cents,
  }));

  return {
    business_date: bizDate,
    total_transactions: txs.length,
    paid_transactions: paidCount,
    pending_transactions: pendingCount,
    failed_transactions: failedCount,
    expired_transactions: expiredCount,
    gross_paid_cents: gross,
    refunded_cents: refunded,
    net_settled_cents: gross - refunded,
    unmatched_orders: 0,
    by_provider_method: byPM,
    transactions: txs,
  };
}

export function renderPaymentQRSVG(tx: PaymentTransaction): string {
  const payload = tx.qr_payload || tx.checkout_url || "";
  if (!payload) throw new HttpError(400, "this payment transaction does not have a QR payload");
  return generateQRSVG(payload);
}

export function exportPaymentsCSV(txs: PaymentTransaction[]): string {
  const esc = (v: string) => {
    const s = /^[=+\-@\t\r]/.test(v) ? `'${v}` : v;
    return /[",\n\r]/.test(s) ? `"${s.replace(/"/g, '""')}"` : s;
  };
  const fmt = (c: number) => `${(c / 100).toFixed(2)}`;
  const lines = [
    "payment_id,order_id,queue_number,business_date,provider,payment_method,status,currency,amount,refunded,net_settled,provider_reference,paid_at,created_by,created_at",
  ];
  for (const t of txs) {
    const net = ["PAID", "PARTIALLY_REFUNDED", "REFUNDED"].includes(t.status) ? t.amount_cents - t.refunded_cents : 0;
    lines.push(
      [
        String(t.id),
        String(t.order_id),
        esc(t.queue_number || ""),
        t.business_date,
        esc(t.provider),
        esc(t.payment_method),
        t.status,
        t.currency,
        fmt(t.amount_cents),
        fmt(t.refunded_cents),
        fmt(net),
        esc(t.provider_reference || ""),
        t.paid_at || "",
        esc(t.created_by),
        t.created_at,
      ].join(",")
    );
  }
  return lines.join("\n") + "\n";
}

function normalizePreorderWallet(raw?: string): { wallet: "GCASH" | "MAYA" | "MARIBANK"; method: "GCASH" | "EWALLET" | "QRPH" } {
  const up = String(raw || "").trim().toUpperCase();
  if (up === "MAYA" || up === "PAYMAYA" || up === "EWALLET") {
    return { wallet: "MAYA", method: "EWALLET" };
  }
  if (up === "MARIBANK" || up === "SEABANK" || up === "QRPH") {
    return { wallet: "MARIBANK", method: "QRPH" };
  }
  return { wallet: "GCASH", method: "GCASH" };
}

export async function getLiveGatewaySummary(env: Env): Promise<{
  available: boolean;
  primary_provider: string;
  providers: string[];
  supported_wallets: string[];
}> {
  const { providers } = await listPaymentProviders(env);
  const configuredLive = providers.filter((p) => p.online && p.name !== "sandbox" && p.configured && p.available);
  return {
    available: configuredLive.length > 0,
    primary_provider: configuredLive[0]?.name || "",
    providers: configuredLive.map((p) => p.name),
    supported_wallets: ["GCASH", "MAYA", "MARIBANK"],
  };
}

async function createLiveGatewayCheckoutURL(
  env: Env,
  providerName: string,
  wallet: "GCASH" | "MAYA" | "MARIBANK",
  ord: { id: number; queue_number: string; claim_code?: string; total_cents: number },
  currency: string,
  returnUrl: string
): Promise<{ sessionId: string; ref: string; checkoutUrl: string; qrPayload: string } | null> {
  const desc = `Agri Drive Thru Order ${ord.claim_code || ord.queue_number} (${wallet})`;
  const safeReturn = returnUrl && (returnUrl.startsWith("http://") || returnUrl.startsWith("https://")) ? returnUrl : "";

  if (providerName === "paymongo") {
    const key = (env.AGRY_PAYMONGO_SECRET_KEY || "").trim();
    if (!key) return null;
    const ref = `AGRY-PM-${ord.id}-${randomHex(4)}`;
    const pmTypes = wallet === "GCASH" ? ["gcash"] : wallet === "MAYA" ? ["paymaya"] : ["qrph"];
    const attrs: Record<string, unknown> = {
      send_email_receipt: false,
      show_description: true,
      show_line_items: true,
      description: desc,
      reference_number: ref,
      payment_method_types: pmTypes,
      line_items: [{ currency, amount: ord.total_cents, name: desc, quantity: 1 }],
    };
    if (safeReturn) {
      attrs.success_url = safeReturn;
      attrs.cancel_url = safeReturn;
    }
    const resp = await fetch("https://api.paymongo.com/v1/checkout_sessions", {
      method: "POST",
      headers: {
        Authorization: "Basic " + btoa(`${key}:`),
        "Content-Type": "application/json",
        Accept: "application/json",
      },
      body: JSON.stringify({ data: { attributes: attrs } }),
    });
    if (!resp.ok) return null;
    const data = (await resp.json().catch(() => ({}))) as {
      data?: { id?: string; attributes?: { checkout_url?: string; reference_number?: string } };
    };
    const checkoutUrl = String(data?.data?.attributes?.checkout_url || "").trim();
    if (!data?.data?.id || !checkoutUrl) return null;
    return {
      sessionId: data.data.id,
      ref: data.data.attributes?.reference_number || ref,
      checkoutUrl,
      qrPayload: checkoutUrl,
    };
  }

  if (providerName === "maya") {
    const pub = (env.AGRY_MAYA_PUBLIC_KEY || "").trim();
    if (!pub) return null;
    const ref = `AGRY-MY-${ord.id}-${randomHex(4)}`;
    const base = pub.startsWith("pk-") && !pub.includes("sandbox") ? "https://pg.paymaya.com" : "https://pg-sandbox.paymaya.com";
    const body: Record<string, unknown> = {
      totalAmount: { value: (ord.total_cents / 100).toFixed(2), currency },
      requestReferenceNumber: ref,
    };
    if (safeReturn) {
      body.redirectUrl = { success: safeReturn, failure: safeReturn, cancel: safeReturn };
    }
    const resp = await fetch(`${base}/checkout/v1/checkouts`, {
      method: "POST",
      headers: {
        Authorization: "Basic " + btoa(`${pub}:`),
        "Content-Type": "application/json",
      },
      body: JSON.stringify(body),
    });
    if (!resp.ok) return null;
    const out = (await resp.json().catch(() => ({}))) as { checkoutId?: string; redirectUrl?: string; qrCode?: string };
    const checkoutUrl = String(out?.redirectUrl || "").trim();
    if (!out?.checkoutId || !checkoutUrl) return null;
    return {
      sessionId: out.checkoutId,
      ref,
      checkoutUrl,
      qrPayload: String(out.qrCode || checkoutUrl),
    };
  }

  if (providerName === "xendit") {
    const key = (env.AGRY_XENDIT_SECRET_KEY || "").trim();
    if (!key) return null;
    const ref = `AGRY-XD-${ord.id}-${randomHex(4)}`;
    const methods = wallet === "GCASH" ? ["GCASH"] : wallet === "MAYA" ? ["PAYMAYA"] : ["QRPH"];
    const body: Record<string, unknown> = {
      external_id: ref,
      amount: Number((ord.total_cents / 100).toFixed(2)),
      currency,
      description: desc,
      payment_methods: methods,
    };
    if (safeReturn) {
      body.success_redirect_url = safeReturn;
      body.failure_redirect_url = safeReturn;
    }
    const resp = await fetch("https://api.xendit.co/v2/invoices", {
      method: "POST",
      headers: {
        Authorization: "Basic " + btoa(`${key}:`),
        "Content-Type": "application/json",
      },
      body: JSON.stringify(body),
    });
    if (!resp.ok) return null;
    const out = (await resp.json().catch(() => ({}))) as { id?: string; external_id?: string; invoice_url?: string; qr_string?: string };
    const checkoutUrl = String(out?.invoice_url || "").trim();
    if (!out?.id || !checkoutUrl) return null;
    return {
      sessionId: out.id,
      ref: out.external_id || ref,
      checkoutUrl,
      qrPayload: String(out.qr_string || checkoutUrl),
    };
  }

  return null;
}

export async function createPreorderCheckoutSession(
  env: Env,
  orderId: number,
  trackerToken: string,
  input: { wallet?: string; return_url?: string }
): Promise<Record<string, unknown>> {
  const ord = await getPreorderByToken(env.DB, orderId, trackerToken);
  if (ord.payment_status === "PAID") {
    return {
      mode: "already_paid",
      order_id: ord.id,
      amount_cents: ord.total_cents,
    };
  }
  const { wallet, method } = normalizePreorderWallet(input.wallet);
  const qrCfg = await getPaymentQRConfig(env.DB);
  const { offline_mode, providers } = await listPaymentProviders(env);

  let chosenName = "";
  if (!offline_mode) {
    const orderPref = wallet === "MAYA" ? ["maya", "paymongo", "xendit"] : ["paymongo", "xendit", "maya"];
    for (const name of orderPref) {
      const p = providers.find((x) => x.name === name && x.configured && x.available && x.supported_methods.includes(method));
      if (p) {
        chosenName = p.name;
        break;
      }
    }
  }

  if (!chosenName) {
    return {
      mode: "static_qr",
      wallet,
      order_id: ord.id,
      claim_code: ord.claim_code,
      amount_cents: ord.total_cents,
      qr_image_url: qrCfg.image_url,
      provider_label: qrCfg.provider_label,
      account_name: qrCfg.account_name,
      mobile_mask: qrCfg.mobile_mask,
      instructions: qrCfg.instructions,
    };
  }

  const settings = await getSettings(env.DB);
  const currency = settings.currency_code || "PHP";
  const idemKey = `pre-chk-${ord.id}-${wallet}-${Math.floor(Date.now() / 30000)}`;

  // Idempotent short-circuit before calling external payment gateway APIs (prevents duplicate charges/500s on double-tap)
  const existingTx = await env.DB.prepare(
    `SELECT id, provider, checkout_url, qr_payload, status FROM payment_transactions WHERE idempotency_key = ? LIMIT 1;`
  )
    .bind(idemKey)
    .first<{ id: number; provider: string; checkout_url: string; qr_payload: string; status: string }>();
  if (existingTx && existingTx.checkout_url) {
    return {
      mode: "gateway",
      wallet,
      provider: existingTx.provider,
      payment_id: Number(existingTx.id),
      order_id: ord.id,
      claim_code: ord.claim_code,
      amount_cents: ord.total_cents,
      checkout_url: existingTx.checkout_url,
      qr_payload: existingTx.qr_payload,
      status: existingTx.status,
    };
  }

  const live = await createLiveGatewayCheckoutURL(
    env,
    chosenName,
    wallet,
    ord,
    currency,
    String(input.return_url || "").trim()
  ).catch(() => null);

  if (!live) {
    return {
      mode: "static_qr",
      wallet,
      order_id: ord.id,
      claim_code: ord.claim_code,
      amount_cents: ord.total_cents,
      qr_image_url: qrCfg.image_url,
      provider_label: qrCfg.provider_label,
      account_name: qrCfg.account_name,
      mobile_mask: qrCfg.mobile_mask,
      instructions: qrCfg.instructions,
      gateway_notice: "Live gateway temporarily unavailable; showing Merchant QR Ph.",
    };
  }

  const now = nowUTC();
  const expStr = new Date(Date.now() + 600 * 1000).toISOString().replace(/\.\d{3}Z$/, "Z");
  let newPayId = 0;
  try {
    const ins = await env.DB.prepare(
      `INSERT INTO payment_transactions (
         order_id, business_date, idempotency_key, provider, payment_method, status,
         amount_cents, refunded_cents, currency, amount_tendered_cents, change_cents,
         provider_session_id, provider_payment_id, provider_reference,
         checkout_url, qr_payload, failure_reason, expires_at, paid_at,
         created_by, created_at, updated_at
       ) VALUES (?, ?, ?, ?, ?, 'AWAITING_PAYMENT', ?, 0, ?, 0, 0, ?, '', ?, ?, ?, '', ?, '', ?, ?, ?);`
    )
      .bind(
        ord.id,
        businessDateUTC(),
        idemKey,
        chosenName,
        method,
        ord.total_cents,
        currency,
        live.sessionId,
        live.ref,
        live.checkoutUrl,
        live.qrPayload,
        expStr,
        `online:${wallet}`,
        now,
        now
      )
      .run();
    newPayId = Number(ins.meta.last_row_id);
  } catch (err) {
    const raced = await env.DB.prepare(
      `SELECT id, provider, checkout_url, qr_payload, status FROM payment_transactions WHERE idempotency_key = ? LIMIT 1;`
    )
      .bind(idemKey)
      .first<{ id: number; provider: string; checkout_url: string; qr_payload: string; status: string }>();
    if (raced && raced.checkout_url) {
      return {
        mode: "gateway",
        wallet,
        provider: raced.provider,
        payment_id: Number(raced.id),
        order_id: ord.id,
        claim_code: ord.claim_code,
        amount_cents: ord.total_cents,
        checkout_url: raced.checkout_url,
        qr_payload: raced.qr_payload,
        status: raced.status,
      };
    }
    throw err;
  }

  await env.DB.prepare(
    "INSERT INTO audit_events (order_id, action, actor, detail, created_at) VALUES (?, 'PAYMENT_SESSION_CREATED', ?, ?, ?);"
  )
    .bind(ord.id, `online:${wallet}`, `payment_id=${newPayId} provider=${chosenName} wallet=${wallet} ref=${live.ref}`, now)
    .run();

  return {
    mode: "gateway",
    wallet,
    provider: chosenName,
    payment_id: newPayId,
    order_id: ord.id,
    claim_code: ord.claim_code,
    amount_cents: ord.total_cents,
    checkout_url: live.checkoutUrl,
    qr_payload: live.qrPayload,
    status: "AWAITING_PAYMENT",
  };
}


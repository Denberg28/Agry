// Format — Exact integer money and milli-unit weight helpers
// Mirrors internal/domain/state.go integer math so UI previews match backend totals.

export function formatMoney(cents, symbol = "₱") {
  const n = Math.trunc(Number(cents) || 0);
  const sign = n < 0 ? "-" : "";
  const abs = Math.abs(n);
  const whole = Math.floor(abs / 100);
  const frac = String(abs % 100).padStart(2, "0");
  return `${sign}${symbol}${whole.toLocaleString("en-US")}.${frac}`;
}

export function formatMilli(milli) {
  const n = Math.trunc(Number(milli) || 0);
  const sign = n < 0 ? "-" : "";
  const abs = Math.abs(n);
  const whole = Math.floor(abs / 1000);
  const frac = String(abs % 1000).padStart(3, "0").replace(/0+$/, "");
  return frac ? `${sign}${whole}.${frac}` : `${sign}${whole}`;
}

export function parseDecimalToCents(raw) {
  const val = Number(String(raw ?? "").trim());
  if (!Number.isFinite(val) || val < 0) return 0;
  return Math.round(val * 100);
}

export function parseDecimalToMilli(raw) {
  const val = Number(String(raw ?? "").trim());
  if (!Number.isFinite(val) || val <= 0) return 0;
  return Math.round(val * 1000);
}

export function computeLineTotalCents(unitPriceCents, qtyMilli) {
  return Math.floor((unitPriceCents * qtyMilli + 500) / 1000);
}

export function computeTicketTotals(items, discountType, discountValue, taxRateBps) {
  let subtotal = 0;
  for (const it of items) {
    subtotal += computeLineTotalCents(it.price_cents, it.qty_milli);
  }
  let discount = 0;
  if (discountType === "FLAT") {
    discount = Math.max(0, Math.trunc(discountValue || 0));
  } else if (discountType === "PERCENT") {
    const bps = Math.min(10000, Math.max(0, Math.trunc(discountValue || 0)));
    discount = Math.floor((subtotal * bps + 5000) / 10000);
  }
  if (discount > subtotal) discount = subtotal;
  const taxable = subtotal - discount;
  const tax = Math.floor((taxable * (taxRateBps || 0) + 5000) / 10000);
  return {
    subtotal,
    discount,
    tax,
    total: taxable + tax,
  };
}

export function elapsedSeconds(isoString) {
  const ts = Date.parse(isoString);
  if (Number.isNaN(ts)) return 0;
  return Math.max(0, Math.floor((Date.now() - ts) / 1000));
}

export function formatDuration(seconds) {
  const mins = Math.floor(seconds / 60);
  const secs = seconds % 60;
  return `${String(mins).padStart(2, "0")}:${String(secs).padStart(2, "0")}`;
}

export function todayLocalISO() {
  const d = new Date();
  const y = d.getFullYear();
  const m = String(d.getMonth() + 1).padStart(2, "0");
  const day = String(d.getDate()).padStart(2, "0");
  return `${y}-${m}-${day}`;
}

// UI — Safe DOM helper avoiding raw innerHTML injection of untrusted strings
export function el(tag, attrs = {}, children = []) {
  const node = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (v === undefined || v === null) continue;
    if (k === "class") node.className = v;
    else if (k === "text") node.textContent = v;
    else if (k.startsWith("on") && typeof v === "function") {
      node.addEventListener(k.slice(2).toLowerCase(), v);
    } else if (k === "disabled" || k === "checked" || k === "selected") {
      node[k] = Boolean(v);
    } else {
      node.setAttribute(k, String(v));
    }
  }
  for (const child of children) {
    if (child === null || child === undefined) continue;
    if (typeof child === "string") node.appendChild(document.createTextNode(child));
    else node.appendChild(child);
  }
  return node;
}

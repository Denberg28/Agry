// Worker — CSV Interop (with Formula Injection Defense), Thermal Receipts & SVG QR Code

import qrcode from "qrcode-generator";
import {
  computeOrderControlCode,
  formatSINumber,
  normalizeReceiptTemplate,
  parseDecimalToCents,
  parseDecimalToMilli,
} from "./domain";
import { HttpError, Order, Product, Settings } from "./types";

function csvSafeCell(val: string): string {
  const s = String(val ?? "");
  if (s.length > 0 && "=+-@\t\r".includes(s[0])) {
    return `'${s}`;
  }
  return s;
}

export function csvEscape(val: string): string {
  const safe = csvSafeCell(val);
  if (/[",\r\n]/.test(safe)) {
    return `"${safe.replace(/"/g, '""')}"`;
  }
  return safe;
}

export function formatMoneyPlain(cents: number): string {
  const sign = cents < 0 ? "-" : "";
  const abs = Math.abs(Math.trunc(cents));
  return `${sign}${Math.floor(abs / 100)}.${String(abs % 100).padStart(2, "0")}`;
}

function formatMilliPlain(milli: number): string {
  const sign = milli < 0 ? "-" : "";
  const abs = Math.abs(Math.trunc(milli));
  return `${sign}${Math.floor(abs / 1000)}.${String(abs % 1000).padStart(3, "0")}`;
}

export function exportCatalogCSV(products: Product[]): string {
  const rows = [
    ["sku", "name", "category", "unit", "price", "weighted", "stock", "low_stock", "active"].join(","),
  ];
  for (const p of products) {
    rows.push(
      [
        csvEscape(p.sku),
        csvEscape(p.name),
        csvEscape(p.category),
        csvEscape(p.unit),
        formatMoneyPlain(p.price_cents),
        String(Boolean(p.weighted)),
        formatMilliPlain(p.stock_milli),
        formatMilliPlain(p.low_stock_milli),
        String(Boolean(p.active)),
      ].join(",")
    );
  }
  return rows.join("\r\n") + "\r\n";
}

function parseCSVLines(text: string): string[][] {
  const rows: string[][] = [];
  let row: string[] = [];
  let cell = "";
  let inQuotes = false;

  for (let i = 0; i < text.length; i++) {
    const ch = text[i];
    if (inQuotes) {
      if (ch === '"') {
        if (text[i + 1] === '"') {
          cell += '"';
          i++;
        } else {
          inQuotes = false;
        }
      } else {
        cell += ch;
      }
    } else if (ch === '"') {
      inQuotes = true;
    } else if (ch === ",") {
      row.push(cell);
      cell = "";
    } else if (ch === "\r") {
      if (text[i + 1] === "\n") i++;
      row.push(cell);
      rows.push(row);
      row = [];
      cell = "";
    } else if (ch === "\n") {
      row.push(cell);
      rows.push(row);
      row = [];
      cell = "";
    } else {
      cell += ch;
    }
  }
  if (cell.length > 0 || row.length > 0) {
    row.push(cell);
    rows.push(row);
  }
  return rows.filter((r) => r.some((c) => c.trim() !== ""));
}

export function parseCatalogCSV(csvText: string): Partial<Product>[] {
  const lines = parseCSVLines(csvText.replace(/^\uFEFF/, ""));
  if (lines.length < 2) {
    throw new HttpError(400, "CSV requires a header row and at least one product row");
  }
  const header = lines[0].map((h) => h.trim().toLowerCase());
  const idx = (name: string) => header.indexOf(name);
  const iSku = idx("sku");
  const iName = idx("name");
  const iPrice = idx("price");
  if (iSku < 0 || iName < 0 || iPrice < 0) {
    throw new HttpError(400, "CSV header must include sku, name, price");
  }

  const out: Partial<Product>[] = [];
  for (let r = 1; r < lines.length; r++) {
    const cols = lines[r];
    const get = (colIdx: number) => (colIdx >= 0 && colIdx < cols.length ? cols[colIdx].trim() : "");
    const weightedRaw = get(idx("weighted")).toLowerCase();
    const activeRaw = get(idx("active")).toLowerCase();
    out.push({
      sku: get(iSku),
      name: get(iName),
      category: get(idx("category")) || "Produce",
      unit: get(idx("unit")) || "kg",
      price_cents: parseDecimalToCents(get(iPrice)),
      weighted: weightedRaw === "true" || weightedRaw === "1" || weightedRaw === "yes",
      stock_milli: parseDecimalToMilli(get(idx("stock")) || "0"),
      low_stock_milli: parseDecimalToMilli(get(idx("low_stock")) || "5"),
      active: activeRaw === "" ? true : activeRaw === "true" || activeRaw === "1" || activeRaw === "yes",
    });
  }
  return out;
}

export function exportOrdersCSV(orders: Order[]): string {
  const rows = [
    [
      "order_id",
      "queue_number",
      "business_date",
      "source",
      "claim_code",
      "lane",
      "vehicle_tag",
      "status",
      "payment_status",
      "payment_method",
      "subtotal",
      "discount",
      "tax",
      "total",
      "created_at",
      "completed_at",
      "void_reason",
    ].join(","),
  ];
  for (const o of orders) {
    rows.push(
      [
        String(o.id),
        csvEscape(o.queue_number),
        o.business_date,
        csvEscape(o.source),
        csvEscape(o.claim_code),
        csvEscape(o.lane),
        csvEscape(o.vehicle_tag),
        o.status,
        o.payment_status,
        csvEscape(o.payment_method),
        formatMoneyPlain(o.subtotal_cents),
        formatMoneyPlain(o.discount_cents),
        formatMoneyPlain(o.tax_cents),
        formatMoneyPlain(o.total_cents),
        o.created_at,
        o.completed_at,
        csvEscape(o.void_reason),
      ].join(",")
    );
  }
  return rows.join("\r\n") + "\r\n";
}

function formatCompactReceiptTimePHT(raw: string): string {
  const dt = new Date(raw);
  if (Number.isNaN(dt.getTime())) return String(raw || "").slice(0, 20);
  const ph = new Date(dt.getTime() + 8 * 60 * 60 * 1000);
  const mm = String(ph.getUTCMonth() + 1).padStart(2, "0");
  const dd = String(ph.getUTCDate()).padStart(2, "0");
  const yy = String(ph.getUTCFullYear()).slice(-2);
  let h = ph.getUTCHours();
  const ampm = h >= 12 ? "PM" : "AM";
  h = h % 12 || 12;
  const hh = String(h).padStart(2, "0");
  const min = String(ph.getUTCMinutes()).padStart(2, "0");
  return `${mm}/${dd}/${yy} ${hh}:${min}${ampm}`;
}

function wrapReceiptWords(s: string, width: number): string[] {
  const words = String(s || "").trim().split(/\s+/).filter(Boolean);
  if (!words.length) return [];
  const out: string[] = [];
  let cur = "";
  for (const w of words) {
    if (!cur) {
      cur = w;
    } else if (cur.length + 1 + w.length <= width) {
      cur += " " + w;
    } else {
      out.push(cur);
      cur = w;
    }
  }
  if (cur) out.push(cur);
  return out;
}

function truncateReceipt(s: string, max: number): string {
  const chars = Array.from(String(s || ""));
  if (chars.length <= max) return chars.join("");
  if (max <= 3) return chars.slice(0, Math.max(0, max)).join("");
  return chars.slice(0, max - 3).join("") + "...";
}

export interface ReceiptMeta {
  cashier_name?: string;
  bagger_name?: string;
}

export function extractBaggerFromShiftNotes(notes: string): string {
  const idx = String(notes || "").indexOf("[Bagger:");
  if (idx < 0) return "";
  const rest = String(notes).slice(idx + "[Bagger:".length);
  const end = rest.indexOf("]");
  return (end < 0 ? rest : rest.slice(0, end)).trim();
}

function formatReferenceReceiptTimePHT(iso: string): string {
  const ms = Date.parse(iso);
  if (!Number.isFinite(ms)) return truncateReceipt(iso, 22);
  const pht = new Date(ms + 8 * 3600 * 1000);
  const dd = String(pht.getUTCDate()).padStart(2, "0");
  const mm = String(pht.getUTCMonth() + 1).padStart(2, "0");
  const yyyy = String(pht.getUTCFullYear());
  let hh = pht.getUTCHours();
  const ap = hh >= 12 ? "PM" : "AM";
  hh = hh % 12 || 12;
  const min = String(pht.getUTCMinutes()).padStart(2, "0");
  return `${dd}/${mm}/${yyyy}, ${String(hh).padStart(2, "0")}:${min} ${ap}`;
}

export function formatReceiptText(ord: Order, cfg: Settings, width?: number, meta: ReceiptMeta = {}): string {
  const tpl = normalizeReceiptTemplate(cfg.receipt_template);
  let w = Number(width || tpl.paper_width || 32);
  if (!Number.isFinite(w) || w < 24 || w > 64) w = 32;
  const hr = "-".repeat(w);
  const eq = "=".repeat(w);
  const sym = cfg.currency_symbol || "₱";
  const money = (c: number) => `${sym}${formatMoneyPlain(c)}`;
  const siNumber = formatSINumber(ord.id, tpl);
  const controlCode = computeOrderControlCode(ord, tpl);
  const padLine = (left: string, right: string) => {
    let l = left;
    const rLen = Array.from(right).length;
    let lLen = Array.from(l).length;
    if (w - lLen - rLen < 1) {
      const avail = w - rLen - 1;
      if (avail >= 4 && lLen > avail) {
        l = truncateReceipt(l, avail);
        lLen = Array.from(l).length;
      }
    }
    const gap = Math.max(1, w - lLen - rLen);
    return `${l}${" ".repeat(gap)}${right}`;
  };
  const center = (s: string) => {
    const clean = String(s || "").trim();
    const len = Array.from(clean).length;
    if (len >= w) return truncateReceipt(clean, w);
    const left = Math.floor((w - len) / 2);
    return `${" ".repeat(left)}${clean}`;
  };

  const lines: string[] = [];
  const headerTitle = tpl.header_title || cfg.store_name || "Agri Drive Thru";
  const headerSub = tpl.header_sub || cfg.store_address || "";
  if (headerTitle) {
    for (const ln of wrapReceiptWords(headerTitle, w)) lines.push(center(ln));
  }
  if (tpl.operated_by) {
    const op = /^(oprtd|operated)/i.test(tpl.operated_by) ? tpl.operated_by : `Oprtd by: ${tpl.operated_by}`;
    for (const ln of wrapReceiptWords(op, w)) lines.push(center(ln));
  }
  if (headerSub) {
    for (const ln of wrapReceiptWords(headerSub, w)) lines.push(center(ln));
  }
  if (tpl.tin_line) {
    for (const ln of wrapReceiptWords(tpl.tin_line, w)) lines.push(center(ln));
  }
  if (tpl.header_extra) {
    for (const raw of tpl.header_extra.split("\n")) {
      const t = raw.trim();
      if (!t) continue;
      for (const ln of wrapReceiptWords(t, w)) lines.push(center(ln));
    }
  }

  if (tpl.serial_number || tpl.min_number || tpl.ptu_number) {
    lines.push("");
    if (tpl.serial_number) {
      const sn = /^sn:/i.test(tpl.serial_number) ? tpl.serial_number : `SN:${tpl.serial_number}`;
      for (const ln of wrapReceiptWords(sn, w)) lines.push(center(ln));
    }
    if (tpl.min_number) {
      const mn = /^min:/i.test(tpl.min_number) ? tpl.min_number : `MIN:${tpl.min_number}`;
      for (const ln of wrapReceiptWords(mn, w)) lines.push(center(ln));
    }
    if (tpl.ptu_number) {
      const ptu = /^ptu/i.test(tpl.ptu_number) ? tpl.ptu_number : `PTU #: ${tpl.ptu_number}`;
      for (const ln of wrapReceiptWords(ptu, w)) lines.push(center(ln));
    }
  }
  if (tpl.show_trx_details) {
    lines.push(padLine("SI:", siNumber));
  }

  lines.push(eq);
  let hasDriveThruMeta = false;
  if (tpl.show_queue_lane) {
    const val = ord.lane ? `${ord.queue_number} (${ord.lane})` : ord.queue_number;
    lines.push(padLine("Queue:", val));
    hasDriveThruMeta = true;
  }
  if (ord.claim_code) {
    lines.push(padLine("Claim:", ord.claim_code));
    hasDriveThruMeta = true;
  }
  if (tpl.show_customer && ord.customer_name) {
    lines.push(padLine("Customer:", truncateReceipt(ord.customer_name, Math.max(8, w - 10))));
    hasDriveThruMeta = true;
  }
  if (tpl.show_customer && ord.pickup_slot && ord.source === "PREORDER") {
    lines.push(padLine("Pickup:", ord.pickup_slot));
    hasDriveThruMeta = true;
  }
  if (tpl.show_vehicle && ord.vehicle_tag) {
    lines.push(padLine("Vehicle:", truncateReceipt(ord.vehicle_tag, Math.max(8, w - 9))));
    hasDriveThruMeta = true;
  }
  if (tpl.show_order_id) {
    lines.push(padLine("Order #:", String(ord.id)));
    hasDriveThruMeta = true;
  }
  if (tpl.show_status) {
    lines.push(padLine("Status:", `${ord.status}/${ord.payment_status}`));
    hasDriveThruMeta = true;
  }
  if (tpl.show_time && ord.created_at) {
    lines.push(padLine("Time:", formatCompactReceiptTimePHT(ord.created_at)));
    hasDriveThruMeta = true;
  }
  if (hasDriveThruMeta) lines.push(hr);

  const vatFlag = ord.tax_rate_bps > 0 ? "V" : "";
  let itemCount = 0;
  for (const it of ord.items) {
    itemCount += !it.weighted && it.qty_milli % 1000 === 0 && it.qty_milli > 0 ? Math.trunc(it.qty_milli / 1000) : 1;
    const right = money(it.line_total_cents) + vatFlag;
    const qtyTrim = formatMilliPlain(it.qty_milli).replace(/\.?0+$/, "");
    if (tpl.show_unit_price) {
      lines.push(truncateReceipt(it.product_name, w));
      lines.push(padLine(` ${qtyTrim} ${it.unit} x ${money(it.unit_price_cents)}`, right));
    } else {
      const prefix = `${qtyTrim}${it.unit} `;
      const maxName = Math.max(6, w - Array.from(right).length - 1 - Array.from(prefix).length);
      lines.push(padLine(prefix + truncateReceipt(it.product_name, maxName), right));
    }
    if (it.notes) lines.push(" * " + truncateReceipt(it.notes, Math.max(6, w - 3)));
  }

  lines.push(hr);
  lines.push(padLine("Items Purchased:", String(itemCount)));
  lines.push(padLine("Sub Total:", money(ord.subtotal_cents)));
  if (ord.discount_cents > 0) lines.push(padLine("Discount:", `-${money(ord.discount_cents)}`));
  if (ord.tax_cents > 0) lines.push(padLine(`Tax (${(ord.tax_rate_bps / 100).toFixed(2)}%):`, money(ord.tax_cents)));
  lines.push(eq);
  lines.push(padLine("TOTAL:", money(ord.total_cents)));

  if (tpl.show_payment && ord.payment_status === "PAID") {
    const payLabel = !ord.payment_method || ord.payment_method.toUpperCase() === "CASH" ? "Cash:" : `Paid (${ord.payment_method}):`;
    lines.push(padLine(payLabel, money(ord.amount_tendered_cents)));
    if (ord.change_cents > 0) lines.push(padLine("Change:", money(ord.change_cents)));
    if (ord.payment_ref) lines.push(padLine("Ref:", truncateReceipt(ord.payment_ref, Math.max(8, w - 5))));
  }
  if (ord.void_reason) {
    lines.push(hr);
    lines.push(`VOID: ${truncateReceipt(ord.void_reason, Math.max(8, w - 6))}`);
  }

  if (tpl.show_customer_blank) {
    const blankRule = "_".repeat(Math.max(8, w - 9));
    lines.push("");
    lines.push(padLine("NAME:", blankRule));
    lines.push(padLine("TIN:", blankRule));
    lines.push(padLine("ADDRESS:", blankRule));
  }

  if (tpl.show_vat_breakdown) {
    const vatable = ord.tax_rate_bps > 0 ? Math.max(0, ord.subtotal_cents - ord.discount_cents) : 0;
    const vatAmt = ord.tax_rate_bps > 0 ? ord.tax_cents : 0;
    const exempt = ord.tax_rate_bps > 0 ? 0 : ord.total_cents;
    lines.push("");
    lines.push(padLine("VATABLE SALES", formatMoneyPlain(vatable)));
    lines.push(padLine("VAT AMOUNT", formatMoneyPlain(vatAmt)));
    lines.push(padLine("VAT EXEMPT SALE", formatMoneyPlain(exempt)));
    lines.push(padLine("ZERO RATED", formatMoneyPlain(0)));
  }

  if (tpl.show_cashier) {
    const cashier = String(meta.cashier_name || "").trim() || "Cashier";
    const bagger = String(meta.bagger_name || ord.assigned_packer || "").trim();
    lines.push("");
    lines.push(padLine("Cashier:", truncateReceipt(cashier, Math.max(8, w - 9))));
    lines.push(padLine("Bagger/Checker:", bagger ? truncateReceipt(bagger, Math.max(6, w - 16)) : "_".repeat(Math.max(6, w - 16))));
  }

  if (tpl.show_trx_details) {
    lines.push("");
    lines.push(padLine("Trx:", controlCode));
    if (ord.created_at) lines.push(truncateReceipt(formatReferenceReceiptTimePHT(ord.created_at), w));
    lines.push(padLine("SI:", siNumber));
  }

  if (tpl.provider_block) {
    lines.push(eq);
    for (const raw of tpl.provider_block.split("\n")) {
      const t = raw.trim();
      if (!t) continue;
      for (const ln of wrapReceiptWords(t, w)) lines.push(center(ln));
    }
  }

  const footerMain = tpl.footer_text || cfg.receipt_footer || "";
  if (footerMain || tpl.footer_extra) {
    lines.push(eq);
    for (const block of [footerMain, tpl.footer_extra]) {
      if (!block) continue;
      for (const raw of block.split("\n")) {
        const t = raw.trim();
        if (!t) continue;
        for (const ln of wrapReceiptWords(t, w)) lines.push(center(ln));
      }
    }
    lines.push(eq);
  }

  if (tpl.show_barcode) {
    const docKind = ord.status === "VOIDED" || ord.status === "CANCELLED" ? ord.status : "SALE";
    lines.push(docKind);
    lines.push(center(`*${controlCode}*`));
  }
  return lines.join("\n") + "\n";
}

export function formatPackingSlipText(ord: Order, cfg: Settings, width?: number, meta: ReceiptMeta = {}): string {
  const tpl = normalizeReceiptTemplate(cfg.receipt_template);
  let w = Number(width || tpl.paper_width || 32);
  if (!Number.isFinite(w) || w < 24 || w > 64) w = 32;
  const hr = "-".repeat(w);
  const eq = "=".repeat(w);
  const siNumber = formatSINumber(ord.id, tpl);
  const controlCode = computeOrderControlCode(ord, tpl);
  const storeName = tpl.header_title || cfg.store_name || "AGRI DRIVE THRU";
  const center = (s: string) => {
    const t = truncateReceipt(String(s || "").trim(), w);
    const pad = Math.max(0, Math.floor((w - Array.from(t).length) / 2));
    return " ".repeat(pad) + t;
  };
  const padLine = (left: string, right: string) => {
    let l = left;
    const rLen = Array.from(right).length;
    let lLen = Array.from(l).length;
    if (w - lLen - rLen < 1) {
      const avail = w - rLen - 1;
      if (avail >= 4 && lLen > avail) {
        l = truncateReceipt(l, avail);
        lLen = Array.from(l).length;
      }
    }
    const gap = Math.max(1, w - lLen - rLen);
    return `${l}${" ".repeat(gap)}${right}`;
  };
  const lines: string[] = [
    eq,
    center("*** PACKING SECTION COPY ***"),
    center("INTERNAL PACKING SLIP ONLY"),
    eq,
    center(storeName),
    padLine(`QUEUE: ${ord.queue_number}`, `[${ord.lane}]`),
  ];
  if (ord.vehicle_tag) lines.push(padLine("VEHICLE:", truncateReceipt(ord.vehicle_tag, w - 9)));
  if (ord.customer_name) lines.push(padLine("CUSTOMER:", truncateReceipt(ord.customer_name, w - 10)));
  if (ord.claim_code) lines.push(padLine("CLAIM:", ord.claim_code));
  lines.push(padLine(`SI: ${siNumber}`, formatCompactReceiptTimePHT(ord.created_at)));
  if (meta.cashier_name) lines.push(padLine("Cashier:", truncateReceipt(meta.cashier_name, w - 9)));
  const packer = (ord.assigned_packer || meta.bagger_name || "").trim();
  if (packer) lines.push(padLine("Packer:", truncateReceipt(packer, w - 8)));
  if (ord.notes) {
    for (const l of wrapReceiptWords(`NOTE: ${ord.notes}`, w)) lines.push(l);
  }
  lines.push(hr, center("--- PACKING SECTION ---"), hr);
  for (const it of ord.items || []) {
    const tag = it.weighted ? " [WEIGH]" : "";
    const qtyTrim = formatMilliPlain(it.qty_milli).replace(/\.?0+$/, "");
    const wrapped = wrapReceiptWords(`[ ] ${qtyTrim} ${it.unit}  ${it.product_name}${tag}`, w);
    wrapped.forEach((l, idx) => lines.push(idx === 0 ? l : `    ${truncateReceipt(l, Math.max(4, w - 4))}`));
    if (it.sku) lines.push(`    SKU: ${truncateReceipt(it.sku, Math.max(4, w - 9))}`);
    if (it.notes) {
      for (const nl of wrapReceiptWords(`Note: ${it.notes}`, Math.max(8, w - 4))) lines.push(`    ${nl}`);
    }
  }
  lines.push(
    hr,
    padLine("Items to Pack:", String((ord.items || []).length)),
    padLine("Payment:", String(ord.payment_status || "")),
    "",
    center("PACKING SECTION COPY")
  );
  if (tpl.show_barcode && controlCode) lines.push(center(`*${controlCode}*`));
  lines.push(eq, center("*** PACKING SECTION COPY ***"), eq);
  return lines.join("\n") + "\n";
}

export function generateQRSVG(targetURL: string): string {
  const qr = qrcode(0, "M");
  qr.addData(targetURL);
  qr.make();
  const count = qr.getModuleCount();
  const quiet = 2;
  const size = count + quiet * 2;
  let path = "";
  for (let r = 0; r < count; r++) {
    for (let c = 0; c < count; c++) {
      if (qr.isDark(r, c)) {
        path += `M${c + quiet},${r + quiet}h1v1h-1z`;
      }
    }
  }
  return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 ${size} ${size}" shape-rendering="crispEdges"><rect width="${size}" height="${size}" fill="#ffffff"/><path d="${path}" fill="#0b3321"/></svg>`;
}

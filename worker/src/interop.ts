// Worker — CSV Interop (with Formula Injection Defense), Thermal Receipts & SVG QR Code

import qrcode from "qrcode-generator";
import { parseDecimalToCents, parseDecimalToMilli } from "./domain";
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

export function formatReceiptText(ord: Order, cfg: Settings, width = 42): string {
  const w = width === 32 ? 32 : 42;
  const hr = "-".repeat(w);
  const sym = cfg.currency_symbol || "₱";
  const money = (c: number) => `${sym}${formatMoneyPlain(c)}`;
  const padLine = (left: string, right: string) => {
    const gap = Math.max(1, w - left.length - right.length);
    return `${left}${" ".repeat(gap)}${right}`;
  };
  const center = (s: string) => {
    if (s.length >= w) return s.slice(0, w);
    const left = Math.floor((w - s.length) / 2);
    return `${" ".repeat(left)}${s}`;
  };

  const lines: string[] = [
    center(cfg.store_name || "Agry Market"),
    ...(cfg.store_address ? [center(cfg.store_address)] : []),
    hr,
    padLine(`Queue: ${ord.queue_number}`, ord.lane),
    ...(ord.claim_code ? [padLine(`Claim: ${ord.claim_code}`, ord.pickup_slot || "ASAP")] : []),
    ...(ord.customer_name ? [`Customer: ${ord.customer_name}`] : []),
    ...(ord.vehicle_tag ? [`Vehicle: ${ord.vehicle_tag}`] : []),
    `Time: ${ord.created_at}`,
    `Status: ${ord.status} (${ord.payment_status})`,
    hr,
  ];

  for (const it of ord.items) {
    lines.push(it.product_name.slice(0, w));
    const qtyStr = `${formatMilliPlain(it.qty_milli).replace(/\.?0+$/, "")} ${it.unit} x ${money(it.unit_price_cents)}`;
    lines.push(padLine(`  ${qtyStr}`, money(it.line_total_cents)));
  }

  lines.push(hr);
  lines.push(padLine("SUBTOTAL", money(ord.subtotal_cents)));
  if (ord.discount_cents > 0) lines.push(padLine("DISCOUNT", `-${money(ord.discount_cents)}`));
  if (ord.tax_cents > 0) lines.push(padLine("TAX", money(ord.tax_cents)));
  lines.push(padLine("TOTAL", money(ord.total_cents)));

  if (ord.payment_status === "PAID") {
    lines.push(padLine(`PAID (${ord.payment_method})`, money(ord.amount_tendered_cents)));
    lines.push(padLine("CHANGE", money(ord.change_cents)));
  }
  if (ord.void_reason) lines.push(`Reason: ${ord.void_reason}`);
  if (cfg.receipt_footer) {
    lines.push(hr);
    lines.push(center(cfg.receipt_footer));
  }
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

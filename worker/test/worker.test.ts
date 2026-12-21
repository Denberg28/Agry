import { describe, expect, it } from "vitest";
import { hashAdminPassword, verifyAdminPassword } from "../src/auth";
import {
  canTransition,
  computeLineTotalCents,
  computeOrderTotals,
  parseOptionalDate,
  sanitizePlainText,
  validatePaymentMethod,
  validateStrongPassword,
  validateUserRole,
} from "../src/domain";
import { exportCatalogCSV, formatReceiptText, generateQRSVG, parseCatalogCSV } from "../src/interop";
import { exportShiftsCSV } from "../src/operations";
import { exportPaymentsCSV } from "../src/payments";
import { defaultSettings } from "../src/domain";

describe("Worker Exact Integer Pricing & State Machine", () => {
  it("computes exact round-half-up centavo totals without float drift", () => {
    // 1.335 kg * ₱95.00 (9500 cents) = 12682.5 -> 12683 cents
    expect(computeLineTotalCents(9500, 1335)).toBe(12683);
    expect(computeLineTotalCents(148000, 2000)).toBe(296000);

    const totals = computeOrderTotals(
      [{ line_total_cents: 12683 }, { line_total_cents: 296000 }],
      "PERCENT",
      1000, // 10.00%
      1200 // 12.00% VAT
    );
    expect(totals.subtotal_cents).toBe(308683);
    expect(totals.discount_cents).toBe(30868);
    expect(totals.tax_cents).toBe(33338);
    expect(totals.total_cents).toBe(311153);
  });

  it("enforces authoritative drive-thru order state transitions including ABANDONED", () => {
    expect(canTransition("PREORDER", "QUEUED")).toBe(true);
    expect(canTransition("PREORDER", "COMPLETED")).toBe(false);
    expect(canTransition("QUEUED", "PACKING")).toBe(true);
    expect(canTransition("PACKING", "READY")).toBe(true);
    expect(canTransition("READY", "COMPLETED")).toBe(true);
    expect(canTransition("READY", "ABANDONED")).toBe(true);
    expect(canTransition("ABANDONED", "QUEUED")).toBe(false);
    expect(canTransition("COMPLETED", "VOIDED")).toBe(true);
    expect(canTransition("VOIDED", "QUEUED")).toBe(false);
  });

  it("validates YYYY-MM-DD dates and strips control characters", () => {
    expect(parseOptionalDate("2026-12-15")).toBe("2026-12-15");
    expect(() => parseOptionalDate("2026-02-30")).toThrow();
    expect(() => parseOptionalDate("2026-12-15;evil")).toThrow();
    expect(sanitizePlainText("Fresh\x00Roma\nTomatoes", 100)).toBe("FreshRoma Tomatoes");
  });

  it("enforces RBAC role, payment methods (GCASH/QRPH), and strong password policy parity with Go", () => {
    expect(validatePaymentMethod("gcash")).toBe("GCASH");
    expect(validatePaymentMethod("qrph")).toBe("QRPH");
    expect(validatePaymentMethod("cash")).toBe("CASH");
    expect(() => validatePaymentMethod("CRYPTO")).toThrow();

    expect(validateUserRole("admin")).toBe("ADMIN");
    expect(validateUserRole("Manager")).toBe("MANAGER");
    expect(validateUserRole("cashier")).toBe("CASHIER");
    expect(validateUserRole("packing")).toBe("PACKING");
    expect(() => validateUserRole("SUPERUSER")).toThrow();

    for (const weak of ["1234", "admin", "admin123", "password", "onlyletters", "12345678", "cashier1"]) {
      expect(() => validateStrongPassword("cashier1", weak)).toThrow();
    }
    expect(() => validateStrongPassword("admin", "Harvest2026!")).not.toThrow();

    const payCsv = exportPaymentsCSV([
      {
        id: 1,
        order_id: 1,
        queue_number: "A-001",
        business_date: "2026-12-21",
        idempotency_key: "k1",
        provider: "sandbox",
        payment_method: "QRPH",
        status: "PARTIALLY_REFUNDED",
        amount_cents: 19000,
        refunded_cents: 5000,
        currency: "PHP",
        amount_tendered_cents: 19000,
        change_cents: 0,
        provider_reference: "=EVIL()",
        created_by: "cashier",
        created_at: "2026-12-21T00:00:00Z",
        updated_at: "2026-12-21T00:00:00Z",
      },
    ]);
    expect(payCsv).toContain("190.00,50.00,140.00");
    expect(payCsv).toContain("'=EVIL()");

    const shiftCsv = exportShiftsCSV([
      {
        id: 1,
        business_date: "2026-12-21",
        station_name: "Window 1",
        lane: "Lane 1",
        cashier_user_id: 2,
        cashier_username: "cashier1",
        status: "CLOSED",
        opening_float_cents: 200000,
        cash_sales_cents: 45000,
        cash_refunds_cents: 5000,
        non_cash_sales_cents: 19000,
        paid_in_cents: 10000,
        paid_out_cents: 2000,
        cash_drop_cents: 50000,
        expected_cash_cents: 198000,
        counted_cash_cents: 197500,
        variance_cents: -500,
        order_count: 3,
        opening_notes: "Morning shift",
        closing_notes: "=HYPERLINK()",
        opened_at: "2026-12-21T00:00:00Z",
        closed_at: "2026-12-21T08:00:00Z",
        closed_by: "cashier1",
      },
    ]);
    expect(shiftCsv).toContain("2000.00,450.00,50.00,190.00,100.00,20.00,500.00,1980.00,1975.00,-5.00");
    expect(shiftCsv).toContain("'=HYPERLINK()");
  });
});

describe("Worker Web Crypto PBKDF2 Auth", () => {
  it("hashes and verifies admin passwords with random salt", async () => {
    const h1 = await hashAdminPassword("admin");
    const h2 = await hashAdminPassword("admin");
    expect(h1).not.toBe(h2);
    expect(h1.startsWith("pbkdf2-sha256$60000$")).toBe(true);
    expect(await verifyAdminPassword("admin", h1)).toBe(true);
    expect(await verifyAdminPassword("wrong", h1)).toBe(false);
  });
});

describe("Worker CSV Interop, Receipt & Offline QR", () => {
  it("neutralizes spreadsheet formula injection on CSV export and round-trips cleanly", () => {
    const csv = exportCatalogCSV([
      {
        id: 1,
        sku: "VEG-TOM",
        name: "=CMD|calc",
        category: "Vegetables",
        unit: "kg",
        price_cents: 9500,
        weighted: true,
        stock_milli: 80000,
        low_stock_milli: 10000,
        active: true,
        updated_at: "2026-12-15T00:00:00Z",
      },
    ]);
    expect(csv).toContain("'=CMD|calc");
    const parsed = parseCatalogCSV(csv);
    expect(parsed.length).toBe(1);
    expect(parsed[0].sku).toBe("VEG-TOM");
    expect(parsed[0].price_cents).toBe(9500);
  });

  it("formats 42-col thermal receipts and crisp SVG QR codes", () => {
    const svg = generateQRSVG("https://pos.example.com/preorder");
    expect(svg).toContain("<svg");
    expect(svg).toContain("#0b3321");

    const txt = formatReceiptText(
      {
        id: 1,
        queue_number: "A-001",
        business_date: "2026-12-15",
        client_request_id: "req-1",
        source: "ONSITE",
        customer_name: "",
        customer_phone: "",
        pickup_slot: "ASAP",
        claim_code: "",
        lane: "Lane 1",
        vehicle_tag: "White Pickup",
        notes: "",
        status: "COMPLETED",
        payment_status: "PAID",
        payment_method: "CASH",
        payment_ref: "",
        subtotal_cents: 9500,
        discount_type: "NONE",
        discount_value: 0,
        discount_cents: 0,
        tax_rate_bps: 0,
        tax_cents: 0,
        total_cents: 9500,
        amount_tendered_cents: 10000,
        change_cents: 500,
        void_reason: "",
        version: 2,
        created_at: "2026-12-15T00:00:00Z",
        updated_at: "2026-12-15T00:01:00Z",
        packing_at: "",
        ready_at: "",
        completed_at: "2026-12-15T00:01:00Z",
        items: [
          {
            id: 1,
            order_id: 1,
            product_id: 1,
            sku: "VEG-TOM",
            product_name: "Fresh Roma Tomatoes",
            unit: "kg",
            weighted: true,
            unit_price_cents: 9500,
            ordered_qty_milli: 1000,
            qty_milli: 1000,
            weight_verified: true,
            line_total_cents: 9500,
            notes: "",
          },
        ],
      },
      defaultSettings(),
      42
    );
    expect(txt).toContain("A-001");
    expect(txt).toContain("White Pickup");
    expect(txt).toContain("CHANGE");
  });
});

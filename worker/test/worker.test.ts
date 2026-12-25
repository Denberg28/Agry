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
import {
  exportInventoryValuationCSV,
  exportProfitabilityCSV,
  exportPurchasesCSV,
  exportWastageCSV,
} from "../src/procurement";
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
        cost_cents: 6000,
        weighted: true,
        stock_milli: 80000,
        hold_milli: 0,
        low_stock_milli: 10000,
        reorder_qty_milli: 25000,
        pack_unit: "crate",
        pack_size_milli: 20000,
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
            unit_cost_cents: 6000,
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
    expect(txt).toContain("Change");

    // 58mm RP21 (32-col) ReceiptTemplate customization & width guarantee
    const cfg58 = defaultSettings();
    cfg58.receipt_template = {
      ...cfg58.receipt_template!,
      header_title: "Agri Hub Batangas",
      header_sub: "Highway Drive-Thru",
      header_extra: "Tel: 0917-555-0199",
      serial_number: "B180IC52450103",
      si_prefix: "00-",
      si_start_number: 1,
      paper_width: 32,
      font_size_pt: 8,
      feed_lines: 1,
      show_queue_lane: true,
      show_order_id: false,
      show_vehicle: false,
      show_customer: false,
      show_status: false,
      show_time: true,
      show_unit_price: false,
      show_payment: true,
      footer_text: "Salamat po!",
      footer_extra: "Not an Official Receipt",
    };
    const txt58 = formatReceiptText(
      {
        id: 7,
        queue_number: "A-007",
        business_date: "2026-12-25",
        client_request_id: "",
        source: "ONSITE",
        customer_name: "Maria",
        customer_phone: "",
        pickup_slot: "",
        claim_code: "",
        lane: "Lane 1",
        vehicle_tag: "Red SUV",
        notes: "",
        status: "COMPLETED",
        payment_status: "PAID",
        payment_method: "CASH",
        payment_ref: "",
        subtotal_cents: 33000,
        discount_type: "NONE",
        discount_value: 0,
        discount_cents: 0,
        tax_rate_bps: 0,
        tax_cents: 0,
        total_cents: 33000,
        amount_tendered_cents: 50000,
        change_cents: 17000,
        void_reason: "",
        version: 1,
        created_at: "2026-12-25T04:21:00Z",
        updated_at: "2026-12-25T04:21:00Z",
        packing_at: "",
        ready_at: "",
        completed_at: "2026-12-25T04:21:00Z",
        items: [
          {
            id: 1,
            order_id: 7,
            product_id: 1,
            sku: "FRT-MANG",
            product_name: "Carabao Mangoes Extra Sweet Export",
            unit: "kg",
            weighted: true,
            unit_price_cents: 16500,
            unit_cost_cents: 10000,
            ordered_qty_milli: 2000,
            qty_milli: 2000,
            weight_verified: true,
            line_total_cents: 33000,
            notes: "",
          },
        ],
      },
      cfg58
    );
    expect(txt58).toContain("Agri Hub Batangas");
    expect(txt58).toContain("Tel: 0917-555-0199");
    expect(txt58).toContain("Salamat po!");
    expect(txt58).toContain("Not an Official Receipt");
    expect(txt58).not.toContain("Order #:");
    expect(txt58).not.toContain("Vehicle:");
    for (const line of txt58.trimEnd().split("\n")) {
      expect(Array.from(line).length).toBeLessThanOrEqual(32);
    }
  });

  it("exports Phase 4 valuation, wastage, profitability, and purchases CSVs with formula neutralization", () => {
    const valCSV = exportInventoryValuationCSV({
      branch_code: "LAGUNA-01",
      store_name: "Agry",
      as_of_date: "2026-12-22",
      total_skus: 1,
      low_stock_count: 1,
      expiring_soon_count: 0,
      expired_lots_count: 0,
      total_cost_value_cents: 100000,
      total_retail_value_cents: 150000,
      potential_margin_cents: 50000,
      products: [
        {
          product_id: 1,
          sku: "GRN-RICE25",
          name: "=Rice Sack",
          category: "Grains",
          unit: "kg",
          stock_milli: 25000,
          low_stock_milli: 30000,
          reorder_qty_milli: 50000,
          cost_cents: 4000,
          price_cents: 6000,
          cost_value_cents: 100000,
          retail_value_cents: 150000,
          low_stock: true,
        },
      ],
      expiring_lots: [],
    });
    expect(valCSV).toContain("LAGUNA-01,2026-12-22,GRN-RICE25,'=Rice Sack");

    const wasteCSV = exportWastageCSV([
      {
        id: 7,
        business_date: "2026-12-22",
        product_id: 1,
        sku: "VEG-TOM",
        product_name: "Tomatoes",
        unit: "kg",
        lot_id: 2,
        lot_code: "LOT-01",
        adjustment_type: "SPOILAGE",
        delta_milli: -2500,
        before_milli: 10000,
        after_milli: 7500,
        unit_cost_cents: 4000,
        cost_impact_cents: -10000,
        reason: "@Storm damage",
        actor: "admin",
        created_at: "2026-12-22T01:00:00Z",
      },
    ]);
    expect(wasteCSV).toContain("'@Storm damage");
    expect(wasteCSV).toContain("-100.00");

    const profCSV = exportProfitabilityCSV({
      branch_code: "LAGUNA-01",
      store_name: "Agry",
      from_date: "2026-12-22",
      to_date: "2026-12-22",
      completed_orders: 1,
      voided_orders: 0,
      cancelled_orders: 0,
      abandoned_orders: 0,
      gross_sales_cents: 60000,
      discounts_cents: 0,
      tax_cents: 0,
      net_sales_cents: 60000,
      cogs_cents: 44000,
      gross_profit_cents: 16000,
      margin_bps: 2667,
      voided_sales_cents: 0,
      refunded_cents: 0,
      refund_count: 0,
      wastage_count: 0,
      wastage_cost_cents: 0,
      by_payment_method: { CASH: 60000 },
      product_profit: [
        {
          sku: "GRN-RICE25",
          product_name: "Sinandomeng Rice",
          unit: "kg",
          qty_sold_milli: 10000,
          revenue_cents: 60000,
          cogs_cents: 44000,
          profit_cents: 16000,
          margin_bps: 2667,
        },
      ],
      supplier_purchases: [],
      recent_wastage: [],
    });
    expect(profCSV).toContain("600.00,440.00,160.00,26.67");

    const poCSV = exportPurchasesCSV([
      {
        id: 1,
        po_number: "PO-001",
        supplier_id: 1,
        supplier_name: "+Highland Coop",
        status: "RECEIVED",
        expected_date: "2026-12-22",
        total_cost_cents: 230000,
        received_cost_cents: 230000,
        notes: "",
        created_by: "admin",
        created_at: "2026-12-22T00:00:00Z",
        updated_at: "2026-12-22T01:00:00Z",
        received_at: "2026-12-22T01:00:00Z",
        items: [],
      },
    ]);
    expect(poCSV).toContain("'+Highland Coop");
  });
});

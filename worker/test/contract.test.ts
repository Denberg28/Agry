import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { describe, expect, it } from "vitest";
import {
  canTransition,
  computeLineTotalCents,
  computeOrderTotals,
  validateStrongPassword,
} from "../src/domain";
import { csvEscape } from "../src/interop";
import { API_CONTRACT_VERSION } from "../src/types";

interface ContractVectors {
  contract_version: string;
  schema_version: number;
  line_totals: { label: string; unit_price_cents: number; qty_milli: number; expected_cents: number }[];
  order_totals: {
    label: string;
    line_totals_cents: number[];
    discount_type: string;
    discount_value: number;
    tax_rate_bps: number;
    expected: { subtotal_cents: number; discount_cents: number; tax_cents: number; total_cents: number };
  }[];
  state_transitions: { from: string; to: string; allowed: boolean }[];
  password_policy: { username: string; password: string; valid: boolean }[];
  csv_formula_neutralization: { input: string; expected_prefix: string }[];
}

const vectors: ContractVectors = JSON.parse(
  readFileSync(resolve(process.cwd(), "tests/contract/vectors.json"), "utf8")
);

describe("Shared Go <-> Cloudflare Worker Contract Parity Vectors", () => {
  it("matches authoritative contract version", () => {
    expect(API_CONTRACT_VERSION).toBe(vectors.contract_version);
  });

  it("matches exact integer centavo line totals", () => {
    for (const tc of vectors.line_totals) {
      expect(computeLineTotalCents(tc.unit_price_cents, tc.qty_milli), tc.label).toBe(tc.expected_cents);
    }
  });

  it("matches exact integer order totals (discounts + VAT)", () => {
    for (const tc of vectors.order_totals) {
      const items = tc.line_totals_cents.map((c) => ({ line_total_cents: c }));
      const got = computeOrderTotals(items, tc.discount_type, tc.discount_value, tc.tax_rate_bps);
      expect(got, tc.label).toEqual(tc.expected);
    }
  });

  it("matches order state-machine transition matrix", () => {
    for (const tc of vectors.state_transitions) {
      expect(canTransition(tc.from, tc.to), `${tc.from} -> ${tc.to}`).toBe(tc.allowed);
    }
  });

  it("matches strong password policy rules", () => {
    for (const tc of vectors.password_policy) {
      let valid = true;
      try {
        validateStrongPassword(tc.username, tc.password);
      } catch {
        valid = false;
      }
      expect(valid, `${tc.username}/${tc.password}`).toBe(tc.valid);
    }
  });

  it("matches CSV formula-injection neutralization rules", () => {
    for (const tc of vectors.csv_formula_neutralization) {
      const escaped = csvEscape(tc.input);
      expect(escaped.startsWith(tc.expected_prefix) || escaped.startsWith(`"${tc.expected_prefix}`), tc.input).toBe(true);
    }
  });
});

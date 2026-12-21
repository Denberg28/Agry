// Worker — Stateless Web Crypto Admin Auth (PBKDF2-HMAC-SHA256 + Signed HMAC Sessions)
// Works cleanly across distributed Cloudflare Workers isolates with zero in-memory state.
// Password changes increment `admin_password_version` in D1, immediately revoking all
// other station sessions worldwide.

import { Env, HttpError, jsonResponse, nowUTC, readJsonBody } from "./types";

const ADMIN_COOKIE_NAME = "agry_admin_session";
const ADMIN_TOKEN_HEADER = "X-Agry-Admin-Token";
const ADMIN_SESSION_TTL_SEC = 8 * 60 * 60;
const PBKDF2_ITERATIONS = 60000;
const DEFAULT_ADMIN_USER = "admin";
const DEFAULT_ADMIN_PASS = "admin";

const encoder = new TextEncoder();

function toHex(buf: ArrayBuffer | Uint8Array): string {
  const bytes = buf instanceof Uint8Array ? buf : new Uint8Array(buf);
  let out = "";
  for (let i = 0; i < bytes.length; i++) {
    out += bytes[i].toString(16).padStart(2, "0");
  }
  return out;
}

function fromHex(hex: string): Uint8Array | null {
  if (!hex || hex.length % 2 !== 0 || !/^[0-9a-fA-F]+$/.test(hex)) return null;
  const out = new Uint8Array(hex.length / 2);
  for (let i = 0; i < out.length; i++) {
    out[i] = parseInt(hex.slice(i * 2, i * 2 + 2), 16);
  }
  return out;
}

export function constantTimeEqualBytes(a: Uint8Array, b: Uint8Array): boolean {
  if (a.length !== b.length) return false;
  let diff = 0;
  for (let i = 0; i < a.length; i++) {
    diff |= a[i] ^ b[i];
  }
  return diff === 0;
}

export function constantTimeEqualStrings(a: string, b: string): boolean {
  return constantTimeEqualBytes(encoder.encode(a), encoder.encode(b));
}

async function derivePBKDF2(password: string, salt: Uint8Array, iterations: number, keyBytes: number): Promise<Uint8Array> {
  const baseKey = await crypto.subtle.importKey("raw", encoder.encode(password), "PBKDF2", false, ["deriveBits"]);
  const bits = await crypto.subtle.deriveBits(
    { name: "PBKDF2", hash: "SHA-256", salt, iterations },
    baseKey,
    keyBytes * 8
  );
  return new Uint8Array(bits);
}

export async function hashAdminPassword(password: string): Promise<string> {
  const salt = new Uint8Array(16);
  crypto.getRandomValues(salt);
  const derived = await derivePBKDF2(password, salt, PBKDF2_ITERATIONS, 32);
  return `pbkdf2-sha256$${PBKDF2_ITERATIONS}$${toHex(salt)}$${toHex(derived)}`;
}

export async function verifyAdminPassword(password: string, encoded: string): Promise<boolean> {
  const parts = String(encoded || "").split("$");
  if (parts.length !== 4 || parts[0] !== "pbkdf2-sha256") return false;
  const iters = Number(parts[1]);
  if (!Number.isInteger(iters) || iters < 1000 || iters > 1_000_000) return false;
  const salt = fromHex(parts[2]);
  const expected = fromHex(parts[3]);
  if (!salt || !expected || salt.length === 0 || expected.length === 0) return false;
  const actual = await derivePBKDF2(password, salt, iters, expected.length);
  return constantTimeEqualBytes(actual, expected);
}

interface AdminRecord {
  username: string;
  passwordHash: string;
  usingDefault: boolean;
  passwordVersion: number;
}

export async function loadAdminRecord(env: Env): Promise<AdminRecord> {
  const rows = await env.DB.prepare(
    "SELECT key, value FROM settings WHERE key IN ('admin_username', 'admin_password_hash', 'admin_using_default', 'admin_password_version');"
  ).all<{ key: string; value: string }>();

  const map = new Map<string, string>();
  for (const r of rows.results || []) {
    map.set(r.key, r.value);
  }

  let hash = (map.get("admin_password_hash") || "").trim();
  if (!hash) {
    const seedPass = (env.AGRY_ADMIN_PASSWORD || "").trim() || DEFAULT_ADMIN_PASS;
    hash = await hashAdminPassword(seedPass);
    const usingDef = seedPass === DEFAULT_ADMIN_PASS ? "true" : "false";
    await env.DB.batch([
      env.DB.prepare("INSERT INTO settings (key, value) VALUES ('admin_username', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value;").bind(DEFAULT_ADMIN_USER),
      env.DB.prepare("INSERT INTO settings (key, value) VALUES ('admin_password_hash', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value;").bind(hash),
      env.DB.prepare("INSERT INTO settings (key, value) VALUES ('admin_using_default', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value;").bind(usingDef),
      env.DB.prepare("INSERT INTO settings (key, value) VALUES ('admin_password_version', '1') ON CONFLICT(key) DO NOTHING;"),
    ]);
    return {
      username: DEFAULT_ADMIN_USER,
      passwordHash: hash,
      usingDefault: usingDef === "true",
      passwordVersion: 1,
    };
  }

  return {
    username: (map.get("admin_username") || DEFAULT_ADMIN_USER).trim() || DEFAULT_ADMIN_USER,
    passwordHash: hash,
    usingDefault: (map.get("admin_using_default") || "false") === "true",
    passwordVersion: Math.max(1, parseInt(map.get("admin_password_version") || "1", 10) || 1),
  };
}

async function getSigningKey(env: Env, rec: AdminRecord): Promise<CryptoKey> {
  // Prefer AGRY_SESSION_SECRET; fall back to DB-bound material for local wrangler dev only.
  const secretMaterial =
    (env.AGRY_SESSION_SECRET || "").trim() || `local-dev-only:${rec.passwordHash}`;
  return crypto.subtle.importKey(
    "raw",
    encoder.encode(secretMaterial),
    { name: "HMAC", hash: "SHA-256" },
    false,
    ["sign", "verify"]
  );
}

function base64UrlEncode(input: string): string {
  return btoa(input).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/g, "");
}

function base64UrlDecode(input: string): string {
  const padded = input.replace(/-/g, "+").replace(/_/g, "/") + "===".slice((input.length + 3) % 4);
  return atob(padded);
}

interface TokenPayload {
  u: string;
  pv: number;
  exp: number;
}

async function signAdminToken(env: Env, rec: AdminRecord): Promise<{ token: string; expiresAt: string }> {
  const expSec = Math.floor(Date.now() / 1000) + ADMIN_SESSION_TTL_SEC;
  const payloadB64 = base64UrlEncode(JSON.stringify({ u: rec.username, pv: rec.passwordVersion, exp: expSec }));
  const key = await getSigningKey(env, rec);
  const sigBuf = await crypto.subtle.sign("HMAC", key, encoder.encode(payloadB64));
  const token = `${payloadB64}.${toHex(sigBuf)}`;
  return { token, expiresAt: new Date(expSec * 1000).toISOString().replace(/\.\d{3}Z$/, "Z") };
}

function extractCookie(req: Request, name: string): string {
  const raw = req.headers.get("Cookie") || "";
  for (const part of raw.split(";")) {
    const idx = part.indexOf("=");
    if (idx < 0) continue;
    const k = part.slice(0, idx).trim();
    if (k === name) return decodeURIComponent(part.slice(idx + 1).trim());
  }
  return "";
}

function adminTokenFromRequest(req: Request): string {
  const hdr = (req.headers.get(ADMIN_TOKEN_HEADER) || "").trim();
  if (hdr) return hdr;
  return extractCookie(req, ADMIN_COOKIE_NAME);
}

async function verifyAdminToken(req: Request, env: Env, rec: AdminRecord): Promise<string | null> {
  const token = adminTokenFromRequest(req);
  if (!token) return null;
  const dot = token.indexOf(".");
  if (dot <= 0) return null;
  const payloadB64 = token.slice(0, dot);
  const sigHex = token.slice(dot + 1);
  const sigBytes = fromHex(sigHex);
  if (!sigBytes) return null;

  const key = await getSigningKey(env, rec);
  const expectedSig = new Uint8Array(await crypto.subtle.sign("HMAC", key, encoder.encode(payloadB64)));
  if (!constantTimeEqualBytes(sigBytes, expectedSig)) return null;

  try {
    const parsed = JSON.parse(base64UrlDecode(payloadB64)) as TokenPayload;
    if (!parsed || typeof parsed.u !== "string" || typeof parsed.exp !== "number") return null;
    if (parsed.exp <= Math.floor(Date.now() / 1000)) return null;
    if (parsed.pv !== rec.passwordVersion) return null;
    return parsed.u;
  } catch {
    return null;
  }
}

export async function requireAdmin(req: Request, env: Env): Promise<{ username: string; record: AdminRecord }> {
  const rec = await loadAdminRecord(env);
  const user = await verifyAdminToken(req, env, rec);
  if (!user) {
    throw new HttpError(401, "admin login required to edit products");
  }
  return { username: user, record: rec };
}

export function checkStaffPin(req: Request, env: Env): boolean {
  const expected = (env.AGRY_STAFF_PIN || "").trim();
  if (!expected) return true;
  const supplied = (req.headers.get("X-Agry-Pin") || "").trim();
  return constantTimeEqualStrings(supplied, expected);
}

export async function handleAdminStatus(req: Request, env: Env): Promise<Response> {
  const rec = await loadAdminRecord(env);
  const user = await verifyAdminToken(req, env, rec);
  return jsonResponse({
    authenticated: Boolean(user),
    username: user || rec.username,
    using_default_password: rec.usingDefault,
  });
}

export async function handleAdminLogin(req: Request, env: Env): Promise<Response> {
  const body = await readJsonBody<{ username?: string; password?: string }>(req);
  const rec = await loadAdminRecord(env);
  const cleanUser = String(body.username || "").trim().toLowerCase();
  const userOK = constantTimeEqualStrings(cleanUser, rec.username.toLowerCase());
  const passOK = await verifyAdminPassword(String(body.password || ""), rec.passwordHash);
  if (!userOK || !passOK) {
    throw new HttpError(401, "invalid admin username or password");
  }

  const { token, expiresAt } = await signAdminToken(env, rec);
  const isHTTPS = new URL(req.url).protocol === "https:";
  const cookie = `${ADMIN_COOKIE_NAME}=${encodeURIComponent(token)}; Path=/; HttpOnly; SameSite=Strict; Max-Age=${ADMIN_SESSION_TTL_SEC}${isHTTPS ? "; Secure" : ""}`;

  return jsonResponse(
    {
      authenticated: true,
      username: rec.username,
      token,
      expires_at: expiresAt,
      using_default_password: rec.usingDefault,
    },
    200,
    { "Set-Cookie": cookie }
  );
}

export function handleAdminLogout(req: Request): Response {
  const isHTTPS = new URL(req.url).protocol === "https:";
  const cookie = `${ADMIN_COOKIE_NAME}=; Path=/; HttpOnly; SameSite=Strict; Max-Age=0${isHTTPS ? "; Secure" : ""}`;
  return jsonResponse({ authenticated: false }, 200, { "Set-Cookie": cookie });
}

export async function handleAdminChangePassword(req: Request, env: Env): Promise<Response> {
  const { record } = await requireAdmin(req, env);
  const body = await readJsonBody<{ current_password?: string; new_password?: string }>(req);
  const currentPass = String(body.current_password || "");
  const newPass = String(body.new_password || "");

  const ok = await verifyAdminPassword(currentPass, record.passwordHash);
  if (!ok) {
    throw new HttpError(401, "current admin password is incorrect");
  }
  if (newPass.length < 4 || newPass.length > 128 || !newPass.trim()) {
    throw new HttpError(400, "new password must be 4..128 characters");
  }

  const newHash = await hashAdminPassword(newPass);
  const nextVersion = record.passwordVersion + 1;
  const usingDef = newPass === DEFAULT_ADMIN_PASS;

  await env.DB.batch([
    env.DB.prepare("INSERT INTO settings (key, value) VALUES ('admin_password_hash', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value;").bind(newHash),
    env.DB.prepare("INSERT INTO settings (key, value) VALUES ('admin_using_default', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value;").bind(String(usingDef)),
    env.DB.prepare("INSERT INTO settings (key, value) VALUES ('admin_password_version', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value;").bind(String(nextVersion)),
  ]);

  // Re-issue a fresh session token for the calling station so it remains signed in
  // while every other station's old-version token is immediately invalidated.
  const updatedRec: AdminRecord = {
    username: record.username,
    passwordHash: newHash,
    usingDefault: usingDef,
    passwordVersion: nextVersion,
  };
  const { token } = await signAdminToken(env, updatedRec);
  const isHTTPS = new URL(req.url).protocol === "https:";
  const cookie = `${ADMIN_COOKIE_NAME}=${encodeURIComponent(token)}; Path=/; HttpOnly; SameSite=Strict; Max-Age=${ADMIN_SESSION_TTL_SEC}${isHTTPS ? "; Secure" : ""}`;

  return jsonResponse(
    {
      ok: true,
      token,
      using_default_password: usingDef,
    },
    200,
    { "Set-Cookie": cookie }
  );
}

export async function handleVerifyDB(req: Request, env: Env): Promise<Response> {
  await requireAdmin(req, env);

  const fkCheck = await env.DB.prepare("PRAGMA foreign_key_check;").all();
  const prodCount = await env.DB.prepare("SELECT COUNT(*) AS cnt FROM products;").first<{ cnt: number }>();
  const orderCount = await env.DB.prepare("SELECT COUNT(*) AS cnt FROM orders;").first<{ cnt: number }>();
  const fkIssues = (fkCheck.results || []).length;
  const warnings: string[] = [];
  if (!(env.AGRY_STAFF_PIN || "").trim()) {
    warnings.push("AGRY_STAFF_PIN secret is not configured (set via wrangler secret put AGRY_STAFF_PIN)");
  }
  if (!(env.AGRY_SESSION_SECRET || "").trim()) {
    warnings.push("AGRY_SESSION_SECRET secret is not configured (set via wrangler secret put AGRY_SESSION_SECRET)");
  }

  return jsonResponse({
    ok: fkIssues === 0,
    integrity_check: `d1-managed (${prodCount?.cnt ?? 0} products, ${orderCount?.cnt ?? 0} orders)`,
    foreign_key_issues: fkIssues,
    journal_mode: "d1-replicated",
    synchronous_mode: 2,
    schema_version: 3,
    db_size_bytes: 0,
    wal_size_bytes: 0,
    latest_auto_backup: "Cloudflare D1 Time Travel",
    auto_backup_count: 1,
    checked_at_utc: nowUTC(),
    warnings: warnings.length ? warnings : undefined,
  });
}

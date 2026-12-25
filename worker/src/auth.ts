// Worker — Stateless Web Crypto RBAC Staff Auth, Lockout & System Audit Trail
// Parity with internal/store/users.go and internal/api/admin.go:
// - Individual staff accounts (ADMIN, MANAGER, CASHIER, PACKING) stored in D1 `users`
// - Mandatory initial password rotation (`must_change_password = 1` -> 403 password_change_required)
// - Strong password policy + DB-backed 5-attempt / 5-minute account lockout (429)
// - Signed HMAC tokens verified live against D1 `active` & `password_version`
// - Immutable `system_audit_events` log for security, RBAC, catalog, and void events

import { sanitizePlainText, validateStrongPassword, validateUserRole } from "./domain";
import {
  Env,
  HttpError,
  jsonResponse,
  nowUTC,
  parsePathId,
  readJsonBody,
  SystemAuditEvent,
  User,
  UserRole,
} from "./types";

const ADMIN_COOKIE_NAME = "agry_admin_session";
const ADMIN_TOKEN_HEADER = "X-Agry-Admin-Token";
const AUTH_TOKEN_HEADER = "X-Agry-Auth-Token";
const ADMIN_SESSION_TTL_SEC = 8 * 60 * 60;
const PBKDF2_ITERATIONS = 60000;
const DEFAULT_ADMIN_USER = "admin";
const DEFAULT_ADMIN_PASS = "admin";
const MAX_FAILED_LOGINS = 5;
const LOCKOUT_MS = 5 * 60 * 1000;

const encoder = new TextEncoder();

interface UserRow {
  id: number;
  username: string;
  display_name: string;
  role: string;
  password_hash: string;
  active: number;
  must_change_password: number;
  password_version: number;
  failed_login_count: number;
  locked_until: string;
  last_login_at: string;
  created_at: string;
  updated_at: string;
}

function mapUser(r: UserRow): User {
  return {
    id: Number(r.id),
    username: r.username,
    display_name: r.display_name,
    role: r.role as UserRole,
    active: Number(r.active) !== 0,
    must_change_password: Number(r.must_change_password) !== 0,
    password_version: Number(r.password_version),
    failed_login_count: Number(r.failed_login_count),
    ...(r.locked_until ? { locked_until: r.locked_until } : {}),
    ...(r.last_login_at ? { last_login_at: r.last_login_at } : {}),
    created_at: r.created_at,
    updated_at: r.updated_at,
  };
}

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

export function clientIPFromRequest(req: Request): string {
  return (
    (req.headers.get("CF-Connecting-IP") || "").trim() ||
    (req.headers.get("X-Forwarded-For") || "").split(",")[0].trim() ||
    "edge"
  );
}

async function derivePBKDF2(
  password: string,
  salt: Uint8Array,
  iterations: number,
  keyBytes: number
): Promise<Uint8Array> {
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

function normalizeUsername(raw: unknown): string {
  return String(raw ?? "").trim().toLowerCase();
}

function isValidUsername(u: string): boolean {
  return /^[a-z0-9._-]{3,32}$/.test(u);
}

// ==========================================================================
// D1 User Bootstrap & System Audit Logging
// ==========================================================================
export async function ensureDefaultAdminUser(env: Env): Promise<void> {
  const cnt = await env.DB.prepare("SELECT COUNT(*) AS cnt FROM users;").first<{ cnt: number }>();
  if (Number(cnt?.cnt || 0) > 0) return;

  // Migrate any existing v3 settings-based admin credentials seamlessly.
  const rows = await env.DB.prepare(
    "SELECT key, value FROM settings WHERE key IN ('admin_username', 'admin_password_hash', 'admin_using_default', 'admin_password_version');"
  ).all<{ key: string; value: string }>();
  const map = new Map<string, string>();
  for (const r of rows.results || []) map.set(r.key, r.value);

  const username = normalizeUsername(map.get("admin_username") || DEFAULT_ADMIN_USER) || DEFAULT_ADMIN_USER;
  let hash = (map.get("admin_password_hash") || "").trim();
  let mustChange = true;
  const passVer = Math.max(1, parseInt(map.get("admin_password_version") || "1", 10) || 1);

  if (hash) {
    mustChange = (map.get("admin_using_default") || "true") === "true";
  } else {
    const envPass = (env.AGRY_ADMIN_PASSWORD || "").trim();
    const seedPass = envPass || DEFAULT_ADMIN_PASS;
    hash = await hashAdminPassword(seedPass);
    mustChange = seedPass === DEFAULT_ADMIN_PASS;
  }

  const now = nowUTC();
  await env.DB.prepare(
    `INSERT OR IGNORE INTO users (
       username, display_name, role, password_hash, active, must_change_password,
       password_version, failed_login_count, locked_until, last_login_at, created_at, updated_at
     ) VALUES (?, 'Administrator', 'ADMIN', ?, 1, ?, ?, 0, '', '', ?, ?);`
  )
    .bind(username, hash, mustChange ? 1 : 0, passVer, now, now)
    .run();
}

export async function logSystemAudit(
  db: D1Database,
  ev: {
    actor_user_id?: number;
    actor_username?: string;
    actor_role?: string;
    action: string;
    target_type?: string;
    target_id?: string;
    detail?: string;
    ip_addr?: string;
  }
): Promise<void> {
  try {
    await db
      .prepare(
        `INSERT INTO system_audit_events (
           actor_user_id, actor_username, actor_role, action, target_type, target_id, detail, ip_addr, created_at
         ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);`
      )
      .bind(
        Math.trunc(Number(ev.actor_user_id) || 0),
        sanitizePlainText(ev.actor_username, 48) || "system",
        sanitizePlainText(ev.actor_role, 24),
        sanitizePlainText(ev.action, 48),
        sanitizePlainText(ev.target_type, 32),
        sanitizePlainText(ev.target_id, 64),
        sanitizePlainText(ev.detail, 240),
        sanitizePlainText(ev.ip_addr, 64),
        nowUTC()
      )
      .run();
  } catch {
    // Audit logging must not crash callers if called during error paths
  }
}

async function getUserRowById(db: D1Database, id: number): Promise<UserRow | null> {
  return db
    .prepare(
      `SELECT id, username, display_name, role, password_hash, active, must_change_password,
              password_version, failed_login_count, locked_until, last_login_at, created_at, updated_at
       FROM users WHERE id = ?;`
    )
    .bind(id)
    .first<UserRow>();
}

async function getUserRowByUsername(db: D1Database, username: string): Promise<UserRow | null> {
  return db
    .prepare(
      `SELECT id, username, display_name, role, password_hash, active, must_change_password,
              password_version, failed_login_count, locked_until, last_login_at, created_at, updated_at
       FROM users WHERE username = ?;`
    )
    .bind(username)
    .first<UserRow>();
}

async function defaultAdminNeedsPasswordChange(db: D1Database): Promise<boolean> {
  const row = await db
    .prepare("SELECT must_change_password FROM users WHERE role = 'ADMIN' ORDER BY id ASC LIMIT 1;")
    .first<{ must_change_password: number }>();
  if (!row) return true;
  return Number(row.must_change_password) !== 0;
}

// ==========================================================================
// Stateless Signed HMAC Session Tokens (Verified Live Against D1 `users`)
// ==========================================================================
async function getSigningKey(env: Env, userPasswordHash: string): Promise<CryptoKey> {
  const secretMaterial =
    (env.AGRY_SESSION_SECRET || "").trim() || `local-dev-only:${userPasswordHash}`;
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
  uid: number;
  u: string;
  role: UserRole;
  pv: number;
  exp: number;
}

async function signUserToken(env: Env, row: UserRow): Promise<{ token: string; expiresAt: string }> {
  const expSec = Math.floor(Date.now() / 1000) + ADMIN_SESSION_TTL_SEC;
  const payload: TokenPayload = {
    uid: Number(row.id),
    u: row.username,
    role: row.role as UserRole,
    pv: Number(row.password_version),
    exp: expSec,
  };
  const payloadB64 = base64UrlEncode(JSON.stringify(payload));
  const key = await getSigningKey(env, row.password_hash);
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

export function authTokenFromRequest(req: Request): string {
  const authHdr = (req.headers.get(AUTH_TOKEN_HEADER) || "").trim();
  if (authHdr) return authHdr;
  const adminHdr = (req.headers.get(ADMIN_TOKEN_HEADER) || "").trim();
  if (adminHdr) return adminHdr;
  return extractCookie(req, ADMIN_COOKIE_NAME);
}

async function resolveSessionUser(req: Request, env: Env): Promise<{ user: User; row: UserRow } | null> {
  await ensureDefaultAdminUser(env);
  const token = authTokenFromRequest(req);
  if (!token) return null;
  const dot = token.indexOf(".");
  if (dot <= 0) return null;
  const payloadB64 = token.slice(0, dot);
  const sigBytes = fromHex(token.slice(dot + 1));
  if (!sigBytes) return null;

  let parsed: TokenPayload;
  try {
    parsed = JSON.parse(base64UrlDecode(payloadB64)) as TokenPayload;
    if (!parsed || typeof parsed.uid !== "number" || typeof parsed.exp !== "number") return null;
    if (parsed.exp <= Math.floor(Date.now() / 1000)) return null;
  } catch {
    return null;
  }

  const row = await getUserRowById(env.DB, parsed.uid);
  if (!row || Number(row.active) === 0 || Number(row.password_version) !== parsed.pv) {
    return null;
  }

  const key = await getSigningKey(env, row.password_hash);
  const expectedSig = new Uint8Array(await crypto.subtle.sign("HMAC", key, encoder.encode(payloadB64)));
  if (!constantTimeEqualBytes(sigBytes, expectedSig)) return null;

  return { user: mapUser(row), row };
}

// ==========================================================================
// RBAC Guards
// ==========================================================================
export async function requireUser(
  req: Request,
  env: Env,
  allowPendingPasswordChange = false
): Promise<{ user: User; row: UserRow }> {
  const resolved = await resolveSessionUser(req, env);
  if (!resolved) {
    throw new HttpError(401, "sign-in required");
  }
  if (!allowPendingPasswordChange && resolved.user.must_change_password) {
    throw new HttpError(
      403,
      "initial password must be changed before continuing",
      "password_change_required"
    );
  }
  return resolved;
}

export async function requireRoles(
  req: Request,
  env: Env,
  ...allowed: UserRole[]
): Promise<{ user: User; row: UserRow }> {
  const resolved = await requireUser(req, env, false);
  if (!allowed.includes(resolved.user.role)) {
    const url = new URL(req.url);
    await logSystemAudit(env.DB, {
      actor_user_id: resolved.user.id,
      actor_username: resolved.user.username,
      actor_role: resolved.user.role,
      action: "ACCESS_DENIED",
      target_type: "endpoint",
      target_id: `${req.method} ${url.pathname}`,
      detail: `role ${resolved.user.role} not permitted`,
      ip_addr: clientIPFromRequest(req),
    });
    throw new HttpError(
      403,
      `insufficient role permissions (role ${resolved.user.role} cannot perform this action)`
    );
  }
  return resolved;
}

export async function requireOperationalRole(
  req: Request,
  env: Env,
  ...allowed: UserRole[]
): Promise<User> {
  if (authTokenFromRequest(req)) {
    const { user } = await requireRoles(req, env, ...allowed);
    return user;
  }
  // When no staff session token is supplied on cloud deploys, AGRY_STAFF_PIN (already checked
  // by router) authorizes the terminal; otherwise require sign-in on non-local origins.
  const hasPin = Boolean((env.AGRY_STAFF_PIN || "").trim());
  const host = new URL(req.url).hostname.toLowerCase();
  const isLocal = host === "127.0.0.1" || host === "localhost" || host === "::1";
  if (!hasPin && !isLocal) {
    throw new HttpError(401, "staff sign-in required");
  }
  return {
    id: 0,
    username: "station",
    display_name: "Station",
    role: allowed[0],
    active: true,
    must_change_password: false,
    password_version: 1,
    failed_login_count: 0,
    created_at: "",
    updated_at: "",
  };
}

export function checkStaffPin(req: Request, env: Env): boolean {
  const expected = (env.AGRY_STAFF_PIN || "").trim();
  if (!expected) return true;
  const supplied = (req.headers.get("X-Agry-Pin") || "").trim();
  return constantTimeEqualStrings(supplied, expected);
}

// ==========================================================================
// Auth Handlers (/api/v1/auth/* and /api/v1/admin/* aliases)
// ==========================================================================
export async function handleAdminStatus(req: Request, env: Env): Promise<Response> {
  await ensureDefaultAdminUser(env);
  const defaultNeedsChange = await defaultAdminNeedsPasswordChange(env.DB);
  const resolved = await resolveSessionUser(req, env);
  if (!resolved) {
    return jsonResponse({
      authenticated: false,
      username: DEFAULT_ADMIN_USER,
      role: "",
      must_change_password: defaultNeedsChange,
      using_default_password: defaultNeedsChange,
    });
  }
  return jsonResponse({
    authenticated: true,
    user: resolved.user,
    username: resolved.user.username,
    role: resolved.user.role,
    must_change_password: resolved.user.must_change_password,
    using_default_password: resolved.user.must_change_password,
  });
}

export async function handleAdminLogin(req: Request, env: Env): Promise<Response> {
  await ensureDefaultAdminUser(env);
  const body = await readJsonBody<{ username?: string; password?: string }>(req);
  const cleanUser = normalizeUsername(body.username);
  const password = String(body.password || "");
  const ip = clientIPFromRequest(req);

  if (!cleanUser || !password) {
    throw new HttpError(401, "invalid username or password");
  }

  const row = await getUserRowByUsername(env.DB, cleanUser);
  if (!row || Number(row.active) === 0) {
    await logSystemAudit(env.DB, {
      actor_username: cleanUser,
      action: "LOGIN_FAILED",
      target_type: "user",
      target_id: cleanUser,
      detail: row ? "inactive account" : "unknown username",
      ip_addr: ip,
    });
    throw new HttpError(401, "invalid username or password");
  }

  const nowMs = Date.now();
  if (row.locked_until) {
    const lockUntilMs = Date.parse(row.locked_until);
    if (!Number.isNaN(lockUntilMs) && lockUntilMs > nowMs) {
      await logSystemAudit(env.DB, {
        actor_user_id: Number(row.id),
        actor_username: row.username,
        actor_role: row.role,
        action: "LOGIN_LOCKED",
        target_type: "user",
        target_id: String(row.id),
        detail: `locked until ${row.locked_until}`,
        ip_addr: ip,
      });
      throw new HttpError(429, "account temporarily locked due to too many failed logins");
    }
  }

  const passOK = await verifyAdminPassword(password, row.password_hash);
  const nowStr = nowUTC();
  if (!passOK) {
    const nextFails = Number(row.failed_login_count) + 1;
    let lockedUntil = "";
    let action = "LOGIN_FAILED";
    let detail = `failed attempt ${nextFails}/${MAX_FAILED_LOGINS}`;
    if (nextFails >= MAX_FAILED_LOGINS) {
      lockedUntil = new Date(nowMs + LOCKOUT_MS).toISOString().replace(/\.\d{3}Z$/, "Z");
      action = "ACCOUNT_LOCKED";
      detail = `locked for 5m after ${nextFails} failed attempts`;
    }
    await env.DB.prepare(
      "UPDATE users SET failed_login_count = ?, locked_until = ?, updated_at = ? WHERE id = ?;"
    )
      .bind(nextFails, lockedUntil, nowStr, row.id)
      .run();
    await logSystemAudit(env.DB, {
      actor_user_id: Number(row.id),
      actor_username: row.username,
      actor_role: row.role,
      action,
      target_type: "user",
      target_id: String(row.id),
      detail,
      ip_addr: ip,
    });
    if (lockedUntil) {
      throw new HttpError(429, "account temporarily locked due to too many failed logins");
    }
    throw new HttpError(401, "invalid username or password");
  }

  await env.DB.prepare(
    "UPDATE users SET failed_login_count = 0, locked_until = '', last_login_at = ?, updated_at = ? WHERE id = ?;"
  )
    .bind(nowStr, nowStr, row.id)
    .run();

  const updatedRow: UserRow = {
    ...row,
    failed_login_count: 0,
    locked_until: "",
    last_login_at: nowStr,
    updated_at: nowStr,
  };
  const user = mapUser(updatedRow);

  await logSystemAudit(env.DB, {
    actor_user_id: user.id,
    actor_username: user.username,
    actor_role: user.role,
    action: "LOGIN_SUCCESS",
    target_type: "user",
    target_id: String(user.id),
    detail: `role=${user.role} must_change_password=${user.must_change_password}`,
    ip_addr: ip,
  });

  const { token, expiresAt } = await signUserToken(env, updatedRow);
  const isHTTPS = new URL(req.url).protocol === "https:";
  const cookie = `${ADMIN_COOKIE_NAME}=${encodeURIComponent(token)}; Path=/; HttpOnly; SameSite=Strict; Max-Age=${ADMIN_SESSION_TTL_SEC}${isHTTPS ? "; Secure" : ""}`;

  return jsonResponse(
    {
      authenticated: true,
      user,
      username: user.username,
      role: user.role,
      token,
      expires_at: expiresAt,
      must_change_password: user.must_change_password,
      using_default_password: user.must_change_password,
    },
    200,
    { "Set-Cookie": cookie }
  );
}

export async function handleAdminLogout(req: Request, env: Env): Promise<Response> {
  const resolved = await resolveSessionUser(req, env);
  if (resolved) {
    await logSystemAudit(env.DB, {
      actor_user_id: resolved.user.id,
      actor_username: resolved.user.username,
      actor_role: resolved.user.role,
      action: "LOGOUT",
      target_type: "user",
      target_id: String(resolved.user.id),
      ip_addr: clientIPFromRequest(req),
    });
  }
  const isHTTPS = new URL(req.url).protocol === "https:";
  const cookie = `${ADMIN_COOKIE_NAME}=; Path=/; HttpOnly; SameSite=Strict; Max-Age=0${isHTTPS ? "; Secure" : ""}`;
  return jsonResponse({ authenticated: false }, 200, { "Set-Cookie": cookie });
}

export async function handleAdminChangePassword(req: Request, env: Env): Promise<Response> {
  const { user, row } = await requireUser(req, env, true);
  const body = await readJsonBody<{ current_password?: string; new_password?: string }>(req);
  const currentPass = String(body.current_password || "");
  const newPass = String(body.new_password || "");

  const ok = await verifyAdminPassword(currentPass, row.password_hash);
  if (!ok) {
    throw new HttpError(401, "current password is incorrect");
  }
  validateStrongPassword(user.username, newPass);
  if (currentPass === newPass) {
    throw new HttpError(400, "new password must differ from current password");
  }

  const newHash = await hashAdminPassword(newPass);
  const nextVersion = Number(row.password_version) + 1;
  const nowStr = nowUTC();

  await env.DB.prepare(
    `UPDATE users
     SET password_hash = ?, must_change_password = 0, password_version = ?,
         failed_login_count = 0, locked_until = '', updated_at = ?
     WHERE id = ?;`
  )
    .bind(newHash, nextVersion, nowStr, row.id)
    .run();

  await logSystemAudit(env.DB, {
    actor_user_id: user.id,
    actor_username: user.username,
    actor_role: user.role,
    action: "PASSWORD_CHANGED",
    target_type: "user",
    target_id: String(user.id),
    detail: `password_version=${nextVersion}`,
    ip_addr: clientIPFromRequest(req),
  });

  const updatedRow: UserRow = {
    ...row,
    password_hash: newHash,
    must_change_password: 0,
    password_version: nextVersion,
    failed_login_count: 0,
    locked_until: "",
    updated_at: nowStr,
  };
  const updatedUser = mapUser(updatedRow);
  const { token } = await signUserToken(env, updatedRow);
  const isHTTPS = new URL(req.url).protocol === "https:";
  const cookie = `${ADMIN_COOKIE_NAME}=${encodeURIComponent(token)}; Path=/; HttpOnly; SameSite=Strict; Max-Age=${ADMIN_SESSION_TTL_SEC}${isHTTPS ? "; Secure" : ""}`;

  return jsonResponse(
    {
      ok: true,
      user: updatedUser,
      token,
      must_change_password: false,
      using_default_password: false,
    },
    200,
    { "Set-Cookie": cookie }
  );
}

// ==========================================================================
// Individual Staff Account Management (ADMIN Only)
// ==========================================================================
export async function handleListUsers(req: Request, env: Env): Promise<Response> {
  await requireRoles(req, env, "ADMIN");
  const res = await env.DB.prepare(
    `SELECT id, username, display_name, role, password_hash, active, must_change_password,
            password_version, failed_login_count, locked_until, last_login_at, created_at, updated_at
     FROM users ORDER BY id ASC;`
  ).all<UserRow>();
  return jsonResponse({ users: (res.results || []).map(mapUser) });
}

export async function handleCreateUser(req: Request, env: Env): Promise<Response> {
  const { user: actor } = await requireRoles(req, env, "ADMIN");
  const body = await readJsonBody<{
    username?: string;
    display_name?: string;
    role?: string;
    password?: string;
  }>(req);

  const username = normalizeUsername(body.username);
  if (!isValidUsername(username)) {
    throw new HttpError(400, "username must be 3..32 lowercase letters, digits, '_', '-', or '.'");
  }
  const displayName = sanitizePlainText(body.display_name, 64) || username;
  const role = validateUserRole(body.role);
  const password = String(body.password || "");
  validateStrongPassword(username, password);

  const hash = await hashAdminPassword(password);
  const now = nowUTC();

  let newId: number;
  try {
    const ins = await env.DB.prepare(
      `INSERT INTO users (
         username, display_name, role, password_hash, active, must_change_password,
         password_version, failed_login_count, locked_until, last_login_at, created_at, updated_at
       ) VALUES (?, ?, ?, ?, 1, 1, 1, 0, '', '', ?, ?);`
    )
      .bind(username, displayName, role, hash, now, now)
      .run();
    newId = Number(ins.meta.last_row_id);
  } catch (err) {
    const msg = err instanceof Error ? err.message : "";
    if (msg.toLowerCase().includes("unique")) {
      throw new HttpError(409, "username already exists");
    }
    throw err;
  }

  await logSystemAudit(env.DB, {
    actor_user_id: actor.id,
    actor_username: actor.username,
    actor_role: actor.role,
    action: "USER_CREATED",
    target_type: "user",
    target_id: String(newId),
    detail: `username=${username} role=${role}`,
    ip_addr: clientIPFromRequest(req),
  });

  const created = await getUserRowById(env.DB, newId);
  if (!created) throw new HttpError(500, "failed to load created user");
  return jsonResponse(mapUser(created), 201);
}

export async function handleUpdateUser(req: Request, env: Env, rawId: string): Promise<Response> {
  const { user: actor } = await requireRoles(req, env, "ADMIN");
  const id = parsePathId(rawId);
  const existing = await getUserRowById(env.DB, id);
  if (!existing) throw new HttpError(404, "record not found");

  const body = await readJsonBody<{ display_name?: string; role?: string; active?: boolean }>(req);
  const displayName = sanitizePlainText(body.display_name, 64) || existing.display_name;
  const role = body.role ? validateUserRole(body.role) : (existing.role as UserRole);
  const active = typeof body.active === "boolean" ? body.active : Number(existing.active) !== 0;

  // Prevent locking out the last active ADMIN account.
  if (existing.role === "ADMIN" && Number(existing.active) !== 0 && (role !== "ADMIN" || !active)) {
    const cnt = await env.DB.prepare(
      "SELECT COUNT(*) AS cnt FROM users WHERE role = 'ADMIN' AND active = 1 AND id != ?;"
    )
      .bind(id)
      .first<{ cnt: number }>();
    if (Number(cnt?.cnt || 0) === 0) {
      throw new HttpError(400, "cannot deactivate or demote the last active ADMIN account");
    }
  }

  const nextPV = !active ? Number(existing.password_version) + 1 : Number(existing.password_version);
  const now = nowUTC();
  await env.DB.prepare(
    `UPDATE users
     SET display_name = ?, role = ?, active = ?, password_version = ?, updated_at = ?
     WHERE id = ?;`
  )
    .bind(displayName, role, active ? 1 : 0, nextPV, now, id)
    .run();

  await logSystemAudit(env.DB, {
    actor_user_id: actor.id,
    actor_username: actor.username,
    actor_role: actor.role,
    action: "USER_UPDATED",
    target_type: "user",
    target_id: String(id),
    detail: `username=${existing.username} role=${role} active=${active}`,
    ip_addr: clientIPFromRequest(req),
  });

  const updated = await getUserRowById(env.DB, id);
  if (!updated) throw new HttpError(404, "record not found");
  return jsonResponse(mapUser(updated));
}

export async function handleResetUserPassword(
  req: Request,
  env: Env,
  rawId: string
): Promise<Response> {
  const { user: actor } = await requireRoles(req, env, "ADMIN");
  const id = parsePathId(rawId);
  const target = await getUserRowById(env.DB, id);
  if (!target) throw new HttpError(404, "record not found");

  const body = await readJsonBody<{ new_password?: string }>(req);
  const newPass = String(body.new_password || "");
  validateStrongPassword(target.username, newPass);

  const hash = await hashAdminPassword(newPass);
  const nextPV = Number(target.password_version) + 1;
  const now = nowUTC();

  await env.DB.prepare(
    `UPDATE users
     SET password_hash = ?, must_change_password = 1, password_version = ?,
         failed_login_count = 0, locked_until = '', updated_at = ?
     WHERE id = ?;`
  )
    .bind(hash, nextPV, now, id)
    .run();

  await logSystemAudit(env.DB, {
    actor_user_id: actor.id,
    actor_username: actor.username,
    actor_role: actor.role,
    action: "PASSWORD_RESET",
    target_type: "user",
    target_id: String(id),
    detail: `reset password for ${target.username} (must change on next sign-in)`,
    ip_addr: clientIPFromRequest(req),
  });

  const updated = await getUserRowById(env.DB, id);
  if (!updated) throw new HttpError(404, "record not found");
  return jsonResponse({ ok: true, user: mapUser(updated) });
}

export async function handleListSystemAudit(req: Request, env: Env, url: URL): Promise<Response> {
  await requireRoles(req, env, "ADMIN", "MANAGER");
  const rawLimit = parseInt(url.searchParams.get("limit") || "100", 10) || 100;
  const limit = Math.min(Math.max(rawLimit, 1), 500);
  const res = await env.DB.prepare(
    `SELECT id, actor_user_id, actor_username, actor_role, action, target_type, target_id, detail, ip_addr, created_at
     FROM system_audit_events ORDER BY id DESC LIMIT ?;`
  )
    .bind(limit)
    .all<SystemAuditEvent>();
  return jsonResponse({ events: res.results || [] });
}

export async function handleVerifyDB(req: Request, env: Env): Promise<Response> {
  const { user: actor } = await requireRoles(req, env, "ADMIN");

  const fkCheck = await env.DB.prepare("PRAGMA foreign_key_check;").all();
  const prodCount = await env.DB.prepare("SELECT COUNT(*) AS cnt FROM products;").first<{ cnt: number }>();
  const orderCount = await env.DB.prepare("SELECT COUNT(*) AS cnt FROM orders;").first<{ cnt: number }>();
  const userCount = await env.DB.prepare("SELECT COUNT(*) AS cnt FROM users;").first<{ cnt: number }>();
  const fkIssues = (fkCheck.results || []).length;
  const warnings: string[] = [];
  if (!(env.AGRY_STAFF_PIN || "").trim()) {
    warnings.push("AGRY_STAFF_PIN secret is not configured (set via wrangler secret put AGRY_STAFF_PIN)");
  }
  if (!(env.AGRY_SESSION_SECRET || "").trim()) {
    warnings.push("AGRY_SESSION_SECRET secret is not configured (set via wrangler secret put AGRY_SESSION_SECRET)");
  }

  await logSystemAudit(env.DB, {
    actor_user_id: actor.id,
    actor_username: actor.username,
    actor_role: actor.role,
    action: "VERIFY_DB",
    target_type: "database",
    target_id: "d1",
    detail: `fk_issues=${fkIssues} users=${userCount?.cnt ?? 0}`,
    ip_addr: clientIPFromRequest(req),
  });

  return jsonResponse({
    ok: fkIssues === 0,
    integrity_check: `d1-managed (${prodCount?.cnt ?? 0} products, ${orderCount?.cnt ?? 0} orders, ${userCount?.cnt ?? 0} staff)`,
    foreign_key_issues: fkIssues,
    journal_mode: "d1-replicated",
    synchronous_mode: 2,
    schema_version: 8,
    db_size_bytes: 0,
    wal_size_bytes: 0,
    latest_auto_backup: "Cloudflare D1 Time Travel",
    auto_backup_count: 1,
    checked_at_utc: nowUTC(),
    warnings: warnings.length ? warnings : undefined,
  });
}

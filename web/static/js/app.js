import { api, connectEvents, getAdminToken, getStoredPin, makeIdempotencyKey, setAdminToken, setStoredPin } from "./api.js";
import {
  computeLineTotalCents,
  computeTicketTotals,
  el,
  elapsedSeconds,
  formatDuration,
  formatMilli,
  formatMoney,
  parseDecimalToCents,
  parseDecimalToMilli,
  todayLocalISO,
} from "./format.js";
import { getDefaultSplashData, initLaunchSplash, showSplashOverlay, splashHeroImageUrl } from "./splash.js";

// ==========================================================================
// State — Single owner of client POS state
// ==========================================================================
const state = {
  view: "pos",
  health: null,
  settings: {
    store_name: "Agri Drive Thru",
    store_address: "Drive-Thru Hub",
    currency_code: "PHP",
    currency_symbol: "₱",
    tax_rate_bps: 0,
    sla_warn_sec: 180,
    sla_crit_sec: 360,
    receipt_footer: "",
    lanes: ["Lane 1", "Lane 2", "Walk-up"],
  },
  admin: {
    authenticated: false,
    username: "admin",
    display_name: "",
    role: "",
    must_change_password: false,
    using_default_password: true,
  },
  showHiddenProducts: false,
  products: [],
  allProducts: [],
  activeOrders: [],
  todayOrders: [],
  report: null,
  paymentConfig: {
    offline_mode: false,
    providers: [],
  },
  currentShift: null,
  packingLane: "All",
  packingSearch: "",
  windowLane: "All",
  windowSearch: "",
  selectedCategory: "All",
  searchQuery: "",

  // Draft ticket being built on the Order POS screen
  draft: {
    requestKey: makeIdempotencyKey(),
    lane: "Lane 1",
    vehicleTag: "",
    notes: "",
    discountType: "NONE",
    discountValue: 0, // cents for FLAT, bps for PERCENT
    items: [], // { product_id, sku, name, unit, weighted, price_cents, qty_milli, notes }
  },
  submitting: false,
  cashRegister: null,
  modalLocked: false,
  paymentQR: {
    enabled: true,
    provider_label: "GCash / InstaPay QR Ph",
    account_name: "MA***U D.",
    mobile_mask: "+63 945 889 ••••",
    instructions: "Scan with GCash, Maya, or any InstaPay app and enter the exact Order Total.",
    test_payment_enabled: true,
    image_url: "/assets/gcash-qr-default.jpg",
    default_image_url: "/assets/gcash-qr-default.jpg",
    has_custom_image: false,
    updated_at: "",
  },
  splash: getDefaultSplashData(),
};

const $ = (id) => document.getElementById(id);

// ==========================================================================
// UI — Notifications, Theme & Modals
// ==========================================================================
function toast(message, isError = false) {
  const stack = $("toast-stack");
  const node = el("div", { class: `toast ${isError ? "error" : ""}`, text: message });
  stack.appendChild(node);
  setTimeout(() => node.remove(), isError ? 4500 : 2800);
}

function initTheme() {
  const saved = localStorage.getItem("agry_theme") || "light";
  applyTheme(saved);
  $("btn-theme-toggle").addEventListener("click", () => {
    const next = document.documentElement.getAttribute("data-theme") === "dark" ? "light" : "dark";
    localStorage.setItem("agry_theme", next);
    applyTheme(next);
  });
}

function applyTheme(theme) {
  if (theme === "dark") {
    document.documentElement.setAttribute("data-theme", "dark");
    $("btn-theme-toggle").textContent = "Daylight";
  } else {
    document.documentElement.removeAttribute("data-theme");
    $("btn-theme-toggle").textContent = "Night";
  }
}

function openModal(title, bodyNodes, actionNodes = [], options = {}) {
  const panel = $("modal-panel");
  const locked = Boolean(options && options.locked);
  state.modalLocked = locked;
  panel.classList.toggle("modal-wide", Boolean(options && options.wide));
  const headChildren = [el("h3", { text: title })];
  if (!locked) {
    headChildren.push(el("button", { class: "btn btn-sm btn-ghost", type: "button", text: "Close", onClick: () => closeModal() }));
  }
  const children = [
    el("div", { class: "modal-head" }, headChildren),
    ...bodyNodes.filter(Boolean),
  ];
  if (actionNodes.length) {
    children.push(el("div", { class: "modal-actions" }, actionNodes));
  }
  panel.replaceChildren(...children);
  $("modal-backdrop").classList.remove("hidden");
}

function closeModal(force = false) {
  if (state.modalLocked && !force) return;
  state.modalLocked = false;
  $("modal-backdrop").classList.add("hidden");
  $("modal-panel").classList.remove("modal-wide");
  $("modal-panel").replaceChildren();
}

// ==========================================================================
// POS — Cash Register Open & Next-Transaction Confirmation Gate
// Automatically triggers the RJ11 cash drawer pulse (best-effort) + opens the
// Print Receipt popup on cash payment, and holds next transactions until the
// cashier closes the cash register to confirm readiness for the next customer.
// ==========================================================================
const CASH_REGISTER_STORAGE_KEY = "agry_cash_register_open_v1";

function saveCashRegisterState() {
  try {
    if (state.cashRegister && state.cashRegister.open) {
      sessionStorage.setItem(CASH_REGISTER_STORAGE_KEY, JSON.stringify(state.cashRegister));
    } else {
      sessionStorage.removeItem(CASH_REGISTER_STORAGE_KEY);
    }
  } catch (_) {}
}

function restoreCashRegisterState() {
  try {
    const raw = sessionStorage.getItem(CASH_REGISTER_STORAGE_KEY);
    if (!raw) return;
    const parsed = JSON.parse(raw);
    if (parsed && parsed.open && parsed.orderId) {
      state.cashRegister = parsed;
      renderCashRegisterBanner();
    }
  } catch (_) {}
}

function isCashRegisterOpen() {
  return Boolean(state.cashRegister && state.cashRegister.open);
}

function playCashRegisterTone() {
  try {
    const AC = window.AudioContext || window.webkitAudioContext;
    if (!AC) return;
    const ctx = new AC();
    const now = ctx.currentTime;
    const notes = [880, 1318.5];
    notes.forEach((freq, idx) => {
      const osc = ctx.createOscillator();
      const gain = ctx.createGain();
      osc.type = "triangle";
      osc.frequency.setValueAtTime(freq, now + idx * 0.09);
      gain.gain.setValueAtTime(0.12, now + idx * 0.09);
      gain.gain.exponentialRampToValueAtTime(0.001, now + idx * 0.09 + 0.24);
      osc.connect(gain);
      gain.connect(ctx.destination);
      osc.start(now + idx * 0.09);
      osc.stop(now + idx * 0.09 + 0.25);
    });
    setTimeout(() => ctx.close().catch(() => {}), 600);
  } catch (_) {}
}

function renderCashRegisterBanner() {
  const banner = $("cash-register-banner");
  const label = $("cash-register-banner-label");
  if (!banner) return;
  const cr = state.cashRegister;
  if (!cr || !cr.open) {
    banner.classList.add("hidden");
    return;
  }
  const sym = (state.settings && state.settings.currency_symbol) || "₱";
  if (label) {
    label.textContent = `Cash Register OPEN — ${cr.queueNumber || `Order #${cr.orderId}`} · Change Due: ${formatMoney(cr.changeCents || 0, sym)} — Close cash register to confirm next transaction.`;
  }
  banner.classList.remove("hidden");
}

function requireClosedCashRegister(actionLabel = "start the next transaction") {
  if (!isCashRegisterOpen()) return true;
  toast(`Cash register is open — close cash register first to ${actionLabel}.`, true);
  if (state.cashRegister && state.cashRegister.orderId) {
    openReceiptModal(state.cashRegister.orderId, null, { cashRegisterFlow: true });
  }
  return false;
}

async function openCashRegisterAfterCashPayment(order) {
  if (!order || !order.id) return;
  state.cashRegister = {
    open: true,
    orderId: order.id,
    queueNumber: order.queue_number || `#${order.id}`,
    totalCents: Number(order.total_cents) || 0,
    tenderedCents: Number(order.amount_tendered_cents) || Number(order.total_cents) || 0,
    changeCents: Number(order.change_cents) || 0,
    drawerKickStatus: "software_register",
    drawerKickNote: "Cash register open — count change & close drawer to confirm next transaction.",
    openedAt: new Date().toISOString(),
  };
  saveCashRegisterState();
  renderCashRegisterBanner();
  playCashRegisterTone();

  // Best-effort hardware RJ11 cash drawer open pulse via configured ESC/POS printer
  try {
    await api.kickCashDrawer(`Cash payment ${state.cashRegister.queueNumber}`);
    if (state.cashRegister && state.cashRegister.orderId === order.id) {
      state.cashRegister.drawerKickStatus = "hardware_kicked";
      state.cashRegister.drawerKickNote = "RJ11 Cash Drawer opened automatically — close drawer to confirm next transaction.";
      saveCashRegisterState();
    }
  } catch (_) {
    // Browser-only mode or drawer kick disabled: keep on-screen Cash Register Open gate active
  }

  await openReceiptModal(order.id, null, { cashRegisterFlow: true });
}

function closeCashRegisterAndConfirmNext() {
  state.cashRegister = null;
  saveCashRegisterState();
  renderCashRegisterBanner();
  closeModal(true);
  if (state.draft.items.length > 0) {
    resetDraft();
  }
  toast("Cash register closed — ready for next transaction");
  if (state.view === "pos" && $("pos-search")) {
    setTimeout(() => {
      $("pos-search").focus();
      $("pos-search").select();
    }, 30);
  }
}

// ==========================================================================
// Reliability — Power-Interruption Draft Ticket Recovery (localStorage)
// Preserves the active POS cart and its client_request_id across reloads or
// brownouts so cashiers never lose an order or accidentally double-submit it.
// ==========================================================================
const DRAFT_STORAGE_KEY = "agry_pos_draft_v1";

function saveDraftToStorage() {
  try {
    const hasContent =
      state.draft.items.length > 0 ||
      Boolean(state.draft.vehicleTag.trim()) ||
      Boolean(state.draft.notes.trim()) ||
      state.draft.discountType !== "NONE";
    if (!hasContent) {
      localStorage.removeItem(DRAFT_STORAGE_KEY);
      return;
    }
    localStorage.setItem(DRAFT_STORAGE_KEY, JSON.stringify(state.draft));
  } catch (_) {}
}

function restoreDraftFromStorage() {
  try {
    const raw = localStorage.getItem(DRAFT_STORAGE_KEY);
    if (!raw) return;
    const saved = JSON.parse(raw);
    if (!saved || typeof saved !== "object") return;
    const validItems = Array.isArray(saved.items)
      ? saved.items.filter((it) => it && Number(it.product_id) > 0 && Number(it.qty_milli) > 0)
      : [];
    state.draft.requestKey = typeof saved.requestKey === "string" && saved.requestKey ? saved.requestKey : makeIdempotencyKey();
    state.draft.lane = typeof saved.lane === "string" && saved.lane ? saved.lane : state.draft.lane;
    state.draft.vehicleTag = typeof saved.vehicleTag === "string" ? saved.vehicleTag.slice(0, 80) : "";
    state.draft.notes = typeof saved.notes === "string" ? saved.notes.slice(0, 400) : "";
    state.draft.discountType = ["NONE", "FLAT", "PERCENT"].includes(saved.discountType) ? saved.discountType : "NONE";
    state.draft.discountValue = Math.max(0, Math.trunc(Number(saved.discountValue) || 0));
    state.draft.items = validItems.map((it) => ({
      product_id: Number(it.product_id),
      sku: String(it.sku || ""),
      name: String(it.name || ""),
      unit: String(it.unit || "kg"),
      weighted: Boolean(it.weighted),
      price_cents: Math.max(0, Math.trunc(Number(it.price_cents) || 0)),
      qty_milli: Math.max(1, Math.trunc(Number(it.qty_milli) || 1000)),
      notes: String(it.notes || ""),
    }));

    $("ticket-vehicle").value = state.draft.vehicleTag;
    $("ticket-notes").value = state.draft.notes;
    $("ticket-discount-type").value = state.draft.discountType;
    const valInput = $("ticket-discount-value");
    valInput.disabled = state.draft.discountType === "NONE";
    if (state.draft.discountType !== "NONE" && state.draft.discountValue > 0) {
      valInput.value = (state.draft.discountValue / 100).toFixed(2);
    }
    if (state.draft.items.length > 0) {
      toast(`Recovered unfinished ticket (${state.draft.items.length} item${state.draft.items.length === 1 ? "" : "s"})`);
    }
  } catch (_) {
    try { localStorage.removeItem(DRAFT_STORAGE_KEY); } catch (_) {}
  }
}

function reconcileDraftWithCatalog() {
  if (!state.draft.items.length) return;
  const byId = new Map(state.products.map((p) => [p.id, p]));
  let changed = false;
  state.draft.items = state.draft.items.filter((it) => {
    const fresh = byId.get(it.product_id);
    if (!fresh) {
      changed = true;
      return false;
    }
    if (it.price_cents !== fresh.price_cents || it.name !== fresh.name || it.sku !== fresh.sku || it.unit !== fresh.unit) {
      it.price_cents = fresh.price_cents;
      it.name = fresh.name;
      it.sku = fresh.sku;
      it.unit = fresh.unit;
      it.weighted = fresh.weighted;
      changed = true;
    }
    return true;
  });
  if (changed) saveDraftToStorage();
}

// ==========================================================================
// Reliability — Offline Catalog Cache, Bounded Retry Queue & Conflict Quarantine
// Lets Windows cashiers keep ringing up produce during hub/internet drops.
// Deduplicates by client_request_id, applies bounded exponential backoff (max 5
// retries, 2s..32s), and quarantines non-retriable conflicts instead of dropping them.
// ==========================================================================
const CACHED_CATALOG_KEY = "agry_cached_catalog_v1";
const OFFLINE_QUEUE_KEY = "agry_offline_order_queue_v1";
const SYNC_CONFLICTS_KEY = "agry_sync_conflicts_v1";
const OFFLINE_MAX_RETRIES = 5;
const OFFLINE_BASE_BACKOFF_MS = 2000;
const OFFLINE_MAX_BACKOFF_MS = 32000;
let flushingOfflineQueue = false;
let promptedStaffPin = false;

function saveCachedCatalog() {
  try {
    localStorage.setItem(
      CACHED_CATALOG_KEY,
      JSON.stringify({
        savedAt: Date.now(),
        settings: state.settings,
        allProducts: state.allProducts,
      })
    );
  } catch (_) {}
}

function restoreCachedCatalog() {
  try {
    const raw = localStorage.getItem(CACHED_CATALOG_KEY);
    if (!raw) return;
    const cached = JSON.parse(raw);
    if (!cached || typeof cached !== "object") return;
    if (cached.settings && typeof cached.settings === "object") {
      state.settings = { ...state.settings, ...cached.settings };
    }
    if (Array.isArray(cached.allProducts) && cached.allProducts.length) {
      state.allProducts = cached.allProducts;
      state.products = state.allProducts.filter((p) => p.active);
    }
  } catch (_) {}
}

function getOfflineQueue() {
  try {
    const raw = localStorage.getItem(OFFLINE_QUEUE_KEY);
    const parsed = raw ? JSON.parse(raw) : [];
    return Array.isArray(parsed) ? parsed : [];
  } catch (_) {
    return [];
  }
}

function setOfflineQueue(items) {
  try {
    if (!items || !items.length) localStorage.removeItem(OFFLINE_QUEUE_KEY);
    else localStorage.setItem(OFFLINE_QUEUE_KEY, JSON.stringify(items));
  } catch (_) {}
}

function getSyncConflicts() {
  try {
    const raw = localStorage.getItem(SYNC_CONFLICTS_KEY);
    const parsed = raw ? JSON.parse(raw) : [];
    return Array.isArray(parsed) ? parsed : [];
  } catch (_) {
    return [];
  }
}

function setSyncConflicts(items) {
  try {
    if (!items || !items.length) localStorage.removeItem(SYNC_CONFLICTS_KEY);
    else localStorage.setItem(SYNC_CONFLICTS_KEY, JSON.stringify(items));
  } catch (_) {}
}

function quarantineSyncConflict(entry, status, errorMsg) {
  const conflicts = getSyncConflicts();
  const reqId = (entry.payload && entry.payload.client_request_id) || entry.id || makeIdempotencyKey();
  if (!conflicts.some((c) => c.client_request_id === reqId)) {
    conflicts.unshift({
      client_request_id: reqId,
      queued_at: entry.queued_at || new Date().toISOString(),
      quarantined_at: new Date().toISOString(),
      attempts: Number(entry.attempts || 0),
      status: Number(status || 0),
      error: String(errorMsg || "sync conflict"),
      payload: entry.payload,
    });
    setSyncConflicts(conflicts.slice(0, 50));
  }
}

function computeBackoffMs(attempts) {
  const exp = Math.min(OFFLINE_MAX_BACKOFF_MS, OFFLINE_BASE_BACKOFF_MS * Math.pow(2, Math.max(0, attempts - 1)));
  const jitter = Math.floor(Math.random() * 400);
  return exp + jitter;
}

function enqueueOfflineOrder(payload) {
  const queue = getOfflineQueue();
  const reqId = (payload && payload.client_request_id) || makeIdempotencyKey();
  if (payload && !payload.client_request_id) payload.client_request_id = reqId;
  // Prevent duplicate queue entries for the same idempotency key.
  if (queue.some((item) => item && item.payload && item.payload.client_request_id === reqId)) {
    renderHeaderAndBadges();
    return queue.length;
  }
  queue.push({
    id: reqId,
    queued_at: new Date().toISOString(),
    attempts: 0,
    max_attempts: OFFLINE_MAX_RETRIES,
    next_retry_at: 0,
    last_error: "",
    payload,
  });
  setOfflineQueue(queue);
  renderHeaderAndBadges();
  return queue.length;
}

async function flushOfflineOrderQueue(options = {}) {
  const force = Boolean(options && options.force);
  if (flushingOfflineQueue || navigator.onLine === false) return 0;
  const queue = getOfflineQueue();
  if (!queue.length) return 0;
  flushingOfflineQueue = true;
  let synced = 0;
  let quarantined = 0;
  const now = Date.now();
  try {
    const remaining = [];
    for (let i = 0; i < queue.length; i++) {
      const entry = queue[i];
      if (!force && entry.next_retry_at && now < Number(entry.next_retry_at)) {
        remaining.push(entry);
        continue;
      }
      try {
        await api.createOrder(entry.payload);
        synced++;
      } catch (err) {
        const status = err && typeof err.status === "number" ? err.status : 0;
        const msg = (err && err.message) || "Network unreachable";
        if (status === 401) {
          // Pause without discarding or burning retries when Staff PIN/session needs refresh.
          remaining.push({ ...entry, last_error: msg }, ...queue.slice(i + 1));
          break;
        }
        const isPermanentConflict = status >= 400 && status < 500 && status !== 408 && status !== 429;
        const nextAttempts = Number(entry.attempts || 0) + 1;
        const maxAtt = Number(entry.max_attempts || OFFLINE_MAX_RETRIES);
        if (isPermanentConflict || nextAttempts >= maxAtt) {
          quarantineSyncConflict({ ...entry, attempts: nextAttempts }, status, isPermanentConflict ? msg : `Max retries (${maxAtt}) exhausted: ${msg}`);
          quarantined++;
        } else {
          remaining.push({
            ...entry,
            attempts: nextAttempts,
            next_retry_at: Date.now() + computeBackoffMs(nextAttempts),
            last_error: msg,
          });
          // Stop further attempts on transient outage and preserve ordering for subsequent entries.
          remaining.push(...queue.slice(i + 1));
          break;
        }
      }
    }
    setOfflineQueue(remaining);
    if (synced > 0) {
      toast(`Synced ${synced} offline queued order${synced === 1 ? "" : "s"}`);
    }
    if (quarantined > 0) {
      toast(`${quarantined} offline order${quarantined === 1 ? "" : "s"} moved to Sync Conflicts — review required`, true);
    }
  } finally {
    flushingOfflineQueue = false;
    renderHeaderAndBadges();
  }
  return synced;
}

// ==========================================================================
// Sync — Load backend data & refresh active station views
// ==========================================================================
async function syncAll() {
  try {
    const [health, adminStatus] = await Promise.all([api.health(), api.adminStatus()]);
    state.health = health;
    state.admin = {
      authenticated: Boolean(adminStatus && adminStatus.authenticated),
      username: (adminStatus && adminStatus.username) || "admin",
      display_name: (adminStatus && adminStatus.user && adminStatus.user.display_name) || "",
      role: (adminStatus && adminStatus.role) || "",
      must_change_password: Boolean(adminStatus && adminStatus.must_change_password),
      using_default_password: Boolean(adminStatus && adminStatus.using_default_password),
    };
    if (!state.admin.authenticated && getAdminToken()) {
      setAdminToken("");
    }

    const today = todayLocalISO();
    const [settings, prodRes, activeRes, preorderRes, todayRes, payProv, shiftRes, paymentQR, cloudSync, splashCfg] = await Promise.all([
      api.getSettings(),
      api.listProducts(true),
      api.listOrders({ active: true }),
      api.listOrders({ status: "PREORDER", limit: 100 }),
      api.listOrders({ date: today, limit: 100 }),
      api.paymentProviders().catch(() => state.paymentConfig),
      api.currentShift().catch(() => ({ shift: null })),
      api.getPaymentQR().catch(() => state.paymentQR),
      api.cloudSyncStatus().catch(() => null),
      api.getSplash().catch(() => state.splash),
    ]);

    state.settings = settings;
    state.paymentConfig = payProv && Array.isArray(payProv.providers) ? payProv : state.paymentConfig;
    state.currentShift = shiftRes && shiftRes.shift ? shiftRes.shift : null;
    if (paymentQR && paymentQR.image_url) state.paymentQR = paymentQR;
    if (cloudSync) state.cloudSync = cloudSync;
    if (splashCfg && typeof splashCfg.title === "string") state.splash = splashCfg;
    state.allProducts = prodRes.products || [];
    state.products = state.allProducts.filter((p) => p.active);
    state.activeOrders = activeRes.orders || [];
    const incomingPreorders = preorderRes.orders || [];
    if (state._seenPreorderIds) {
      const brandNew = incomingPreorders.filter((o) => !state._seenPreorderIds.has(o.id));
      if (brandNew.length > 0) {
        try {
          playCashRegisterBell();
        } catch (_) {}
        const first = brandNew[0];
        const sym = (state.settings && state.settings.currency_symbol) || "₱";
        toast(
          brandNew.length === 1
            ? `New Online Order ${first.claim_code || first.queue_number} from ${first.customer_name || "Customer"} — ${formatMoney(first.total_cents, sym)}!`
            : `${brandNew.length} new Online Orders arrived! Check Pre-orders tab.`
        );
      }
    }
    state._seenPreorderIds = new Set(incomingPreorders.map((o) => o.id));
    state.pendingPreorders = incomingPreorders;
    state.todayOrders = todayRes.orders || [];

    saveCachedCatalog();
    reconcileDraftWithCatalog();

    if (!state.settings.lanes.includes(state.draft.lane) && state.settings.lanes.length > 0) {
      state.draft.lane = state.settings.lanes[0];
    }

    renderHeaderAndBadges();
    renderCurrentView();
    if (getOfflineQueue().length > 0) {
      const flushed = await flushOfflineOrderQueue();
      if (flushed > 0) await syncAll();
    }
  } catch (err) {
    renderHeaderAndBadges();
    renderCurrentView();
    if (err && err.status === 401 && state.health && state.health.lan_pin_required) {
      if (!promptedStaffPin) {
        promptedStaffPin = true;
        openLanPinModal();
      }
      return;
    }
    toast(`Sync failed (using cached catalog): ${err.message}`, true);
  }
}

function renderHeaderAndBadges() {
  $("brand-store-name").textContent = state.settings.store_name || "Agri Drive Thru";
  $("brand-store-sub").textContent = state.settings.store_address || "Drive-Thru POS";

  const preorderCount = (state.pendingPreorders || []).length;
  const packingCount = state.activeOrders.filter((o) => o.status === "QUEUED" || o.status === "PACKING").length;
  const readyCount = state.activeOrders.filter((o) => o.status === "READY").length;
  if ($("badge-preorders")) $("badge-preorders").textContent = String(preorderCount);
  $("badge-packing").textContent = String(packingCount);
  $("badge-window").textContent = String(readyCount);

  if ($("btn-cloud-sync-top")) {
    const csBtn = $("btn-cloud-sync-top");
    const csLbl = $("btn-cloud-sync-label");
    const cs = state.cloudSync || null;
    const isCloudMode = state.health && state.health.deployment_mode === "cloudflare";
    csBtn.classList.toggle("hidden", Boolean(isCloudMode));
    if (!isCloudMode) {
      const st = (cs && cs.state) || "disabled";
      const isOnline = st === "online";
      const isAuthErr = st === "auth_error";
      const isRetry = st === "offline_retrying";
      csBtn.classList.toggle("tb-admin-on", isOnline);
      csBtn.classList.toggle("tb-admin-off", !isOnline && !isAuthErr);
      csBtn.classList.toggle("tb-shift-closed", isAuthErr);
      if (csLbl) {
        csLbl.textContent = isOnline
          ? "Cloud: LIVE"
          : isAuthErr
          ? "Cloud: PIN?"
          : isRetry
          ? "Cloud: RETRY"
          : "Cloud: OFF";
      }
      csBtn.title = isOnline
        ? `Online 4G Sync LIVE (${cs.cloud_url}) — Pulled: ${cs.pulled_count || 0}, Pushed: ${cs.pushed_count || 0}`
        : isAuthErr
        ? `Cloud Sync Auth Error — Click to check Staff Sync PIN (${cs.last_error || "401"})`
        : isRetry
        ? `Cloud Sync Reconnecting — Local LAN continues offline (${cs.last_error || ""})`
        : "Cloud Sync OFF — Click to connect Online Orders from Cloudflare";
    }
  }

  if ($("sidebar-active-meta")) {
    $("sidebar-active-meta").textContent = `${state.activeOrders.length + preorderCount} active`;
  }
  if ($("sidebar-catalog-meta")) {
    $("sidebar-catalog-meta").textContent = `${state.products.length} items`;
  }

  const queuedOffline = getOfflineQueue().length;
  const conflictCount = getSyncConflicts().length;
  if (conflictCount > 0 || queuedOffline > 0) {
    $("lan-banner").classList.remove("hidden");
    const parts = [];
    if (queuedOffline > 0) parts.push(`${queuedOffline} queued`);
    if (conflictCount > 0) parts.push(`${conflictCount} conflict${conflictCount === 1 ? "" : "s"}`);
    $("lan-banner-text").textContent = `Sync Attention: ${parts.join(" • ")}`;
    $("lan-banner-clients").textContent = "Open Sync & Backups";
  } else if (state.health && state.health.lan_exposed) {
    $("lan-banner").classList.remove("hidden");
    $("lan-banner-text").textContent = `LAN Mode (${state.health.listen_addr})${state.health.lan_pin_required ? " • PIN On" : ""}`;
    $("lan-banner-clients").textContent = `Screens: ${state.health.sse_clients}`;
  } else {
    $("lan-banner").classList.add("hidden");
  }

  if ($("btn-cashier-shift")) {
    const sh = state.currentShift;
    const sym = state.settings.currency_symbol || "₱";
    const btn = $("btn-cashier-shift");
    const lbl = $("btn-cashier-shift-label");
    const open = Boolean(sh && sh.status === "OPEN");
    const labelText = open
      ? `Shift: ${sh.cashier_username} (${formatMoney(sh.expected_cash_cents, sym)})`
      : "Shift: Closed";
    if (lbl) lbl.textContent = labelText;
    else btn.textContent = labelText;
    btn.classList.toggle("tb-shift-open", open);
    btn.classList.toggle("tb-shift-closed", !open);
    btn.title = open ? "Cashier Shift Open — Click to manage drawer or close shift (F8)" : "Shift Closed — Click to open shift (F8)";
  }

  if ($("btn-admin-auth")) {
    const adminBtn = $("btn-admin-auth");
    const adminLbl = $("btn-admin-auth-label");
    let labelText = "Admin";
    if (state.admin.authenticated) {
      const roleTag = state.admin.role ? ` (${state.admin.role})` : "";
      labelText = `Admin: ${state.admin.username}`;
      adminBtn.title = `Admin active — signed in as ${state.admin.username}${roleTag}`;
    } else {
      adminBtn.title = "Admin Sign-In";
    }
    if (adminLbl) adminLbl.textContent = labelText;
    else adminBtn.textContent = labelText;
    adminBtn.classList.toggle("tb-admin-on", state.admin.authenticated);
    adminBtn.classList.toggle("tb-admin-off", !state.admin.authenticated);
  }

  if (state.health && state.health.lan_pin_required) {
    $("btn-lan-pin").classList.remove("hidden");
    $("btn-lan-pin").textContent = getStoredPin() ? "PIN ✓" : "Set PIN";
  } else {
    $("btn-lan-pin").classList.add("hidden");
  }

  applyShiftLockUI();
}

function isShiftOpen() {
  return Boolean(state.currentShift && state.currentShift.status === "OPEN");
}

function requireOpenShift(actionLabel = "process transactions") {
  if (isShiftOpen()) return true;
  toast(`Shift is closed — open a cashier shift to ${actionLabel}.`, true);
  openCashierShiftModal();
  return false;
}

function applyShiftLockUI() {
  const locked = !isShiftOpen();
  for (const id of ["pos", "preorders", "packing", "window"]) {
    const section = $(`view-${id}`);
    if (section) section.classList.toggle("shift-closed-lock", locked);
  }
  const banner = $("shift-closed-banner");
  if (banner) {
    const onTransactionView = state.view !== "catalog";
    banner.classList.toggle("hidden", !locked || !onTransactionView);
  }
  const clearBtn = $("btn-clear-ticket");
  if (clearBtn) clearBtn.disabled = locked;
}

const VIEW_LABELS = {
  pos: "Order",
  preorders: "Preorders",
  packing: "Packing",
  window: "Pickup",
  catalog: "Catalog & Settings",
};

function switchView(view) {
  state.view = view;
  if ($("titlebar-context")) {
    $("titlebar-context").textContent = VIEW_LABELS[view] || "Order";
  }
  for (const btn of document.querySelectorAll(".nav-tab")) {
    btn.classList.toggle("active", btn.dataset.view === view);
  }
  for (const id of ["pos", "preorders", "packing", "window", "catalog"]) {
    $(`view-${id}`).classList.toggle("hidden", id !== view);
  }
  applyShiftLockUI();
  renderCurrentView();
  if (view === "catalog") {
    loadDailyReport();
  }
}

function renderCurrentView() {
  if (state.view === "pos") {
    renderCategories();
    renderProductGrid();
    renderLaneStrip();
    renderTicket();
  } else if (state.view === "preorders") {
    renderPreordersView();
  } else if (state.view === "packing") {
    renderPackingBoard();
  } else if (state.view === "window") {
    renderPickupWindow();
  } else if (state.view === "catalog") {
    renderCatalogTable();
    renderSettingsForm();
  }
}

function renderPreordersView() {
  const sym = state.settings.currency_symbol;
  const preorderURL = (state.health && state.health.preorder_url) || `${window.location.origin}/preorder`;
  $("preorder-url-text").textContent = preorderURL;
  $("preorder-qr-img").src = `/api/v1/interop/preorder-qr.svg?url=${encodeURIComponent(preorderURL)}`;

  const badge = $("preorder-mode-badge");
  if (state.settings.preorders_enabled) {
    badge.className = "badge badge-paid";
    badge.textContent = "Open";
  } else {
    badge.className = "badge badge-void";
    badge.textContent = "Paused";
  }

  const hint = $("preorder-lan-hint");
  if (state.health && !state.health.lan_exposed) {
    hint.textContent = "Start with launch-agry-lan.bat to accept orders from phones on booth Wi-Fi.";
  } else if (state.health && state.health.lan_ips && state.health.lan_ips.length > 1) {
    hint.textContent = `Hub IPs: ${state.health.lan_ips.join(", ")}`;
  } else {
    hint.textContent = "LAN active — phones on booth Wi-Fi can scan this QR directly.";
  }

  const grid = $("preorder-grid");
  const pending = state.pendingPreorders || [];
  if (!pending.length) {
    grid.replaceChildren(
      el("div", { class: "card", text: "No pending preorders." })
    );
    return;
  }

  grid.replaceChildren(
    ...pending.map((ord) =>
      el("article", { class: "order-card", "data-preorder-id": ord.id }, [
        el("div", { class: "order-card-head" }, [
          el("div", {}, [
            el("div", { class: "queue-code num", text: `${ord.claim_code || ord.queue_number} • ${ord.queue_number}` }),
            el("div", { class: "pill-row", style: "margin-top: 4px;" }, [
              el("span", { class: "badge badge-preorder", text: (ord.notes || "").includes("[Online 4G Preorder]") ? "ONLINE 4G ORDER" : "ANDROID PREORDER" }),
              el("span", { class: "badge badge-lane", text: `Pickup: ${ord.pickup_slot || "ASAP"}` }),
              ord.payment_status === "PAID"
                ? el("span", { class: "badge badge-paid", text: `PAID (${ord.payment_method || "GCASH"}${ord.payment_ref ? " • " + ord.payment_ref : ""})` })
                : el("span", { class: "badge badge-unpaid", text: `Pay at Window (${ord.payment_method || "CASH"})` }),
            ]),
          ]),
          el("div", { class: "money", style: "font-size: 1.2rem; font-weight: 800;", text: formatMoney(ord.total_cents, sym) }),
        ]),
        el("div", {
          class: "order-vehicle",
          text: [ord.customer_name, ord.customer_phone, ord.vehicle_tag].filter(Boolean).join(" • "),
        }),
        ord.notes ? el("div", { class: "order-note", text: `Note: ${ord.notes}` }) : null,
        el(
          "ul",
          { class: "order-item-list" },
          (ord.items || []).map((it) =>
            el("li", {}, [
              el("span", { text: `${formatMilli(it.qty_milli)} ${it.unit} ${it.product_name}` }),
              el("span", { class: "money", text: formatMoney(it.line_total_cents, sym) }),
            ])
          )
        ),
        el("div", { class: "order-card-actions" }, [
          el("button", {
            class: "btn btn-primary",
            type: "button",
            text: "Accept to Packing",
            onClick: () => transitionOrder(ord, "QUEUED"),
          }),
          el("button", {
            class: "btn btn-sm btn-danger",
            type: "button",
            text: "Decline",
            onClick: () => openReasonModal(ord, "cancel"),
          }),
        ]),
      ])
    )
  );
}

// ==========================================================================
// Station 1: Order Window POS
// ==========================================================================
function renderCategories() {
  const cats = ["All", ...new Set(state.products.map((p) => p.category))];
  const container = $("pos-categories");
  container.replaceChildren(
    ...cats.map((cat) =>
      el("button", {
        type: "button",
        class: `cat-pill ${state.selectedCategory === cat ? "active" : ""}`,
        text: cat,
        onClick: () => {
          state.selectedCategory = cat;
          renderCategories();
          renderProductGrid();
        },
      })
    )
  );
}

function renderProductGrid() {
  const grid = $("pos-product-grid");
  const q = state.searchQuery.trim().toLowerCase();
  const sym = state.settings.currency_symbol;
  const shiftOpen = isShiftOpen();

  const filtered = state.products.filter((p) => {
    if (state.selectedCategory !== "All" && p.category !== state.selectedCategory) return false;
    if (!q) return true;
    return p.name.toLowerCase().includes(q) || p.sku.toLowerCase().includes(q) || p.category.toLowerCase().includes(q);
  });

  if (!filtered.length) {
    grid.replaceChildren(el("div", { class: "empty-ticket", text: "No agricultural products match your filter." }));
    return;
  }

  grid.replaceChildren(
    ...filtered.map((p) => {
      const holdMilli = Number(p.hold_milli || 0);
      const availMilli = holdMilli > 0 ? Math.max(0, p.stock_milli - holdMilli) : p.stock_milli;
      const stockClass = availMilli <= 0 ? "out" : availMilli <= p.low_stock_milli ? "low" : "";
      const heldOut = holdMilli > 0 && availMilli <= 0;
      const rowDisabled = !shiftOpen || heldOut;

      const qtyInput = el("input", {
        class: "row-qty-input num",
        type: "number",
        min: p.weighted ? "0.05" : "1",
        step: p.weighted ? "0.05" : "1",
        placeholder: "Qty",
        disabled: rowDisabled,
        "aria-label": `Enter ${p.unit} amount for ${p.name}`,
      });

      const addCustomQty = () => {
        if (!requireOpenShift("add items")) return;
        const milli = parseDecimalToMilli(qtyInput.value);
        if (milli <= 0) {
          toast(`Enter a valid ${p.unit} amount > 0`, true);
          qtyInput.focus();
          return;
        }
        if (addToCart(p, milli)) {
          qtyInput.value = "";
          toast(`Added ${formatMilli(milli)} ${p.unit} ${p.name}`);
        }
      };

      qtyInput.addEventListener("keydown", (e) => {
        if (e.key === "Enter") {
          e.preventDefault();
          addCustomQty();
        }
      });

      const actions = [
        el("button", {
          class: "btn btn-sm btn-primary",
          type: "button",
          text: "+1",
          disabled: rowDisabled,
          title: !shiftOpen ? "Open a shift to add items" : heldOut ? "All stock is currently on hold" : `Add 1 ${p.unit}`,
          onClick: () => addToCart(p, 1000),
        }),
        qtyInput,
        el("button", {
          class: "btn btn-sm btn-info",
          type: "button",
          text: "Add",
          disabled: rowDisabled,
          title: !shiftOpen ? "Open a shift to add items" : heldOut ? "All stock is currently on hold" : `Add typed ${p.unit} amount`,
          onClick: addCustomQty,
        }),
      ];

      return el("div", { class: "product-row", "data-sku": p.sku }, [
        el("span", { class: "sku-tag", text: p.sku }),
        el("div", { class: "product-title-cell" }, [
          el("span", { class: "product-name", text: p.name, title: p.name }),
          el("span", { class: "product-cat-sub", text: p.category }),
        ]),
        el("div", { class: "product-stock-cell", style: "display: flex; flex-direction: column; align-items: flex-start; gap: 2px;" }, [
          el("span", {
            class: `stock-pill num ${stockClass}`,
            text: `${formatMilli(availMilli)} ${p.unit}`,
            title: holdMilli > 0 ? `System: ${formatMilli(p.stock_milli)} ${p.unit} | On Hold: ${formatMilli(holdMilli)} ${p.unit}` : "",
          }),
          holdMilli > 0
            ? el("span", { class: "stock-hold-pill num", text: `Hold ${formatMilli(holdMilli)}` })
            : null,
        ]),
        el("div", { class: "product-price money" }, [
          formatMoney(p.price_cents, sym),
          el("span", { text: `/${p.unit}` }),
        ]),
        el("div", { class: "product-actions" }, actions),
      ]);
    })
  );
}

// Keyboard-wedge barcode/scale input: supports "VEG-TOM" or "VEG-TOM*2.5"
function handleScanEnter(rawInput) {
  if (!requireOpenShift("scan items")) return;
  const raw = rawInput.trim();
  if (!raw) return;
  const parts = raw.split("*");
  const sku = parts[0].trim().toUpperCase();
  const qtyMilli = parts.length > 1 ? parseDecimalToMilli(parts[1]) : 1000;
  if (qtyMilli <= 0) {
    toast("Invalid scanned weight/quantity", true);
    return;
  }
  const prod = state.products.find((p) => p.sku.toUpperCase() === sku);
  if (!prod) {
    toast(`SKU "${sku}" not found in active catalog`, true);
    return;
  }
  if (addToCart(prod, qtyMilli)) {
    $("pos-search").value = "";
    state.searchQuery = "";
    renderProductGrid();
    toast(`Added ${formatMilli(qtyMilli)} ${prod.unit} ${prod.name}`);
  }
}

function addToCart(product, qtyMilli) {
  if (!requireOpenShift("add items")) return false;
  const holdMilli = Number(product.hold_milli || 0);
  const existing = state.draft.items.find((it) => it.product_id === product.id);
  const nextQty = (existing ? existing.qty_milli : 0) + qtyMilli;
  if (holdMilli > 0) {
    const avail = Math.max(0, product.stock_milli - holdMilli);
    if (nextQty > avail) {
      toast(`${product.name}: only ${formatMilli(avail)} ${product.unit} sellable (${formatMilli(holdMilli)} ${product.unit} on hold)`, true);
      return false;
    }
  }
  if (existing) {
    existing.qty_milli = nextQty;
  } else {
    state.draft.items.push({
      product_id: product.id,
      sku: product.sku,
      name: product.name,
      unit: product.unit,
      weighted: product.weighted,
      price_cents: product.price_cents,
      qty_milli: qtyMilli,
      notes: "",
    });
  }
  renderTicket();
  return true;
}

function renderLaneStrip() {
  const strip = $("pos-lane-strip");
  const lanes = state.settings.lanes || ["Lane 1", "Lane 2", "Walk-up"];
  strip.replaceChildren(
    ...lanes.map((lane) =>
      el("button", {
        type: "button",
        class: `lane-btn ${state.draft.lane === lane ? "active" : ""}`,
        text: lane,
        onClick: () => {
          state.draft.lane = lane;
          saveDraftToStorage();
          renderLaneStrip();
        },
      })
    )
  );
}

function renderTicket() {
  const list = $("ticket-items");
  const sym = state.settings.currency_symbol;
  if ($("ticket-item-count")) {
    const n = state.draft.items.length;
    $("ticket-item-count").textContent = `${n} item${n === 1 ? "" : "s"}`;
  }

  if (!state.draft.items.length) {
    list.replaceChildren(
      el("div", { class: "empty-ticket", text: "Add produce rows or scan SKU*QTY (F2) to start a drive-thru ticket." })
    );
  } else {
    list.replaceChildren(
      ...state.draft.items.map((it, idx) => {
        const lineTotal = computeLineTotalCents(it.price_cents, it.qty_milli);
        const step = it.weighted ? 250 : 1000;
        const qtyInput = el("input", {
          class: "qty-input num",
          type: "number",
          step: it.weighted ? "0.05" : "1",
          min: it.weighted ? "0.05" : "1",
          value: formatMilli(it.qty_milli),
          "aria-label": `Quantity for ${it.name}`,
          onChange: (e) => {
            const parsed = parseDecimalToMilli(e.target.value);
            if (parsed > 0) {
              it.qty_milli = parsed;
              renderTicket();
            }
          },
        });

        return el("div", { class: "cart-row" }, [
          el("div", { class: "cart-item-info" }, [
            el("div", { class: "cart-item-title", text: it.name, title: it.name }),
            el("div", { class: "cart-item-sub money", text: `${formatMoney(it.price_cents, sym)}/${it.unit}` }),
          ]),
          el("div", { class: "qty-stepper" }, [
            el("button", {
              class: "btn btn-sm qty-step-btn",
              type: "button",
              text: "−",
              onClick: () => {
                it.qty_milli -= step;
                if (it.qty_milli <= 0) state.draft.items.splice(idx, 1);
                renderTicket();
              },
            }),
            qtyInput,
            el("button", {
              class: "btn btn-sm qty-step-btn",
              type: "button",
              text: "+",
              onClick: () => {
                it.qty_milli += step;
                renderTicket();
              },
            }),
          ]),
          el("div", { class: "cart-line-total money", text: formatMoney(lineTotal, sym) }),
          el("button", {
            class: "btn btn-sm btn-ghost cart-remove-btn",
            type: "button",
            title: `Remove ${it.name}`,
            "aria-label": `Remove ${it.name}`,
            text: "×",
            onClick: () => {
              state.draft.items.splice(idx, 1);
              renderTicket();
            },
          }),
        ]);
      })
    );
  }

  const totals = computeTicketTotals(
    state.draft.items,
    state.draft.discountType,
    state.draft.discountValue,
    state.settings.tax_rate_bps
  );
  $("sum-subtotal").textContent = formatMoney(totals.subtotal, sym);
  $("sum-discount").textContent = `-${formatMoney(totals.discount, sym)}`;
  $("sum-tax").textContent = formatMoney(totals.tax, sym);
  $("sum-total").textContent = formatMoney(totals.total, sym);

  const disabled = !isShiftOpen() || state.draft.items.length === 0 || state.submitting;
  $("btn-send-packing").disabled = disabled;
  $("btn-pay-send").disabled = disabled;
  saveDraftToStorage();
}

function resetDraft() {
  state.draft.requestKey = makeIdempotencyKey();
  state.draft.vehicleTag = "";
  state.draft.notes = "";
  state.draft.discountType = "NONE";
  state.draft.discountValue = 0;
  state.draft.items = [];
  $("ticket-vehicle").value = "";
  $("ticket-notes").value = "";
  $("ticket-discount-type").value = "NONE";
  $("ticket-discount-value").value = "";
  $("ticket-discount-value").disabled = true;
  try { localStorage.removeItem(DRAFT_STORAGE_KEY); } catch (_) {}
  renderTicket();
}

async function submitDraftOrder(paymentOptions = null) {
  if (!requireOpenShift("submit orders")) return;
  if (!requireClosedCashRegister("submit orders")) return;
  if (!state.draft.items.length || state.submitting) return;
  state.submitting = true;
  renderTicket();

  const payload = {
    client_request_id: state.draft.requestKey,
    lane: state.draft.lane,
    vehicle_tag: state.draft.vehicleTag.trim(),
    notes: state.draft.notes.trim(),
    discount_type: state.draft.discountType,
    discount_value: state.draft.discountValue,
    actor: "order-window",
    items: state.draft.items.map((it) => ({
      product_id: it.product_id,
      qty_milli: it.qty_milli,
      notes: it.notes || "",
    })),
  };
  if (paymentOptions) {
    payload.pay_now = true;
    payload.payment_method = paymentOptions.method;
    payload.payment_ref = paymentOptions.ref;
    payload.amount_tendered_cents = paymentOptions.tenderedCents;
    payload.complete_immediately = paymentOptions.completeImmediately;
  }

  try {
    const created = await api.createOrder(payload);
    closeModal();
    resetDraft();
    toast(`Order ${created.queue_number} sent (${created.status} • ${created.payment_status})`);
    await syncAll();
    if (paymentOptions && paymentOptions.method === "CASH") {
      await openCashRegisterAfterCashPayment(created);
    } else if (paymentOptions && paymentOptions.showReceipt) {
      openReceiptModal(created.id);
    }
  } catch (err) {
    const isNetworkErr = navigator.onLine === false || (err && typeof err.status !== "number");
    if (isNetworkErr) {
      const count = enqueueOfflineOrder(payload);
      closeModal();
      resetDraft();
      toast(`Offline: Order queued locally (${count} pending) — auto-syncs when online`);
    } else {
      toast(err.message, true);
    }
  } finally {
    state.submitting = false;
    renderTicket();
  }
}

function openCustomWeightModal(product) {
  const input = el("input", {
    id: "modal-weight-input",
    class: "input num",
    type: "number",
    step: "0.05",
    min: "0.05",
    value: "1.00",
    style: "font-size: 1.25rem; font-weight: 700;",
  });
  const presets = [0.25, 0.5, 0.75, 1, 1.5, 2, 3, 5];
  const chips = el(
    "div",
    { class: "quick-chips" },
    presets.map((val) =>
      el("button", {
        class: "btn btn-sm",
        type: "button",
        text: `${val} ${product.unit}`,
        onClick: () => { input.value = String(val); },
      })
    )
  );

  openModal(
    `Weigh ${product.name}`,
    [
      el("div", {}, [
        el("label", { class: "label", text: `Weight / Quantity (${product.unit})` }),
        input,
      ]),
      chips,
    ],
    [
      el("button", { class: "btn", type: "button", text: "Cancel", onClick: closeModal }),
      el("button", {
        class: "btn btn-primary",
        type: "button",
        text: "Add to Ticket",
        onClick: () => {
          const milli = parseDecimalToMilli(input.value);
          if (milli <= 0) {
            toast("Enter a weight greater than 0", true);
            return;
          }
          addToCart(product, milli);
          closeModal();
        },
      }),
    ]
  );
  input.focus();
  input.select();
}

// ==========================================================================
// Station 2: Packing & Weighing Bay Queue (KDS) — Lane-Filtered & Assigned
// ==========================================================================
function matchesOrderQuery(ord, q) {
  if (!q) return true;
  const needle = q.trim().toLowerCase();
  if (!needle) return true;
  return (
    String(ord.queue_number || "").toLowerCase().includes(needle) ||
    String(ord.vehicle_tag || "").toLowerCase().includes(needle) ||
    String(ord.claim_code || "").toLowerCase().includes(needle) ||
    String(ord.customer_name || "").toLowerCase().includes(needle) ||
    String(ord.assigned_packer || "").toLowerCase().includes(needle) ||
    String(ord.lane || "").toLowerCase().includes(needle)
  );
}

function renderLaneFilterStrip(container, activeLane, orders, onSelect) {
  if (!container) return;
  const configured = state.settings.lanes || ["Lane 1", "Lane 2", "Walk-up"];
  const allLanes = [...new Set([...configured, ...orders.map((o) => o.lane).filter(Boolean)])];
  const counts = new Map();
  for (const o of orders) {
    counts.set(o.lane, (counts.get(o.lane) || 0) + 1);
  }
  const pills = [
    el("button", {
      type: "button",
      class: `lane-btn ${activeLane === "All" ? "active" : ""}`,
      text: `All Lanes (${orders.length})`,
      onClick: () => onSelect("All"),
    }),
    ...allLanes.map((lane) =>
      el("button", {
        type: "button",
        class: `lane-btn ${activeLane === lane ? "active" : ""}`,
        text: `${lane} (${counts.get(lane) || 0})`,
        onClick: () => onSelect(lane),
      })
    ),
  ];
  container.replaceChildren(...pills);
}

function renderPackingBoard() {
  renderLaneFilterStrip($("packing-lane-strip"), state.packingLane, state.activeOrders, (lane) => {
    state.packingLane = lane;
    renderPackingBoard();
  });

  const filtered = state.activeOrders.filter(
    (o) => (state.packingLane === "All" || o.lane === state.packingLane) && matchesOrderQuery(o, state.packingSearch)
  );
  const queued = filtered.filter((o) => o.status === "QUEUED");
  const packing = filtered.filter((o) => o.status === "PACKING");
  const ready = filtered.filter((o) => o.status === "READY");

  $("count-queued").textContent = String(queued.length);
  $("count-packing").textContent = String(packing.length);
  $("count-ready").textContent = String(ready.length);

  renderKDSColumn($("col-queued"), queued, "QUEUED");
  renderKDSColumn($("col-packing"), packing, "PACKING");
  renderKDSColumn($("col-ready"), ready, "READY");
}

function renderKDSColumn(container, orders, stage) {
  if (!orders.length) {
    container.replaceChildren(el("div", { class: "empty-ticket", text: `No ${stage.toLowerCase()} orders.` }));
    return;
  }
  const sym = state.settings.currency_symbol;

  container.replaceChildren(
    ...orders.map((ord) => {
      const secs = elapsedSeconds(ord.created_at);
      const timerClass = secs >= state.settings.sla_crit_sec ? "crit" : secs >= state.settings.sla_warn_sec ? "warn" : "";
      const unweighedCount = (ord.items || []).filter((it) => it.weighted && !it.weight_verified).length;

      const itemRows = (ord.items || []).map((it) => {
        const weightDiff =
          it.ordered_qty_milli && it.ordered_qty_milli !== it.qty_milli
            ? ` (ord ${formatMilli(it.ordered_qty_milli)})`
            : "";
        return el("li", {}, [
          el("span", {}, [
            el("strong", { class: "num", text: `${formatMilli(it.qty_milli)} ${it.unit} ` }),
            it.product_name,
            weightDiff ? el("span", { style: "font-size: 11px; color: var(--ui-ink-muted);", text: weightDiff }) : null,
            it.weighted
              ? el("span", {
                  class: `badge ${it.weight_verified ? "badge-paid" : "badge-unpaid"}`,
                  style: "margin-left: 6px; font-size: 10px;",
                  text: it.weight_verified ? "Weighed ✓" : "Needs Scale",
                })
              : null,
          ]),
          stage !== "READY"
            ? el("button", {
                class: `btn btn-sm ${it.weighted && !it.weight_verified ? "btn-info" : ""}`,
                type: "button",
                text: it.weight_verified ? "Re-weigh" : "Weigh",
                title: "Verify or adjust actual scale weight",
                onClick: () => openAdjustItemWeightModal(ord, it),
              })
            : el("span", { class: "money", text: formatMoney(it.line_total_cents, sym) }),
        ]);
      });

      const actionBtns = [];
      if (stage === "QUEUED") {
        actionBtns.push(
          el("button", {
            class: "btn btn-info",
            type: "button",
            text: "Start Packing",
            onClick: () => transitionOrder(ord, "PACKING"),
          }),
          el("button", {
            class: "btn btn-sm",
            type: "button",
            text: ord.assigned_packer ? "Reassign" : "Assign / Lane",
            onClick: () => openAssignOrderModal(ord),
          })
        );
      } else if (stage === "PACKING") {
        actionBtns.push(
          el("button", {
            class: "btn btn-primary",
            type: "button",
            text: unweighedCount > 0 ? `Mark Ready (${unweighedCount} unweighed)` : "Mark Ready",
            onClick: () => transitionOrder(ord, "READY"),
          }),
          el("button", {
            class: "btn btn-sm",
            type: "button",
            text: "Assign / Lane",
            onClick: () => openAssignOrderModal(ord),
          }),
          el("button", {
            class: "btn btn-sm",
            type: "button",
            text: "Recall",
            onClick: () => openRecallOrderModal(ord, "QUEUED"),
          })
        );
      } else if (stage === "READY") {
        actionBtns.push(
          el("button", {
            class: "btn btn-sm",
            type: "button",
            text: "Recall to Packing",
            onClick: () => openRecallOrderModal(ord, "PACKING"),
          }),
          el("button", {
            class: "btn btn-sm btn-primary",
            type: "button",
            text: "Open Window",
            onClick: () => switchView("window"),
          })
        );
      }
      actionBtns.push(
        el("button", {
          class: "btn btn-sm btn-ghost",
          type: "button",
          text: "Abandon",
          title: "Flag no-show, incomplete, or abandoned order",
          onClick: () => openAbandonOrderModal(ord),
        })
      );

      return el("article", { class: "order-card", "data-order-id": ord.id }, [
        el("div", { class: "order-card-head" }, [
          el("div", {}, [
            el("div", { class: "queue-code num", text: ord.queue_number }),
            el("div", { class: "pill-row", style: "margin-top: 4px;" }, [
              ord.source === "PREORDER" ? el("span", { class: "badge badge-preorder", text: `PREORDER • ${ord.claim_code || ""}` }) : null,
              el("span", { class: "badge badge-lane", text: ord.lane }),
              ord.assigned_packer
                ? el("span", { class: "badge", style: "background: var(--green-100); color: var(--green-950);", text: `Packer: ${ord.assigned_packer}` })
                : null,
              el("span", {
                class: `badge ${ord.payment_status === "PAID" ? "badge-paid" : "badge-unpaid"}`,
                text: `${ord.payment_status} • ${formatMoney(ord.total_cents, sym)}`,
              }),
            ]),
          ]),
          el("span", { class: `timer-badge timer ${timerClass}`, "data-created": ord.created_at, text: formatDuration(secs) }),
        ]),
        (ord.customer_name || ord.vehicle_tag)
          ? el("div", { class: "order-vehicle", text: [ord.customer_name, ord.vehicle_tag].filter(Boolean).join(" • ") })
          : null,
        ord.notes ? el("div", { class: "order-note", text: `Note: ${ord.notes}` }) : null,
        el("ul", { class: "order-item-list" }, itemRows),
        el("div", { class: "order-card-actions" }, actionBtns),
      ]);
    })
  );
}

async function transitionOrder(ord, status, reason = "") {
  if (!requireOpenShift("update order status")) return;
  try {
    await api.transitionOrder(ord.id, {
      status,
      expected_version: ord.version,
      actor: state.admin.authenticated ? state.admin.username : state.view === "packing" ? "packing-bay" : state.view === "preorders" ? "preorder-desk" : "pickup-window",
      reason,
    });
    toast(`${ord.queue_number} -> ${status}`);
    await syncAll();
  } catch (err) {
    toast(err.message, true);
    if (err.status === 409) await syncAll();
  }
}

function openAssignOrderModal(ord) {
  const lanes = state.settings.lanes || ["Lane 1", "Lane 2", "Walk-up"];
  const packerInput = el("input", {
    class: "input",
    type: "text",
    maxlength: "48",
    value: ord.assigned_packer || (state.admin.authenticated ? state.admin.username : ""),
    placeholder: "Packer name / username (leave blank to keep)",
  });
  const laneSelect = el(
    "select",
    { class: "select" },
    [...new Set([...lanes, ord.lane].filter(Boolean))].map((l) =>
      el("option", { value: l, text: l, ...(l === ord.lane ? { selected: "selected" } : {}) })
    )
  );
  const vehicleInput = el("input", {
    class: "input",
    type: "text",
    maxlength: "80",
    value: ord.vehicle_tag || "",
    placeholder: "Vehicle plate / color (e.g. White Pickup ABC-123)",
  });

  openModal(
    `Assign Packer / Route Lane — ${ord.queue_number}`,
    [
      el("div", {}, [el("label", { class: "label", text: "Assigned Packer" }), packerInput]),
      el("div", {}, [el("label", { class: "label", text: "Drive-Thru Lane" }), laneSelect]),
      el("div", {}, [el("label", { class: "label", text: "Vehicle Identification" }), vehicleInput]),
    ],
    [
      el("button", { class: "btn", type: "button", text: "Cancel", onClick: closeModal }),
      ord.assigned_packer
        ? el("button", {
            class: "btn btn-ghost",
            type: "button",
            text: "Unassign Packer",
            onClick: async () => {
              try {
                await api.assignOrder(ord.id, {
                  expected_version: ord.version,
                  clear_packer: true,
                  lane: laneSelect.value,
                  vehicle_tag: vehicleInput.value.trim(),
                });
                closeModal();
                toast(`${ord.queue_number} packer unassigned`);
                await syncAll();
              } catch (err) {
                toast(err.message, true);
                if (err.status === 409) await syncAll();
              }
            },
          })
        : null,
      el("button", {
        class: "btn btn-primary",
        type: "button",
        text: "Save Assignment",
        onClick: async () => {
          try {
            await api.assignOrder(ord.id, {
              expected_version: ord.version,
              assigned_packer: packerInput.value.trim(),
              lane: laneSelect.value,
              vehicle_tag: vehicleInput.value.trim(),
            });
            closeModal();
            toast(`${ord.queue_number} assignment updated`);
            await syncAll();
          } catch (err) {
            toast(err.message, true);
            if (err.status === 409) await syncAll();
          }
        },
      }),
    ].filter(Boolean)
  );
  packerInput.focus();
}

function openRecallOrderModal(ord, defaultTarget = "PACKING") {
  const lanes = state.settings.lanes || ["Lane 1", "Lane 2", "Walk-up"];
  const targetSelect = el("select", { class: "select" }, [
    ord.status === "READY" ? el("option", { value: "PACKING", text: "Back to Packing & Weighing", ...(defaultTarget === "PACKING" ? { selected: "selected" } : {}) }) : null,
    el("option", { value: "QUEUED", text: "Back to Queued", ...(defaultTarget === "QUEUED" || ord.status === "PACKING" ? { selected: "selected" } : {}) }),
  ].filter(Boolean));
  const laneSelect = el(
    "select",
    { class: "select" },
    [...new Set([...lanes, ord.lane].filter(Boolean))].map((l) =>
      el("option", { value: l, text: l, ...(l === ord.lane ? { selected: "selected" } : {}) })
    )
  );
  const packerInput = el("input", {
    class: "input",
    type: "text",
    maxlength: "48",
    value: ord.assigned_packer || "",
    placeholder: "Reassign packer (optional)",
  });
  const reasonInput = el("input", {
    class: "input",
    type: "text",
    maxlength: "240",
    placeholder: "Mandatory reason (e.g. re-weigh damaged tomatoes, missing egg tray)",
  });

  openModal(
    `Recall Order ${ord.queue_number}`,
    [
      el("div", {}, [el("label", { class: "label", text: "Recall Stage" }), targetSelect]),
      el("div", {}, [el("label", { class: "label", text: "Lane Routing" }), laneSelect]),
      el("div", {}, [el("label", { class: "label", text: "Assigned Packer (optional)" }), packerInput]),
      el("div", {}, [el("label", { class: "label", text: "Mandatory Recall Reason" }), reasonInput]),
    ],
    [
      el("button", { class: "btn", type: "button", text: "Cancel", onClick: closeModal }),
      el("button", {
        class: "btn btn-primary",
        type: "button",
        text: "Confirm Recall",
        onClick: async () => {
          const reason = reasonInput.value.trim();
          if (!reason) {
            toast("Recall reason is required for audit trail", true);
            reasonInput.focus();
            return;
          }
          try {
            await api.recallOrder(ord.id, {
              expected_version: ord.version,
              target_status: targetSelect.value,
              lane: laneSelect.value,
              assigned_packer: packerInput.value.trim(),
              reason,
            });
            closeModal();
            toast(`${ord.queue_number} recalled to ${targetSelect.value}`);
            await syncAll();
          } catch (err) {
            toast(err.message, true);
            if (err.status === 409) await syncAll();
          }
        },
      }),
    ]
  );
  reasonInput.focus();
}

function openVerifyPickupModal(ord) {
  const defaultMethod = ord.claim_code ? "CLAIM_CODE" : ord.vehicle_tag ? "VEHICLE_TAG" : "ORDER_NO";
  const methodSelect = el("select", { class: "select" }, [
    el("option", { value: "CLAIM_CODE", text: `Preorder Claim Code${ord.claim_code ? ` (${ord.claim_code})` : ""}`, ...(defaultMethod === "CLAIM_CODE" ? { selected: "selected" } : {}) }),
    el("option", { value: "VEHICLE_TAG", text: `Vehicle Tag / Plate${ord.vehicle_tag ? ` (${ord.vehicle_tag})` : ""}`, ...(defaultMethod === "VEHICLE_TAG" ? { selected: "selected" } : {}) }),
    el("option", { value: "ORDER_NO", text: `Queue Number (${ord.queue_number})`, ...(defaultMethod === "ORDER_NO" ? { selected: "selected" } : {}) }),
  ]);
  const codeInput = el("input", {
    class: "input",
    type: "text",
    value: defaultMethod === "ORDER_NO" ? ord.queue_number : defaultMethod === "VEHICLE_TAG" ? (ord.vehicle_tag || "") : "",
    placeholder: defaultMethod === "CLAIM_CODE" ? "Enter customer claim code (e.g. AG-XXXX)" : "Enter plate or queue #",
  });
  const completeCheck = el("input", {
    type: "checkbox",
    ...(ord.payment_status === "PAID" && (ord.status === "READY" || ord.status === "QUEUED") ? { checked: "checked" } : { disabled: "disabled" }),
  });

  openModal(
    `Verify Customer Pickup — ${ord.queue_number}`,
    [
      el("div", { style: "font-size: 13px; color: var(--ui-ink-secondary);", text: `Lane: ${ord.lane} • Payment: ${ord.payment_status} • Status: ${ord.status}` }),
      el("div", {}, [el("label", { class: "label", text: "Verification Method" }), methodSelect]),
      el("div", {}, [el("label", { class: "label", text: "Customer Confirmation Value" }), codeInput]),
      el("label", { style: "display: flex; align-items: center; gap: 8px; font-size: 13px; font-weight: 600;" }, [
        completeCheck,
        ord.payment_status === "PAID" ? "Complete Handoff Immediately" : "Order must be PAID before completing handoff",
      ]),
    ],
    [
      el("button", { class: "btn", type: "button", text: "Cancel", onClick: closeModal }),
      el("button", {
        class: "btn btn-primary",
        type: "button",
        text: "Confirm Pickup",
        onClick: async () => {
          try {
            const updated = await api.verifyPickup(ord.id, {
              expected_version: ord.version,
              method: methodSelect.value,
              code: codeInput.value.trim(),
              complete_order: completeCheck.checked && !completeCheck.disabled,
            });
            closeModal();
            toast(`${updated.queue_number} pickup verified (${updated.status})`);
            await syncAll();
          } catch (err) {
            toast(err.message, true);
            if (err.status === 409) await syncAll();
          }
        },
      }),
    ]
  );
  codeInput.focus();
}

function openAbandonOrderModal(ord) {
  const typeSelect = el("select", { class: "select" }, [
    el("option", { value: "ABANDONED", text: "Abandoned in Drive-Thru" }),
    el("option", { value: "NO_SHOW", text: "Customer No-Show (Preorder / Pickup)" }),
    el("option", { value: "INCOMPLETE", text: "Incomplete / Unfulfilled Exception" }),
  ]);
  const reasonInput = el("input", {
    class: "input",
    type: "text",
    maxlength: "240",
    placeholder: "Mandatory reason (e.g. car drove off before window, no-show > 30 mins)",
  });
  const restoreCheck = el("input", { type: "checkbox", checked: "checked" });

  openModal(
    `Flag Order Exception — ${ord.queue_number}`,
    [
      el("div", { style: "font-size: 13px; color: var(--ui-ink-secondary);", text: `Current stage: ${ord.status} • Lane: ${ord.lane} • Payment: ${ord.payment_status}` }),
      el("div", {}, [el("label", { class: "label", text: "Exception Type" }), typeSelect]),
      el("div", {}, [el("label", { class: "label", text: "Mandatory Audit Reason" }), reasonInput]),
      el("label", { style: "display: flex; align-items: center; gap: 8px; font-size: 13px; font-weight: 600;" }, [
        restoreCheck,
        "Restore intact stock to inventory (uncheck for spoiled / unrecoverable perishables)",
      ]),
    ],
    [
      el("button", { class: "btn", type: "button", text: "Cancel", onClick: closeModal }),
      el("button", {
        class: "btn btn-danger",
        type: "button",
        text: "Mark Abandoned",
        onClick: async () => {
          const reason = reasonInput.value.trim();
          if (!reason) {
            toast("Reason is required", true);
            reasonInput.focus();
            return;
          }
          try {
            await api.abandonOrder(ord.id, {
              expected_version: ord.version,
              exception_type: typeSelect.value,
              reason,
              restore_stock: restoreCheck.checked,
            });
            closeModal();
            toast(`${ord.queue_number} marked ${typeSelect.value}`);
            await syncAll();
          } catch (err) {
            toast(err.message, true);
            if (err.status === 409) await syncAll();
          }
        },
      }),
    ]
  );
  reasonInput.focus();
}

function openAdjustItemWeightModal(ord, item) {
  const input = el("input", {
    class: "input num",
    type: "number",
    step: "0.01",
    min: "0.01",
    value: formatMilli(item.qty_milli),
    style: "font-size: 1.25rem; font-weight: 700;",
  });
  const scaleBanner = el("div", {
    style: "font-size: 12px; color: var(--ui-ink-muted); min-height: 18px;",
    text: "Enter actual scale weight or click Read Live Scale (requires stable + fresh reading).",
  });

  const handleReadScale = async () => {
    scaleBanner.style.color = "var(--ui-ink-muted)";
    scaleBanner.textContent = "Reading connected scale...";
    try {
      const reading = await api.readScale();
      if (!reading.stable) {
        scaleBanner.style.color = "var(--ui-danger)";
        scaleBanner.textContent = `UNSTABLE reading (${formatMilli(reading.weight_milli)} ${reading.unit}, frame "${reading.raw_frame}") — wait for scale to settle and re-read.`;
        toast("Scale reading unstable — rejected by safety check", true);
        return;
      }
      if (!reading.fresh) {
        scaleBanner.style.color = "var(--ui-danger)";
        scaleBanner.textContent = reading.stale_warning || `STALE reading (${reading.age_ms}ms > ${reading.max_age_ms}ms watchdog) — re-weigh before accepting.`;
        toast("Scale reading stale — rejected by freshness watchdog", true);
        return;
      }
      input.value = formatMilli(reading.weight_milli);
      scaleBanner.style.color = "var(--ui-accent-primary)";
      scaleBanner.textContent = `Live scale captured: ${formatMilli(reading.weight_milli)} ${reading.unit} (STABLE, ${reading.age_ms}ms old via ${reading.source})`;
      toast(`Scale read: ${formatMilli(reading.weight_milli)} ${reading.unit}`);
    } catch (err) {
      scaleBanner.style.color = "var(--ui-danger)";
      scaleBanner.textContent = `Scale unavailable: ${err.message}`;
      toast(err.message, true);
    }
  };

  openModal(
    `Actual Scale Weight — ${ord.queue_number}`,
    [
      el("div", { text: `${item.product_name} (${formatMoney(item.unit_price_cents, state.settings.currency_symbol)} / ${item.unit})` }),
      el("div", { style: "font-size: 12px; color: var(--ui-ink-muted);", text: `Original ordered: ${formatMilli(item.ordered_qty_milli || item.qty_milli)} ${item.unit} • Status: ${item.weight_verified ? "Verified" : "Pending Scale"}` }),
      el("div", {}, [
        el("label", { class: "label", text: `Weighed quantity (${item.unit})` }),
        el("div", { style: "display: flex; gap: 8px; align-items: center;" }, [
          input,
          el("button", { class: "btn btn-info", type: "button", text: "Read Live Scale", onClick: handleReadScale }),
        ]),
      ]),
      scaleBanner,
    ],
    [
      el("button", { class: "btn", type: "button", text: "Cancel", onClick: closeModal }),
      el("button", {
        class: "btn btn-primary",
        type: "button",
        text: "Save Weight & Verify",
        onClick: async () => {
          const milli = parseDecimalToMilli(input.value);
          if (milli <= 0) {
            toast("Enter a valid weight > 0", true);
            return;
          }
          try {
            const updated = await api.updateWeight(ord.id, item.id, {
              qty_milli: milli,
              expected_version: ord.version,
              actor: state.admin.authenticated ? state.admin.username : "packing-bay",
            });
            closeModal();
            toast(`${ord.queue_number} verified at ${formatMilli(milli)} ${item.unit} (${formatMoney(updated.total_cents, state.settings.currency_symbol)})`);
            await syncAll();
          } catch (err) {
            toast(err.message, true);
            if (err.status === 409) await syncAll();
          }
        },
      }),
    ]
  );
  input.focus();
  input.select();
}

// ==========================================================================
// Station 3: Pickup & Cashier Window — Lane-Filtered & Verified Handoff
// ==========================================================================
function renderPickupWindow() {
  renderLaneFilterStrip($("window-lane-strip"), state.windowLane, state.activeOrders, (lane) => {
    state.windowLane = lane;
    renderPickupWindow();
  });

  const readyGrid = $("window-ready-grid");
  const sym = state.settings.currency_symbol;
  const filtered = state.activeOrders.filter(
    (o) => (state.windowLane === "All" || o.lane === state.windowLane) && matchesOrderQuery(o, state.windowSearch)
  );
  const sorted = [...filtered].sort((a, b) => {
    const rank = { READY: 0, PACKING: 1, QUEUED: 2 };
    return (rank[a.status] ?? 9) - (rank[b.status] ?? 9) || a.id - b.id;
  });

  if (!sorted.length) {
    readyGrid.replaceChildren(el("div", { class: "card", text: "No active drive-thru orders matching current lane/filter." }));
  } else {
    readyGrid.replaceChildren(
      ...sorted.map((ord) => {
        const actions = [];
        if (ord.payment_status !== "PAID") {
          actions.push(
            el("button", {
              class: "btn btn-primary",
              type: "button",
              text: ord.status === "READY" ? "Collect & Complete" : "Collect Payment",
              onClick: () => openPaymentModal({ mode: "existing", order: ord }),
            })
          );
        } else if (ord.status === "READY") {
          actions.push(
            el("button", {
              class: "btn btn-primary",
              type: "button",
              text: "Verify & Complete",
              onClick: () => openVerifyPickupModal(ord),
            })
          );
        }
        if (ord.status === "READY" || ord.status === "PACKING") {
          actions.push(
            el("button", {
              class: "btn btn-sm",
              type: "button",
              text: "Recall",
              onClick: () => openRecallOrderModal(ord, "PACKING"),
            })
          );
        }
        actions.push(
          el("button", { class: "btn btn-sm", type: "button", text: "Receipt", onClick: () => openReceiptModal(ord.id) }),
          el("button", { class: "btn btn-sm btn-ghost", type: "button", text: "Abandon", onClick: () => openAbandonOrderModal(ord) }),
          el("button", { class: "btn btn-sm btn-ghost", type: "button", text: "Cancel", onClick: () => openReasonModal(ord, "cancel") })
        );

        return el("article", { class: "order-card" }, [
          el("div", { class: "order-card-head" }, [
            el("div", {}, [
              el("div", { class: "queue-code num", text: `${ord.queue_number} — ${ord.status}` }),
              el("div", { class: "pill-row", style: "margin-top: 4px;" }, [
                ord.source === "PREORDER" ? el("span", { class: "badge badge-preorder", text: `CLAIM ${ord.claim_code || ""}` }) : null,
                el("span", { class: "badge badge-lane", text: ord.lane }),
                ord.assigned_packer
                  ? el("span", { class: "badge", style: "background: var(--green-100); color: var(--green-950);", text: `Packer: ${ord.assigned_packer}` })
                  : null,
                ord.pickup_verified_at
                  ? el("span", { class: "badge badge-paid", text: `Verified (${ord.pickup_verification_method})` })
                  : null,
                el("span", {
                  class: `badge ${ord.payment_status === "PAID" ? "badge-paid" : "badge-unpaid"}`,
                  text: ord.payment_status,
                }),
              ]),
            ]),
            el("div", { class: "money", style: "font-size: 1.25rem; font-weight: 800;", text: formatMoney(ord.total_cents, sym) }),
          ]),
          (ord.customer_name || ord.vehicle_tag)
            ? el("div", { class: "order-vehicle", text: [ord.customer_name, ord.vehicle_tag].filter(Boolean).join(" • ") })
            : null,
          el(
            "ul",
            { class: "order-item-list" },
            (ord.items || []).map((it) =>
              el("li", {}, [
                el("span", { text: `${formatMilli(it.qty_milli)} ${it.unit} ${it.product_name}` }),
                el("span", { class: "money", text: formatMoney(it.line_total_cents, sym) }),
              ])
            )
          ),
          el("div", { class: "order-card-actions" }, actions),
        ]);
      })
    );
  }

  // History table (Completed / Voided / Cancelled / Abandoned today)
  const historyBody = $("window-history-body");
  const finished = state.todayOrders.filter(
    (o) => o.status === "COMPLETED" || o.status === "VOIDED" || o.status === "CANCELLED" || o.status === "ABANDONED"
  );
  $("link-export-orders-today").href = `/api/v1/interop/orders.csv?date=${todayLocalISO()}`;

  if (!finished.length) {
    historyBody.replaceChildren(
      el("tr", {}, [el("td", { colspan: "6", style: "color: var(--ui-ink-muted);", text: "No completed orders yet today." })])
    );
    return;
  }

  historyBody.replaceChildren(
    ...finished.map((ord) =>
      el("tr", {}, [
        el("td", { class: "num", style: "font-weight: 700;", text: ord.queue_number }),
        el("td", { text: ord.vehicle_tag ? `${ord.lane} • ${ord.vehicle_tag}` : ord.lane }),
        el("td", {}, [
          el("span", {
            class: `badge ${ord.status === "COMPLETED" ? "badge-paid" : "badge-void"}`,
            text: ord.exception_type ? `${ord.status} (${ord.exception_type})` : ord.status,
          }),
        ]),
        el("td", { text: ord.payment_method || ord.payment_status }),
        el("td", { class: "money", text: formatMoney(ord.total_cents, sym) }),
        el("td", {}, [
          el("div", { class: "pill-row" }, [
            el("button", { class: "btn btn-sm", type: "button", text: "Receipt", onClick: () => openReceiptModal(ord.id) }),
            el("button", { class: "btn btn-sm", type: "button", text: "Audit", onClick: () => openAuditModal(ord.id, ord.queue_number) }),
            ord.status === "COMPLETED"
              ? el("button", { class: "btn btn-sm btn-danger", type: "button", text: "Void", onClick: () => openReasonModal(ord, "void") })
              : null,
          ]),
        ]),
      ])
    )
  );
}

// ==========================================================================
// Cashier Shift Management & Cash Drawer Reconciliation Modal (Phase 3)
// ==========================================================================
async function openCashierShiftModal() {
  const sym = state.settings.currency_symbol || "₱";
  let curShift = null;
  let shifts = [];
  try {
    const [curRes, listRes] = await Promise.all([
      api.currentShift(),
      api.listShifts(todayLocalISO()).catch(() => ({ shifts: [] })),
    ]);
    curShift = curRes && curRes.shift ? curRes.shift : null;
    state.currentShift = curShift;
    shifts = (listRes && listRes.shifts) || [];
    renderHeaderAndBadges();
  } catch (err) {
    toast(err.message, true);
    return;
  }

  const body = [];

  if (!curShift) {
    const lanes = state.settings.lanes || ["Lane 1", "Lane 2", "Walk-up"];
    const defaultCashier =
      localStorage.getItem("agry_last_cashier_name") ||
      (state.admin && state.admin.authenticated && state.admin.username) ||
      "";
    const defaultBagger = localStorage.getItem("agry_last_bagger_name") || "";
    const cashierNameInput = el("input", {
      class: "input",
      type: "text",
      placeholder: "e.g. Arlene Morante (printed on receipt)",
      value: defaultCashier,
      maxlength: "64",
    });
    const baggerNameInput = el("input", {
      class: "input",
      type: "text",
      placeholder: "Optional Bagger / Checker name",
      value: defaultBagger,
      maxlength: "64",
    });
    const stationInput = el("input", { class: "input", type: "text", value: "Window 1", maxlength: "64" });
    const laneSelect = el("select", { class: "select" }, lanes.map((l) => el("option", { value: l, text: l })));
    const floatInput = el("input", { class: "input num", type: "number", step: "0.01", min: "0", value: "2000.00" });
    const notesInput = el("input", { class: "input", type: "text", placeholder: "Opening float count note (optional)", maxlength: "320" });

    body.push(
      el("div", { class: "card", style: "padding: 12px;" }, [
        el("h4", { style: "margin: 0 0 8px 0;", text: "Open Cashier Shift" }),
        el("div", { class: "form-grid" }, [
          el("div", {}, [el("label", { class: "label", text: "Cashier Name (on receipt)" }), cashierNameInput]),
          el("div", {}, [el("label", { class: "label", text: "Bagger / Checker (optional)" }), baggerNameInput]),
          el("div", {}, [el("label", { class: "label", text: "Station / Register" }), stationInput]),
          el("div", {}, [el("label", { class: "label", text: "Primary Lane" }), laneSelect]),
          el("div", {}, [el("label", { class: "label", text: `Opening Cash Float (${sym})` }), floatInput]),
          el("div", {}, [el("label", { class: "label", text: "Opening Notes" }), notesInput]),
        ]),
        el("div", { style: "margin-top: 10px; display: flex; justify-content: flex-end;" }, [
          el("button", {
            class: "btn btn-primary",
            type: "button",
            text: "Open Shift",
            onClick: async () => {
              const cashierName = cashierNameInput.value.trim();
              if (!cashierName) {
                toast("Enter Cashier Name for receipts & shift audit", true);
                cashierNameInput.focus();
                return;
              }
              const baggerName = baggerNameInput.value.trim();
              const floatCents = parseDecimalToCents(floatInput.value);
              if (floatCents < 0) {
                toast("Opening float must be >= 0", true);
                return;
              }
              const noteParts = [];
              if (baggerName) noteParts.push(`[Bagger: ${baggerName}]`);
              if (notesInput.value.trim()) noteParts.push(notesInput.value.trim());
              try {
                localStorage.setItem("agry_last_cashier_name", cashierName);
                localStorage.setItem("agry_last_bagger_name", baggerName);
                await api.openShift({
                  cashier_username: cashierName,
                  station_name: stationInput.value.trim() || "Window 1",
                  lane: laneSelect.value,
                  opening_float_cents: floatCents,
                  opening_notes: noteParts.join(" "),
                });
                toast(`Shift opened — Cashier: ${cashierName}`);
                await syncAll();
                openCashierShiftModal();
              } catch (err) {
                toast(err.message, true);
              }
            },
          }),
        ]),
      ])
    );
  } else {
    const netMov = curShift.paid_in_cents - curShift.paid_out_cents - curShift.cash_drop_cents;
    body.push(
      el("div", { class: "kpi-row" }, [
        el("div", { class: "kpi" }, [el("div", { class: "kpi-label", text: "Opening Float" }), el("div", { class: "kpi-val money", text: formatMoney(curShift.opening_float_cents, sym) })]),
        el("div", { class: "kpi" }, [el("div", { class: "kpi-label", text: "Cash Sales" }), el("div", { class: "kpi-val money", text: formatMoney(curShift.cash_sales_cents, sym) })]),
        el("div", { class: "kpi" }, [el("div", { class: "kpi-label", text: "Cash Refunds" }), el("div", { class: "kpi-val money", text: `-${formatMoney(curShift.cash_refunds_cents, sym)}` })]),
        el("div", { class: "kpi" }, [el("div", { class: "kpi-label", text: "Drawer Moves" }), el("div", { class: "kpi-val money", text: `${netMov >= 0 ? "+" : "-"}${formatMoney(Math.abs(netMov), sym)}` })]),
        el("div", { class: "kpi" }, [el("div", { class: "kpi-label", text: "Expected Cash Drawer" }), el("div", { class: "kpi-val money", style: "color: var(--green-900);", text: formatMoney(curShift.expected_cash_cents, sym) })]),
      ])
    );

    const movTypeSelect = el("select", { class: "select" }, [
      el("option", { value: "CASH_DROP", text: "Cash Drop (to Safe)" }),
      el("option", { value: "PAID_IN", text: "Paid In (Add Change Fund)" }),
      el("option", { value: "PAID_OUT", text: "Paid Out (Petty Cash Expense)" }),
    ]);
    const movAmountInput = el("input", { class: "input num", type: "number", step: "0.01", min: "0.01", placeholder: "0.00" });
    const movReasonInput = el("input", { class: "input", type: "text", maxlength: "240", placeholder: "Mandatory reason (e.g. midday safe drop)" });

    body.push(
      el("div", { class: "card", style: "padding: 12px;" }, [
        el("h4", { style: "margin: 0 0 8px 0;", text: `Drawer Movement — ${curShift.cashier_username} (${curShift.station_name} • ${curShift.lane})` }),
        el("div", { class: "form-grid" }, [
          el("div", {}, [el("label", { class: "label", text: "Type" }), movTypeSelect]),
          el("div", {}, [el("label", { class: "label", text: `Amount (${sym})` }), movAmountInput]),
          el("div", { style: "grid-column: 1 / -1;" }, [el("label", { class: "label", text: "Reason" }), movReasonInput]),
        ]),
        el("div", { style: "margin-top: 8px; display: flex; justify-content: flex-end;" }, [
          el("button", {
            class: "btn btn-sm btn-info",
            type: "button",
            text: "Record Drawer Movement",
            onClick: async () => {
              const cents = parseDecimalToCents(movAmountInput.value);
              const reason = movReasonInput.value.trim();
              if (cents <= 0 || !reason) {
                toast("Enter amount > 0 and mandatory reason", true);
                return;
              }
              try {
                await api.recordDrawerMovement(curShift.id, {
                  movement_type: movTypeSelect.value,
                  amount_cents: cents,
                  reason,
                });
                toast(`${movTypeSelect.value} recorded`);
                await syncAll();
                openCashierShiftModal();
              } catch (err) {
                toast(err.message, true);
              }
            },
          }),
        ]),
      ])
    );

    const countedInput = el("input", {
      class: "input num",
      type: "number",
      step: "0.01",
      min: "0",
      value: (curShift.expected_cash_cents / 100).toFixed(2),
    });
    const variancePreview = el("div", { style: "font-size: 13px; font-weight: 700; margin-top: 4px;", text: "Variance: ₱0.00 (Exact)" });
    const updateVar = () => {
      const counted = parseDecimalToCents(countedInput.value);
      const diff = counted - curShift.expected_cash_cents;
      const label = diff === 0 ? "Exact" : diff > 0 ? "OVER" : "SHORT";
      variancePreview.textContent = `Variance: ${diff >= 0 ? "+" : "-"}${formatMoney(Math.abs(diff), sym)} (${label})`;
      variancePreview.style.color = diff === 0 ? "var(--green-900)" : "var(--status-crit)";
    };
    countedInput.addEventListener("input", updateVar);
    const closeNotesInput = el("input", { class: "input", type: "text", maxlength: "400", placeholder: "Closing count notes / variance explanation" });

    body.push(
      el("div", { class: "card", style: "padding: 12px;" }, [
        el("h4", { style: "margin: 0 0 8px 0;", text: "Close Shift & Reconcile Cash Drawer" }),
        el("div", { class: "form-grid" }, [
          el("div", {}, [el("label", { class: "label", text: `Physical Counted Cash (${sym})` }), countedInput, variancePreview]),
          el("div", {}, [el("label", { class: "label", text: "Closing Notes" }), closeNotesInput]),
        ]),
        el("div", { style: "margin-top: 10px; display: flex; justify-content: flex-end;" }, [
          el("button", {
            class: "btn btn-danger",
            type: "button",
            text: "Close Shift & Lock Count",
            onClick: async () => {
              const counted = parseDecimalToCents(countedInput.value);
              if (counted < 0) {
                toast("Counted cash must be >= 0", true);
                return;
              }
              try {
                const closed = await api.closeShift(curShift.id, {
                  counted_cash_cents: counted,
                  closing_notes: closeNotesInput.value.trim(),
                });
                toast(`Shift #${closed.id} closed (variance ${closed.variance_cents >= 0 ? "+" : "-"}${formatMoney(Math.abs(closed.variance_cents), sym)})`);
                await syncAll();
                openCashierShiftModal();
              } catch (err) {
                toast(err.message, true);
              }
            },
          }),
        ]),
      ])
    );
  }

  if (shifts.length) {
    body.push(
      el("div", { class: "table-wrap", style: "margin-top: 8px;" }, [
        el("table", { class: "data-table" }, [
          el("thead", {}, [
            el("tr", {}, [
              el("th", { text: "Shift" }),
              el("th", { text: "Cashier / Lane" }),
              el("th", { text: "Status" }),
              el("th", { text: "Expected Cash" }),
              el("th", { text: "Counted" }),
              el("th", { text: "Variance" }),
            ]),
          ]),
          el(
            "tbody",
            {},
            shifts.map((s) =>
              el("tr", {}, [
                el("td", { class: "num", text: `#${s.id}` }),
                el("td", { text: `${s.cashier_username} • ${s.lane}` }),
                el("td", {}, [el("span", { class: `badge ${s.status === "OPEN" ? "badge-paid" : "badge-lane"}`, text: s.status })]),
                el("td", { class: "money", text: formatMoney(s.expected_cash_cents, sym) }),
                el("td", { class: "money", text: s.status === "CLOSED" ? formatMoney(s.counted_cash_cents, sym) : "—" }),
                el("td", {
                  class: "money",
                  text: s.status === "CLOSED" ? `${s.variance_cents >= 0 ? "+" : "-"}${formatMoney(Math.abs(s.variance_cents), sym)}` : "—",
                }),
              ])
            )
          ),
        ]),
      ])
    );
  }

  openModal(
    "Cashier Shift & Cash Drawer Reconciliation",
    body,
    [
      el("a", { class: "btn btn-sm", href: `/api/v1/interop/shifts.csv?date=${todayLocalISO()}`, text: "Export Shifts CSV" }),
      el("button", { class: "btn", type: "button", text: "Close", onClick: closeModal }),
    ],
    { wide: true }
  );
}

// ==========================================================================
// Payment, Dynamic QR Gateway Session, Refunds, Reconciliation & Receipt Modals
// Never trusts browser redirects or screenshots: online methods settle strictly via
// server-side Verify or cryptographically signed webhooks. Offline Cash always works.
// ==========================================================================
function isOnlinePaymentsAvailable() {
  if (navigator.onLine === false) return false;
  if (state.paymentConfig && state.paymentConfig.offline_mode) return false;
  const provs = (state.paymentConfig && state.paymentConfig.providers) || [];
  return provs.some((p) => p.online && p.available);
}

function activeOnlineProviderForMethod(method) {
  if (!isOnlinePaymentsAvailable()) return null;
  const provs = (state.paymentConfig && state.paymentConfig.providers) || [];
  return provs.find((p) => p.online && p.available && (p.supported_methods || []).includes(method)) || null;
}

function openPaymentModal({ mode, order = null }) {
  if (!requireOpenShift("process payments")) return;
  if (!requireClosedCashRegister("process payments")) return;
  const sym = state.settings.currency_symbol;
  const totalCents =
    mode !== "draft" && order
      ? order.total_cents
      : computeTicketTotals(state.draft.items, state.draft.discountType, state.draft.discountValue, state.settings.tax_rate_bps).total;

  const onlineReady = isOnlinePaymentsAvailable();
  const qrCfg = state.paymentQR || {};
  const methodOptions = [
    { value: "CASH", label: "Cash (Offline Always Available)", online: false },
    { value: "GCASH_QR", label: `${qrCfg.provider_label || "GCash / InstaPay QR Ph"} (Merchant QR)`, online: false, disabled: qrCfg.enabled === false },
    { value: "QRPH", label: "QR Ph — Dynamic Gateway QR", online: true },
    { value: "GCASH", label: "GCash (Gateway Session)", online: true },
    { value: "CARD", label: "Credit / Debit Card (Gateway)", online: true },
    { value: "EWALLET", label: "Other E-Wallet (Maya / GrabPay)", online: true },
    { value: "VOUCHER", label: "Agri Voucher / Counter Credit", online: false },
  ];

  const methodSelect = el(
    "select",
    { id: "pay-method", class: "select" },
    methodOptions.map((opt) => {
      const prov = opt.online ? activeOnlineProviderForMethod(opt.value) : null;
      const disabled = Boolean(opt.disabled) || (opt.online && !prov);
      const suffix = opt.disabled
        ? " [Disabled in QR Editor]"
        : disabled
        ? " [Unavailable Offline]"
        : prov && prov.sandbox
        ? " (Sandbox)"
        : prov
        ? ` (${prov.name})`
        : "";
      return el("option", { value: opt.value, text: opt.label + suffix, disabled });
    })
  );

  const offlineNotice = !onlineReady
    ? el("div", {
        style:
          "padding: 8px 10px; border-radius: var(--radius-sm); background: var(--ui-warn-soft); color: var(--ui-warn); font-size: 12.5px; font-weight: 600;",
        text: "Offline / Local Mode: Cash and Merchant GCash QR remain available. Automated gateway webhooks require internet.",
      })
    : null;

  const tenderedInput = el("input", {
    id: "pay-tendered",
    class: "input num",
    type: "number",
    step: "0.01",
    min: "0",
    value: (totalCents / 100).toFixed(2),
    style: "font-size: 1.25rem; font-weight: 700;",
  });
  const refInput = el("input", {
    id: "pay-ref",
    class: "input",
    type: "text",
    placeholder: "Reference # (optional for cash/voucher)",
  });
  const completeCheck = el("input", {
    id: "pay-complete-check",
    type: "checkbox",
    checked: mode === "existing" ? order.status === "READY" : false,
  });
  const changeReadout = el("div", {
    class: "money",
    style: "font-size: 1.35rem; font-weight: 800; color: var(--ui-primary);",
    text: `Change: ${formatMoney(0, sym)}`,
  });

  const cashOnlySection = el("div", { style: "display: flex; flex-direction: column; gap: 8px;" });
  const gcashQRSection = el("div", {
    class: "hidden",
    style:
      "display: flex; flex-direction: column; gap: 8px; padding: 10px 12px; border-radius: var(--radius-md); border: 1.5px solid #2563eb; background: #eff6ff;",
  });
  const gcashRefInput = el("input", {
    id: "pay-gcash-ref",
    class: "input",
    type: "text",
    maxlength: "48",
    placeholder: "Enter GCash Reference # (e.g. 1029 8841 7211)",
  });
  const gcashQRHead = el("div", { style: "display:flex; align-items:center; justify-content:space-between; gap:8px;" }, [
    el("div", {}, [
      el("div", { style: "font-size:13px; font-weight:800; color:#1d4ed8;", text: qrCfg.provider_label || "GCash / InstaPay QR Ph" }),
      el("div", {
        style: "font-size:12px; color:#1e3a8a; font-weight:600;",
        text: [qrCfg.account_name, qrCfg.mobile_mask].filter(Boolean).join(" · "),
      }),
    ]),
    el("button", {
      type: "button",
      class: "btn btn-sm",
      text: "Edit QR",
      onClick: () => openPaymentQREditorModal(() => openPaymentModal({ mode, order })),
    }),
  ]);
  const gcashQRImg = el("img", {
    src: qrCfg.image_url || "/assets/gcash-qr-default.jpg",
    alt: "Merchant GCash Payment QR",
    style: "max-width: 210px; max-height: 270px; width: 100%; height: auto; object-fit: contain; border-radius: 8px; background: #ffffff; padding: 4px; border: 1px solid #bfdbfe; margin: 0 auto; display: block;",
  });
  const gcashTestBtn = qrCfg.test_payment_enabled
    ? el("button", {
        type: "button",
        class: "btn btn-sm",
        text: "Run Test GCash Payment (Demo)",
        style: "background: #dcfce7; border-color: #86efac; color: #14532d; font-weight: 700;",
        onClick: () => {
          gcashRefInput.value = `TEST-GCASH-${Date.now().toString().slice(-6)}`;
          toast("Test GCash reference filled — confirming demo payment...");
          confirmBtn.click();
        },
      })
    : null;
  gcashQRSection.append(
    gcashQRHead,
    gcashQRImg,
    el("div", { style: "font-size:11.5px; color:#1e40af;", text: qrCfg.instructions || "Have customer scan QR and verify payment in GCash app before confirming." }),
    el("div", {}, [el("label", { class: "label", text: "GCash Reference #" }), gcashRefInput]),
    gcashTestBtn
  );

  const gatewayInfoBox = el("div", {
    class: "hidden",
    style:
      "padding: 10px 12px; border-radius: var(--radius-sm); border: 1px solid var(--ui-border); background: var(--ui-surface-subtle); font-size: 12.5px; color: var(--ui-ink-secondary);",
  });

  // Customer cash-given shortcuts: sets Amount Tendered directly to exact total or standard PH bill amounts.
  const quickBills = [
    { label: "Exact", val: totalCents },
    { label: `${sym}100`, val: 10000 },
    { label: `${sym}500`, val: 50000 },
    { label: `${sym}1000`, val: 100000 },
    { label: `${sym}2000`, val: 200000 },
    { label: `${sym}5000`, val: 500000 },
  ];
  const billRow = el(
    "div",
    { class: "quick-chips" },
    quickBills.map((b) =>
      el("button", {
        class: "btn btn-sm",
        type: "button",
        text: b.label,
        onClick: () => {
          tenderedInput.value = (b.val / 100).toFixed(2);
          updateChange();
        },
      })
    )
  );
  cashOnlySection.append(
    el("div", {}, [el("label", { class: "label", text: "Amount Tendered" }), tenderedInput]),
    billRow,
    changeReadout,
    el("div", {}, [el("label", { class: "label", text: "Payment Reference" }), refInput])
  );

  const confirmBtn = el("button", {
    id: "btn-confirm-payment",
    class: "btn btn-primary",
    type: "button",
    text: "Confirm Cash Payment",
  });

  function isGatewaySelected() {
    return ["QRPH", "GCASH", "CARD", "EWALLET"].includes(methodSelect.value);
  }

  function isMerchantGCashSelected() {
    return methodSelect.value === "GCASH_QR";
  }

  function updateChange() {
    const tendered = parseDecimalToCents(tenderedInput.value);
    const diff = tendered - totalCents;
    if (diff < 0) {
      changeReadout.style.color = "var(--ui-danger)";
      changeReadout.textContent = `Short by ${formatMoney(-diff, sym)}`;
    } else {
      changeReadout.style.color = "var(--ui-primary)";
      changeReadout.textContent = `Change: ${formatMoney(diff, sym)}`;
    }
  }

  function refreshMethodUI() {
    const gw = isGatewaySelected();
    const gcashQR = isMerchantGCashSelected();
    cashOnlySection.classList.toggle("hidden", gw || gcashQR);
    gcashQRSection.classList.toggle("hidden", !gcashQR);
    gatewayInfoBox.classList.toggle("hidden", !gw);
    if (gw) {
      const prov = activeOnlineProviderForMethod(methodSelect.value);
      gatewayInfoBox.textContent = prov
        ? `Provider: ${prov.display_name}. Agry will generate a dynamic QR code and wait for server-side verification or a signed webhook before marking the order PAID (never trusting screenshots).`
        : "No online gateway available for this method.";
      confirmBtn.textContent = "Generate Dynamic QR / Start Session";
    } else if (gcashQR) {
      confirmBtn.textContent = "Confirm GCash QR Payment";
    } else {
      confirmBtn.textContent = methodSelect.value === "CASH" ? "Confirm Cash Payment" : "Confirm Voucher Settlement";
      if (methodSelect.value !== "CASH") tenderedInput.value = (totalCents / 100).toFixed(2);
      updateChange();
    }
  }

  methodSelect.addEventListener("change", refreshMethodUI);
  tenderedInput.addEventListener("input", updateChange);

  confirmBtn.addEventListener("click", async () => {
    const selectedMethod = methodSelect.value;
    if (isGatewaySelected()) {
      try {
        let targetOrder = order;
        if (mode === "draft") {
          // Create the unpaid order first so the online payment session tracks against a real order ID.
          const created = await api.createOrder({
            client_request_id: state.draft.requestKey,
            lane: state.draft.lane,
            vehicle_tag: state.draft.vehicleTag.trim(),
            notes: state.draft.notes.trim(),
            discount_type: state.draft.discountType,
            discount_value: state.draft.discountValue,
            actor: "order-window",
            items: state.draft.items.map((it) => ({
              product_id: it.product_id,
              qty_milli: it.qty_milli,
              notes: it.notes || "",
            })),
          });
          resetDraft();
          targetOrder = created;
        }
        const prov = activeOnlineProviderForMethod(selectedMethod);
        const sess = await api.createPaymentSession(targetOrder.id, {
          client_request_id: makeIdempotencyKey(),
          expected_version: targetOrder.version,
          provider: prov ? prov.name : "",
          payment_method: selectedMethod,
          complete_after_pay: completeCheck.checked,
        });
        await syncAll();
        openOnlinePaymentSessionModal(sess.payment, sess.order, completeCheck.checked);
      } catch (err) {
        if (!handleAdminAuthError(err)) toast(err.message, true);
      }
      return;
    }

    const isMerchantGCash = selectedMethod === "GCASH_QR";
    const apiMethod = isMerchantGCash ? "GCASH" : selectedMethod;
    const payRef = isMerchantGCash ? gcashRefInput.value.trim() : refInput.value.trim();
    const tenderedCents = isMerchantGCash ? totalCents : parseDecimalToCents(tenderedInput.value);
    if (isMerchantGCash && !payRef) {
      toast("Enter the verified GCash Reference # (or click Run Test GCash Payment for demo)", true);
      gcashRefInput.focus();
      return;
    }
    if (!isMerchantGCash && tenderedCents < totalCents) {
      toast("Amount tendered is less than order total", true);
      return;
    }
    if (mode === "draft") {
      await submitDraftOrder({
        method: apiMethod,
        ref: payRef,
        tenderedCents,
        completeImmediately: completeCheck.checked,
        showReceipt: apiMethod === "CASH" || isMerchantGCash || completeCheck.checked,
      });
    } else {
      try {
        const updated = await api.payOrder(order.id, {
          expected_version: order.version,
          payment_method: apiMethod,
          payment_ref: payRef,
          amount_tendered_cents: tenderedCents,
          complete_after_pay: completeCheck.checked,
          actor: "pickup-window",
        });
        closeModal();
        toast(
          isMerchantGCash
            ? `${updated.queue_number} paid via GCash QR (${payRef})`
            : `${updated.queue_number} paid (${formatMoney(updated.change_cents, sym)} change)`
        );
        await syncAll();
        if (apiMethod === "CASH") {
          await openCashRegisterAfterCashPayment(updated);
        } else {
          openReceiptModal(updated.id, null, { copyMode: "both" });
        }
      } catch (err) {
        if (!handleAdminAuthError(err)) {
          toast(err.message, true);
          if (err.status === 409) await syncAll();
        }
      }
    }
  });

  const title = mode !== "draft" && order ? `Collect Payment — ${order.queue_number}` : "Pay & Send Drive-Thru Order";
  openModal(
    title,
    [
      offlineNotice,
      el("div", { class: "kpi-box" }, [
        el("div", { class: "kpi-label", text: "Amount Due" }),
        el("div", { class: "kpi-value money", text: formatMoney(totalCents, sym) }),
      ]),
      el("div", {}, [el("label", { class: "label", text: "Payment Method" }), methodSelect]),
      cashOnlySection,
      gcashQRSection,
      gatewayInfoBox,
      el("label", { style: "display: flex; align-items: center; gap: 8px; font-size: 14px;" }, [
        completeCheck,
        mode !== "draft" ? "Mark order COMPLETED once verified PAID" : "Grab-and-go (skip packing queue & complete once PAID)",
      ]),
    ],
    [el("button", { class: "btn", type: "button", text: "Cancel", onClick: closeModal }), confirmBtn]
  );
  refreshMethodUI();
  tenderedInput.focus();
  tenderedInput.select();
}

function openOnlinePaymentSessionModal(payment, order, completeAfterPay = false) {
  const sym = state.settings.currency_symbol;
  const isPaid = payment.status === "PAID";
  const isTerminalFail = ["FAILED", "EXPIRED", "CANCELLED"].includes(payment.status);

  const qrImg = el("img", {
    src: `/api/v1/payments/${payment.id}/qr.svg?t=${Date.now()}`,
    alt: `Dynamic Payment QR for ${order.queue_number}`,
    width: "210",
    height: "210",
    style: "display: block; margin: 0 auto; border: 1px solid var(--ui-border); border-radius: var(--radius-sm); background: #fff; padding: 8px;",
  });

  async function verifyNow() {
    try {
      const res = await api.verifyPayment(payment.id, completeAfterPay);
      await syncAll();
      if (res.verified) {
        closeModal();
        toast(`Payment verified PAID (${res.payment.provider_reference || res.payment.provider})`);
        openReceiptModal(res.order.id);
      } else {
        toast(`Gateway status: ${res.payment.status}`);
        openOnlinePaymentSessionModal(res.payment, res.order, completeAfterPay);
      }
    } catch (err) {
      toast(err.message, true);
    }
  }

  async function cancelAndFallbackToCash() {
    try {
      const res = await api.cancelPayment(payment.id, "cashier switched to cash");
      await syncAll();
      toast("Online payment session cancelled — order unlocked for Cash checkout");
      openPaymentModal({ mode: "existing", order: res.order });
    } catch (err) {
      toast(err.message, true);
    }
  }

  async function simulate(outcome) {
    try {
      const res = await api.simulateSandboxPayment(payment.id, outcome, outcome === "FAILED" ? "insufficient wallet balance" : "");
      await syncAll();
      if (res.payment.status === "PAID") {
        if (completeAfterPay && res.order.status !== "COMPLETED") {
          await api.verifyPayment(res.payment.id, true).catch(() => {});
          await syncAll();
        }
        closeModal();
        toast(`Signed sandbox webhook verified PAID (${res.payment.provider_reference})`);
        openReceiptModal(res.order.id);
      } else {
        toast(`Sandbox webhook applied: ${res.payment.status}`);
        openOnlinePaymentSessionModal(res.payment, res.order, completeAfterPay);
      }
    } catch (err) {
      toast(err.message, true);
    }
  }

  const actions = [];
  if (!isPaid && !isTerminalFail) {
    actions.push(
      el("button", { class: "btn btn-danger", type: "button", text: "Cancel & Pay Cash", onClick: cancelAndFallbackToCash }),
      el("button", { class: "btn btn-primary", type: "button", text: "Verify Status (Server)", onClick: verifyNow })
    );
  } else if (isTerminalFail) {
    actions.push(
      el("button", { class: "btn", type: "button", text: "Close", onClick: closeModal }),
      el("button", {
        class: "btn btn-primary",
        type: "button",
        text: "Retry / Switch to Cash",
        onClick: () => openPaymentModal({ mode: "existing", order }),
      })
    );
  } else {
    actions.push(
      el("button", { class: "btn btn-primary", type: "button", text: "View Receipt", onClick: () => openReceiptModal(order.id) })
    );
  }

  const sandboxBox =
    payment.provider === "sandbox" && !isPaid && !isTerminalFail
      ? el("div", {
          style:
            "display: flex; flex-wrap: wrap; gap: 8px; align-items: center; justify-content: space-between; padding: 8px 10px; border: 1px dashed var(--ui-border-strong); border-radius: var(--radius-sm); background: var(--ui-surface-subtle);",
        }, [
          el("span", { style: "font-size: 12px; font-weight: 600; color: var(--ui-ink-secondary);", text: "Local Sandbox (Signed Webhook):" }),
          el("div", { class: "pill-row" }, [
            el("button", { class: "btn btn-sm btn-primary", type: "button", text: "Simulate Paid", onClick: () => simulate("PAID") }),
            el("button", { class: "btn btn-sm btn-danger", type: "button", text: "Simulate Failed", onClick: () => simulate("FAILED") }),
          ]),
        ])
      : null;

  openModal(
    `Dynamic Payment QR — ${order.queue_number} (${payment.payment_method})`,
    [
      el("div", { style: "display: flex; justify-content: space-between; align-items: center; gap: 8px;" }, [
        el("span", { class: "money", style: "font-size: 1.3rem; font-weight: 800;", text: formatMoney(payment.amount_cents, sym) }),
        el("span", {
          class: `badge ${isPaid ? "badge-paid" : isTerminalFail ? "badge-void" : "badge-unpaid"}`,
          text: payment.status,
        }),
      ]),
      !isTerminalFail ? qrImg : null,
      el("div", { style: "font-size: 12px; color: var(--ui-ink-secondary); text-align: center;" }, [
        el("div", { text: `Provider: ${payment.provider.toUpperCase()} • Ref: ${payment.provider_reference || payment.provider_session_id || "—"}` }),
        payment.expires_at ? el("div", { text: `Expires (UTC): ${payment.expires_at.slice(0, 19).replace("T", " ")}` }) : null,
        payment.failure_reason ? el("div", { style: "color: var(--ui-danger); font-weight: 600;", text: `Reason: ${payment.failure_reason}` }) : null,
      ]),
      sandboxBox,
    ],
    actions
  );
}

async function openPaymentReconciliationModal(dateOverride = "") {
  const date = dateOverride || ($("report-date") && $("report-date").value) || todayLocalISO();
  const sym = state.settings.currency_symbol;
  try {
    const rep = await api.paymentReconciliation(date);
    const canRefund = canManageCatalog();

    const summaryRows = (rep.by_provider_method || []).length
      ? rep.by_provider_method.map((r) =>
          el("tr", {}, [
            el("td", { style: "font-weight: 700;", text: r.provider.toUpperCase() }),
            el("td", { text: r.payment_method }),
            el("td", { class: "num", text: `${r.paid_count} / ${r.pending_count} / ${r.failed_count + r.expired_count}` }),
            el("td", { class: "money", text: formatMoney(r.gross_paid_cents, sym) }),
            el("td", { class: "money", text: formatMoney(r.refunded_cents, sym) }),
            el("td", { class: "money", style: "font-weight: 700;", text: formatMoney(r.net_settled_cents, sym) }),
          ])
        )
      : [el("tr", {}, [el("td", { colspan: "6", style: "color: var(--ui-ink-muted);", text: "No payment transactions on this date." })])];

    const txRows = (rep.transactions || []).length
      ? rep.transactions.map((tx) => {
          const refundable = ["PAID", "PARTIALLY_REFUNDED"].includes(tx.status) && tx.amount_cents - tx.refunded_cents > 0;
          return el("tr", {}, [
            el("td", { style: "font-weight: 700;", text: tx.queue_number || `#${tx.order_id}` }),
            el("td", { text: `${tx.provider.toUpperCase()} / ${tx.payment_method}` }),
            el("td", {}, [
              el("span", {
                class: `badge ${tx.status === "PAID" ? "badge-paid" : tx.status === "REFUNDED" || tx.status === "FAILED" ? "badge-void" : "badge-lane"}`,
                text: tx.status,
              }),
            ]),
            el("td", { class: "money", text: formatMoney(tx.amount_cents, sym) }),
            el("td", { class: "money", text: formatMoney(tx.refunded_cents, sym) }),
            el("td", { style: "font-size: 11.5px; color: var(--ui-ink-muted);", text: tx.provider_reference || "—" }),
            el("td", {}, [
              canRefund && refundable
                ? el("button", {
                    class: "btn btn-sm btn-danger",
                    type: "button",
                    text: "Refund",
                    onClick: () => openRefundPaymentModal(tx, rep.business_date),
                  })
                : el("span", { style: "font-size: 11.5px; color: var(--ui-ink-muted);", text: "—" }),
            ]),
          ]);
        })
      : [el("tr", {}, [el("td", { colspan: "7", style: "color: var(--ui-ink-muted);", text: "No payment ledger entries yet." })])];

    openModal(
      `Daily Payment Reconciliation (${rep.business_date} PHT)`,
      [
        el("div", { class: "kpi-row" }, [
          kpiCard("Gross Paid", formatMoney(rep.gross_paid_cents, sym)),
          kpiCard("Refunded", formatMoney(rep.refunded_cents, sym)),
          kpiCard("Net Settled", formatMoney(rep.net_settled_cents, sym)),
          kpiCard("Pending / Failed", `${rep.pending_transactions} / ${rep.failed_transactions + rep.expired_transactions}`),
          kpiCard("Unmatched Orders", String(rep.unmatched_orders)),
        ]),
        el("div", { class: "table-wrap", style: "max-height: 160px; overflow-y: auto;" }, [
          el("table", { class: "data-table" }, [
            el("thead", {}, [
              el("tr", {}, [
                el("th", { text: "Provider" }),
                el("th", { text: "Method" }),
                el("th", { text: "Paid / Pend / Fail" }),
                el("th", { text: "Gross" }),
                el("th", { text: "Refunded" }),
                el("th", { text: "Net Settled" }),
              ]),
            ]),
            el("tbody", {}, summaryRows),
          ]),
        ]),
        el("div", { class: "table-wrap", style: "max-height: 240px; overflow-y: auto;" }, [
          el("table", { class: "data-table" }, [
            el("thead", {}, [
              el("tr", {}, [
                el("th", { text: "Order" }),
                el("th", { text: "Provider / Method" }),
                el("th", { text: "Status" }),
                el("th", { text: "Amount" }),
                el("th", { text: "Refunded" }),
                el("th", { text: "Reference" }),
                el("th", { text: "Action" }),
              ]),
            ]),
            el("tbody", {}, txRows),
          ]),
        ]),
      ],
      [
        el("a", {
          class: "btn btn-sm",
          href: `/api/v1/interop/payments.csv?date=${encodeURIComponent(rep.business_date)}`,
          text: "Download Payments CSV",
        }),
        el("button", { class: "btn btn-primary", type: "button", text: "Close", onClick: closeModal }),
      ],
      { wide: true }
    );
  } catch (err) {
    if (!handleAdminAuthError(err)) toast(`Reconciliation failed: ${err.message}`, true);
  }
}

function openRefundPaymentModal(tx, reconDate) {
  const sym = state.settings.currency_symbol;
  const remaining = tx.amount_cents - tx.refunded_cents;
  const amtInput = el("input", {
    class: "input num",
    type: "number",
    step: "0.01",
    min: "0.01",
    max: (remaining / 100).toFixed(2),
    value: (remaining / 100).toFixed(2),
  });
  const reasonInput = el("input", {
    class: "input",
    type: "text",
    maxlength: "240",
    placeholder: "Mandatory refund reason (e.g. damaged produce / customer return)",
  });

  openModal(
    `Refund Payment #${tx.id} (${tx.queue_number || "Order #" + tx.order_id})`,
    [
      el("p", {
        style: "margin: 0; font-size: 13px; color: var(--ui-ink-secondary);",
        text: `Provider: ${tx.provider.toUpperCase()} (${tx.payment_method}) • Refundable balance: ${formatMoney(remaining, sym)}`,
      }),
      el("div", {}, [el("label", { class: "label", text: `Refund Amount (${sym})` }), amtInput]),
      el("div", {}, [el("label", { class: "label", text: "Reason (Required)" }), reasonInput]),
    ],
    [
      el("button", { class: "btn", type: "button", text: "Back", onClick: () => openPaymentReconciliationModal(reconDate) }),
      el("button", {
        class: "btn btn-danger",
        type: "button",
        text: "Confirm Refund",
        onClick: async () => {
          const cents = parseDecimalToCents(amtInput.value);
          const reason = reasonInput.value.trim();
          if (!reason) {
            toast("Refund reason is required", true);
            return;
          }
          if (cents <= 0 || cents > remaining) {
            toast("Refund amount out of range", true);
            return;
          }
          try {
            await api.refundPayment(tx.id, {
              client_request_id: makeIdempotencyKey(),
              amount_cents: cents,
              reason,
            });
            toast(`Refunded ${formatMoney(cents, sym)}`);
            await syncAll();
            openPaymentReconciliationModal(reconDate);
          } catch (err) {
            if (!handleAdminAuthError(err)) toast(err.message, true);
          }
        },
      }),
    ]
  );
  reasonInput.focus();
}

// ==========================================================================
// Thermal Receipt — RP21 58mm / 80mm Print Fit & Receipt Editor
// ==========================================================================
function defaultReceiptTemplate() {
  return {
    header_title: "",
    operated_by: "",
    header_sub: "",
    tin_line: "",
    header_extra: "",
    serial_number: "",
    min_number: "",
    ptu_number: "",
    si_prefix: "00-",
    si_start_number: 1,
    paper_width: 32,
    font_size_pt: 8,
    feed_lines: 2,
    show_queue_lane: true,
    show_order_id: true,
    show_vehicle: true,
    show_customer: true,
    show_status: false,
    show_time: true,
    show_unit_price: true,
    show_payment: true,
    show_customer_blank: true,
    show_vat_breakdown: true,
    show_cashier: true,
    show_trx_details: true,
    provider_block: "",
    footer_text: "This serves as your SALES INVOICE. Thank you, Come again",
    footer_extra: "",
    show_barcode: true,
  };
}

function getReceiptTemplate() {
  const def = defaultReceiptTemplate();
  const raw = state.settings && state.settings.receipt_template;
  if (!raw || typeof raw !== "object") return def;
  const clamp = (v, min, max, fb) => {
    const n = parseInt(v, 10);
    return Number.isFinite(n) && n >= min && n <= max ? n : fb;
  };
  const siStart = parseInt(raw.si_start_number, 10);
  return {
    header_title: String(raw.header_title || "").trim(),
    operated_by: String(raw.operated_by || "").trim(),
    header_sub: String(raw.header_sub || "").trim(),
    tin_line: String(raw.tin_line || "").trim(),
    header_extra: String(raw.header_extra || "").trim(),
    serial_number: String(raw.serial_number || "").trim(),
    min_number: String(raw.min_number || "").trim(),
    ptu_number: String(raw.ptu_number || "").trim(),
    si_prefix: String(raw.si_prefix || "").trim() || def.si_prefix,
    si_start_number: Number.isFinite(siStart) && siStart >= 1 ? siStart : def.si_start_number,
    paper_width: clamp(raw.paper_width, 24, 48, def.paper_width),
    font_size_pt: clamp(raw.font_size_pt, 6, 12, def.font_size_pt),
    feed_lines: clamp(raw.feed_lines, 0, 6, def.feed_lines),
    show_queue_lane: raw.show_queue_lane !== undefined ? Boolean(raw.show_queue_lane) : def.show_queue_lane,
    show_order_id: raw.show_order_id !== undefined ? Boolean(raw.show_order_id) : def.show_order_id,
    show_vehicle: raw.show_vehicle !== undefined ? Boolean(raw.show_vehicle) : def.show_vehicle,
    show_customer: raw.show_customer !== undefined ? Boolean(raw.show_customer) : def.show_customer,
    show_status: raw.show_status !== undefined ? Boolean(raw.show_status) : def.show_status,
    show_time: raw.show_time !== undefined ? Boolean(raw.show_time) : def.show_time,
    show_unit_price: raw.show_unit_price !== undefined ? Boolean(raw.show_unit_price) : def.show_unit_price,
    show_payment: raw.show_payment !== undefined ? Boolean(raw.show_payment) : def.show_payment,
    show_customer_blank: raw.show_customer_blank !== undefined ? Boolean(raw.show_customer_blank) : def.show_customer_blank,
    show_vat_breakdown: raw.show_vat_breakdown !== undefined ? Boolean(raw.show_vat_breakdown) : def.show_vat_breakdown,
    show_cashier: raw.show_cashier !== undefined ? Boolean(raw.show_cashier) : def.show_cashier,
    show_trx_details: raw.show_trx_details !== undefined ? Boolean(raw.show_trx_details) : def.show_trx_details,
    provider_block: String(raw.provider_block || "").trim(),
    footer_text: String(raw.footer_text || "").trim(),
    footer_extra: String(raw.footer_extra || "").trim(),
    show_barcode: raw.show_barcode !== undefined ? Boolean(raw.show_barcode) : def.show_barcode,
  };
}

// Offline 1D Code39 SVG Control Barcode renderer (scannable by standard USB 1D laser/CCD scanners)
const CODE39_PATTERNS = {
  "0": "nnnwwnwnn", "1": "wnnwnnnnw", "2": "nnwwnnnnw", "3": "wnwwnnnnn", "4": "nnnwwnnnw",
  "5": "wnnwwnnnn", "6": "nnwwwnnnn", "7": "nnnwnnwnw", "8": "wnnwnnwnn", "9": "nnwwnnwnn",
  A: "wnnnnwnnw", B: "nnwnnwnnw", C: "wnwnnwnnn", D: "nnnnwwnnw", E: "wnnnwwnnn",
  F: "nnwnwwnnn", G: "nnnnnwwnw", H: "wnnnnwwnn", I: "nnwnnwwnn", J: "nnnnwwwnn",
  K: "wnnnnnnww", L: "nnwnnnnww", M: "wnwnnnnwn", N: "nnnnwnnww", O: "wnnnwnnwn",
  P: "nnwnwnnwn", Q: "nnnnnnwww", R: "wnnnnnwwn", S: "nnwnnnwwn", T: "nnnnwnwwn",
  U: "wwnnnnnnw", V: "nwwnnnnnw", W: "wwwnnnnnn", X: "nwnnwnnnw", Y: "wwnnwnnnn",
  Z: "nwwnwnnnn", "-": "nwnnnnwnw", ".": "wwnnnnwnn", " ": "nwwnnnwnn", "$": "nwnwnwnnn",
  "/": "nwnwnnnwn", "+": "nwnnnwnwn", "%": "nnnwnwnwn", "*": "nwnnwnwnn",
};

function buildCode39BarcodeSVG(rawCode) {
  const clean = String(rawCode || "").trim().replace(/^[* ]+|[* ]+$/g, "").toUpperCase();
  if (!clean) return "";
  const encoded = `*${clean}*`;
  const narrow = 1;
  const wide = 2.5;
  const barH = 38;
  const quiet = 8;
  let x = quiet;
  const rects = [];
  for (const ch of encoded) {
    const pat = CODE39_PATTERNS[ch];
    if (!pat) continue;
    for (let i = 0; i < pat.length; i++) {
      const w = pat[i] === "w" ? wide : narrow;
      if (i % 2 === 0) {
        rects.push(`<rect x="${x.toFixed(1)}" y="0" width="${w.toFixed(1)}" height="${barH}" fill="#000000"/>`);
      }
      x += w;
    }
    x += narrow; // inter-character gap
  }
  const totalW = Math.ceil(x + quiet);
  return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 ${totalW} ${barH + 14}" width="100%" height="52" preserveAspectRatio="xMidYMid meet" role="img" aria-label="Control Barcode ${encoded}">${rects.join("")}<text x="${(totalW / 2).toFixed(1)}" y="${barH + 11}" text-anchor="middle" font-family="Consolas,Courier New,monospace" font-size="10" font-weight="700" fill="#000000">${encoded}</text></svg>`;
}

function renderReceiptPreviewLocal(tpl) {
  const cfg = state.settings || {};
  const w = Math.max(24, Math.min(48, parseInt(tpl.paper_width, 10) || 32));
  const hr = "-".repeat(w);
  const eq = "=".repeat(w);
  const sym = cfg.currency_symbol || "₱";
  const money = (cents) => `${sym}${(cents / 100).toFixed(2)}`;
  const plain = (cents) => (cents / 100).toFixed(2);
  const trunc = (s, max) => {
    const chars = Array.from(String(s || ""));
    if (chars.length <= max) return chars.join("");
    if (max <= 3) return chars.slice(0, Math.max(0, max)).join("");
    return chars.slice(0, max - 3).join("") + "...";
  };
  const wrap = (s) => {
    const words = String(s || "").trim().split(/\s+/).filter(Boolean);
    if (!words.length) return [];
    const out = [];
    let cur = "";
    for (const wd of words) {
      if (!cur) cur = wd;
      else if (cur.length + 1 + wd.length <= w) cur += " " + wd;
      else {
        out.push(cur);
        cur = wd;
      }
    }
    if (cur) out.push(cur);
    return out;
  };
  const center = (s) => {
    const clean = String(s || "").trim();
    const len = Array.from(clean).length;
    if (len >= w) return trunc(clean, w);
    return " ".repeat(Math.floor((w - len) / 2)) + clean;
  };
  const kv = (left, right) => {
    let l = left;
    const rLen = Array.from(right).length;
    let lLen = Array.from(l).length;
    if (w - lLen - rLen < 1) {
      const avail = w - rLen - 1;
      if (avail >= 4 && lLen > avail) {
        l = trunc(l, avail);
        lLen = Array.from(l).length;
      }
    }
    return `${l}${" ".repeat(Math.max(1, w - lLen - rLen))}${right}`;
  };

  const siNum = `${tpl.si_prefix || "00-"}${String(Math.max(1, (parseInt(tpl.si_start_number, 10) || 1) + 11)).padStart(6, "0")}`;
  const sampleCtrl = `X261225${String(Math.max(1, (parseInt(tpl.si_start_number, 10) || 1) + 11)).padStart(6, "0")}47`;
  const activeCashier =
    (state.currentShift && state.currentShift.cashier_username) ||
    localStorage.getItem("agry_last_cashier_name") ||
    "Arlene Morante";
  const activeBagger = localStorage.getItem("agry_last_bagger_name") || "Packing 1";

  const lines = [];
  const title = tpl.header_title || cfg.store_name || "Agri Drive Thru";
  const sub = tpl.header_sub || cfg.store_address || "Drive-Thru Hub";
  if (title) wrap(title).forEach((ln) => lines.push(center(ln)));
  if (tpl.operated_by) {
    const op = /^(oprtd|operated)/i.test(tpl.operated_by) ? tpl.operated_by : `Oprtd by: ${tpl.operated_by}`;
    wrap(op).forEach((ln) => lines.push(center(ln)));
  }
  if (sub) wrap(sub).forEach((ln) => lines.push(center(ln)));
  if (tpl.tin_line) wrap(tpl.tin_line).forEach((ln) => lines.push(center(ln)));
  if (tpl.header_extra) {
    tpl.header_extra.split("\n").forEach((raw) => {
      if (raw.trim()) wrap(raw.trim()).forEach((ln) => lines.push(center(ln)));
    });
  }

  if (tpl.serial_number || tpl.min_number || tpl.ptu_number) {
    lines.push("");
    if (tpl.serial_number) {
      const sn = /^sn:/i.test(tpl.serial_number) ? tpl.serial_number : `SN:${tpl.serial_number}`;
      wrap(sn).forEach((ln) => lines.push(center(ln)));
    }
    if (tpl.min_number) {
      const mn = /^min:/i.test(tpl.min_number) ? tpl.min_number : `MIN:${tpl.min_number}`;
      wrap(mn).forEach((ln) => lines.push(center(ln)));
    }
    if (tpl.ptu_number) {
      const ptu = /^ptu/i.test(tpl.ptu_number) ? tpl.ptu_number : `PTU #: ${tpl.ptu_number}`;
      wrap(ptu).forEach((ln) => lines.push(center(ln)));
    }
  }
  if (tpl.show_trx_details) lines.push(kv("SI:", siNum));

  lines.push(eq);
  let hasMeta = false;
  if (tpl.show_queue_lane) { lines.push(kv("Queue:", "A-012 (Lane 1)")); hasMeta = true; }
  if (tpl.show_customer) { lines.push(kv("Customer:", trunc("Juan Dela Cruz", Math.max(8, w - 10)))); hasMeta = true; }
  if (tpl.show_vehicle) { lines.push(kv("Vehicle:", trunc("White Pick-up", Math.max(8, w - 9)))); hasMeta = true; }
  if (tpl.show_order_id) { lines.push(kv("Order #:", "12")); hasMeta = true; }
  if (tpl.show_status) { lines.push(kv("Status:", "COMPLETED/PAID")); hasMeta = true; }
  if (tpl.show_time) { lines.push(kv("Time:", "12/25/26 04:05PM")); hasMeta = true; }
  if (hasMeta) lines.push(hr);

  const sampleItems = [
    { name: "Carabao Mangoes (Fresh)", qty: "2", unit: "kg", unitPrice: 16500, total: 33000 },
    { name: "Farm Fresh Eggs (30s)", qty: "1", unit: "tray", unitPrice: 24500, total: 24500 },
  ];
  for (const it of sampleItems) {
    const right = money(it.total);
    if (tpl.show_unit_price) {
      lines.push(trunc(it.name, w));
      lines.push(kv(` ${it.qty} ${it.unit} x ${money(it.unitPrice)}`, right));
    } else {
      const prefix = `${it.qty}${it.unit} `;
      const maxName = Math.max(6, w - Array.from(right).length - 1 - Array.from(prefix).length);
      lines.push(kv(prefix + trunc(it.name, maxName), right));
    }
  }

  lines.push(hr);
  lines.push(kv("Items Purchased:", "2"));
  lines.push(kv("Sub Total:", money(57500)));
  lines.push(eq);
  lines.push(kv("TOTAL:", money(57500)));
  if (tpl.show_payment) {
    lines.push(kv("Cash:", money(60000)));
    lines.push(kv("Change:", money(2500)));
  }

  if (tpl.show_customer_blank) {
    const rule = "_".repeat(Math.max(8, w - 9));
    lines.push("");
    lines.push(kv("NAME:", rule));
    lines.push(kv("TIN:", rule));
    lines.push(kv("ADDRESS:", rule));
  }

  if (tpl.show_vat_breakdown) {
    const taxBps = Number(cfg.tax_rate_bps || 0);
    const vatable = taxBps > 0 ? 57500 : 0;
    const vatAmt = taxBps > 0 ? Math.round((57500 * taxBps) / 10000) : 0;
    const exempt = taxBps > 0 ? 0 : 57500;
    lines.push("");
    lines.push(kv("VATABLE SALES", plain(vatable)));
    lines.push(kv("VAT AMOUNT", plain(vatAmt)));
    lines.push(kv("VAT EXEMPT SALE", plain(exempt)));
    lines.push(kv("ZERO RATED", plain(0)));
  }

  if (tpl.show_cashier) {
    lines.push("");
    lines.push(kv("Cashier:", trunc(activeCashier, Math.max(8, w - 9))));
    lines.push(kv("Bagger/Checker:", trunc(activeBagger, Math.max(6, w - 16))));
  }

  if (tpl.show_trx_details) {
    lines.push("");
    lines.push(kv("Trx:", sampleCtrl));
    lines.push("25/12/2026, 04:05 PM");
    lines.push(kv("SI:", siNum));
  }

  if (tpl.provider_block) {
    lines.push(eq);
    tpl.provider_block.split("\n").forEach((raw) => {
      if (raw.trim()) wrap(raw.trim()).forEach((ln) => lines.push(center(ln)));
    });
  }

  const footerMain = tpl.footer_text || cfg.receipt_footer || "";
  if (footerMain || tpl.footer_extra) {
    lines.push(eq);
    [footerMain, tpl.footer_extra].forEach((blk) => {
      if (!blk) return;
      blk.split("\n").forEach((raw) => {
        if (raw.trim()) wrap(raw.trim()).forEach((ln) => lines.push(center(ln)));
      });
    });
    lines.push(eq);
  }
  if (tpl.show_barcode) {
    lines.push("SALE");
  }
  return lines.join("\n") + "\n";
}

// Prints thermal receipt text + optional 1D SVG control barcode inside an isolated zero-margin
// iframe with BOTH exact numeric width AND exact measured numeric height (@page { size: Wmm Hmm; }).
function printReceiptViaIframe(text, opts = {}) {
  const tpl = getReceiptTemplate();
  const cols = Math.max(24, Math.min(48, parseInt(opts.paperWidthCols || tpl.paper_width, 10) || 32));
  const is58 = cols <= 34;
  // RP21 58mm physical thermal head is 48mm (384 dots); 80mm thermal head is 72mm (576 dots).
  const printableMM = is58 ? 48 : 72;
  const targetPt = Math.max(6, Math.min(12, parseInt(opts.fontSizePt || tpl.font_size_pt, 10) || (is58 ? 8 : 9)));
  const feedLines = Math.max(0, Math.min(6, opts.feedLines !== undefined ? parseInt(opts.feedLines, 10) : tpl.feed_lines));
  const barcodeCode = String(opts.barcodeCode || "").trim();
  const copyMode = opts.copyMode === "packing" || opts.copyMode === "both" ? opts.copyMode : "cashier";
  const packingText = String(opts.packingText || "");

  const iframe = document.createElement("iframe");
  iframe.setAttribute("aria-hidden", "true");
  iframe.style.position = "fixed";
  iframe.style.left = "-10000px";
  iframe.style.top = "0";
  iframe.style.width = `${printableMM}mm`;
  iframe.style.height = "600px";
  iframe.style.border = "0";
  iframe.style.opacity = "0";
  iframe.style.pointerEvents = "none";
  document.body.appendChild(iframe);

  const doc = iframe.contentDocument || iframe.contentWindow.document;
  doc.open();
  doc.write(`<!doctype html>
<html>
<head>
<meta charset="utf-8" />
<title></title>
<style id="agry-base-print">
  * {
    box-sizing: border-box;
  }
  html, body {
    width: ${printableMM}mm;
    max-width: ${printableMM}mm;
    margin: 0 !important;
    padding: 0 !important;
    background: #ffffff;
    color: #000000;
    overflow: hidden;
  }
  .slip-block {
    position: relative;
    width: ${printableMM}mm;
    overflow: hidden;
  }
  .slip-watermark {
    position: absolute;
    inset: 0;
    display: flex;
    flex-direction: column;
    justify-content: space-evenly;
    align-items: center;
    pointer-events: none;
    z-index: 1;
    overflow: hidden;
  }
  .slip-watermark span {
    font-family: "Segoe UI", Arial, sans-serif;
    font-size: ${is58 ? "10pt" : "13pt"};
    font-weight: 900;
    letter-spacing: 0.08em;
    color: rgba(0, 0, 0, 0.14);
    transform: rotate(-28deg);
    white-space: nowrap;
    border: 1.5px solid rgba(0, 0, 0, 0.14);
    padding: 2px 6px;
  }
  pre {
    position: relative;
    z-index: 2;
    display: inline-block;
    margin: 0;
    padding: 0.5mm 0 0 0;
    font-family: Consolas, "Lucida Console", "Courier New", monospace;
    font-size: ${targetPt}pt;
    line-height: 1.14;
    font-weight: 600;
    letter-spacing: 0;
    white-space: pre;
    color: #000000;
  }
  .barcode-wrap {
    position: relative;
    z-index: 2;
    width: 100%;
    padding: 1mm 1mm 0 1mm;
    text-align: center;
  }
  .tear-divider {
    width: 100%;
    height: 10mm;
    border-bottom: 1px dashed #444;
    margin-bottom: 4mm;
    display: flex;
    align-items: flex-end;
    justify-content: center;
    font-family: Consolas, monospace;
    font-size: 6.5pt;
    color: #555;
  }
</style>
<style id="agry-page-size"></style>
</head>
<body></body>
</html>`);
  doc.close();

  const pxPerMM = 96 / 25.4;
  const targetWidthPx = doc.body.clientWidth || Math.round(printableMM * pxPerMM);
  let totalHeightPx = 0;

  function appendSlip(rawText, withPackingWatermark) {
    const block = doc.createElement("div");
    block.className = "slip-block";
    if (withPackingWatermark) {
      const wm = doc.createElement("div");
      wm.className = "slip-watermark";
      for (let i = 0; i < 3; i++) {
        const s = doc.createElement("span");
        s.textContent = "PACKING SECTION";
        wm.appendChild(s);
      }
      block.appendChild(wm);
    }
    const pre = doc.createElement("pre");
    let trimmed = String(rawText || "").replace(/\s+$/, "");
    if (barcodeCode) {
      trimmed = trimmed.replace(/\n\s*\*X\d{14}\*\s*$/, "");
    }
    const tail = !barcodeCode && feedLines > 0 ? "\n".repeat(feedLines) + " " : "";
    pre.textContent = trimmed + tail;
    block.appendChild(pre);
    doc.body.appendChild(block);

    const measuredWidthPx = pre.scrollWidth || targetWidthPx;
    if (measuredWidthPx > 0 && targetWidthPx > 0) {
      const fittedPt = Math.max(
        5.5,
        Math.min(12.5, Number(((targetPt * targetWidthPx) / measuredWidthPx) * 0.985).toFixed(2))
      );
      pre.style.fontSize = `${fittedPt}pt`;
    }

    let barcodeH = 0;
    if (barcodeCode) {
      const bw = doc.createElement("div");
      bw.className = "barcode-wrap";
      bw.innerHTML = buildCode39BarcodeSVG(barcodeCode);
      block.appendChild(bw);
      barcodeH = Math.ceil(bw.getBoundingClientRect().height || 54);
    }
    totalHeightPx += Math.ceil(pre.getBoundingClientRect().height || pre.scrollHeight || 120) + barcodeH;
  }

  if (copyMode === "packing") {
    appendSlip(packingText || text, true);
  } else if (copyMode === "both") {
    appendSlip(text, false);
    const tear = doc.createElement("div");
    tear.className = "tear-divider";
    tear.textContent = "✂ TEAR HERE — PACKING COPY BELOW";
    doc.body.appendChild(tear);
    totalHeightPx += Math.ceil(14 * pxPerMM);
    appendSlip(packingText || text, true);
  } else {
    appendSlip(text, false);
  }

  // Guaranteed 10mm (1cm) tear-off feed space below last printed line
  const tailSpacer = doc.createElement("div");
  tailSpacer.style.height = "10mm";
  tailSpacer.style.width = "100%";
  tailSpacer.style.lineHeight = "10mm";
  tailSpacer.textContent = "\u200B";
  doc.body.appendChild(tailSpacer);

  const exactHeightMM = Math.max(34, Math.ceil(totalHeightPx / pxPerMM) + 10 + feedLines * 3);
  const pageStyle = doc.getElementById("agry-page-size");
  if (pageStyle) {
    pageStyle.textContent = `
      @page {
        size: ${printableMM}mm ${exactHeightMM}mm;
        margin: 0mm !important;
      }
      html, body {
        width: ${printableMM}mm !important;
        height: ${exactHeightMM}mm !important;
        min-height: 0 !important;
        overflow: hidden !important;
      }
    `;
  }
  iframe.style.height = `${exactHeightMM}mm`;

  let cleaned = false;
  const cleanup = () => {
    if (cleaned) return;
    cleaned = true;
    setTimeout(() => {
      if (iframe.parentNode) iframe.parentNode.removeChild(iframe);
    }, 300);
  };
  if (iframe.contentWindow) {
    iframe.contentWindow.addEventListener("afterprint", cleanup);
    setTimeout(() => {
      try {
        iframe.contentWindow.focus();
        iframe.contentWindow.print();
      } catch (_) {
        window.print();
      }
    }, 50);
  }
  setTimeout(cleanup, 60000);
}

async function openReceiptModal(orderId, requestedWidth, options = {}) {
  try {
    let hwCfg = state.hardwareConfig;
    let autoPrinter = state.hardwareAutoPrinter || "";
    try {
      const hw = await api.hardwareStatus();
      if (hw && hw.config) {
        hwCfg = hw.config;
        state.hardwareConfig = hwCfg;
      }
      if (hw && typeof hw.auto_printer === "string") {
        autoPrinter = hw.auto_printer;
        state.hardwareAutoPrinter = autoPrinter;
      }
    } catch (_) {}

    const tpl = getReceiptTemplate();
    const width = requestedWidth || tpl.paper_width || (hwCfg && hwCfg.printer_width) || 32;
    const is58 = width <= 34;
    const configuredTarget = hwCfg && hwCfg.printer_mode && hwCfg.printer_mode !== "browser" ? hwCfg.printer_target || hwCfg.printer_mode : "";
    const resolvedThermalName = configuredTarget || autoPrinter;
    const hasDirectPrinter = Boolean(resolvedThermalName);

    const data = await api.getReceipt(orderId, width);
    const originalText = data.text;
    const packingOriginalText = data.packing_text || "";
    const controlCode = data.show_barcode && data.control_code ? String(data.control_code) : "";
    const stripAsciiBarcode = (raw) => (controlCode ? String(raw || "").replace(/\n\s*\*X\d{14}\*\s*$/, "\n") : String(raw || ""));
    const displayText = stripAsciiBarcode(originalText);
    const packingDisplayText = stripAsciiBarcode(packingOriginalText);
    let editedText = originalText;
    let editMode = false;

    const isCashRegisterFlow = Boolean(
      (options && options.cashRegisterFlow) ||
      (state.cashRegister && state.cashRegister.open && Number(state.cashRegister.orderId) === Number(orderId))
    );
    let activeCopy =
      options && (options.copyMode === "cashier" || options.copyMode === "packing" || options.copyMode === "both")
        ? options.copyMode
        : isCashRegisterFlow
        ? "both"
        : "cashier";

    const sym = (state.settings && state.settings.currency_symbol) || "₱";
    let cashRegisterCard = null;
    if (isCashRegisterFlow) {
      const cr = state.cashRegister || {};
      const ord = data.order || {};
      const dueCents = typeof ord.total_cents === "number" ? ord.total_cents : cr.totalCents || 0;
      const tenderedCents =
        typeof ord.amount_tendered_cents === "number" && ord.amount_tendered_cents > 0
          ? ord.amount_tendered_cents
          : cr.tenderedCents || dueCents;
      const changeCents =
        typeof ord.change_cents === "number"
          ? ord.change_cents
          : cr.changeCents || Math.max(0, tenderedCents - dueCents);

      const kickAgainBtn = el("button", {
        class: "btn btn-sm",
        type: "button",
        text: "Kick Drawer",
        title: "Send RJ11 cash drawer open pulse again",
        onClick: async () => {
          try {
            await api.kickCashDrawer(`Re-open cash drawer ${ord.queue_number || orderId}`);
            toast("Cash drawer open pulse sent");
          } catch (err) {
            toast(err.message, true);
          }
        },
      });

      cashRegisterCard = el("div", { class: "cash-register-card no-print" }, [
        el("div", { class: "cash-register-card-head" }, [
          el("div", { class: "cash-register-badge" }, [
            el("span", { class: "tb-dot", "aria-hidden": "true" }),
            el("span", { text: "Cash Register Open" }),
          ]),
          hwCfg && hwCfg.drawer_enabled ? kickAgainBtn : null,
        ]),
        el("div", {
          style: "font-size: 12px; color: var(--ui-ink-secondary);",
          text: cr.drawerKickNote || "Cash register open — print Cashier + Packing copies at Cashier Area, then close cash register to confirm next transaction.",
        }),
        el("div", { class: "cash-register-kpis" }, [
          el("div", { class: "cash-register-kpi" }, [
            el("div", { class: "cash-register-kpi-label", text: "Amount Due" }),
            el("div", { class: "cash-register-kpi-value money", text: formatMoney(dueCents, sym) }),
          ]),
          el("div", { class: "cash-register-kpi" }, [
            el("div", { class: "cash-register-kpi-label", text: "Tendered" }),
            el("div", { class: "cash-register-kpi-value money", text: formatMoney(tenderedCents, sym) }),
          ]),
          el("div", { class: "cash-register-kpi cash-register-kpi-change" }, [
            el("div", { class: "cash-register-kpi-label", text: "Change Due" }),
            el("div", { class: "cash-register-kpi-value money", text: formatMoney(changeCents, sym) }),
          ]),
        ]),
      ]);
    }

    function buildSlipCard(textBody, withPackingWatermark) {
      const preNode = el("pre", {
        class: `receipt-pre${is58 ? " receipt-58mm" : ""}`,
        text: textBody,
      });
      preNode.style.border = "0";
      preNode.style.boxShadow = "none";
      preNode.style.borderRadius = "0";
      preNode.style.position = "relative";
      preNode.style.zIndex = "2";
      preNode.style.background = "transparent";

      const children = [];
      if (withPackingWatermark) {
        children.push(
          el(
            "div",
            {
              "aria-hidden": "true",
              style:
                "position:absolute; inset:0; display:flex; flex-direction:column; justify-content:space-evenly; align-items:center; pointer-events:none; z-index:1; overflow:hidden;",
            },
            [0, 1, 2].map(() =>
              el("span", {
                style:
                  "font-family:var(--font-sans); font-size:15px; font-weight:900; letter-spacing:0.1em; color:rgba(180,35,24,0.16); border:2px solid rgba(180,35,24,0.16); padding:3px 10px; transform:rotate(-24deg); white-space:nowrap;",
                text: "PACKING SECTION",
              })
            )
          )
        );
      }
      children.push(preNode);
      if (controlCode) {
        const bcBox = el("div", {
          style: "position:relative; z-index:2; padding: 4px 10px 8px 10px; background: transparent; text-align: center;",
        });
        bcBox.innerHTML = buildCode39BarcodeSVG(controlCode);
        children.push(bcBox);
      }
      return {
        card: el(
          "div",
          {
            style:
              "position:relative; display: flex; flex-direction: column; align-items: stretch; background: #ffffff; border: 1px solid var(--ui-border-strong); border-radius: var(--radius-md); overflow: hidden; box-shadow: 0 2px 10px rgba(0, 0, 0, 0.08);",
          },
          children
        ),
        preNode,
      };
    }

    const cashierSlip = buildSlipCard(displayText, false);
    const packingSlip = buildSlipCard(packingDisplayText || displayText, true);
    const previewStage = el("div", { class: "receipt-preview-stage", style: "gap: 12px; flex-wrap: wrap;" }, []);
    const editArea = el("textarea", {
      class: "receipt-edit-area hidden",
      spellcheck: "false",
      value: originalText,
    });
    editArea.value = originalText;
    editArea.addEventListener("input", () => {
      editedText = editArea.value;
      cashierSlip.preNode.textContent = stripAsciiBarcode(editedText);
    });

    const editToggleBtn = el("button", {
      class: "btn btn-sm",
      type: "button",
      text: "Edit Copy",
    });
    const resetCopyBtn = el("button", {
      class: "btn btn-sm hidden",
      type: "button",
      text: "Reset",
      onClick: () => {
        editedText = originalText;
        editArea.value = originalText;
        cashierSlip.preNode.textContent = displayText;
      },
    });
    editToggleBtn.addEventListener("click", () => {
      editMode = !editMode;
      previewStage.classList.toggle("hidden", editMode);
      editArea.classList.toggle("hidden", !editMode);
      resetCopyBtn.classList.toggle("hidden", !editMode);
      editToggleBtn.textContent = editMode ? "Preview" : "Edit Copy";
      editToggleBtn.classList.toggle("btn-primary", editMode);
      if (editMode) editArea.focus();
    });

    const thermalPrintBtn = el("button", {
      class: !isCashRegisterFlow && hasDirectPrinter ? "btn btn-primary" : "btn btn-info",
      type: "button",
      text: "Thermal Print",
    });
    const browserPrintBtn = el("button", {
      class: !isCashRegisterFlow && !hasDirectPrinter ? "btn btn-primary" : "btn",
      type: "button",
      text: "Browser Print",
    });

    const copyButtons = {
      both: el("button", { class: "btn btn-sm", type: "button", text: "Synced: Cashier + Packing" }),
      cashier: el("button", { class: "btn btn-sm", type: "button", text: "Cashier Only" }),
      packing: el("button", { class: "btn btn-sm", type: "button", text: "Packing Watermark Only" }),
    };

    function syncCopyView() {
      Object.entries(copyButtons).forEach(([k, btn]) => {
        btn.classList.toggle("btn-primary", k === activeCopy);
      });
      if (activeCopy === "both") {
        previewStage.replaceChildren(cashierSlip.card, packingSlip.card);
        thermalPrintBtn.textContent = "Thermal Print (Cashier + Packing)";
        browserPrintBtn.textContent = "Browser Print (Both)";
      } else if (activeCopy === "packing") {
        previewStage.replaceChildren(packingSlip.card);
        thermalPrintBtn.textContent = "Thermal Print (Packing Copy)";
        browserPrintBtn.textContent = "Browser Print (Packing)";
      } else {
        previewStage.replaceChildren(cashierSlip.card);
        thermalPrintBtn.textContent = "Thermal Print (Cashier)";
        browserPrintBtn.textContent = "Browser Print";
      }
    }

    copyButtons.both.addEventListener("click", () => {
      activeCopy = "both";
      syncCopyView();
    });
    copyButtons.cashier.addEventListener("click", () => {
      activeCopy = "cashier";
      syncCopyView();
    });
    copyButtons.packing.addEventListener("click", () => {
      activeCopy = "packing";
      syncCopyView();
    });
    syncCopyView();

    thermalPrintBtn.addEventListener("click", async () => {
      try {
        const payload = { kick_drawer: false, width, copy: activeCopy };
        if (activeCopy === "cashier" && editedText !== originalText) {
          payload.custom_text = editedText;
        }
        const res = await api.printOrderDirect(orderId, payload);
        const targetLabel = res.printer_target ? ` → ${res.printer_target}` : "";
        const copyLabel = res.copy === "both" ? "Cashier + Packing" : res.copy === "packing" ? "Packing Copy" : "Cashier";
        toast(`Printed ${res.queue_number} (${copyLabel})${targetLabel} (${res.bytes_sent} bytes)`);
      } catch (err) {
        toast(err.message, true);
      }
    });

    browserPrintBtn.addEventListener("click", () =>
      printReceiptViaIframe(editedText, {
        paperWidthCols: width,
        fontSizePt: tpl.font_size_pt,
        feedLines: tpl.feed_lines,
        barcodeCode: controlCode,
        copyMode: activeCopy,
        packingText: packingOriginalText,
      })
    );

    const siTag = data.si_number ? ` · SI ${data.si_number}` : "";
    const rollSubtitle = is58
      ? `58mm RP21 (${width} cols${siTag})`
      : `80mm Roll (${width} cols${siTag})`;
    const printerBadge = resolvedThermalName
      ? `${rollSubtitle} · Cashier Printer: ${resolvedThermalName}`
      : `${rollSubtitle} · Cashier Area Print Only`;

    const widthSwitch = el("div", { class: "no-print", style: "display: flex; justify-content: space-between; align-items: center; gap: 8px; flex-wrap: wrap; margin-bottom: 6px;" }, [
      el("span", {
        style: "font-size: 12px; color: var(--ui-ink-muted);",
        text: printerBadge,
      }),
      el("div", { class: "pill-row" }, [
        el("button", {
          class: `btn btn-sm${is58 ? " btn-primary" : ""}`,
          type: "button",
          text: "58mm",
          onClick: () => openReceiptModal(orderId, 32, { cashRegisterFlow: isCashRegisterFlow, copyMode: activeCopy }),
        }),
        el("button", {
          class: `btn btn-sm${!is58 ? " btn-primary" : ""}`,
          type: "button",
          text: "80mm",
          onClick: () => openReceiptModal(orderId, 42, { cashRegisterFlow: isCashRegisterFlow, copyMode: activeCopy }),
        }),
        editToggleBtn,
        resetCopyBtn,
        el("button", {
          class: "btn btn-sm",
          type: "button",
          text: "Template",
          onClick: () => openReceiptEditorModal(() => openReceiptModal(orderId, width, { cashRegisterFlow: isCashRegisterFlow, copyMode: activeCopy })),
        }),
      ]),
    ]);

    const copyBar = el("div", {
      class: "no-print",
      style: "display: flex; align-items: center; justify-content: space-between; gap: 8px; flex-wrap: wrap; margin-bottom: 8px; padding: 6px 8px; border-radius: 8px; background: var(--ui-surface-2); border: 1px solid var(--ui-border);",
    }, [
      el("span", { style: "font-size: 11.5px; font-weight: 700; color: var(--ui-ink-secondary);", text: "Synced Print Copy (Cashier Area Only):" }),
      el("div", { class: "pill-row" }, [copyButtons.both, copyButtons.cashier, copyButtons.packing]),
    ]);

    const closeRegisterBtn = isCashRegisterFlow
      ? el("button", {
          id: "btn-close-cash-register",
          class: "btn btn-primary",
          type: "button",
          text: "Close Cash Register — Confirm Next Transaction",
          onClick: () => closeCashRegisterAndConfirmNext(),
        })
      : null;

    const actions = [
      el("a", {
        class: "btn btn-sm",
        href: `/api/v1/orders/${orderId}/receipt?format=text&width=${width}&copy=${activeCopy}`,
        download: `receipt-${data.order.queue_number}.txt`,
        text: ".TXT",
      }),
      el("a", {
        class: "btn btn-sm",
        href: `/api/v1/orders/${orderId}/receipt?format=escpos&width=${width}&copy=${activeCopy}`,
        download: `receipt-${data.order.queue_number}.escpos`,
        text: ".ESCPOS",
      }),
      thermalPrintBtn,
      browserPrintBtn,
      closeRegisterBtn,
    ].filter(Boolean);

    const modalTitle = isCashRegisterFlow
      ? `Cash Register Open & Synced Receipts — ${data.order.queue_number}`
      : `Synced Receipts — ${data.order.queue_number}`;
    openModal(modalTitle, [cashRegisterCard, widthSwitch, copyBar, previewStage, editArea], actions, {
      locked: isCashRegisterFlow,
      wide: true,
    });
    if (closeRegisterBtn) {
      setTimeout(() => closeRegisterBtn.focus(), 40);
    }
  } catch (err) {
    toast(`Receipt failed: ${err.message}`, true);
  }
}

async function openReceiptEditorModal(onSavedCallback) {
  const draft = getReceiptTemplate();
  const cfg = state.settings || {};

  const titleInput = el("input", {
    class: "input",
    type: "text",
    maxlength: "100",
    placeholder: cfg.store_name || "AGRI DRIVE THRU",
    value: draft.header_title,
  });
  const operatedByInput = el("input", {
    class: "input",
    type: "text",
    maxlength: "140",
    placeholder: "Oprtd by: Your Corporation / Farm (optional)",
    value: draft.operated_by,
  });
  const subInput = el("input", {
    class: "input",
    type: "text",
    maxlength: "160",
    placeholder: cfg.store_address || "Store / Branch Address",
    value: draft.header_sub,
  });
  const tinInput = el("input", {
    class: "input",
    type: "text",
    maxlength: "80",
    placeholder: "VAT REG TIN: 000-000-000-000 (optional)",
    value: draft.tin_line,
  });
  const headerExtraInput = el("textarea", {
    class: "input",
    rows: "2",
    maxlength: "240",
    placeholder: "Optional phone / extra header note",
  });
  headerExtraInput.value = draft.header_extra;

  const snInput = el("input", {
    class: "input",
    type: "text",
    maxlength: "64",
    placeholder: "SN:B180IC52450103",
    value: draft.serial_number,
  });
  const minInput = el("input", {
    class: "input",
    type: "text",
    maxlength: "64",
    placeholder: "Optional MIN #",
    value: draft.min_number,
  });
  const ptuInput = el("input", {
    class: "input",
    type: "text",
    maxlength: "80",
    placeholder: "Optional PTU #",
    value: draft.ptu_number,
  });
  const siPrefixInput = el("input", {
    class: "input",
    type: "text",
    maxlength: "16",
    placeholder: "00-",
    value: draft.si_prefix,
  });
  const siStartInput = el("input", {
    class: "input",
    type: "number",
    min: "1",
    step: "1",
    value: String(draft.si_start_number || 1),
  });

  const widthInput = el("input", {
    class: "input",
    type: "number",
    min: "24",
    max: "48",
    step: "1",
    value: String(draft.paper_width),
  });
  const fontPtInput = el("input", {
    class: "input",
    type: "number",
    min: "6",
    max: "12",
    step: "1",
    value: String(draft.font_size_pt),
  });
  const feedInput = el("input", {
    class: "input",
    type: "number",
    min: "0",
    max: "6",
    step: "1",
    value: String(draft.feed_lines),
  });

  const providerInput = el("textarea", {
    class: "input",
    rows: "3",
    maxlength: "420",
    placeholder: "Optional POS Provider / Accreditation / Date of Issuance block",
  });
  providerInput.value = draft.provider_block;

  const footerInput = el("input", {
    class: "input",
    type: "text",
    maxlength: "240",
    placeholder: "This serves as your SALES INVOICE. Thank you, Come again",
    value: draft.footer_text,
  });
  const footerExtraInput = el("textarea", {
    class: "input",
    rows: "2",
    maxlength: "240",
    placeholder: "Optional 2nd footer / disclaimer line",
  });
  footerExtraInput.value = draft.footer_extra;

  const toggleDefs = [
    ["show_queue_lane", "Queue & Lane"],
    ["show_order_id", "Order #"],
    ["show_vehicle", "Vehicle / Plate"],
    ["show_customer", "Customer / Slot"],
    ["show_status", "Order Status"],
    ["show_time", "Compact Time"],
    ["show_unit_price", "Qty x Unit Price"],
    ["show_payment", "Cash & Change"],
    ["show_customer_blank", "NAME / TIN / ADDR"],
    ["show_vat_breakdown", "VAT Breakdown"],
    ["show_cashier", "Cashier & Bagger"],
    ["show_trx_details", "SI & Trx Details"],
    ["show_barcode", "1D Control Barcode"],
  ];
  const toggleInputs = {};
  const toggleGrid = el(
    "div",
    { class: "receipt-toggle-grid" },
    toggleDefs.map(([key, label]) => {
      const cb = el("input", { type: "checkbox" });
      cb.checked = Boolean(draft[key]);
      toggleInputs[key] = cb;
      return el("label", { class: "receipt-toggle-item" }, [cb, document.createTextNode(label)]);
    })
  );

  const previewMeta = el("div", {
    style: "font-size: 12px; color: var(--ui-ink-muted); font-weight: 600;",
  });
  const previewPre = el("pre", { class: "receipt-paper-preview" });
  const previewBarcodeWrap = el("div", {
    style: "width: 100%; max-width: 280px; background: #ffffff; padding: 2px 8px 6px 8px; border-radius: 0 0 8px 8px;",
  });

  const readDraft = () => ({
    header_title: titleInput.value.trim(),
    operated_by: operatedByInput.value.trim(),
    header_sub: subInput.value.trim(),
    tin_line: tinInput.value.trim(),
    header_extra: headerExtraInput.value.trim(),
    serial_number: snInput.value.trim(),
    min_number: minInput.value.trim(),
    ptu_number: ptuInput.value.trim(),
    si_prefix: siPrefixInput.value.trim() || "00-",
    si_start_number: Math.max(1, parseInt(siStartInput.value, 10) || 1),
    paper_width: Math.max(24, Math.min(48, parseInt(widthInput.value, 10) || 32)),
    font_size_pt: Math.max(6, Math.min(12, parseInt(fontPtInput.value, 10) || 8)),
    feed_lines: Math.max(0, Math.min(6, parseInt(feedInput.value, 10) || 0)),
    show_queue_lane: toggleInputs.show_queue_lane.checked,
    show_order_id: toggleInputs.show_order_id.checked,
    show_vehicle: toggleInputs.show_vehicle.checked,
    show_customer: toggleInputs.show_customer.checked,
    show_status: toggleInputs.show_status.checked,
    show_time: toggleInputs.show_time.checked,
    show_unit_price: toggleInputs.show_unit_price.checked,
    show_payment: toggleInputs.show_payment.checked,
    show_customer_blank: toggleInputs.show_customer_blank.checked,
    show_vat_breakdown: toggleInputs.show_vat_breakdown.checked,
    show_cashier: toggleInputs.show_cashier.checked,
    show_trx_details: toggleInputs.show_trx_details.checked,
    provider_block: providerInput.value.trim(),
    footer_text: footerInput.value.trim(),
    footer_extra: footerExtraInput.value.trim(),
    show_barcode: toggleInputs.show_barcode.checked,
  });

  const refreshPreview = () => {
    const cur = readDraft();
    const txt = renderReceiptPreviewLocal(cur);
    const lineCount = txt.trimEnd().split("\n").length;
    const is58 = cur.paper_width <= 34;
    previewPre.textContent = txt;
    const sampleCtrl = `X261225${String(cur.si_start_number + 11).padStart(6, "0")}47`;
    if (cur.show_barcode) {
      previewBarcodeWrap.innerHTML = buildCode39BarcodeSVG(sampleCtrl);
      previewBarcodeWrap.style.display = "";
    } else {
      previewBarcodeWrap.innerHTML = "";
      previewBarcodeWrap.style.display = "none";
    }
    previewMeta.textContent = `${is58 ? "58mm RP21 (48mm head)" : "80mm Roll"} · ${cur.paper_width} cols · ${lineCount} lines · +${cur.feed_lines} feed`;
  };

  [
    titleInput, operatedByInput, subInput, tinInput, headerExtraInput,
    snInput, minInput, ptuInput, siPrefixInput, siStartInput,
    widthInput, fontPtInput, feedInput, providerInput, footerInput, footerExtraInput,
  ].forEach((inp) => inp.addEventListener("input", refreshPreview));
  Object.values(toggleInputs).forEach((cb) => cb.addEventListener("change", refreshPreview));

  const presetRow = el("div", { class: "pill-row" }, [
    el("button", {
      class: "btn btn-sm",
      type: "button",
      text: "58mm RP21 (32)",
      onClick: () => {
        widthInput.value = "32";
        fontPtInput.value = "8";
        feedInput.value = "2";
        refreshPreview();
      },
    }),
    el("button", {
      class: "btn btn-sm",
      type: "button",
      text: "58mm Ultra-Compact",
      onClick: () => {
        widthInput.value = "32";
        fontPtInput.value = "8";
        feedInput.value = "1";
        toggleInputs.show_unit_price.checked = false;
        toggleInputs.show_customer_blank.checked = false;
        toggleInputs.show_status.checked = false;
        toggleInputs.show_order_id.checked = false;
        refreshPreview();
      },
    }),
    el("button", {
      class: "btn btn-sm",
      type: "button",
      text: "80mm (42)",
      onClick: () => {
        widthInput.value = "42";
        fontPtInput.value = "9";
        feedInput.value = "3";
        refreshPreview();
      },
    }),
  ]);

  const leftCol = el("div", { class: "receipt-editor-fields" }, [
    el("div", { class: "form-grid" }, [
      el("div", {}, [el("label", { class: "label", text: "Store / Header Title" }), titleInput]),
      el("div", {}, [el("label", { class: "label", text: "Operated By (Oprtd by)" }), operatedByInput]),
      el("div", {}, [el("label", { class: "label", text: "Store Address / Subtitle" }), subInput]),
      el("div", {}, [el("label", { class: "label", text: "VAT / NON-VAT REG TIN" }), tinInput]),
    ]),
    el("div", { class: "form-grid", style: "grid-template-columns: repeat(3, minmax(0, 1fr));" }, [
      el("div", {}, [el("label", { class: "label", text: "SN (Serial #)" }), snInput]),
      el("div", {}, [el("label", { class: "label", text: "MIN #" }), minInput]),
      el("div", {}, [el("label", { class: "label", text: "PTU #" }), ptuInput]),
    ]),
    el("div", { class: "form-grid" }, [
      el("div", {}, [el("label", { class: "label", text: "SI Prefix (e.g. 00-)" }), siPrefixInput]),
      el("div", {}, [el("label", { class: "label", text: "SI Starting Sequence #" }), siStartInput]),
    ]),
    el("div", {}, [el("label", { class: "label", text: "Header Extra Lines (optional)" }), headerExtraInput]),
    el("div", {}, [el("label", { class: "label", text: "Paper Presets" }), presetRow]),
    el("div", { class: "form-grid", style: "grid-template-columns: repeat(3, minmax(0, 1fr));" }, [
      el("div", {}, [el("label", { class: "label", text: "Columns (24-48)" }), widthInput]),
      el("div", {}, [el("label", { class: "label", text: "Font Size (pt)" }), fontPtInput]),
      el("div", {}, [el("label", { class: "label", text: "Tail Feed Lines" }), feedInput]),
    ]),
    el("div", {}, [el("label", { class: "label", text: "Visible Sections & Control Features" }), toggleGrid]),
    el("div", {}, [el("label", { class: "label", text: "Provider / Accreditation Footer Block (optional)" }), providerInput]),
    el("div", {}, [el("label", { class: "label", text: "Sales Invoice Statement / Footer" }), footerInput]),
    el("div", {}, [el("label", { class: "label", text: "Footer Extra / Disclaimer" }), footerExtraInput]),
  ]);

  const rightCol = el("div", { class: "receipt-paper-wrap" }, [
    previewMeta,
    previewPre,
    previewBarcodeWrap,
    el("div", {
      style: "font-size: 11.5px; color: var(--ui-ink-muted); text-align: center; line-height: 1.35;",
      text: "Cashier & Bagger pull automatically from your active Shift Opening. Control Barcode is scannable in Pickup → Scan Control.",
    }),
  ]);

  refreshPreview();

  const actions = [
    el("button", {
      class: "btn btn-sm",
      type: "button",
      text: "Reset Defaults",
      onClick: () => {
        const def = defaultReceiptTemplate();
        titleInput.value = def.header_title;
        operatedByInput.value = def.operated_by;
        subInput.value = def.header_sub;
        tinInput.value = def.tin_line;
        headerExtraInput.value = def.header_extra;
        snInput.value = def.serial_number;
        minInput.value = def.min_number;
        ptuInput.value = def.ptu_number;
        siPrefixInput.value = def.si_prefix;
        siStartInput.value = String(def.si_start_number);
        widthInput.value = String(def.paper_width);
        fontPtInput.value = String(def.font_size_pt);
        feedInput.value = String(def.feed_lines);
        providerInput.value = def.provider_block;
        footerInput.value = def.footer_text;
        footerExtraInput.value = def.footer_extra;
        toggleDefs.forEach(([k]) => {
          toggleInputs[k].checked = Boolean(def[k]);
        });
        refreshPreview();
      },
    }),
    el("button", {
      class: "btn btn-info",
      type: "button",
      text: "Test Browser Print",
      onClick: () => {
        const cur = readDraft();
        const sampleCtrl = cur.show_barcode ? `X261225${String(cur.si_start_number + 11).padStart(6, "0")}47` : "";
        printReceiptViaIframe(renderReceiptPreviewLocal(cur), {
          paperWidthCols: cur.paper_width,
          fontSizePt: cur.font_size_pt,
          feedLines: cur.feed_lines,
          barcodeCode: sampleCtrl,
        });
      },
    }),
    el("button", {
      class: "btn btn-primary",
      type: "button",
      text: "Save Template",
      onClick: () =>
        requireAdminAction(async () => {
          const cur = readDraft();
          const currentSettings = state.settings || {};
          const payload = {
            ...currentSettings,
            receipt_template: cur,
          };
          try {
            const saved = await api.updateSettings(payload);
            state.settings = saved;
            renderSettingsForm();
            // Keep local thermal hardware column width in sync when editing template width.
            if (state.hardwareConfig && state.hardwareConfig.printer_width !== cur.paper_width) {
              try {
                const updatedHw = await api.updateHardwareConfig({
                  ...state.hardwareConfig,
                  printer_width: cur.paper_width,
                });
                if (updatedHw && updatedHw.config) state.hardwareConfig = updatedHw.config;
              } catch (_) {}
            }
            toast(`Receipt template saved (${cur.paper_width} cols)`);
            closeModal();
            if (typeof onSavedCallback === "function") onSavedCallback();
          } catch (err) {
            toast(`Save template failed: ${err.message}`, true);
          }
        }, ["ADMIN", "MANAGER"]),
    }),
  ];

  openModal("Receipt Editor — Layout & Entries", [el("div", { class: "receipt-editor-grid" }, [leftCol, rightCol])], actions, {
    wide: true,
  });
}

// ==========================================================================
// Hardware Setup Modal (58mm/80mm Thermal Printer, Drawer, Weighing Scale)
// ==========================================================================
async function openHardwareModal() {
  try {
    const status = await api.hardwareStatus();
    const cfg = status.config || {};
    state.hardwareConfig = cfg;
    const isLocal = status.hardware_mode === "local-direct";
    const detected = Array.isArray(status.available_printers) ? status.available_printers : [];

    const printerModeSel = el("select", { class: "input" }, [
      el("option", { value: "browser", text: "Browser Print" }),
      el("option", { value: "winspool", text: "Windows USB / Installed Printer" }),
      el("option", { value: "serial", text: "Bluetooth / COM Serial (COMx)" }),
      el("option", { value: "tcp", text: "LAN Printer (TCP :9100)" }),
      el("option", { value: "file", text: "Spool File (Test)" }),
    ]);
    printerModeSel.value = cfg.printer_mode || "browser";

    const printerTargetInput = el("input", {
      class: "input",
      type: "text",
      value: cfg.printer_target || "",
      placeholder: "POS-58, RP21, COM5, or 192.168.1.50:9100",
    });

    const printerWidthSel = el("select", { class: "input" }, [
      el("option", { value: "32", text: "58mm Roll (32 cols — RP21 / POS-58)" }),
      el("option", { value: "42", text: "80mm Roll (42 cols)" }),
    ]);
    printerWidthSel.value = String(cfg.printer_width === 32 ? 32 : 42);

    const drawerChk = el("input", { type: "checkbox" });
    drawerChk.checked = Boolean(cfg.drawer_enabled);

    const scaleModeSel = el("select", { class: "input" }, [
      el("option", { value: "wedge", text: "USB Keyboard Wedge" }),
      el("option", { value: "serial", text: "Serial Scale (COMx)" }),
      el("option", { value: "tcp", text: "LAN Scale (TCP)" }),
      el("option", { value: "file", text: "Scale File (Test)" }),
      el("option", { value: "simulator", text: "Simulator" }),
    ]);
    scaleModeSel.value = cfg.scale_mode || "wedge";

    const scaleTargetInput = el("input", {
      class: "input",
      type: "text",
      value: cfg.scale_target || "",
      placeholder: "COM3 or 192.168.1.55:4001",
    });

    const scaleBaudSel = el("select", { class: "input" }, [
      el("option", { value: "9600", text: "9600" }),
      el("option", { value: "19200", text: "19200" }),
      el("option", { value: "38400", text: "38400" }),
      el("option", { value: "115200", text: "115200" }),
    ]);
    scaleBaudSel.value = String(cfg.scale_baud || 9600);

    const maxAgeInput = el("input", {
      class: "input num",
      type: "number",
      min: "500",
      max: "60000",
      step: "500",
      value: String(cfg.scale_max_age_ms || 5000),
    });

    const simFrameInput = el("input", {
      class: "input",
      type: "text",
      value: "ST,GS,+  2.350kg",
      placeholder: "ST,GS,+  2.350kg",
    });

    const diagOut = el("pre", {
      style: "margin: 0; padding: 8px 10px; background: var(--ui-surface-muted); border-radius: 6px; font-size: 11.5px; white-space: pre-wrap;",
      text: [
        `Mode: ${status.hardware_mode}`,
        status.last_print_at_utc ? `Last Print: ${status.last_print_at_utc}` : "Last Print: none",
        status.last_scale_reading
          ? `Scale: ${formatMilli(status.last_scale_reading.weight_milli)} ${status.last_scale_reading.unit} (${status.last_scale_reading.stable ? "STABLE" : "UNSTABLE"}, ${status.last_scale_reading.fresh ? "FRESH" : "STALE"})`
          : "Scale: none",
        status.printer_last_error ? `Printer Error: ${status.printer_last_error}` : "",
        status.scale_last_error ? `Scale Error: ${status.scale_last_error}` : "",
        status.notice ? status.notice : "",
      ]
        .filter(Boolean)
        .join("\n"),
    });

    if (!isLocal) {
      [printerModeSel, printerTargetInput, printerWidthSel, drawerChk, scaleModeSel, scaleTargetInput, scaleBaudSel, maxAgeInput, simFrameInput].forEach(
        (ctrl) => (ctrl.disabled = true)
      );
    }

    const body = [diagOut];

    if (isLocal && detected.length) {
      body.push(
        el("div", { style: "margin-top: 8px;" }, [
          el("div", { class: "label", text: "Detected Windows Printers (click to select)" }),
          el(
            "div",
            { class: "pill-row", style: "flex-wrap: wrap; gap: 6px;" },
            detected.map((pName) =>
              el("button", {
                class: "btn btn-sm",
                type: "button",
                text: pName,
                onClick: () => {
                  printerModeSel.value = "winspool";
                  printerTargetInput.value = pName;
                  if (/58|rp21/i.test(pName)) printerWidthSel.value = "32";
                  toast(`Selected printer: ${pName}`);
                },
              })
            )
          ),
        ])
      );
    }

    body.push(
      el("div", { class: "form-grid", style: "margin-top: 10px;" }, [
        el("div", {}, [el("label", { class: "label", text: "Printer Mode" }), printerModeSel]),
        el("div", {}, [el("label", { class: "label", text: "Printer Name / COM / IP" }), printerTargetInput]),
        el("div", {}, [el("label", { class: "label", text: "Paper Size" }), printerWidthSel]),
        el("div", { style: "display: flex; align-items: flex-end; padding-bottom: 6px;" }, [
          el("label", { style: "display: inline-flex; align-items: center; gap: 8px; font-size: 13px; font-weight: 600;" }, [
            drawerChk,
            document.createTextNode("Cash Drawer Kick (RJ11)"),
          ]),
        ]),
        el("div", {}, [el("label", { class: "label", text: "Scale Mode" }), scaleModeSel]),
        el("div", {}, [el("label", { class: "label", text: "Scale Port / IP" }), scaleTargetInput]),
        el("div", {}, [el("label", { class: "label", text: "Baud" }), scaleBaudSel]),
        el("div", {}, [el("label", { class: "label", text: "Watchdog (ms)" }), maxAgeInput]),
      ])
    );

    if (isLocal) {
      body.push(
        el("div", { style: "margin-top: 10px; display: flex; gap: 8px; flex-wrap: wrap; align-items: center;" }, [
          el("button", {
            class: "btn btn-sm",
            type: "button",
            text: "Test Print",
            onClick: async () => {
              try {
                const res = await api.testPrinter(false);
                toast(`Test ticket sent (${res.bytes_sent} bytes)`);
                openHardwareModal();
              } catch (err) {
                toast(err.message, true);
              }
            },
          }),
          el("button", {
            class: "btn btn-sm",
            type: "button",
            text: "Open Drawer",
            onClick: async () => {
              try {
                await api.kickCashDrawer("manual test");
                toast("Drawer pulse sent");
                openHardwareModal();
              } catch (err) {
                toast(err.message, true);
              }
            },
          }),
          el("button", {
            class: "btn btn-sm btn-info",
            type: "button",
            text: "Read Scale",
            onClick: async () => {
              try {
                const r = await api.readScale();
                toast(`Scale: ${formatMilli(r.weight_milli)} ${r.unit} (${r.stable ? "STABLE" : "UNSTABLE"})`);
                openHardwareModal();
              } catch (err) {
                toast(err.message, true);
              }
            },
          }),
        ]),
        el("div", { style: "margin-top: 8px; display: flex; gap: 8px; align-items: center;" }, [
          simFrameInput,
          el("button", {
            class: "btn btn-sm",
            type: "button",
            text: "Simulate Scale",
            onClick: async () => {
              try {
                const r = await api.simulateScale(simFrameInput.value);
                toast(`Simulated ${formatMilli(r.weight_milli)} ${r.unit}`);
                openHardwareModal();
              } catch (err) {
                toast(err.message, true);
              }
            },
          }),
        ])
      );
    }

    const actions = [el("button", { class: "btn", type: "button", text: "Close", onClick: closeModal })];
    if (isLocal) {
      actions.push(
        el("button", {
          class: "btn btn-primary",
          type: "button",
          text: "Save",
          onClick: () =>
            requireAdminAction(async () => {
              try {
                const saved = await api.updateHardwareConfig({
                  printer_mode: printerModeSel.value,
                  printer_target: printerTargetInput.value.trim(),
                  printer_width: parseInt(printerWidthSel.value, 10) || 32,
                  drawer_enabled: drawerChk.checked,
                  scale_mode: scaleModeSel.value,
                  scale_target: scaleTargetInput.value.trim(),
                  scale_baud: parseInt(scaleBaudSel.value, 10) || 9600,
                  scale_max_age_ms: parseInt(maxAgeInput.value, 10) || 5000,
                });
                if (saved && saved.config) state.hardwareConfig = saved.config;
                toast("Hardware saved");
                openHardwareModal();
              } catch (err) {
                if (!handleAdminAuthError(err)) toast(err.message, true);
              }
            }, ["ADMIN", "MANAGER"]),
        })
      );
    }

    openModal("Hardware", body, actions);
  } catch (err) {
    toast(`Hardware error: ${err.message}`, true);
  }
}

async function openAuditModal(orderId, queueNumber) {
  try {
    const data = await api.listAudit(orderId);
    const events = data.events || [];
    const table = events.length
      ? el("table", { class: "data-table" }, [
          el("thead", {}, [
            el("tr", {}, [
              el("th", { text: "Time (UTC)" }),
              el("th", { text: "Action" }),
              el("th", { text: "Actor" }),
              el("th", { text: "Detail" }),
            ]),
          ]),
          el(
            "tbody",
            {},
            events.map((ev) =>
              el("tr", {}, [
                el("td", { class: "num", text: ev.created_at }),
                el("td", { style: "font-weight: 600;", text: ev.action }),
                el("td", { text: ev.actor }),
                el("td", { text: ev.detail }),
              ])
            )
          ),
        ])
      : el("p", { style: "margin: 0; color: var(--ui-ink-muted);", text: "No audit entries recorded." });
    openModal(`Audit Trail — ${queueNumber}`, [el("div", { class: "table-wrap" }, [table])]);
  } catch (err) {
    toast(`Audit load failed: ${err.message}`, true);
  }
}

function openReasonModal(ord, action) {
  const input = el("input", {
    class: "input",
    type: "text",
    maxlength: "240",
    placeholder: action === "void" ? "Required reason (e.g. customer return, wrong entry)" : "Optional cancellation reason",
  });
  openModal(
    action === "void" ? `Void Order ${ord.queue_number}` : `Cancel Order ${ord.queue_number}`,
    [
      el("p", {
        style: "margin: 0; font-size: 14px; color: var(--ui-ink-muted);",
        text: "Stock quantities will be restored automatically and recorded in the order audit log.",
      }),
      el("div", {}, [el("label", { class: "label", text: "Reason" }), input]),
    ],
    [
      el("button", { class: "btn", type: "button", text: "Back", onClick: closeModal }),
      el("button", {
        class: "btn btn-danger",
        type: "button",
        text: action === "void" ? "Confirm Void" : "Confirm Cancel",
        onClick: async () => {
          const reason = input.value.trim();
          if (action === "void") {
            if (!reason) {
              toast("A reason is required to void a completed order", true);
              return;
            }
            try {
              await api.voidOrder(ord.id, { expected_version: ord.version, reason, actor: "pickup-window" });
              closeModal();
              toast(`Order ${ord.queue_number} voided`);
              await syncAll();
            } catch (err) {
              if (!handleAdminAuthError(err)) {
                toast(err.message, true);
              }
            }
          } else {
            closeModal();
            await transitionOrder(ord, "CANCELLED", reason);
          }
        },
      }),
    ]
  );
  input.focus();
}

function openLanPinModal() {
  const input = el("input", {
    class: "input",
    type: "password",
    value: getStoredPin(),
    placeholder: "Enter Staff / LAN station PIN",
  });
  const savePin = () => {
    setStoredPin(input.value.trim());
    closeModal();
    renderHeaderAndBadges();
    toast("Staff PIN saved for this session");
    syncAll();
  };
  input.addEventListener("keydown", (e) => {
    if (e.key === "Enter") {
      e.preventDefault();
      savePin();
    }
  });
  openModal(
    "Station Staff / LAN PIN",
    [
      el("p", {
        style: "margin: 0; font-size: 14px; color: var(--ui-ink-muted);",
        text: "Stored only in this browser session (sessionStorage) and sent as X-Agry-Pin.",
      }),
      input,
    ],
    [
      el("button", {
        class: "btn",
        type: "button",
        text: "Clear PIN",
        onClick: () => {
          setStoredPin("");
          closeModal();
          renderHeaderAndBadges();
          toast("Staff PIN cleared");
        },
      }),
      el("button", {
        class: "btn btn-primary",
        type: "button",
        text: "Save PIN",
        onClick: savePin,
      }),
    ]
  );
  input.focus();
}

// ==========================================================================
// Station 4: Catalog, Z-Report & Settings
// ==========================================================================
async function loadDailyReport() {
  const dateInput = $("report-date");
  if (!dateInput.value) dateInput.value = todayLocalISO();
  const date = dateInput.value;
  $("link-export-report-csv").href = `/api/v1/interop/orders.csv?date=${encodeURIComponent(date)}`;
  if ($("link-export-payments-csv")) {
    $("link-export-payments-csv").href = `/api/v1/interop/payments.csv?date=${encodeURIComponent(date)}`;
  }

  try {
    const rep = await api.dailyReport(date);
    state.report = rep;
    const sym = state.settings.currency_symbol;

    $("report-kpis").replaceChildren(
      kpiCard("Completed Orders", String(rep.completed_orders)),
      kpiCard("Active Queue", String(rep.active_orders)),
      kpiCard("Net Sales", formatMoney(rep.net_sales_cents, sym)),
      kpiCard("Discounts", formatMoney(rep.discounts_cents, sym)),
      kpiCard("Voided Sales", `${rep.voided_orders} (${formatMoney(rep.voided_sales_cents, sym)})`)
    );

    const methods = Object.entries(rep.by_payment_method || {});
    const breakdown = $("report-breakdown");
    const breakdownNodes = [
      methods.length
        ? el("p", {
            style: "margin: 0 0 12px 0; font-size: 14px;",
            text: "By Tender: " + methods.map(([k, v]) => `${k}: ${formatMoney(v, sym)}`).join("  •  "),
          })
        : el("p", { style: "margin: 0 0 12px 0; color: var(--ui-ink-muted); font-size: 14px;", text: "No settled payments recorded for this date." }),
    ];
    if (rep.top_products && rep.top_products.length) {
      breakdownNodes.push(
        el("table", { class: "data-table" }, [
          el("thead", {}, [
            el("tr", {}, [
              el("th", { text: "SKU" }),
              el("th", { text: "Product" }),
              el("th", { text: "Qty / Weight Sold" }),
              el("th", { text: "Revenue" }),
            ]),
          ]),
          el(
            "tbody",
            {},
            rep.top_products.map((p) =>
              el("tr", {}, [
                el("td", { class: "sku-tag", text: p.sku }),
                el("td", { text: p.product_name }),
                el("td", { class: "num", text: `${formatMilli(p.qty_milli)} ${p.unit}` }),
                el("td", { class: "money", text: formatMoney(p.revenue_cents, sym) }),
              ])
            )
          ),
        ])
      );
    }
    breakdown.replaceChildren(...breakdownNodes);
  } catch (err) {
    toast(`Report failed: ${err.message}`, true);
  }
}

function kpiCard(label, value) {
  return el("div", { class: "kpi-box" }, [
    el("div", { class: "kpi-label", text: label }),
    el("div", { class: "kpi-value money", text: value }),
  ]);
}

// ==========================================================================
// RBAC — Staff Account Login, Mandatory Password Rotation, Staff CRUD & Audit
// ==========================================================================
function isAdminRole() {
  return state.admin.authenticated && !state.admin.must_change_password && state.admin.role === "ADMIN";
}

function canManageCatalog() {
  return (
    state.admin.authenticated &&
    !state.admin.must_change_password &&
    (state.admin.role === "ADMIN" || state.admin.role === "MANAGER")
  );
}

function requireAdminAction(actionFn, roles = ["ADMIN", "MANAGER"]) {
  if (!state.admin.authenticated) {
    openAdminLoginModal(() => requireAdminAction(actionFn, roles));
    return;
  }
  if (state.admin.must_change_password) {
    openChangePasswordModal({
      forced: true,
      onSuccess: () => requireAdminAction(actionFn, roles),
    });
    return;
  }
  if (!roles.includes(state.admin.role)) {
    toast(`Role ${state.admin.role || "GUEST"} cannot perform this action (requires ${roles.join(" or ")})`, true);
    return;
  }
  actionFn();
}

function openAdminAccountMenu() {
  if (!state.admin.authenticated) {
    openAdminLoginModal();
    return;
  }
  if (state.admin.must_change_password) {
    openChangePasswordModal({ forced: true });
    return;
  }

  const actions = [
    el("button", {
      class: "btn",
      type: "button",
      text: "Open Catalog",
      onClick: () => {
        closeModal();
        switchView("catalog");
      },
    }),
  ];
  if (isAdminRole()) {
    actions.push(
      el("button", {
        class: "btn btn-info",
        type: "button",
        text: "Manage Staff",
        onClick: () => openStaffManagementModal(),
      })
    );
  }
  if (canManageCatalog()) {
    actions.push(
      el("button", {
        class: "btn",
        type: "button",
        text: "Security Audit",
        onClick: () => openSecurityAuditModal(),
      })
    );
  }
  actions.push(
    el("button", {
      class: "btn",
      type: "button",
      text: "Change Password",
      onClick: () => openChangePasswordModal(),
    }),
    el("button", {
      class: "btn btn-danger",
      type: "button",
      text: "Sign Out",
      onClick: () => handleAdminLogout(),
    })
  );

  openModal(
    `Staff Session — ${state.admin.username} (${state.admin.role})`,
    [
      el("p", {
        style: "margin: 0; font-size: 13.5px; color: var(--ui-ink-secondary);",
        text: `Signed in as ${state.admin.display_name || state.admin.username} with role ${state.admin.role}. All privileged actions are attributed to this account in the security audit trail.`,
      }),
    ],
    actions
  );
}

function openAdminLoginModal(onSuccess = null) {
  const userInput = el("input", {
    id: "admin-login-user",
    class: "input",
    type: "text",
    value: state.admin.using_default_password ? "admin" : "",
    placeholder: "e.g. admin, mgr_ana, cash_ben",
    autocomplete: "username",
  });
  const passInput = el("input", {
    id: "admin-login-pass",
    class: "input",
    type: "password",
    placeholder: "Enter staff password",
    autocomplete: "current-password",
  });

  async function submitLogin() {
    const username = userInput.value.trim();
    const password = passInput.value;
    if (!username || !password) {
      toast("Enter both username and password", true);
      return;
    }
    try {
      const res = await api.adminLogin(username, password);
      if (res.token) setAdminToken(res.token);
      state.admin = {
        authenticated: true,
        username: res.username || username,
        display_name: (res.user && res.user.display_name) || res.username || username,
        role: res.role || (res.user && res.user.role) || "",
        must_change_password: Boolean(res.must_change_password),
        using_default_password: Boolean(res.using_default_password),
      };
      closeModal();
      renderHeaderAndBadges();
      renderCurrentView();
      if (state.admin.must_change_password) {
        toast("First-run security: set a strong personal password to continue");
        openChangePasswordModal({ forced: true, currentPassword: password, onSuccess });
        return;
      }
      toast(`Signed in as ${state.admin.username} (${state.admin.role})`);
      if (typeof onSuccess === "function") onSuccess();
    } catch (err) {
      toast(err.message, true);
      passInput.select();
      passInput.focus();
    }
  }

  passInput.addEventListener("keydown", (e) => {
    if (e.key === "Enter") {
      e.preventDefault();
      submitLogin();
    }
  });
  userInput.addEventListener("keydown", (e) => {
    if (e.key === "Enter") {
      e.preventDefault();
      passInput.focus();
    }
  });

  const isLocalSetup = state.admin.using_default_password && !(state.health && state.health.deployment_mode === "cloudflare");
  openModal(
    "Staff Sign-In — Agri Drive Thru",
    [
      el("p", {
        style: "margin: 0; font-size: 13px; color: var(--ui-ink-secondary);",
        text: "Sign in with your staff account (Admin, Manager, Cashier, or Packing).",
      }),
      el("div", {}, [
        el("label", { class: "label", for: "admin-login-user", text: "Username" }),
        userInput,
      ]),
      el("div", {}, [
        el("label", { class: "label", for: "admin-login-pass", text: "Password" }),
        passInput,
      ]),
      isLocalSetup
        ? el("p", {
            style: "margin: 0; font-size: 12px; color: var(--ui-ink-muted);",
            text: "First-run local setup: sign in as admin / admin — you will be prompted immediately to set a strong password.",
          })
        : null,
    ],
    [
      el("button", { class: "btn", type: "button", text: "Cancel", onClick: closeModal }),
      el("button", {
        id: "btn-admin-login-submit",
        class: "btn btn-primary",
        type: "button",
        text: "Sign In",
        onClick: submitLogin,
      }),
    ]
  );
  if (userInput.value) passInput.focus();
  else userInput.focus();
}

function openChangePasswordModal(options = {}) {
  const forced = Boolean(options && options.forced);
  const onSuccess = options && typeof options.onSuccess === "function" ? options.onSuccess : null;
  const curInput = el("input", {
    id: "pw-current-input",
    class: "input",
    type: "password",
    value: (options && options.currentPassword) || "",
    placeholder: "Current password",
  });
  const newInput = el("input", {
    id: "pw-new-input",
    class: "input",
    type: "password",
    placeholder: "At least 8 characters with letter + number",
  });
  const confirmInput = el("input", {
    id: "pw-confirm-input",
    class: "input",
    type: "password",
    placeholder: "Confirm new password",
  });

  async function submitPassword() {
    const cur = curInput.value;
    const next = newInput.value;
    const conf = confirmInput.value;
    if (!cur || !next) {
      toast("Enter current and new passwords", true);
      return;
    }
    if (next.length < 8 || !/[a-zA-Z]/.test(next) || !/[0-9]/.test(next)) {
      toast("Password must be at least 8 characters and include a letter and a number", true);
      return;
    }
    if (next !== conf) {
      toast("New password confirmation does not match", true);
      return;
    }
    try {
      const res = await api.changeAdminPassword(cur, next);
      if (res && res.token) setAdminToken(res.token);
      state.admin.must_change_password = false;
      state.admin.using_default_password = false;
      closeModal();
      renderHeaderAndBadges();
      renderCurrentView();
      toast("Password updated securely");
      if (onSuccess) onSuccess();
    } catch (err) {
      toast(err.message, true);
    }
  }

  confirmInput.addEventListener("keydown", (e) => {
    if (e.key === "Enter") {
      e.preventDefault();
      submitPassword();
    }
  });

  openModal(
    forced ? "Mandatory Password Update Required" : "Change Account Password",
    [
      el("p", {
        style: "margin: 0; font-size: 13px; color: var(--ui-ink-secondary);",
        text: forced
          ? "Default or temporary credentials cannot be used for POS operations. Set a strong personal password (min 8 characters, at least 1 letter and 1 number) to unlock your account."
          : "Changing your password immediately signs out all other active tabs/stations for this account.",
      }),
      el("div", {}, [el("label", { class: "label", text: "Current Password" }), curInput]),
      el("div", {}, [el("label", { class: "label", text: "New Strong Password" }), newInput]),
      el("div", {}, [el("label", { class: "label", text: "Confirm New Password" }), confirmInput]),
    ],
    [
      el("button", {
        class: "btn",
        type: "button",
        text: forced ? "Sign Out" : "Cancel",
        onClick: () => (forced ? handleAdminLogout() : closeModal()),
      }),
      el("button", {
        id: "btn-save-password",
        class: "btn btn-primary",
        type: "button",
        text: "Save Strong Password",
        onClick: submitPassword,
      }),
    ]
  );
  if (curInput.value) newInput.focus();
  else curInput.focus();
}

async function openStaffManagementModal() {
  if (!isAdminRole()) {
    requireAdminAction(() => openStaffManagementModal(), ["ADMIN"]);
    return;
  }

  let users = [];
  try {
    const res = await api.listUsers();
    users = res.users || [];
  } catch (err) {
    if (!handleAdminAuthError(err, () => openStaffManagementModal())) {
      toast(`Failed to load staff accounts: ${err.message}`, true);
    }
    return;
  }

  const newUserIn = el("input", { class: "input", type: "text", placeholder: "username (e.g. cash_maria)" });
  const newNameIn = el("input", { class: "input", type: "text", placeholder: "Display Name (e.g. Maria Santos)" });
  const newRoleSel = el("select", { class: "select" }, [
    el("option", { value: "CASHIER", text: "CASHIER — Orders & Payments" }),
    el("option", { value: "PACKING", text: "PACKING — Weighing & Packing" }),
    el("option", { value: "MANAGER", text: "MANAGER — Catalog, Stock, Settings, Voids, Audit" }),
    el("option", { value: "ADMIN", text: "ADMIN — Full Access, Staff & Backups" }),
  ]);
  const newPassIn = el("input", { class: "input", type: "password", placeholder: "Temporary password (8+ chars, letter+number)" });

  async function addStaffUser() {
    try {
      await api.createUser({
        username: newUserIn.value.trim(),
        display_name: newNameIn.value.trim(),
        role: newRoleSel.value,
        password: newPassIn.value,
      });
      toast(`Created staff account ${newUserIn.value.trim()} (must change password on first login)`);
      openStaffManagementModal();
    } catch (err) {
      if (!handleAdminAuthError(err)) toast(err.message, true);
    }
  }

  function openResetPassDialog(u) {
    const tmpIn = el("input", { class: "input", type: "password", placeholder: "New temporary password (8+ chars, letter+number)" });
    openModal(
      `Reset Password — ${u.username}`,
      [
        el("p", {
          style: "margin: 0; font-size: 13px; color: var(--ui-ink-secondary);",
          text: "Resetting forces this user to choose a new personal password on next sign-in and revokes all active sessions.",
        }),
        el("div", {}, [el("label", { class: "label", text: "Temporary Password" }), tmpIn]),
      ],
      [
        el("button", { class: "btn", type: "button", text: "Back", onClick: () => openStaffManagementModal() }),
        el("button", {
          class: "btn btn-primary",
          type: "button",
          text: "Reset Password",
          onClick: async () => {
            try {
              await api.resetUserPassword(u.id, tmpIn.value);
              toast(`Password reset for ${u.username}`);
              openStaffManagementModal();
            } catch (err) {
              toast(err.message, true);
            }
          },
        }),
      ]
    );
    tmpIn.focus();
  }

  const rows = users.map((u) => {
    const roleSelect = el(
      "select",
      { class: "select", style: "min-height: 28px; padding: 2px 6px; font-size: 12px;" },
      ["ADMIN", "MANAGER", "CASHIER", "PACKING"].map((r) =>
        el("option", { value: r, text: r, selected: u.role === r })
      )
    );
    roleSelect.addEventListener("change", async () => {
      try {
        await api.updateUser(u.id, { display_name: u.display_name, role: roleSelect.value, active: u.active });
        toast(`Updated ${u.username} role to ${roleSelect.value}`);
        openStaffManagementModal();
      } catch (err) {
        toast(err.message, true);
        openStaffManagementModal();
      }
    });

    return el("tr", {}, [
      el("td", { style: "font-weight: 700;", text: u.username }),
      el("td", { text: u.display_name }),
      el("td", {}, [roleSelect]),
      el("td", {}, [
        el("span", {
          class: `badge ${u.active ? "badge-paid" : "badge-void"}`,
          text: u.active ? (u.must_change_password ? "Active (Rotate PW)" : "Active") : "Disabled",
        }),
      ]),
      el("td", { style: "font-size: 11.5px; color: var(--ui-ink-muted);", text: u.last_login_at ? u.last_login_at.slice(0, 16).replace("T", " ") : "Never" }),
      el("td", {}, [
        el("div", { class: "admin-row-actions" }, [
          el("button", {
            class: "btn btn-sm",
            type: "button",
            text: "Reset PW",
            onClick: () => openResetPassDialog(u),
          }),
          el("button", {
            class: `btn btn-sm ${u.active ? "btn-danger" : "btn-primary"}`,
            type: "button",
            text: u.active ? "Disable" : "Enable",
            onClick: async () => {
              try {
                await api.updateUser(u.id, { display_name: u.display_name, role: u.role, active: !u.active });
                toast(`${u.active ? "Disabled" : "Enabled"} ${u.username}`);
                openStaffManagementModal();
              } catch (err) {
                toast(err.message, true);
              }
            },
          }),
        ]),
      ]),
    ]);
  });

  openModal(
    "Staff Accounts & Roles (RBAC)",
    [
      el("div", { class: "table-wrap", style: "max-height: 260px; overflow-y: auto;" }, [
        el("table", { class: "data-table" }, [
          el("thead", {}, [
            el("tr", {}, [
              el("th", { text: "Username" }),
              el("th", { text: "Name" }),
              el("th", { text: "Role" }),
              el("th", { text: "Status" }),
              el("th", { text: "Last Login (UTC)" }),
              el("th", { text: "Actions" }),
            ]),
          ]),
          el("tbody", {}, rows),
        ]),
      ]),
      el("div", { style: "border-top: 1px solid var(--ui-border); padding-top: 10px; margin-top: 6px;" }, [
        el("div", { style: "font-weight: 700; font-size: 13px; margin-bottom: 6px;", text: "Add New Staff Account" }),
        el("div", { class: "form-grid" }, [
          el("div", {}, [el("label", { class: "label", text: "Username" }), newUserIn]),
          el("div", {}, [el("label", { class: "label", text: "Display Name" }), newNameIn]),
          el("div", {}, [el("label", { class: "label", text: "Role" }), newRoleSel]),
          el("div", {}, [el("label", { class: "label", text: "Temporary Password" }), newPassIn]),
        ]),
      ]),
    ],
    [
      el("button", { class: "btn", type: "button", text: "Close", onClick: closeModal }),
      el("button", { class: "btn btn-primary", type: "button", text: "+ Create Staff Account", onClick: addStaffUser }),
    ],
    { wide: true }
  );
}

async function openSecurityAuditModal() {
  if (!canManageCatalog()) {
    requireAdminAction(() => openSecurityAuditModal(), ["ADMIN", "MANAGER"]);
    return;
  }
  try {
    const res = await api.listSystemAudit(100);
    const events = res.events || [];
    const rows = events.length
      ? events.map((ev) =>
          el("tr", {}, [
            el("td", { style: "font-size: 11.5px; white-space: nowrap;", text: (ev.created_at || "").slice(0, 19).replace("T", " ") }),
            el("td", { style: "font-weight: 600;", text: `${ev.actor_username || "system"}${ev.actor_role ? ` (${ev.actor_role})` : ""}` }),
            el("td", {}, [el("span", { class: "badge badge-lane", text: ev.action })]),
            el("td", { style: "font-size: 12px;", text: ev.target_type ? `${ev.target_type}:${ev.target_id}` : ev.target_id || "—" }),
            el("td", { style: "font-size: 12px; color: var(--ui-ink-secondary);", text: ev.detail || "—" }),
          ])
        )
      : [el("tr", {}, [el("td", { colspan: "5", style: "color: var(--ui-ink-muted);", text: "No security audit events recorded yet." })])];

    openModal(
      "System Security & Operations Audit Log",
      [
        el("div", { class: "table-wrap", style: "max-height: 420px; overflow-y: auto;" }, [
          el("table", { class: "data-table" }, [
            el("thead", {}, [
              el("tr", {}, [
                el("th", { text: "Time (UTC)" }),
                el("th", { text: "Actor" }),
                el("th", { text: "Action" }),
                el("th", { text: "Target" }),
                el("th", { text: "Detail" }),
              ]),
            ]),
            el("tbody", {}, rows),
          ]),
        ]),
      ],
      [el("button", { class: "btn", type: "button", text: "Close", onClick: closeModal })],
      { wide: true }
    );
  } catch (err) {
    if (!handleAdminAuthError(err, () => openSecurityAuditModal())) {
      toast(`Failed to load security audit: ${err.message}`, true);
    }
  }
}

async function handleAdminLogout() {
  try {
    await api.adminLogout();
  } catch (_) {}
  setAdminToken("");
  state.admin.authenticated = false;
  state.admin.role = "";
  state.admin.display_name = "";
  state.admin.must_change_password = false;
  closeModal();
  renderHeaderAndBadges();
  renderCurrentView();
  toast("Signed out");
}

function handleAdminAuthError(err, retryFn) {
  if (err && err.status === 403 && err.code === "password_change_required") {
    state.admin.must_change_password = true;
    renderHeaderAndBadges();
    renderCurrentView();
    toast("Initial password must be changed before continuing", true);
    openChangePasswordModal({ forced: true, onSuccess: retryFn });
    return true;
  }
  if (err && err.status === 401) {
    setAdminToken("");
    state.admin.authenticated = false;
    state.admin.role = "";
    renderHeaderAndBadges();
    renderCurrentView();
    toast("Staff sign-in required", true);
    openAdminLoginModal(retryFn);
    return true;
  }
  return false;
}

function renderCatalogTable() {
  const bar = $("admin-status-bar");
  const addBtn = $("btn-add-product");
  const receiveBtn = $("btn-receive-stock");
  const importLbl = $("label-import-csv");
  const staffBtn = $("btn-manage-staff");
  const auditBtn = $("btn-security-audit");
  const offlinePayBtn = $("btn-offline-payments");
  const canEdit = canManageCatalog();
  const isAdmin = isAdminRole();

  if (addBtn) addBtn.classList.toggle("hidden", !canEdit);
  if (receiveBtn) receiveBtn.classList.toggle("hidden", !canEdit);
  if (importLbl) importLbl.classList.toggle("hidden", !canEdit);
  if (staffBtn) staffBtn.classList.toggle("hidden", !isAdmin);
  if (auditBtn) auditBtn.classList.toggle("hidden", !canEdit);
  if (offlinePayBtn) {
    offlinePayBtn.classList.toggle("hidden", !canEdit);
    const isOff = Boolean(state.paymentConfig && state.paymentConfig.offline_mode);
    offlinePayBtn.textContent = isOff ? "Offline Cash-Only: ON" : "Online Payments: ON";
    offlinePayBtn.classList.toggle("btn-danger", isOff);
  }

  const hiddenCount = state.allProducts.filter((p) => !p.active).length;
  if (bar) {
    bar.classList.toggle("unlocked", canEdit);
    if (canEdit) {
      const showHiddenCheck = el("input", {
        id: "toggle-show-hidden",
        type: "checkbox",
        checked: state.showHiddenProducts,
      });
      showHiddenCheck.addEventListener("change", (e) => {
        state.showHiddenProducts = e.target.checked;
        renderCatalogTable();
      });

      bar.replaceChildren(
        el("div", { class: "admin-bar-text" }, [
          el("span", { class: "badge badge-paid", text: `${state.admin.role}: ${state.admin.username}` }),
          el("span", {
            text: "Unlocked — add, edit text/price, receive stock batches, or import catalog CSV.",
          }),
        ]),
        el("div", { class: "admin-bar-actions" }, [
          hiddenCount > 0
            ? el("label", { class: "admin-toggle-label" }, [
                showHiddenCheck,
                `Show Archived (${hiddenCount})`,
              ])
            : null,
          isAdmin
            ? el("button", {
                class: "btn btn-sm btn-info",
                type: "button",
                text: "Manage Staff",
                onClick: () => openStaffManagementModal(),
              })
            : null,
          el("button", {
            class: "btn btn-sm",
            type: "button",
            text: "Change Password",
            onClick: () => openChangePasswordModal(),
          }),
          el("button", {
            id: "btn-admin-lock",
            class: "btn btn-sm btn-ghost",
            type: "button",
            text: "Sign Out",
            onClick: () => handleAdminLogout(),
          }),
        ])
      );
    } else if (state.admin.authenticated && state.admin.must_change_password) {
      bar.replaceChildren(
        el("div", { class: "admin-bar-text" }, [
          el("span", { class: "badge badge-warn", text: "Password Update Required" }),
          el("span", {
            text: "Set a strong personal password before editing catalog, settings, or staff accounts.",
          }),
        ]),
        el("div", { class: "admin-bar-actions" }, [
          el("button", {
            class: "btn btn-sm btn-primary",
            type: "button",
            text: "Set Strong Password",
            onClick: () => openChangePasswordModal({ forced: true }),
          }),
        ])
      );
    } else {
      bar.replaceChildren(
        el("div", { class: "admin-bar-text" }, [
          el("span", { class: "badge badge-lane", text: state.admin.authenticated ? `${state.admin.role} (Read-Only)` : "Read-Only" }),
          el("span", {
            text: "Sign in with a Manager or Admin account to add, edit product text/price, receive stock, or remove items.",
          }),
        ]),
        el("div", { class: "admin-bar-actions" }, [
          el("button", {
            id: "btn-admin-unlock",
            class: "btn btn-sm btn-primary",
            type: "button",
            text: state.admin.authenticated ? "Switch Admin" : "Admin",
            onClick: () => openAdminLoginModal(),
          }),
        ])
      );
    }
  }

  const tbody = $("catalog-table-body");
  const sym = state.settings.currency_symbol;
  const visible = state.allProducts.filter((p) => p.active || (canEdit && state.showHiddenProducts));

  if (!visible.length) {
    tbody.replaceChildren(
      el("tr", {}, [el("td", { colspan: "8", style: "color: var(--ui-ink-muted);", text: "No products in catalog." })])
    );
    return;
  }

  tbody.replaceChildren(
    ...visible.map((p) => {
      const holdMilli = Number(p.hold_milli || 0);
      const availMilli = holdMilli > 0 ? Math.max(0, p.stock_milli - holdMilli) : p.stock_milli;
      return el("tr", { class: p.active ? "" : "catalog-row-hidden" }, [
        el("td", { class: "sku-tag", text: p.sku }),
        el("td", { style: "font-weight: 600;", text: p.name }),
        el("td", { text: p.category }),
        el("td", { text: `${p.unit}${p.weighted ? " (scale)" : ""}` }),
        el("td", { class: "money", style: "font-weight: 700;", text: formatMoney(p.price_cents, sym) }),
        el("td", { class: "num" }, [
          el("div", { style: "display: flex; flex-direction: column; gap: 2px; align-items: flex-start;" }, [
            el("span", { text: `${formatMilli(p.stock_milli)} ${p.unit}` }),
            holdMilli > 0
              ? el("span", {
                  class: "stock-hold-pill num",
                  text: `Hold ${formatMilli(holdMilli)} · Avail ${formatMilli(availMilli)}`,
                })
              : null,
          ]),
        ]),
        el("td", {}, [
          el("span", {
            class: `badge ${p.active ? "badge-paid" : "badge-void"}`,
            text: p.active ? "Active" : "Archived",
          }),
        ]),
        el("td", {}, [
          canEdit
            ? el("div", { class: "admin-row-actions" }, [
                el("button", {
                  class: "btn btn-sm",
                  type: "button",
                  text: "Price",
                  title: "Quick edit unit price",
                  onClick: () => openQuickPriceModal(p),
                }),
                el("button", {
                  class: `btn btn-sm${holdMilli > 0 ? " btn-info" : ""}`,
                  type: "button",
                  text: holdMilli > 0 ? "Held" : "Hold",
                  title: "Hold or release stock for system vs actual count mismatch",
                  onClick: () => openStockHoldModal(p),
                }),
                el("button", {
                  class: "btn btn-sm",
                  type: "button",
                  text: "Edit",
                  title: "Edit product name, SKU, category, unit, price, and stock",
                  onClick: () => openProductModal(p),
                }),
                el("button", {
                  class: "btn btn-sm btn-danger",
                  type: "button",
                  text: "Remove",
                  title: "Remove or archive product",
                  onClick: () => openRemoveProductModal(p),
                }),
              ])
            : el("button", {
                class: "btn btn-sm btn-ghost",
                type: "button",
                text: "Admin",
                onClick: () => openAdminLoginModal(),
              }),
        ]),
      ]);
    })
  );
}

// Inventory — Hold / Quarantine stock when system and physical actual counts mismatch
function openStockHoldModal(product) {
  const curStockMilli = Number(product.stock_milli || 0);
  const curHoldMilli = Number(product.hold_milli || 0);
  const curAvailMilli = Math.max(0, curStockMilli - curHoldMilli);

  const actualCountInput = el("input", {
    class: "input num",
    type: "number",
    step: product.weighted ? "0.05" : "1",
    min: "0",
    max: (Math.max(0, curStockMilli) / 1000).toFixed(3),
    value: formatMilli(curAvailMilli),
    placeholder: "Enter physical actual count",
  });

  const holdQtyInput = el("input", {
    id: "stock-hold-qty-input",
    class: "input num",
    type: "number",
    step: product.weighted ? "0.05" : "1",
    min: "0",
    max: (Math.max(0, curStockMilli) / 1000).toFixed(3),
    value: formatMilli(curHoldMilli),
    style: "font-size: 1.15rem; font-weight: 700;",
  });

  const reasonInput = el("input", {
    id: "stock-hold-reason-input",
    class: "input",
    type: "text",
    maxlength: "200",
    placeholder: "System vs actual stock mismatch",
    value: curHoldMilli > 0 ? "System vs actual stock mismatch" : "",
  });

  const summaryBox = el("div", {
    style: "padding: 10px 12px; border-radius: var(--radius-sm); background: var(--ui-surface-subtle); border: 1px solid var(--ui-border); font-size: 12.5px; display: flex; justify-content: space-between; gap: 10px; flex-wrap: wrap;",
  });

  function refreshHoldSummary() {
    const holdM = Math.max(0, parseDecimalToMilli(holdQtyInput.value));
    const availM = Math.max(0, curStockMilli - holdM);
    summaryBox.replaceChildren(
      el("span", { text: `System: ${formatMilli(curStockMilli)} ${product.unit}` }),
      el("span", { style: "font-weight: 700; color: #92400e;", text: `Hold: ${formatMilli(holdM)} ${product.unit}` }),
      el("span", { style: "font-weight: 700; color: var(--ui-primary);", text: `Sellable: ${formatMilli(availM)} ${product.unit}` })
    );
  }

  actualCountInput.addEventListener("input", () => {
    const actualM = Math.max(0, parseDecimalToMilli(actualCountInput.value));
    const diffHold = Math.max(0, curStockMilli - actualM);
    holdQtyInput.value = formatMilli(diffHold);
    refreshHoldSummary();
  });

  holdQtyInput.addEventListener("input", () => {
    const holdM = Math.max(0, parseDecimalToMilli(holdQtyInput.value));
    actualCountInput.value = formatMilli(Math.max(0, curStockMilli - holdM));
    refreshHoldSummary();
  });

  const reasonPresets = [
    "System vs actual mismatch",
    "Damaged / quality check",
    "Reserved for wholesale",
    "Count verified — release hold",
  ];
  const presetChips = el(
    "div",
    { class: "quick-chips" },
    reasonPresets.map((txt) =>
      el("button", {
        class: "btn btn-sm",
        type: "button",
        text: txt,
        onClick: () => {
          reasonInput.value = txt;
        },
      })
    )
  );

  async function saveHold(overrideMilli = null) {
    const holdM = overrideMilli !== null ? overrideMilli : Math.max(0, parseDecimalToMilli(holdQtyInput.value));
    const reason = reasonInput.value.trim() || (holdM === 0 ? "Stock hold released after count check" : "System vs actual stock mismatch");
    if (holdM > curStockMilli && curStockMilli >= 0) {
      toast(`Hold quantity cannot exceed system stock (${formatMilli(curStockMilli)} ${product.unit})`, true);
      return;
    }
    try {
      const updated = await api.setProductHold(product.id, { hold_milli: holdM, reason });
      closeModal();
      toast(
        updated.hold_milli > 0
          ? `Held ${formatMilli(updated.hold_milli)} ${updated.unit} of ${updated.name}`
          : `Released stock hold on ${updated.name}`
      );
      await syncAll();
    } catch (err) {
      if (!handleAdminAuthError(err)) {
        toast(err.message, true);
      }
    }
  }

  refreshHoldSummary();

  const actions = [
    curHoldMilli > 0
      ? el("button", {
          class: "btn btn-sm",
          type: "button",
          text: "Release Hold (0)",
          onClick: () => saveHold(0),
        })
      : null,
    el("button", {
      class: "btn btn-primary",
      type: "button",
      text: "Save Stock Hold",
      onClick: () => saveHold(null),
    }),
  ].filter(Boolean);

  openModal(
    `Stock Hold — ${product.name}`,
    [
      summaryBox,
      el("div", { class: "form-grid" }, [
        el("div", {}, [
          el("label", { class: "label", text: `Actual Physical Count (${product.unit})` }),
          actualCountInput,
        ]),
        el("div", {}, [
          el("label", { class: "label", text: `Hold Quantity (${product.unit})` }),
          holdQtyInput,
        ]),
      ]),
      el("div", {}, [el("label", { class: "label", text: "Reason (Logged to Stock Audit)" }), reasonInput]),
      presetChips,
    ],
    actions
  );
  actualCountInput.focus();
  actualCountInput.select();
}

function openQuickPriceModal(product) {
  const sym = state.settings.currency_symbol;
  const priceInput = el("input", {
    id: "quick-price-input",
    class: "input num",
    type: "number",
    step: "0.01",
    min: "0",
    value: (product.price_cents / 100).toFixed(2),
    style: "font-size: 1.35rem; font-weight: 800;",
  });

  async function savePrice() {
    const newPriceCents = parseDecimalToCents(priceInput.value);
    const payload = {
      sku: product.sku,
      name: product.name,
      category: product.category,
      unit: product.unit,
      price_cents: newPriceCents,
      cost_cents: product.cost_cents || 0,
      weighted: product.weighted,
      stock_milli: product.stock_milli,
      low_stock_milli: product.low_stock_milli,
      reorder_qty_milli: product.reorder_qty_milli || 0,
      pack_unit: product.pack_unit || "",
      pack_size_milli: product.pack_size_milli || 0,
      active: product.active,
    };
    try {
      await api.updateProduct(product.id, payload);
      closeModal();
      toast(`Updated ${product.name} price to ${formatMoney(newPriceCents, sym)}/${product.unit}`);
      await syncAll();
    } catch (err) {
      if (!handleAdminAuthError(err, () => openQuickPriceModal(product))) {
        toast(err.message, true);
      }
    }
  }

  priceInput.addEventListener("keydown", (e) => {
    if (e.key === "Enter") {
      e.preventDefault();
      savePrice();
    }
  });

  openModal(
    `Quick Edit Price — ${product.sku}`,
    [
      el("div", { style: "font-size: 14px; font-weight: 600;", text: `${product.name} (${product.category})` }),
      el("div", {}, [
        el("label", { class: "label", for: "quick-price-input", text: `New Price per ${product.unit} (${sym})` }),
        priceInput,
      ]),
    ],
    [
      el("button", { class: "btn", type: "button", text: "Cancel", onClick: closeModal }),
      el("button", { class: "btn btn-primary", type: "button", text: "Save Price", onClick: savePrice }),
    ]
  );
  priceInput.focus();
  priceInput.select();
}

function openRemoveProductModal(product) {
  openModal(
    `Remove Product — ${product.sku}`,
    [
      el("p", {
        style: "margin: 0; font-size: 14px;",
        text: `Remove "${product.name}" (${product.sku}) from the active POS and Android Preorder catalog?`,
      }),
      el("p", {
        style: "margin: 0; font-size: 12.5px; color: var(--ui-ink-muted);",
        text: "Unused items are deleted permanently. Items already referenced by past receipts are safely archived so sales history and Z-Reports stay intact.",
      }),
    ],
    [
      el("button", { class: "btn", type: "button", text: "Cancel", onClick: closeModal }),
      el("button", {
        id: "btn-confirm-remove-product",
        class: "btn btn-danger",
        type: "button",
        text: "Confirm Remove",
        onClick: async () => {
          try {
            const res = await api.deleteProduct(product.id);
            closeModal();
            toast(res.message || `Removed ${product.name}`);
            await syncAll();
          } catch (err) {
            if (!handleAdminAuthError(err, () => openRemoveProductModal(product))) {
              toast(err.message, true);
            }
          }
        },
      }),
    ]
  );
}

function openProductModal(existing = null) {
  const f = {
    sku: el("input", { id: "prod-sku", class: "input", value: existing?.sku || "", placeholder: "e.g. VEG-CAR" }),
    name: el("input", { id: "prod-name", class: "input", value: existing?.name || "", placeholder: "e.g. Fresh Carrots" }),
    category: el("input", { id: "prod-category", class: "input", value: existing?.category || "Vegetables" }),
    unit: el("input", { id: "prod-unit", class: "input", value: existing?.unit || "kg" }),
    price: el("input", { id: "prod-price", class: "input num", type: "number", step: "0.01", min: "0", value: existing ? (existing.price_cents / 100).toFixed(2) : "0.00" }),
    cost: el("input", { id: "prod-cost", class: "input num", type: "number", step: "0.01", min: "0", value: existing ? ((existing.cost_cents || 0) / 100).toFixed(2) : "0.00" }),
    stock: el("input", { id: "prod-stock", class: "input num", type: "number", step: "0.1", value: existing ? formatMilli(existing.stock_milli) : "50" }),
    low: el("input", { id: "prod-low", class: "input num", type: "number", step: "0.1", min: "0", value: existing ? formatMilli(existing.low_stock_milli) : "5" }),
    reorder: el("input", { id: "prod-reorder", class: "input num", type: "number", step: "0.1", min: "0", value: existing ? formatMilli(existing.reorder_qty_milli || 0) : "0" }),
    packUnit: el("input", { id: "prod-pack-unit", class: "input", value: existing?.pack_unit || "", placeholder: "e.g. sack, crate" }),
    packSize: el("input", { id: "prod-pack-size", class: "input num", type: "number", step: "0.1", min: "0", value: existing ? formatMilli(existing.pack_size_milli || 0) : "0" }),
    weighted: el("input", { type: "checkbox", checked: existing ? existing.weighted : true }),
    active: el("input", { type: "checkbox", checked: existing ? existing.active : true }),
  };

  openModal(
    existing ? `Edit Product — ${existing.sku}` : "Add Agricultural Product",
    [
      el("div", { class: "modal-section-label", text: "Product Text & Identity" }),
      el("div", { class: "form-grid" }, [
        el("div", {}, [el("label", { class: "label", for: "prod-sku", text: "SKU / Barcode" }), f.sku]),
        el("div", {}, [el("label", { class: "label", for: "prod-name", text: "Product Name" }), f.name]),
        el("div", {}, [el("label", { class: "label", for: "prod-category", text: "Category" }), f.category]),
        el("div", {}, [el("label", { class: "label", for: "prod-unit", text: "Base Unit (kg, pc, tray)" }), f.unit]),
      ]),
      el("div", { class: "modal-section-label", text: "Pricing, Cost & Stock Control" }),
      el("div", { class: "form-grid" }, [
        el("div", {}, [el("label", { class: "label", for: "prod-price", text: `Sell Price / unit (${state.settings.currency_symbol})` }), f.price]),
        el("div", {}, [el("label", { class: "label", for: "prod-cost", text: `Unit Cost / COGS (${state.settings.currency_symbol})` }), f.cost]),
        el("div", {}, [el("label", { class: "label", for: "prod-stock", text: "Stock on hand" }), f.stock]),
        el("div", {}, [el("label", { class: "label", for: "prod-low", text: "Low-stock threshold" }), f.low]),
        el("div", {}, [el("label", { class: "label", for: "prod-reorder", text: "Suggested reorder qty" }), f.reorder]),
        el("div", {}, [el("label", { class: "label", for: "prod-pack-unit", text: "Bulk Pack Unit (e.g. sack)" }), f.packUnit]),
        el("div", {}, [el("label", { class: "label", for: "prod-pack-size", text: "Base units per bulk pack" }), f.packSize]),
      ]),
      el("div", { class: "pill-row" }, [
        el("label", { style: "display: inline-flex; align-items: center; gap: 6px; font-size: 14px;" }, [f.weighted, "Weighted produce (allow decimals)"]),
        el("label", { style: "display: inline-flex; align-items: center; gap: 6px; font-size: 14px;" }, [f.active, "Active on POS & Preorder"]),
      ]),
    ],
    [
      el("button", { class: "btn", type: "button", text: "Cancel", onClick: closeModal }),
      el("button", {
        id: "btn-save-product",
        class: "btn btn-primary",
        type: "button",
        text: existing ? "Save Changes" : "Create Product",
        onClick: async () => {
          const payload = {
            sku: f.sku.value.trim(),
            name: f.name.value.trim(),
            category: f.category.value.trim(),
            unit: f.unit.value.trim(),
            price_cents: parseDecimalToCents(f.price.value),
            cost_cents: parseDecimalToCents(f.cost.value),
            weighted: f.weighted.checked,
            stock_milli: Math.round((Number(f.stock.value) || 0) * 1000),
            low_stock_milli: Math.max(0, Math.round((Number(f.low.value) || 0) * 1000)),
            reorder_qty_milli: Math.max(0, Math.round((Number(f.reorder.value) || 0) * 1000)),
            pack_unit: f.packUnit.value.trim(),
            pack_size_milli: Math.max(0, Math.round((Number(f.packSize.value) || 0) * 1000)),
            active: f.active.checked,
          };
          try {
            if (existing) await api.updateProduct(existing.id, payload);
            else await api.createProduct(payload);
            closeModal();
            toast(`Saved ${payload.name}`);
            await syncAll();
          } catch (err) {
            if (!handleAdminAuthError(err, () => openProductModal(existing))) {
              toast(err.message, true);
            }
          }
        },
      }),
    ]
  );
  f.name.focus();
}

// ==========================================================================
// Admin — Multi-Item Batch Stock Acceptance, Movement Log & DB Verification
// ==========================================================================
function openReceiveStockModal() {
  const batchRequestKey = `rcv-${makeIdempotencyKey()}`;
  const entries = new Map(); // product_id -> raw numeric string
  let mode = "ADD";
  let filterText = "";

  const modeSelect = el("select", { id: "batch-stock-mode", class: "select" }, [
    el("option", { value: "ADD", text: "Receive Delivery (+ Add to current stock)" }),
    el("option", { value: "SET", text: "Physical Stocktake (Set exact stock count)" }),
  ]);
  const supplierInput = el("input", {
    id: "batch-stock-supplier",
    class: "input",
    type: "text",
    maxlength: "100",
    placeholder: "Farm / Supplier (e.g. Benguet Coop)",
  });
  const refInput = el("input", {
    id: "batch-stock-ref",
    class: "input",
    type: "text",
    maxlength: "48",
    placeholder: "Delivery Slip / Ref (auto if blank)",
  });
  const notesInput = el("input", {
    id: "batch-stock-notes",
    class: "input",
    type: "text",
    maxlength: "240",
    placeholder: "Notes (e.g. Morning Truck #1, fresh crates)",
  });
  const filterInput = el("input", {
    id: "batch-stock-filter",
    class: "input",
    type: "search",
    placeholder: "Filter products by SKU, name, or category...",
  });
  const summaryEl = el("div", {
    style: "font-size: 12.5px; font-weight: 600; color: var(--ui-ink-secondary);",
    text: "Enter quantities for one or more products below.",
  });
  const tbody = el("tbody", {});

  function collectValidItems() {
    const items = [];
    for (const [productId, rawVal] of entries.entries()) {
      const trimmed = String(rawVal || "").trim();
      if (!trimmed) continue;
      const num = Number(trimmed);
      if (!Number.isFinite(num)) continue;
      const milli = Math.round(num * 1000);
      if (mode === "ADD" && milli <= 0) continue;
      if (mode === "SET" && milli < 0) continue;
      items.push({ product_id: productId, mode, qty_milli: milli });
    }
    return items;
  }

  function updateSummary() {
    const count = collectValidItems().length;
    summaryEl.textContent =
      count > 0
        ? `${count} product${count === 1 ? "" : "s"} queued in this ${mode === "ADD" ? "stock delivery" : "stocktake"} batch.`
        : "Enter quantities for one or more products below.";
  }

  function renderRows() {
    const q = filterText.trim().toLowerCase();
    const list = state.products.filter((p) => {
      if (!q) return true;
      return p.name.toLowerCase().includes(q) || p.sku.toLowerCase().includes(q) || p.category.toLowerCase().includes(q);
    });

    tbody.replaceChildren(
      ...list.map((p) => {
        const currentVal = entries.get(p.id) || "";
        const previewCell = el("td", { class: "num" });

        const refreshPreview = (raw) => {
          const trimmed = String(raw || "").trim();
          if (!trimmed || !Number.isFinite(Number(trimmed))) {
            previewCell.textContent = `${formatMilli(p.stock_milli)} ${p.unit}`;
            previewCell.className = "num";
            return;
          }
          const milli = Math.round(Number(trimmed) * 1000);
          if ((mode === "ADD" && milli <= 0) || (mode === "SET" && milli < 0)) {
            previewCell.textContent = "Invalid";
            previewCell.className = "num";
            return;
          }
          const next = mode === "ADD" ? p.stock_milli + milli : milli;
          previewCell.textContent = `${formatMilli(next)} ${p.unit}`;
          previewCell.className = "num batch-preview-changed";
        };
        refreshPreview(currentVal);

        const qtyInput = el("input", {
          class: "batch-qty-input num",
          type: "number",
          min: mode === "SET" ? "0" : p.weighted ? "0.05" : "1",
          step: p.weighted ? "0.1" : "1",
          value: currentVal,
          placeholder: mode === "ADD" ? `+${p.unit}` : p.unit,
          "data-batch-sku": p.sku,
        });
        qtyInput.addEventListener("input", (e) => {
          entries.set(p.id, e.target.value);
          refreshPreview(e.target.value);
          updateSummary();
        });

        return el("tr", {}, [
          el("td", { class: "sku-tag", text: p.sku }),
          el("td", { style: "font-weight: 600;", text: p.name }),
          el("td", { class: "num", text: `${formatMilli(p.stock_milli)} ${p.unit}` }),
          el("td", {}, [qtyInput]),
          previewCell,
        ]);
      })
    );
    updateSummary();
  }

  modeSelect.addEventListener("change", (e) => {
    mode = e.target.value;
    renderRows();
  });
  filterInput.addEventListener("input", (e) => {
    filterText = e.target.value;
    renderRows();
  });

  renderRows();

  openModal(
    "Receive Stock / Multi-Item Acceptance",
    [
      el("div", { class: "form-grid" }, [
        el("div", {}, [el("label", { class: "label", for: "batch-stock-mode", text: "Stock Entry Mode" }), modeSelect]),
        el("div", {}, [el("label", { class: "label", for: "batch-stock-supplier", text: "Supplier / Farm Source" }), supplierInput]),
        el("div", {}, [el("label", { class: "label", for: "batch-stock-ref", text: "Batch / Delivery Slip Ref" }), refInput]),
        el("div", {}, [el("label", { class: "label", for: "batch-stock-notes", text: "Notes" }), notesInput]),
      ]),
      filterInput,
      el("div", { class: "batch-stock-table-wrap" }, [
        el("table", { class: "data-table" }, [
          el("thead", {}, [
            el("tr", {}, [
              el("th", { text: "SKU" }),
              el("th", { text: "Product" }),
              el("th", { text: "Current Stock" }),
              el("th", { text: "Accept Qty" }),
              el("th", { text: "New Stock" }),
            ]),
          ]),
          tbody,
        ]),
      ]),
      summaryEl,
    ],
    [
      el("button", { class: "btn", type: "button", text: "Cancel", onClick: closeModal }),
      el("button", {
        id: "btn-submit-stock-batch",
        class: "btn btn-primary",
        type: "button",
        text: "Accept Stock Batch",
        onClick: async () => {
          const items = collectValidItems();
          if (!items.length) {
            toast("Enter at least one valid product quantity to accept", true);
            return;
          }
          try {
            const res = await api.receiveStockBatch({
              client_request_id: batchRequestKey,
              batch_ref: refInput.value.trim(),
              supplier: supplierInput.value.trim(),
              notes: notesInput.value.trim(),
              actor: state.admin.username || "admin",
              items,
            });
            closeModal();
            toast(`Accepted ${res.batch_ref}: updated ${res.item_count} product(s)`);
            await syncAll();
          } catch (err) {
            if (!handleAdminAuthError(err, () => openReceiveStockModal())) {
              toast(err.message, true);
            }
          }
        },
      }),
    ],
    { wide: true }
  );
}

async function openStockLogModal() {
  try {
    const data = await api.listStockMovements(50);
    const moves = data.movements || [];
    openModal(
      "Stock Acceptance & Adjustment Log",
      [
        moves.length
          ? el("div", { class: "batch-stock-table-wrap" }, [
              el("table", { class: "data-table" }, [
                el("thead", {}, [
                  el("tr", {}, [
                    el("th", { text: "Batch / Supplier" }),
                    el("th", { text: "Product" }),
                    el("th", { text: "Mode" }),
                    el("th", { text: "Change" }),
                    el("th", { text: "After" }),
                    el("th", { text: "Time" }),
                  ]),
                ]),
                el(
                  "tbody",
                  {},
                  moves.map((m) => {
                    const sign = m.delta_milli > 0 ? "+" : "";
                    return el("tr", {}, [
                      el("td", { text: m.supplier ? `${m.batch_ref} • ${m.supplier}` : m.batch_ref }),
                      el("td", { text: `${m.sku} — ${m.product_name}` }),
                      el("td", {}, [el("span", { class: "badge badge-lane", text: m.mode })]),
                      el("td", { class: "num", style: "font-weight: 700;", text: `${sign}${formatMilli(m.delta_milli)} ${m.unit}` }),
                      el("td", { class: "num", text: `${formatMilli(m.after_milli)} ${m.unit}` }),
                      el("td", { class: "num", style: "font-size: 11.5px; color: var(--ui-ink-muted);", text: new Date(m.created_at).toLocaleString() }),
                    ]);
                  })
                ),
              ]),
            ])
          : el("p", { style: "margin: 0; color: var(--ui-ink-muted);", text: "No batch stock receiving records yet." }),
      ],
      [el("button", { class: "btn btn-primary", type: "button", text: "Close", onClick: closeModal })],
      { wide: true }
    );
  } catch (err) {
    toast(err.message, true);
  }
}

async function handleVerifyDB() {
  try {
    const rep = await api.verifyDB();
    const kb = (n) => `${(Number(n || 0) / 1024).toFixed(1)} KB`;
    openModal(
      "SQLite Durability & Integrity Verification",
      [
        el("div", { class: "pill-row" }, [
          el("span", {
            class: `badge ${rep.ok ? "badge-paid" : "badge-void"}`,
            text: rep.ok ? "DATABASE HEALTHY (OK)" : "ISSUES DETECTED",
          }),
          el("span", { style: "font-size: 12px; color: var(--ui-ink-muted);", text: `Checked ${new Date(rep.checked_at_utc).toLocaleTimeString()}` }),
        ]),
        el("div", { class: "db-health-grid" }, [
          el("div", { class: "db-health-item" }, [
            el("div", { class: "db-health-label", text: "Integrity Check" }),
            el("div", { class: "db-health-val", text: String(rep.integrity_check || "").toUpperCase() }),
          ]),
          el("div", { class: "db-health-item" }, [
            el("div", { class: "db-health-label", text: "Foreign Keys" }),
            el("div", { class: "db-health-val num", text: `${rep.foreign_key_issues} issues` }),
          ]),
          el("div", { class: "db-health-item" }, [
            el("div", { class: "db-health-label", text: "Journal / Sync" }),
            el("div", { class: "db-health-val", text: `${String(rep.journal_mode || "").toUpperCase()} • sync=${rep.synchronous_mode}` }),
          ]),
          el("div", { class: "db-health-item" }, [
            el("div", { class: "db-health-label", text: "Schema Version" }),
            el("div", { class: "db-health-val num", text: `v${rep.schema_version}` }),
          ]),
          el("div", { class: "db-health-item" }, [
            el("div", { class: "db-health-label", text: "DB / WAL Size" }),
            el("div", { class: "db-health-val num", text: `${kb(rep.db_size_bytes)} / ${kb(rep.wal_size_bytes)}` }),
          ]),
          el("div", { class: "db-health-item" }, [
            el("div", { class: "db-health-label", text: "Auto-Backups (7d)" }),
            el("div", { class: "db-health-val num", text: rep.latest_auto_backup ? `${rep.auto_backup_count} (${rep.latest_auto_backup})` : `${rep.auto_backup_count}` }),
          ]),
        ]),
        rep.warnings && rep.warnings.length
          ? el("p", { style: "margin: 0; color: var(--ui-danger); font-size: 13px;", text: `Warnings: ${rep.warnings.join("; ")}` })
          : el("p", { style: "margin: 0; color: var(--ui-ink-muted); font-size: 12.5px;", text: "WAL + synchronous=FULL + foreign_keys=ON and automatic daily local backups are active." }),
      ],
      [el("button", { class: "btn btn-primary", type: "button", text: "Done", onClick: closeModal })]
    );
  } catch (err) {
    if (!handleAdminAuthError(err, () => handleVerifyDB())) {
      toast(err.message, true);
    }
  }
}

// ==========================================================================
// Phase 4 — Agricultural Procurement, Lots, Wastage, Stocktake & Business Reports
// ==========================================================================
async function openSuppliersPOModal() {
  try {
    const [supRes, poRes] = await Promise.all([api.listSuppliers(true), api.listPurchaseOrders({ limit: 50 })]);
    const suppliers = supRes.suppliers || [];
    const pos = poRes.purchase_orders || [];
    const sym = state.settings.currency_symbol;

    const codeIn = el("input", { class: "input", placeholder: "Code (optional, e.g. SUP-BENGUET)" });
    const nameIn = el("input", { class: "input", placeholder: "Farm / Supplier Name *" });
    const contactIn = el("input", { class: "input", placeholder: "Contact Person" });
    const phoneIn = el("input", { class: "input", placeholder: "Phone" });

    const addSupRow = el("div", { class: "form-grid", style: "margin-bottom: 10px;" }, [
      el("div", {}, [el("label", { class: "label", text: "Supplier Code" }), codeIn]),
      el("div", {}, [el("label", { class: "label", text: "Supplier Name" }), nameIn]),
      el("div", {}, [el("label", { class: "label", text: "Contact" }), contactIn]),
      el("div", {}, [el("label", { class: "label", text: "Phone" }), phoneIn]),
    ]);

    const supTable = suppliers.length
      ? el("table", { class: "data-table" }, [
          el("thead", {}, [el("tr", {}, [el("th", { text: "Code" }), el("th", { text: "Supplier" }), el("th", { text: "Contact / Phone" })])]),
          el(
            "tbody",
            {},
            suppliers.map((s) =>
              el("tr", {}, [
                el("td", { class: "sku-tag", text: s.code }),
                el("td", { style: "font-weight: 600;", text: s.name }),
                el("td", { text: [s.contact_name, s.phone].filter(Boolean).join(" • ") || "—" }),
              ])
            )
          ),
        ])
      : el("p", { style: "margin: 0; font-size: 13px; color: var(--ui-ink-muted);", text: "No suppliers yet. Add your first farm/coop supplier above." });

    const poTable = pos.length
      ? el("table", { class: "data-table" }, [
          el("thead", {}, [
            el("tr", {}, [
              el("th", { text: "PO #" }),
              el("th", { text: "Supplier" }),
              el("th", { text: "Status" }),
              el("th", { text: "Ordered / Received" }),
              el("th", { text: "Actions" }),
            ]),
          ]),
          el(
            "tbody",
            {},
            pos.map((po) =>
              el("tr", {}, [
                el("td", { class: "sku-tag", text: po.po_number }),
                el("td", { text: po.supplier_name }),
                el("td", {}, [
                  el("span", {
                    class: `badge ${po.status === "RECEIVED" ? "badge-paid" : po.status === "CANCELLED" ? "badge-void" : "badge-warn"}`,
                    text: po.status,
                  }),
                ]),
                el("td", {
                  class: "money",
                  text: `${formatMoney(po.total_cost_cents, sym)} / ${formatMoney(po.received_cost_cents, sym)}`,
                }),
                el("td", {}, [
                  po.status === "ORDERED" || po.status === "PARTIAL"
                    ? el("div", { class: "pill-row" }, [
                        el("button", {
                          class: "btn btn-sm btn-primary",
                          type: "button",
                          text: "Receive",
                          onClick: () => openReceivePOModal(po),
                        }),
                        po.status === "ORDERED"
                          ? el("button", {
                              class: "btn btn-sm btn-danger",
                              type: "button",
                              text: "Cancel",
                              onClick: async () => {
                                try {
                                  await api.cancelPurchaseOrder(po.id);
                                  toast(`Cancelled ${po.po_number}`);
                                  openSuppliersPOModal();
                                } catch (err) {
                                  if (!handleAdminAuthError(err)) toast(err.message, true);
                                }
                              },
                            })
                          : null,
                      ])
                    : el("span", { style: "font-size: 12px; color: var(--ui-ink-muted);", text: po.received_at ? po.received_at.slice(0, 10) : "—" }),
                ]),
              ])
            )
          ),
        ])
      : el("p", { style: "margin: 0; font-size: 13px; color: var(--ui-ink-muted);", text: "No purchase orders created yet." });

    openModal(
      "Suppliers & Purchase Orders",
      [
        el("div", { class: "modal-section-label", text: "Add Farm / Cooperative Supplier" }),
        addSupRow,
        el("div", { class: "pill-row", style: "margin-bottom: 12px;" }, [
          el("button", {
            class: "btn btn-sm btn-primary",
            type: "button",
            text: "+ Save Supplier",
            onClick: async () => {
              if (!nameIn.value.trim()) {
                toast("Supplier name is required", true);
                return;
              }
              try {
                await api.createSupplier({
                  code: codeIn.value.trim(),
                  name: nameIn.value.trim(),
                  contact_name: contactIn.value.trim(),
                  phone: phoneIn.value.trim(),
                });
                toast(`Added supplier ${nameIn.value.trim()}`);
                openSuppliersPOModal();
              } catch (err) {
                if (!handleAdminAuthError(err)) toast(err.message, true);
              }
            },
          }),
          el("button", {
            class: "btn btn-sm btn-info",
            type: "button",
            text: "+ Create Purchase Order",
            onClick: () => openCreatePOModal(suppliers),
          }),
          el("a", { class: "btn btn-sm", href: "/api/v1/interop/purchases.csv", text: "Export Purchases CSV" }),
        ]),
        el("div", { class: "modal-section-label", text: `Purchase Orders (${pos.length})` }),
        el("div", { class: "table-wrap", style: "max-height: 220px; overflow-y: auto;" }, [poTable]),
        el("div", { class: "modal-section-label", text: `Registered Suppliers (${suppliers.length})` }),
        el("div", { class: "table-wrap", style: "max-height: 160px; overflow-y: auto;" }, [supTable]),
      ],
      [el("button", { class: "btn", type: "button", text: "Close", onClick: closeModal })]
    );
  } catch (err) {
    if (!handleAdminAuthError(err, () => openSuppliersPOModal())) toast(err.message, true);
  }
}

function openCreatePOModal(suppliers) {
  if (!suppliers || !suppliers.length) {
    toast("Add a supplier first before creating a Purchase Order", true);
    return;
  }
  const supSel = el(
    "select",
    { class: "select" },
    suppliers.filter((s) => s.active).map((s) => el("option", { value: String(s.id), text: `${s.name} (${s.code})` }))
  );
  const expIn = el("input", { class: "input", type: "date", value: todayLocalISO() });
  const prodSel = el(
    "select",
    { class: "select" },
    state.allProducts.map((p) =>
      el("option", {
        value: String(p.id),
        text: `${p.sku} — ${p.name} (${p.unit}${p.pack_size_milli > 0 ? `, 1 ${p.pack_unit || "pack"}=${formatMilli(p.pack_size_milli)} ${p.unit}` : ""})`,
      })
    )
  );
  const qtyIn = el("input", { class: "input num", type: "number", step: "0.1", min: "0", value: "25" });
  const packIn = el("input", { class: "input num", type: "number", step: "1", min: "0", value: "0", placeholder: "Optional pack count" });
  const costIn = el("input", { class: "input num", type: "number", step: "0.01", min: "0", value: "0.00" });
  const lotIn = el("input", { class: "input", placeholder: "Optional lot code" });
  const expiryIn = el("input", { class: "input", type: "date" });
  const notesIn = el("input", { class: "input", placeholder: "Delivery / farm batch notes" });

  function syncProdDefaults() {
    const p = state.allProducts.find((x) => String(x.id) === prodSel.value);
    if (p) costIn.value = ((p.cost_cents || 0) / 100).toFixed(2);
  }
  prodSel.addEventListener("change", syncProdDefaults);
  syncProdDefaults();

  openModal(
    "Create Purchase Order",
    [
      el("div", { class: "form-grid" }, [
        el("div", {}, [el("label", { class: "label", text: "Supplier" }), supSel]),
        el("div", {}, [el("label", { class: "label", text: "Expected Delivery Date" }), expIn]),
        el("div", { style: "grid-column: 1 / -1;" }, [el("label", { class: "label", text: "Agricultural Product" }), prodSel]),
        el("div", {}, [el("label", { class: "label", text: "Order Qty (base units)" }), qtyIn]),
        el("div", {}, [el("label", { class: "label", text: "OR Bulk Pack Count" }), packIn]),
        el("div", {}, [el("label", { class: "label", text: `Unit Cost (${state.settings.currency_symbol})` }), costIn]),
        el("div", {}, [el("label", { class: "label", text: "Lot / Harvest Batch Code" }), lotIn]),
        el("div", {}, [el("label", { class: "label", text: "Expiry / Best-Before Date" }), expiryIn]),
        el("div", { style: "grid-column: 1 / -1;" }, [el("label", { class: "label", text: "Notes" }), notesIn]),
      ]),
    ],
    [
      el("button", { class: "btn", type: "button", text: "Back", onClick: () => openSuppliersPOModal() }),
      el("button", {
        class: "btn btn-primary",
        type: "button",
        text: "Create Purchase Order",
        onClick: async () => {
          const packs = Math.trunc(Number(packIn.value) || 0);
          const qtyMilli = packs > 0 ? 0 : Math.round((Number(qtyIn.value) || 0) * 1000);
          try {
            const po = await api.createPurchaseOrder({
              supplier_id: Number(supSel.value),
              expected_date: expIn.value,
              notes: notesIn.value.trim(),
              items: [
                {
                  product_id: Number(prodSel.value),
                  ordered_qty_milli: qtyMilli,
                  pack_count: packs,
                  unit_cost_cents: parseDecimalToCents(costIn.value),
                  lot_code: lotIn.value.trim(),
                  expiry_date: expiryIn.value,
                },
              ],
            });
            toast(`Created ${po.po_number}`);
            openSuppliersPOModal();
          } catch (err) {
            if (!handleAdminAuthError(err)) toast(err.message, true);
          }
        },
      }),
    ]
  );
}

function openReceivePOModal(po) {
  const rows = (po.items || []).map((it) => {
    const rem = Math.max(0, it.ordered_qty_milli - it.received_qty_milli);
    return {
      po_item_id: it.id,
      sku: it.sku,
      name: it.product_name,
      unit: it.unit,
      qtyIn: el("input", { class: "input num", type: "number", step: "0.1", min: "0", value: formatMilli(rem || it.ordered_qty_milli), style: "width: 90px;" }),
      costIn: el("input", { class: "input num", type: "number", step: "0.01", min: "0", value: (it.unit_cost_cents / 100).toFixed(2), style: "width: 95px;" }),
      lotIn: el("input", { class: "input", value: it.lot_code || "", placeholder: "Auto LOT", style: "width: 120px;" }),
      expIn: el("input", { class: "input", type: "date", value: it.expiry_date || "", style: "width: 140px;" }),
    };
  });
  const notesIn = el("input", { class: "input", placeholder: "Receiving / quality inspection notes" });

  openModal(
    `Receive Purchase Order — ${po.po_number}`,
    [
      el("p", { style: "margin: 0; font-size: 13px; color: var(--ui-ink-secondary);", text: `Supplier: ${po.supplier_name}. Receiving updates product stock, recalculates weighted moving-average unit cost, and creates traceable harvest lots.` }),
      el("div", { class: "table-wrap" }, [
        el("table", { class: "data-table" }, [
          el("thead", {}, [
            el("tr", {}, [
              el("th", { text: "Product" }),
              el("th", { text: "Recv Qty" }),
              el("th", { text: "Unit Cost" }),
              el("th", { text: "Lot Code" }),
              el("th", { text: "Expiry" }),
            ]),
          ]),
          el(
            "tbody",
            {},
            rows.map((r) =>
              el("tr", {}, [
                el("td", { text: `${r.sku} — ${r.name} (${r.unit})` }),
                el("td", {}, [r.qtyIn]),
                el("td", {}, [r.costIn]),
                el("td", {}, [r.lotIn]),
                el("td", {}, [r.expIn]),
              ])
            )
          ),
        ]),
      ]),
      el("div", {}, [el("label", { class: "label", text: "Receiving Notes" }), notesIn]),
    ],
    [
      el("button", { class: "btn", type: "button", text: "Back", onClick: () => openSuppliersPOModal() }),
      el("button", {
        class: "btn btn-primary",
        type: "button",
        text: "Confirm Stock Acceptance",
        onClick: async () => {
          const items = rows
            .map((r) => ({
              po_item_id: r.po_item_id,
              received_qty_milli: Math.round((Number(r.qtyIn.value) || 0) * 1000),
              unit_cost_cents: parseDecimalToCents(r.costIn.value),
              lot_code: r.lotIn.value.trim(),
              expiry_date: r.expIn.value,
            }))
            .filter((x) => x.received_qty_milli > 0);
          if (!items.length) {
            toast("Enter a positive received quantity", true);
            return;
          }
          try {
            const updated = await api.receivePurchaseOrder(po.id, { notes: notesIn.value.trim(), items });
            toast(`Received ${updated.po_number} (${updated.status})`);
            await syncAll();
            openSuppliersPOModal();
          } catch (err) {
            if (!handleAdminAuthError(err)) toast(err.message, true);
          }
        },
      }),
    ]
  );
}

async function openLotsModal(expiringOnly = false) {
  try {
    const res = await api.listInventoryLots(expiringOnly ? { status: "ACTIVE", expiring_days: 7 } : { status: "ACTIVE" });
    const lots = res.lots || [];
    const sym = state.settings.currency_symbol;
    const today = todayLocalISO();

    const table = lots.length
      ? el("table", { class: "data-table" }, [
          el("thead", {}, [
            el("tr", {}, [
              el("th", { text: "Lot Code" }),
              el("th", { text: "Product" }),
              el("th", { text: "Supplier" }),
              el("th", { text: "Remaining" }),
              el("th", { text: "Cost" }),
              el("th", { text: "Expiry" }),
              el("th", { text: "Action" }),
            ]),
          ]),
          el(
            "tbody",
            {},
            lots.map((l) => {
              const expired = l.expiry_date && l.expiry_date < today;
              return el("tr", {}, [
                el("td", { class: "sku-tag", text: l.lot_code }),
                el("td", { style: "font-weight: 600;", text: `${l.product_name} (${l.sku})` }),
                el("td", { text: l.supplier_name || "—" }),
                el("td", { class: "num", text: `${formatMilli(l.remaining_qty_milli)} / ${formatMilli(l.received_qty_milli)} ${l.unit}` }),
                el("td", { class: "money", text: formatMoney(l.unit_cost_cents, sym) }),
                el("td", {}, [
                  el("span", {
                    class: `badge ${expired ? "badge-void" : l.expiry_date ? "badge-warn" : "badge-paid"}`,
                    text: l.expiry_date || "No expiry",
                  }),
                ]),
                el("td", {}, [
                  el("button", {
                    class: "btn btn-sm btn-danger",
                    type: "button",
                    text: "Dispose",
                    onClick: () => requireAdminAction(() => openWastageModal(l), ["ADMIN", "MANAGER"]),
                  }),
                ]),
              ]);
            })
          ),
        ])
      : el("p", { style: "margin: 0; color: var(--ui-ink-muted);", text: expiringOnly ? "No lots expiring within 7 days." : "No active lots recorded yet. Receive a Purchase Order to track harvest lots and expiry dates." });

    openModal(
      expiringOnly ? "Expiring Lots (Next 7 Days — FEFO)" : "Inventory Lots & Expiry (FEFO)",
      [
        el("div", { class: "pill-row" }, [
          el("button", { class: `btn btn-sm ${!expiringOnly ? "btn-primary" : ""}`, type: "button", text: "All Active Lots", onClick: () => openLotsModal(false) }),
          el("button", { class: `btn btn-sm ${expiringOnly ? "btn-danger" : ""}`, type: "button", text: "Expiring ≤ 7 Days", onClick: () => openLotsModal(true) }),
        ]),
        el("div", { class: "table-wrap", style: "max-height: 360px; overflow-y: auto;" }, [table]),
      ],
      [el("button", { class: "btn", type: "button", text: "Close", onClick: closeModal })]
    );
  } catch (err) {
    if (!handleAdminAuthError(err)) toast(err.message, true);
  }
}

async function openWastageModal(prefillLot = null) {
  const sym = state.settings.currency_symbol;
  const prodSel = el(
    "select",
    { class: "select" },
    state.allProducts.map((p) =>
      el("option", { value: String(p.id), selected: prefillLot && prefillLot.product_id === p.id, text: `${p.sku} — ${p.name} (Stock: ${formatMilli(p.stock_milli)} ${p.unit})` })
    )
  );
  const typeSel = el("select", { class: "select" }, [
    el("option", { value: "SPOILAGE", text: "SPOILAGE — Perishable / rotten produce" }),
    el("option", { value: "WASTAGE", text: "WASTAGE — Trim / unsellable waste" }),
    el("option", { value: "DAMAGE", text: "DAMAGE — Crushed / broken packaging" }),
    el("option", { value: "SHRINKAGE", text: "SHRINKAGE — Moisture / weighing loss" }),
    el("option", { value: "CORRECTION", text: "CORRECTION — Manual +/- inventory fix" }),
  ]);
  const qtyIn = el("input", {
    class: "input num",
    type: "number",
    step: "0.1",
    value: prefillLot ? formatMilli(prefillLot.remaining_qty_milli) : "1",
  });
  const reasonIn = el("input", {
    class: "input",
    maxlength: "240",
    placeholder: "Mandatory reason (e.g. bruised tomatoes after storm, expired harvest lot)",
  });

  let recentRows = [];
  try {
    const res = await api.listInventoryAdjustments({ limit: 15 });
    recentRows = res.adjustments || [];
  } catch (_) {}

  const histTable = recentRows.length
    ? el("table", { class: "data-table" }, [
        el("thead", {}, [el("tr", {}, [el("th", { text: "Date" }), el("th", { text: "Type" }), el("th", { text: "Product" }), el("th", { text: "Delta" }), el("th", { text: "Cost Impact" }), el("th", { text: "Reason" })])]),
        el(
          "tbody",
          {},
          recentRows.map((a) =>
            el("tr", {}, [
              el("td", { class: "num", text: a.business_date }),
              el("td", {}, [el("span", { class: "badge badge-void", text: a.adjustment_type })]),
              el("td", { text: `${a.sku} — ${a.product_name}` }),
              el("td", { class: "num", text: `${formatMilli(a.delta_milli)} ${a.unit}` }),
              el("td", { class: "money", text: formatMoney(a.cost_impact_cents, sym) }),
              el("td", { text: a.reason }),
            ])
          )
        ),
      ])
    : el("p", { style: "margin: 0; font-size: 12.5px; color: var(--ui-ink-muted);", text: "No wastage or adjustments logged yet." });

  openModal(
    prefillLot ? `Dispose Lot ${prefillLot.lot_code} — ${prefillLot.product_name}` : "Record Spoilage, Wastage & Inventory Adjustment",
    [
      el("div", { class: "form-grid" }, [
        el("div", { style: "grid-column: 1 / -1;" }, [el("label", { class: "label", text: "Product" }), prodSel]),
        el("div", {}, [el("label", { class: "label", text: "Adjustment Type" }), typeSel]),
        el("div", {}, [el("label", { class: "label", text: "Quantity (base units)" }), qtyIn]),
        el("div", { style: "grid-column: 1 / -1;" }, [el("label", { class: "label", text: "Mandatory Reason" }), reasonIn]),
      ]),
      el("div", { class: "pill-row" }, [
        el("a", { class: "btn btn-sm", href: "/api/v1/interop/wastage.csv", text: "Export Wastage CSV" }),
      ]),
      el("div", { class: "modal-section-label", text: "Recent Wastage & Adjustments" }),
      el("div", { class: "table-wrap", style: "max-height: 200px; overflow-y: auto;" }, [histTable]),
    ],
    [
      el("button", { class: "btn", type: "button", text: "Cancel", onClick: closeModal }),
      el("button", {
        class: "btn btn-danger",
        type: "button",
        text: "Record Adjustment",
        onClick: async () => {
          const reason = reasonIn.value.trim();
          if (!reason) {
            toast("Mandatory adjustment reason is required", true);
            return;
          }
          const deltaMilli = Math.round((Number(qtyIn.value) || 0) * 1000);
          if (!deltaMilli) {
            toast("Enter a non-zero quantity", true);
            return;
          }
          try {
            const adj = await api.recordInventoryAdjustment({
              product_id: Number(prodSel.value),
              lot_id: prefillLot ? prefillLot.id : 0,
              adjustment_type: typeSel.value,
              delta_milli: deltaMilli,
              reason,
            });
            toast(`Logged ${adj.adjustment_type} (${formatMilli(adj.delta_milli)} ${adj.unit}, impact ${formatMoney(adj.cost_impact_cents, sym)})`);
            await syncAll();
            openWastageModal(null);
          } catch (err) {
            if (!handleAdminAuthError(err)) toast(err.message, true);
          }
        },
      }),
    ]
  );
  reasonIn.focus();
}

function openStocktakeModal() {
  const reasonIn = el("input", { class: "input", value: `Physical Count ${todayLocalISO()}`, placeholder: "Mandatory stocktake label/reason" });
  const rows = state.allProducts.map((p) => ({
    product: p,
    input: el("input", {
      class: "input num",
      type: "number",
      step: "0.1",
      min: "0",
      placeholder: formatMilli(p.stock_milli),
      style: "width: 100px;",
    }),
  }));

  openModal(
    "Physical Stocktake (Atomic Count Reconciliation)",
    [
      el("p", { style: "margin: 0; font-size: 13px; color: var(--ui-ink-secondary);", text: "Enter actual counted quantities for any SKUs being audited. Leave blank to skip a product. Variances are posted atomically to stock_movements and inventory_adjustments." }),
      el("div", {}, [el("label", { class: "label", text: "Stocktake Label / Reason (Required)" }), reasonIn]),
      el("div", { class: "table-wrap", style: "max-height: 320px; overflow-y: auto;" }, [
        el("table", { class: "data-table" }, [
          el("thead", {}, [el("tr", {}, [el("th", { text: "SKU" }), el("th", { text: "Product" }), el("th", { text: "System Stock" }), el("th", { text: "Counted Qty" })])]),
          el(
            "tbody",
            {},
            rows.map((r) =>
              el("tr", {}, [
                el("td", { class: "sku-tag", text: r.product.sku }),
                el("td", { text: r.product.name }),
                el("td", { class: "num", text: `${formatMilli(r.product.stock_milli)} ${r.product.unit}` }),
                el("td", {}, [r.input]),
              ])
            )
          ),
        ]),
      ]),
    ],
    [
      el("button", { class: "btn", type: "button", text: "Cancel", onClick: closeModal }),
      el("button", {
        class: "btn btn-primary",
        type: "button",
        text: "Commit Stocktake",
        onClick: async () => {
          const reason = reasonIn.value.trim();
          if (!reason) {
            toast("Stocktake reason/label is required", true);
            return;
          }
          const items = rows
            .filter((r) => r.input.value.trim() !== "")
            .map((r) => ({
              product_id: r.product.id,
              counted_milli: Math.max(0, Math.round((Number(r.input.value) || 0) * 1000)),
            }));
          if (!items.length) {
            toast("Enter at least one counted quantity", true);
            return;
          }
          try {
            const res = await api.commitStocktake({ reason, items });
            closeModal();
            toast(`Committed stocktake for ${(res.adjustments || []).length} product(s)`);
            await syncAll();
          } catch (err) {
            if (!handleAdminAuthError(err)) toast(err.message, true);
          }
        },
      }),
    ]
  );
}

async function openInventoryValuationModal() {
  try {
    const rep = await api.inventoryValuation(7);
    const sym = state.settings.currency_symbol;
    openModal(
      `Inventory Valuation — Branch ${rep.branch_code} (${rep.as_of_date})`,
      [
        el("div", { class: "kpi-row" }, [
          kpiCard("Cost Value", formatMoney(rep.total_cost_value_cents, sym)),
          kpiCard("Retail Value", formatMoney(rep.total_retail_value_cents, sym)),
          kpiCard("Potential Margin", formatMoney(rep.potential_margin_cents, sym)),
          kpiCard("Low Stock SKUs", String(rep.low_stock_count)),
          kpiCard("Expiring / Expired Lots", `${rep.expiring_soon_count} / ${rep.expired_lots_count}`),
        ]),
        el("div", { class: "table-wrap", style: "max-height: 330px; overflow-y: auto;" }, [
          el("table", { class: "data-table" }, [
            el("thead", {}, [
              el("tr", {}, [
                el("th", { text: "SKU" }),
                el("th", { text: "Product" }),
                el("th", { text: "Stock" }),
                el("th", { text: "Unit Cost" }),
                el("th", { text: "Cost Val" }),
                el("th", { text: "Retail Val" }),
                el("th", { text: "Status" }),
              ]),
            ]),
            el(
              "tbody",
              {},
              (rep.products || []).map((r) =>
                el("tr", {}, [
                  el("td", { class: "sku-tag", text: r.sku }),
                  el("td", { text: r.name }),
                  el("td", { class: "num", text: `${formatMilli(r.stock_milli)} ${r.unit}` }),
                  el("td", { class: "money", text: formatMoney(r.cost_cents, sym) }),
                  el("td", { class: "money", text: formatMoney(r.cost_value_cents, sym) }),
                  el("td", { class: "money", text: formatMoney(r.retail_value_cents, sym) }),
                  el("td", {}, [
                    el("span", {
                      class: `badge ${r.low_stock ? "badge-void" : "badge-paid"}`,
                      text: r.low_stock ? `REORDER${r.reorder_qty_milli ? ` (${formatMilli(r.reorder_qty_milli)})` : ""}` : "OK",
                    }),
                  ]),
                ])
              )
            ),
          ]),
        ]),
      ],
      [
        el("a", { class: "btn btn-info", href: "/api/v1/interop/inventory-valuation.csv", text: "Export Valuation CSV" }),
        el("button", { class: "btn", type: "button", text: "Close", onClick: closeModal }),
      ]
    );
  } catch (err) {
    if (!handleAdminAuthError(err)) toast(err.message, true);
  }
}

async function openBusinessReportModal(fromDate = "", toDate = "") {
  const f = fromDate || $("report-date")?.value || todayLocalISO();
  const t = toDate || f;
  try {
    const rep = await api.businessReport(f, t);
    const sym = state.settings.currency_symbol;
    const fromIn = el("input", { class: "input", type: "date", value: rep.from_date, style: "width: 150px;" });
    const toIn = el("input", { class: "input", type: "date", value: rep.to_date, style: "width: 150px;" });

    const profitTable = (rep.product_profit || []).length
      ? el("table", { class: "data-table" }, [
          el("thead", {}, [el("tr", {}, [el("th", { text: "SKU" }), el("th", { text: "Product" }), el("th", { text: "Sold" }), el("th", { text: "Revenue" }), el("th", { text: "COGS" }), el("th", { text: "Gross Profit" }), el("th", { text: "Margin" })])]),
          el(
            "tbody",
            {},
            rep.product_profit.map((p) =>
              el("tr", {}, [
                el("td", { class: "sku-tag", text: p.sku }),
                el("td", { text: p.product_name }),
                el("td", { class: "num", text: `${formatMilli(p.qty_sold_milli)} ${p.unit}` }),
                el("td", { class: "money", text: formatMoney(p.revenue_cents, sym) }),
                el("td", { class: "money", text: formatMoney(p.cogs_cents, sym) }),
                el("td", { class: "money", style: "font-weight: 700;", text: formatMoney(p.profit_cents, sym) }),
                el("td", { class: "num", text: `${(p.margin_bps / 100).toFixed(2)}%` }),
              ])
            )
          ),
        ])
      : el("p", { style: "margin: 0; font-size: 13px; color: var(--ui-ink-muted);", text: "No completed product sales in this PHT date range." });

    const supTable = (rep.supplier_purchases || []).length
      ? el("table", { class: "data-table" }, [
          el("thead", {}, [el("tr", {}, [el("th", { text: "Supplier" }), el("th", { text: "POs" }), el("th", { text: "Ordered" }), el("th", { text: "Received" })])]),
          el(
            "tbody",
            {},
            rep.supplier_purchases.map((s) =>
              el("tr", {}, [
                el("td", { style: "font-weight: 600;", text: s.supplier_name }),
                el("td", { class: "num", text: String(s.po_count) }),
                el("td", { class: "money", text: formatMoney(s.total_cost_cents, sym) }),
                el("td", { class: "money", text: formatMoney(s.received_cost_cents, sym) }),
              ])
            )
          ),
        ])
      : el("p", { style: "margin: 0; font-size: 13px; color: var(--ui-ink-muted);", text: "No supplier purchase orders in this date range." });

    const qs = `from=${encodeURIComponent(rep.from_date)}&to=${encodeURIComponent(rep.to_date)}`;
    openModal(
      `Business & Profitability Report — Branch ${rep.branch_code} (PHT)`,
      [
        el("div", { class: "pill-row" }, [
          fromIn,
          el("span", { text: "to", style: "font-size: 13px;" }),
          toIn,
          el("button", { class: "btn btn-sm btn-primary", type: "button", text: "Refresh Range", onClick: () => openBusinessReportModal(fromIn.value, toIn.value) }),
        ]),
        el("div", { class: "kpi-row" }, [
          kpiCard("Net Sales", formatMoney(rep.net_sales_cents, sym)),
          kpiCard("COGS", formatMoney(rep.cogs_cents, sym)),
          kpiCard("Gross Profit", `${formatMoney(rep.gross_profit_cents, sym)} (${(rep.margin_bps / 100).toFixed(1)}%)`),
          kpiCard("Wastage Loss", `${rep.wastage_count} (${formatMoney(rep.wastage_cost_cents, sym)})`),
          kpiCard("Voids / Refunds", `${formatMoney(rep.voided_sales_cents, sym)} / ${formatMoney(rep.refunded_cents, sym)}`),
        ]),
        el("div", { class: "modal-section-label", text: "Per-Product Profitability (Immutable Order Cost Snapshots)" }),
        el("div", { class: "table-wrap", style: "max-height: 200px; overflow-y: auto;" }, [profitTable]),
        el("div", { class: "modal-section-label", text: "Supplier Purchase History" }),
        el("div", { class: "table-wrap", style: "max-height: 150px; overflow-y: auto;" }, [supTable]),
      ],
      [
        el("a", { class: "btn btn-info", href: `/api/v1/interop/profitability.csv?${qs}`, text: "Profitability CSV" }),
        el("a", { class: "btn", href: `/api/v1/interop/wastage.csv?${qs}`, text: "Wastage CSV" }),
        el("a", { class: "btn", href: "/api/v1/interop/purchases.csv", text: "Purchases CSV" }),
        el("button", { class: "btn", type: "button", text: "Close", onClick: closeModal }),
      ]
    );
  } catch (err) {
    if (!handleAdminAuthError(err)) toast(err.message, true);
  }
}

// ==========================================================================
// Phase 5 — Sync Ownership, Offline Queue, Conflict Quarantine & Verified Backups
// ==========================================================================
async function openSyncAndBackupsModal() {
  const queue = getOfflineQueue();
  const conflicts = getSyncConflicts();
  const ownership = (state.health && state.health.sync_ownership) || "local-sqlite-primary";
  const contractVer = (state.health && state.health.contract_version) || "1.0.0";
  const schemaVer = (state.health && state.health.db && state.health.db.schema_version) || 7;

  let backupInfo = null;
  if (state.admin && state.admin.authenticated && state.admin.role === "ADMIN") {
    try {
      backupInfo = await api.listBackups();
    } catch (_) {}
  }

  const queueTable = queue.length
    ? el("table", { class: "data-table" }, [
        el("thead", {}, [el("tr", {}, [el("th", { text: "Request ID" }), el("th", { text: "Items" }), el("th", { text: "Attempts" }), el("th", { text: "Last Error" })])]),
        el(
          "tbody",
          {},
          queue.map((q) =>
            el("tr", {}, [
              el("td", { class: "sku-tag", text: (q.payload && q.payload.client_request_id) || q.id || "—" }),
              el("td", { class: "num", text: String((q.payload && q.payload.items && q.payload.items.length) || 0) }),
              el("td", { class: "num", text: `${q.attempts || 0}/${q.max_attempts || OFFLINE_MAX_RETRIES}` }),
              el("td", { style: "font-size: 12px; color: var(--ui-ink-secondary);", text: q.last_error || "Queued for reconnect" }),
            ])
          )
        ),
      ])
    : el("p", { style: "margin: 0; font-size: 13px; color: var(--ui-ink-muted);", text: "No pending offline orders in queue." });

  const conflictTable = conflicts.length
    ? el("table", { class: "data-table" }, [
        el("thead", {}, [el("tr", {}, [el("th", { text: "Request ID" }), el("th", { text: "Status" }), el("th", { text: "Conflict Reason" }), el("th", { text: "Actions" })])]),
        el(
          "tbody",
          {},
          conflicts.map((c, idx) =>
            el("tr", {}, [
              el("td", { class: "sku-tag", text: c.client_request_id }),
              el("td", {}, [el("span", { class: "badge badge-void", text: c.status ? `HTTP ${c.status}` : "RETRY LIMIT" })]),
              el("td", { style: "font-size: 12.5px;", text: c.error }),
              el("td", {}, [
                el("div", { class: "pill-row" }, [
                  el("button", {
                    class: "btn btn-sm btn-primary",
                    type: "button",
                    text: "Retry Once",
                    onClick: async () => {
                      try {
                        await api.createOrder(c.payload);
                        const next = getSyncConflicts().filter((_, i) => i !== idx);
                        setSyncConflicts(next);
                        toast(`Resolved conflict ${c.client_request_id}`);
                        await syncAll();
                        openSyncAndBackupsModal();
                      } catch (err) {
                        toast(`Retry failed: ${err.message}`, true);
                      }
                    },
                  }),
                  el("button", {
                    class: "btn btn-sm btn-danger",
                    type: "button",
                    text: "Dismiss",
                    onClick: () => {
                      const next = getSyncConflicts().filter((_, i) => i !== idx);
                      setSyncConflicts(next);
                      renderHeaderAndBadges();
                      toast(`Dismissed conflict ${c.client_request_id}`);
                      openSyncAndBackupsModal();
                    },
                  }),
                ]),
              ]),
            ])
          )
        ),
      ])
    : el("p", { style: "margin: 0; font-size: 13px; color: var(--ui-ink-muted);", text: "Zero synchronization conflicts quarantined." });

  const backupNodes = [];
  if (backupInfo) {
    const list = backupInfo.backups || [];
    backupNodes.push(
      el("div", { class: "pill-row", style: "margin-bottom: 8px;" }, [
        ownership === "local-sqlite-primary"
          ? el("button", {
              class: "btn btn-sm btn-primary",
              type: "button",
              text: "+ Create Snapshot Now",
              onClick: async () => {
                try {
                  const created = await api.createBackup();
                  toast(`Created verified snapshot ${created.name}`);
                  openSyncAndBackupsModal();
                } catch (err) {
                  if (!handleAdminAuthError(err)) toast(err.message, true);
                }
              },
            })
          : null,
        el("span", { style: "font-size: 12px; color: var(--ui-ink-muted);", text: `Folder: ${backupInfo.backup_dir || "—"}` }),
      ])
    );
    if (list.length) {
      backupNodes.push(
        el("div", { class: "table-wrap", style: "max-height: 170px; overflow-y: auto;" }, [
          el("table", { class: "data-table" }, [
            el("thead", {}, [el("tr", {}, [el("th", { text: "Snapshot File" }), el("th", { text: "Kind" }), el("th", { text: "Size" }), el("th", { text: "SHA256 (prefix)" })])]),
            el(
              "tbody",
              {},
              list.map((b) =>
                el("tr", {}, [
                  el("td", { class: "sku-tag", text: b.name }),
                  el("td", { text: b.kind.toUpperCase() }),
                  el("td", { class: "num", text: `${(b.size_bytes / 1024).toFixed(1)} KiB` }),
                  el("td", { class: "num", text: (b.sha256 || "").slice(0, 16) }),
                ])
              )
            ),
          ]),
        ])
      );
    } else {
      backupNodes.push(el("p", { style: "margin: 0; font-size: 12.5px; color: var(--ui-ink-muted);", text: "No local .db snapshots listed (Cloudflare D1 uses Time Travel + Download Backup JSON)." }));
    }
    if (backupInfo.restore_hint) {
      backupNodes.push(
        el("p", {
          style: "margin: 6px 0 0 0; font-size: 12px; font-family: var(--font-mono); color: var(--ui-ink-secondary);",
          text: `Restore CLI: ${backupInfo.restore_hint}`,
        })
      );
    }
  } else {
    backupNodes.push(
      el("p", {
        style: "margin: 0; font-size: 12.5px; color: var(--ui-ink-muted);",
        text: "Sign in as ADMIN to list/create verified on-disk SQLite snapshots and view restore instructions.",
      })
    );
  }

  openModal(
    "Sync Ownership, Offline Queue & Verified Backups",
    [
      el("div", { class: "kpi-row" }, [
        kpiCard("Sync Ownership", ownership),
        kpiCard("Contract / Schema", `v${contractVer} / v${schemaVer}`),
        kpiCard("Pending Queue", String(queue.length)),
        kpiCard("Sync Conflicts", String(conflicts.length)),
      ]),
      el("div", { class: "modal-section-label", text: `Pending Offline Queue (${queue.length})` }),
      el("div", { class: "table-wrap", style: "max-height: 160px; overflow-y: auto;" }, [queueTable]),
      el("div", { class: "modal-section-label", text: `Quarantined Sync Conflicts (${conflicts.length})` }),
      el("div", { class: "table-wrap", style: "max-height: 180px; overflow-y: auto;" }, [conflictTable]),
      el("div", { class: "modal-section-label", text: "Verified Backups & Offline Restore Procedure" }),
      ...backupNodes,
    ],
    [
      queue.length > 0
        ? el("button", {
            class: "btn btn-primary",
            type: "button",
            text: "Retry Pending Now",
            onClick: async () => {
              const n = await flushOfflineOrderQueue({ force: true });
              if (n > 0) await syncAll();
              openSyncAndBackupsModal();
            },
          })
        : null,
      conflicts.length > 0
        ? el("button", {
            class: "btn btn-info",
            type: "button",
            text: "Export Conflicts JSON",
            onClick: () => {
              const blob = new Blob([JSON.stringify(getSyncConflicts(), null, 2)], { type: "application/json" });
              const url = URL.createObjectURL(blob);
              const a = document.createElement("a");
              a.href = url;
              a.download = `agry-sync-conflicts-${todayLocalISO()}.json`;
              document.body.appendChild(a);
              a.click();
              a.remove();
              setTimeout(() => URL.revokeObjectURL(url), 1000);
            },
          })
        : null,
      el("button", { class: "btn", type: "button", text: "Close", onClick: closeModal }),
    ]
  );
}

function renderSettingsForm() {
  const s = state.settings;
  if ($("set-branch-code")) $("set-branch-code").value = s.branch_code || "MAIN";
  $("set-store-name").value = s.store_name || "";
  $("set-store-address").value = s.store_address || "";
  $("set-currency-code").value = s.currency_code || "PHP";
  $("set-currency-symbol").value = s.currency_symbol || "₱";
  $("set-tax-pct").value = ((s.tax_rate_bps || 0) / 100).toFixed(2);
  $("set-sla-warn").value = String(s.sla_warn_sec || 180);
  $("set-sla-crit").value = String(s.sla_crit_sec || 360);
  $("set-lanes").value = (s.lanes || []).join(", ");
  if ($("set-pickup-slots")) $("set-pickup-slots").value = (s.pickup_slots || []).join(", ");
  if ($("set-preorders-enabled")) $("set-preorders-enabled").checked = Boolean(s.preorders_enabled);
  $("set-footer").value = s.receipt_footer || "";

  if (state.health && state.health.db) {
    const db = state.health.db;
    $("health-summary").textContent =
      `Agri Drive Thru v${state.health.version} • ${s.branch_code || "MAIN"} • SQLite ${db.journal_mode.toUpperCase()} v${db.schema_version}`;
  }
}

// ==========================================================================
// Bootstrap & Event Bindings
// ==========================================================================
function bindEvents() {
  for (const tab of document.querySelectorAll(".nav-tab")) {
    tab.addEventListener("click", () => switchView(tab.dataset.view));
  }

  $("pos-search").addEventListener("input", (e) => {
    state.searchQuery = e.target.value;
    renderProductGrid();
  });
  $("pos-search").addEventListener("keydown", (e) => {
    if (e.key === "Enter") {
      e.preventDefault();
      handleScanEnter(e.target.value);
    }
  });

  $("ticket-vehicle").addEventListener("input", (e) => {
    state.draft.vehicleTag = e.target.value;
    saveDraftToStorage();
  });
  $("ticket-notes").addEventListener("input", (e) => {
    state.draft.notes = e.target.value;
    saveDraftToStorage();
  });

  $("ticket-discount-type").addEventListener("change", (e) => {
    state.draft.discountType = e.target.value;
    const valInput = $("ticket-discount-value");
    valInput.disabled = e.target.value === "NONE";
    if (e.target.value === "NONE") {
      valInput.value = "";
      state.draft.discountValue = 0;
    }
    renderTicket();
  });

  $("ticket-discount-value").addEventListener("input", (e) => {
    if (state.draft.discountType === "FLAT") {
      state.draft.discountValue = parseDecimalToCents(e.target.value);
    } else if (state.draft.discountType === "PERCENT") {
      const pct = Math.min(100, Math.max(0, Number(e.target.value) || 0));
      state.draft.discountValue = Math.round(pct * 100); // basis points
    }
    renderTicket();
  });

  $("btn-clear-ticket").addEventListener("click", resetDraft);
  $("btn-refresh-pos").addEventListener("click", syncAll);
  $("btn-refresh-window").addEventListener("click", syncAll);
  if ($("btn-cashier-shift")) $("btn-cashier-shift").addEventListener("click", openCashierShiftModal);
  if ($("btn-window-shift")) $("btn-window-shift").addEventListener("click", openCashierShiftModal);
  if ($("btn-open-shifts-report")) $("btn-open-shifts-report").addEventListener("click", openCashierShiftModal);
  if ($("packing-search")) {
    $("packing-search").addEventListener("input", (e) => {
      state.packingSearch = e.target.value;
      renderPackingBoard();
    });
  }
  if ($("window-search")) {
    $("window-search").addEventListener("input", (e) => {
      state.windowSearch = e.target.value;
      renderPickupWindow();
    });
    $("window-search").addEventListener("keydown", (e) => {
      if (e.key === "Enter") {
        const val = $("window-search").value.trim();
        if (val) {
          e.preventDefault();
          openBarcodeControlModal(val);
        }
      }
    });
  }
  if ($("btn-scan-control")) {
    $("btn-scan-control").addEventListener("click", () => {
      const val = $("window-search") ? $("window-search").value.trim() : "";
      openBarcodeControlModal(val);
    });
  }

  async function openBarcodeControlModal(prefillCode = "") {
    const sym = state.settings.currency_symbol || "₱";
    const scanInput = el("input", {
      class: "input",
      type: "text",
      placeholder: "Scan receipt barcode (*X...*), SI (00-000001), or Queue (A-001)",
      value: prefillCode,
      autocomplete: "off",
    });
    const resultHost = el("div", { style: "margin-top: 10px;" });

    const runVerify = async () => {
      const code = scanInput.value.trim();
      if (!code) {
        resultHost.replaceChildren(
          el("div", { style: "font-size: 12.5px; color: var(--ui-ink-muted);", text: "Scan a printed receipt barcode with a USB scanner or enter SI / Queue # and press Enter." })
        );
        return;
      }
      resultHost.replaceChildren(el("div", { style: "font-size: 12.5px; color: var(--ui-ink-muted);", text: "Verifying control barcode..." }));
      try {
        const res = await api.lookupOrderByControlCode(code);
        const ord = res.order;
        const ok = res.release_verdict === "OK_TO_RELEASE";
        const warn = res.release_verdict === "UNPAID";
        const bannerBg = ok ? "#dcfce7" : warn ? "#fef3c7" : "#fee2e2";
        const bannerBorder = ok ? "#16a34a" : warn ? "#d97706" : "#dc2626";
        const bannerColor = ok ? "#14532d" : warn ? "#78350f" : "#7f1d1d";

        const actionBtns = [
          el("button", {
            class: "btn btn-sm",
            type: "button",
            text: "View / Reprint Receipt",
            onClick: () => openReceiptModal(ord.id),
          }),
        ];
        if (res.release_verdict === "UNPAID" && ord.status !== "COMPLETED") {
          actionBtns.unshift(
            el("button", {
              class: "btn btn-sm btn-primary",
              type: "button",
              text: "Collect Payment",
              onClick: () => openPaymentModal({ mode: "order", order: ord }),
            })
          );
        }
        if (ok && ord.status === "READY") {
          actionBtns.unshift(
            el("button", {
              class: "btn btn-sm btn-primary",
              type: "button",
              text: "Verify & Release Order",
              onClick: async () => {
                try {
                  await api.verifyPickup(ord.id, {
                    expected_version: ord.version,
                    method: "BARCODE",
                    code: res.control_code || code,
                    complete_order: true,
                    actor: currentActorName("pickup"),
                  });
                  toast(`Released ${ord.queue_number} (SI ${res.si_number})`);
                  closeModal();
                  await syncAll();
                } catch (err) {
                  toast(err.message, true);
                }
              },
            })
          );
        }

        const itemList = el(
          "ul",
          { style: "margin: 8px 0; padding-left: 18px; font-size: 12.5px;" },
          (ord.items || []).map((it) =>
            el("li", { text: `${formatMilli(it.qty_milli)} ${it.unit} × ${it.product_name} — ${formatMoney(it.line_total_cents, sym)}` })
          )
        );

        resultHost.replaceChildren(
          el("div", {
            style: `padding: 10px 12px; border-radius: 8px; background: ${bannerBg}; border: 1.5px solid ${bannerBorder}; color: ${bannerColor}; font-weight: 800; font-size: 13.5px;`,
            text: `${res.release_verdict}: ${res.verdict_message}`,
          }),
          el("div", { style: "margin-top: 8px; display: grid; grid-template-columns: 1fr 1fr; gap: 6px; font-size: 12.5px;" }, [
            el("div", { text: `SI #: ${res.si_number}` }),
            el("div", { text: `Queue: ${ord.queue_number} (${ord.lane})` }),
            el("div", { text: `Control: *${res.control_code}*` }),
            el("div", { text: `Total: ${formatMoney(ord.total_cents, sym)} (${ord.payment_status})` }),
            el("div", { text: `Cashier: ${res.cashier_name || "—"}` }),
            el("div", { text: `Bagger: ${res.bagger_name || "—"}` }),
          ]),
          itemList,
          el("div", { class: "pill-row", style: "margin-top: 10px; gap: 8px;" }, actionBtns)
        );
      } catch (err) {
        resultHost.replaceChildren(
          el("div", {
            style: "padding: 10px 12px; border-radius: 8px; background: #fee2e2; border: 1.5px solid #dc2626; color: #7f1d1d; font-weight: 700; font-size: 13px;",
            text: `NOT FOUND / INVALID: ${err.message}`,
          })
        );
      }
    };

    scanInput.addEventListener("keydown", (e) => {
      if (e.key === "Enter") {
        e.preventDefault();
        runVerify();
      }
    });

    openModal(
      "Receipt Barcode Control Verification",
      [
        el("div", { style: "display: flex; gap: 8px;" }, [
          scanInput,
          el("button", { class: "btn btn-primary", type: "button", text: "Verify", onClick: runVerify }),
        ]),
        resultHost,
      ],
      []
    );
    setTimeout(() => {
      scanInput.focus();
      scanInput.select();
      if (prefillCode) runVerify();
    }, 30);
  }
  if ($("btn-refresh-preorders")) $("btn-refresh-preorders").addEventListener("click", syncAll);
  if ($("btn-cloud-sync-setup")) {
    $("btn-cloud-sync-setup").addEventListener("click", () => openCloudSyncModal());
  }
  if ($("btn-cloud-sync-top")) {
    $("btn-cloud-sync-top").addEventListener("click", () => openCloudSyncModal());
  }

  async function openCloudSyncModal() {
    let status = { enabled: false, cloud_url: "https://agry-pos.agridrivethru.workers.dev", pin_set: false, interval_sec: 8, state: "disabled", pulled_count: 0, pushed_count: 0 };
    try {
      status = await api.cloudSyncStatus();
    } catch (err) {
      toast(err.message || "Cloud bridge unavailable", true);
      return;
    }

    const enabledCb = el("input", { type: "checkbox" });
    enabledCb.checked = Boolean(status.enabled) || !status.pin_set;
    const urlInput = el("input", {
      class: "input",
      type: "url",
      placeholder: "https://agry-pos.agridrivethru.workers.dev",
      value: status.cloud_url || "https://agry-pos.agridrivethru.workers.dev",
    });
    const pinInput = el("input", {
      class: "input",
      type: "password",
      placeholder: status.pin_set ? "PIN saved (leave blank to keep)" : "Enter Cloudflare Staff Sync PIN (e.g. 6 digits)",
      value: "",
    });
    const intervalInput = el("input", {
      class: "input",
      type: "number",
      min: "5",
      max: "120",
      step: "1",
      value: String(status.interval_sec || 8),
    });

    const stateLabel =
      status.state === "online"
        ? "ONLINE — Pulling 4G pre-orders & updating customer trackers live"
        : status.state === "offline_retrying"
        ? "OFFLINE RETRYING — Local LAN booth continues normally"
        : status.state === "auth_error"
        ? "AUTH ERROR — Check Cloudflare Staff PIN"
        : "DISABLED — Enter your Staff Sync PIN below and click Save to receive Online Orders";

    const lanIPs = (state.health && state.health.lan_ips) || [];
    const baseLan = lanIPs.length ? `http://${lanIPs[0]}:8787` : "http://192.168.1.10:8787";

    openModal(
      "Online 4G Pre-Order Bridge & Booth LAN (Option 1)",
      [
        el("div", {
          style: "padding: 8px 10px; border-radius: 8px; background: var(--ui-surface-2); border: 1px solid var(--ui-border); font-size: 12.5px;",
          text: `Status: ${stateLabel} (Pulled: ${status.pulled_count || 0}, Pushed: ${status.pushed_count || 0})${status.last_error ? " • " + status.last_error : ""}`,
        }),
        el("div", { style: "font-size: 12px; color: var(--ui-ink-secondary); margin-top: 8px;" }, [
          `Local Booth Router LAN URLs for your booth tablets: `,
          el("code", { text: `${baseLan}/kiosk` }),
          " (Order Kiosk) · ",
          el("code", { text: `${baseLan}/packing` }),
          " (Packing 1 & 2) · ",
          el("code", { text: `${baseLan}/pickup` }),
          " (Pickup Lanes)",
        ]),
        el("label", { style: "display: flex; align-items: center; gap: 8px; margin-top: 10px; font-weight: 700;" }, [
          enabledCb,
          "Enable automatic 4G/5G Online Order Sync from Cloudflare Worker",
        ]),
        el("div", { style: "display: grid; gap: 8px; margin-top: 8px;" }, [
          el("label", { style: "font-size: 12px; font-weight: 700;" }, ["Cloudflare Store URL", urlInput]),
          el("label", { style: "font-size: 12px; font-weight: 700;" }, ["Cloudflare Staff Sync PIN (X-Agry-Pin)", pinInput]),
          el("label", { style: "font-size: 12px; font-weight: 700;" }, ["Auto-Sync Interval (seconds, 5–120)", intervalInput]),
        ]),
      ],
      [
        el("button", {
          type: "button",
          class: "btn btn-sm",
          text: "Pull Orders Now",
          onClick: async () => {
            try {
              const snap = await api.triggerCloudSync();
              toast(`Cloud sync: ${snap.state} (pulled ${snap.pulled_count || 0}, pushed ${snap.pushed_count || 0})`);
              await syncAll();
              closeModal();
            } catch (err) {
              toast(err.message, true);
            }
          },
        }),
        el("button", {
          type: "button",
          class: "btn btn-sm",
          text: "Push Catalog, QR & Splash",
          onClick: async () => {
            requireAdminAction(async () => {
              try {
                const res = await api.pushCloudCatalogAndQR();
                toast(`Synced ${res.products_synced || 0} products, GCash QR & Splash Ads to Cloudflare!`);
              } catch (err) {
                toast(err.message || "Cloud push failed", true);
              }
            }, ["ADMIN", "MANAGER"]);
          },
        }),
        el("button", {
          type: "button",
          class: "btn btn-sm btn-primary",
          text: "Save & Sync Now",
          onClick: async () => {
            requireAdminAction(async () => {
              try {
                const snap = await api.updateCloudSyncConfig({
                  enabled: enabledCb.checked,
                  cloud_url: urlInput.value.trim() || "https://agry-pos.agridrivethru.workers.dev",
                  cloud_pin: pinInput.value.trim(),
                  interval_sec: Math.max(5, Math.min(120, Number(intervalInput.value) || 8)),
                });
                toast(`Cloud Sync saved (${snap.state} · pulled ${snap.pulled_count || 0})`);
                await syncAll();
                closeModal();
              } catch (err) {
                toast(err.message, true);
              }
            }, ["ADMIN", "MANAGER"]);
          },
        }),
      ]
    );
  }
  if ($("btn-copy-preorder-url")) {
    $("btn-copy-preorder-url").addEventListener("click", async () => {
      const url = $("preorder-url-text").textContent.trim();
      try {
        await navigator.clipboard.writeText(url);
        toast("Copied Android preorder URL");
      } catch (_) {
        toast(url);
      }
    });
  }
  function parseSVGNode(svgText, sizePx = 156) {
    try {
      const doc = new DOMParser().parseFromString(String(svgText || ""), "image/svg+xml");
      const svg = doc.documentElement;
      if (!svg || svg.nodeName.toLowerCase() !== "svg") return null;
      svg.setAttribute("width", String(sizePx));
      svg.setAttribute("height", String(sizePx));
      svg.style.display = "block";
      svg.style.maxWidth = "100%";
      svg.style.height = "auto";
      svg.style.borderRadius = "6px";
      svg.style.background = "#ffffff";
      svg.style.padding = "4px";
      return document.importNode(svg, true);
    } catch (_) {
      return null;
    }
  }

  async function openStationPairQRModal(st, hubUrl) {
    const role = st.role === "pickup" ? "pickup" : st.role === "kiosk" ? "kiosk" : "packing";
    const qs = new URLSearchParams({ role, station: st.station_name });
    if ((role === "pickup" || role === "kiosk") && st.lane && st.lane !== "All") qs.set("lane", st.lane);
    const directUrl = `${hubUrl}/${role}?${new URLSearchParams(
      (role === "pickup" || role === "kiosk") && st.lane && st.lane !== "All"
        ? { station: st.station_name, lane: st.lane }
        : { station: st.station_name }
    ).toString()}`;
    const autoLinkParams = new URLSearchParams({ hub: hubUrl, station: st.station_name });
    if ((role === "pickup" || role === "kiosk") && st.lane && st.lane !== "All") autoLinkParams.set("lane", st.lane);
    const apkAutoLink = `agridrivethru://open?${autoLinkParams.toString()}`;

    const qrBox = el("div", {
      style: "display:flex; justify-content:center; align-items:center; min-height:200px; background:var(--ui-surface-2); border:1px solid var(--ui-border); border-radius:10px; padding:12px;",
      text: "Generating Pair QR...",
    });

    openModal(
      `Pair Tablet — ${st.station_name}`,
      [
        el("div", {
          style: "font-size:12.5px; color:var(--ui-ink-secondary); margin-bottom:8px;",
          text: "1) Connect this Android tablet to Booth Wi-Fi — the Agri Kiosk / Packing / Pickup APK auto-links to this PC automatically on open! 2) Or scan this QR / tap the APK auto-link below.",
        }),
        qrBox,
        el("div", {
          style: "margin-top:8px; padding:8px 10px; border-radius:8px; background:var(--ui-surface-2); border:1px solid var(--ui-border); font-family:var(--font-mono); font-size:12px; word-break:break-all;",
          text: directUrl,
        }),
        el("div", {
          style: "margin-top:6px; padding:6px 10px; border-radius:8px; background:var(--ui-primary-soft); border:1px solid var(--ui-border); font-family:var(--font-mono); font-size:11.5px; color:var(--ui-primary); word-break:break-all;",
          text: `APK Auto-Link: ${apkAutoLink}`,
        }),
      ],
      [
        el("button", {
          type: "button",
          class: "btn btn-sm",
          text: "Copy APK Link",
          onClick: async () => {
            try {
              await navigator.clipboard.writeText(apkAutoLink);
              toast(`Copied APK Auto-Link for ${st.station_name}`);
            } catch (_) {
              toast(apkAutoLink);
            }
          },
        }),
        el("button", {
          type: "button",
          class: "btn btn-sm",
          text: "Copy URL",
          onClick: async () => {
            try {
              await navigator.clipboard.writeText(directUrl);
              toast(`Copied URL for ${st.station_name}`);
            } catch (_) {
              toast(directUrl);
            }
          },
        }),
        el("button", {
          type: "button",
          class: "btn btn-sm btn-primary",
          text: "Back to Wi-Fi Setup",
          onClick: () => openBoothNetworkModal(false),
        }),
      ]
    );

    try {
      const svgText = await api.fetchNetworkQRSVG(`/api/v1/network/station-qr.svg?${qs.toString()}`);
      const node = parseSVGNode(svgText, 196);
      if (node) qrBox.replaceChildren(node);
      else qrBox.textContent = "Unable to render QR";
    } catch (err) {
      qrBox.textContent = err.message || "Failed to load QR";
    }
  }

  async function openBoothNetworkModal(probe = true) {
    let data = null;
    try {
      data = await api.networkStatus(probe);
    } catch (err) {
      toast(err.message || "Booth Wi-Fi status unavailable", true);
      return;
    }

    const cfg = data.config || {};
    const adapters = Array.isArray(data.adapters) ? data.adapters : [];
    const stations = Array.isArray(data.stations) ? data.stations : [];
    const internet = data.internet || null;

    if (data.deployment_mode === "cloudflare") {
      openModal("Booth Wi-Fi Modem LAN Setup", [
        el("div", {
          style: "padding:10px 12px; border-radius:8px; background:var(--ui-surface-2); border:1px solid var(--ui-border); font-size:13px;",
          text: data.notice || "Booth Wi-Fi Modem LAN & 5-tablet local hub configuration runs on the Windows Cashier PC (agry.exe).",
        }),
      ]);
      return;
    }

    const inetOnline = Boolean(internet && internet.online);
    const inetBadgeText = !internet
      ? "Not probed"
      : inetOnline
      ? `ONLINE (${internet.latency_ms}ms)`
      : "OFFLINE — Local LAN Active";
    const inetStyle = inetOnline
      ? "border-color: var(--ui-accent); background: var(--ui-accent-soft);"
      : "border-color: var(--ui-border); background: var(--ui-surface-2);";

    const lanBadgeText = data.lan_exposed
      ? `LAN Ready · ${data.hub_url}`
      : "Local Only (127.0.0.1) — Enable LAN & Restart";
    const lanStyle = data.lan_exposed
      ? "border-color: var(--ui-accent); background: var(--ui-accent-soft);"
      : "border-color: var(--ui-warn, #d97706); background: var(--ui-surface-2);";

    const statusGrid = el(
      "div",
      { style: "display:grid; grid-template-columns:repeat(auto-fit, minmax(170px, 1fr)); gap:8px; margin-bottom:10px;" },
      [
        el("div", { style: `padding:8px 10px; border-radius:8px; border:1px solid var(--ui-border); ${inetStyle}` }, [
          el("div", { style: "font-size:11px; color:var(--ui-ink-muted); font-weight:700; text-transform:uppercase;", text: "Modem Internet" }),
          el("div", { style: "font-size:13px; font-weight:700; margin-top:2px;", text: inetBadgeText }),
        ]),
        el("div", { style: `padding:8px 10px; border-radius:8px; border:1px solid var(--ui-border); ${lanStyle}` }, [
          el("div", { style: "font-size:11px; color:var(--ui-ink-muted); font-weight:700; text-transform:uppercase;", text: "Cashier Hub LAN" }),
          el("div", { style: "font-size:13px; font-weight:700; margin-top:2px; word-break:break-all;", text: lanBadgeText }),
        ]),
        el("div", { style: "padding:8px 10px; border-radius:8px; border:1px solid var(--ui-border); background:var(--ui-surface-2);" }, [
          el("div", { style: "font-size:11px; color:var(--ui-ink-muted); font-weight:700; text-transform:uppercase;", text: "Booth Tablets" }),
          el("div", {
            style: "font-size:13px; font-weight:700; margin-top:2px;",
            text: `${data.online_stations || 0} / ${data.total_stations || stations.length} Online`,
          }),
        ]),
      ]
    );

    const lanEnabledCb = el("input", { type: "checkbox" });
    lanEnabledCb.checked = Boolean(cfg.lan_enabled);
    const ssidIn = el("input", {
      class: "input",
      type: "text",
      placeholder: "e.g. AgriDriveThru_5G",
      value: cfg.wifi_ssid || "",
    });
    const passIn = el("input", {
      class: "input",
      type: "password",
      placeholder: cfg.wifi_password_set ? "Password saved (leave blank to keep)" : "Wi-Fi password",
      value: "",
    });
    const secSel = el("select", { class: "input" }, [
      el("option", { value: "WPA", text: "WPA / WPA2 / WPA3" }),
      el("option", { value: "nopass", text: "Open (No Password)" }),
    ]);
    secSel.value = cfg.wifi_security === "nopass" ? "nopass" : "WPA";
    const gwIn = el("input", {
      class: "input",
      type: "text",
      placeholder: "192.168.1.1",
      value: cfg.modem_gateway_ip || "",
    });
    const hubIpIn = el("input", {
      class: "input",
      type: "text",
      placeholder: `Auto (${data.hub_ip || "192.168.1.10"})`,
      value: cfg.preferred_hub_ip || "",
    });
    const portIn = el("input", {
      class: "input",
      type: "number",
      min: "1024",
      max: "65535",
      value: String(cfg.lan_port || data.hub_port || 8787),
    });

    const adapterRows = adapters.length
      ? adapters.map((ad) =>
          el(
            "div",
            {
              style:
                "display:flex; flex-wrap:wrap; align-items:center; justify-content:space-between; gap:8px; padding:6px 8px; border-radius:6px; border:1px solid var(--ui-border); background:var(--ui-surface); font-size:12px;",
            },
            [
              el("div", {}, [
                el("strong", { text: `${ad.name} (${ad.kind === "ethernet" ? "Ethernet LAN" : ad.kind === "wifi" ? "Wi-Fi" : "LAN"})` }),
                ad.primary ? el("span", { style: "margin-left:6px; color:var(--ui-accent); font-weight:700;", text: "★ Primary" }) : null,
                el("div", {
                  style: "font-family:var(--font-mono); color:var(--ui-ink-secondary); margin-top:2px;",
                  text: `IP: ${ad.ipv4}  ·  MAC: ${ad.mac || "n/a"}`,
                }),
              ]),
              el("div", { style: "display:flex; gap:6px;" }, [
                ad.mac
                  ? el("button", {
                      type: "button",
                      class: "btn btn-sm",
                      text: "Copy MAC",
                      onClick: async () => {
                        try {
                          await navigator.clipboard.writeText(ad.mac);
                          toast(`Copied MAC ${ad.mac} (for Modem Static DHCP)`);
                        } catch (_) {
                          toast(ad.mac);
                        }
                      },
                    })
                  : null,
                el("button", {
                  type: "button",
                  class: "btn btn-sm",
                  text: "Use IP",
                  onClick: () => {
                    hubIpIn.value = ad.ipv4;
                    toast(`Preferred Hub IP set to ${ad.ipv4} — click Save Wi-Fi & LAN`);
                  },
                }),
              ]),
            ]
          )
        )
      : [
          el("div", {
            style: "font-size:12px; color:var(--ui-ink-muted);",
            text: "No active LAN/Wi-Fi IPv4 adapter detected. Plug Cashier PC into the Wi-Fi Modem LAN port or connect to Wi-Fi.",
          }),
        ];

    const wifiQRBox = el("div", {
      style:
        "display:flex; flex-direction:column; align-items:center; justify-content:center; gap:6px; padding:10px; border-radius:8px; border:1px solid var(--ui-border); background:var(--ui-surface-2); min-height:190px; text-align:center;",
    });
    if (cfg.wifi_ssid) {
      wifiQRBox.appendChild(el("div", { style: "font-size:12px; font-weight:700;", text: `Wi-Fi Join QR: ${cfg.wifi_ssid}` }));
      const qrHolder = el("div", { style: "font-size:12px; color:var(--ui-ink-muted);", text: "Loading QR..." });
      wifiQRBox.appendChild(qrHolder);
      wifiQRBox.appendChild(el("div", { style: "font-size:11px; color:var(--ui-ink-secondary);", text: "Scan on Android tablets to join Modem Wi-Fi" }));
      api
        .fetchNetworkQRSVG("/api/v1/network/wifi-qr.svg")
        .then((svgText) => {
          const node = parseSVGNode(svgText, 148);
          if (node) qrHolder.replaceChildren(node);
          else qrHolder.textContent = "QR unavailable";
        })
        .catch((err) => {
          qrHolder.textContent = err.message || "QR unavailable";
        });
    } else {
      wifiQRBox.appendChild(el("div", { style: "font-size:12.5px; font-weight:700;", text: "Wi-Fi Join QR" }));
      wifiQRBox.appendChild(
        el("div", {
          style: "font-size:12px; color:var(--ui-ink-muted); max-width:210px;",
          text: "Enter your Modem Wi-Fi SSID & password and click Save to generate a 1-scan Android Wi-Fi QR code.",
        })
      );
    }

    const stationList = el(
      "div",
      { style: "display:grid; gap:6px;" },
      stations.map((st) => {
        const badgeStyle = st.online
          ? "background:var(--ui-accent-soft); color:var(--ui-accent-strong, #1b5e3a); border:1px solid var(--ui-accent);"
          : "background:var(--ui-surface-2); color:var(--ui-ink-muted); border:1px solid var(--ui-border);";
        const statusText = st.online
          ? `ONLINE · ${st.ip_addr || "LAN"} (${st.seconds_ago || 0}s)`
          : "WAITING";
        return el(
          "div",
          {
            style:
              "display:flex; flex-wrap:wrap; align-items:center; justify-content:space-between; gap:6px; padding:6px 8px; border-radius:6px; border:1px solid var(--ui-border); background:var(--ui-surface); font-size:12px;",
          },
          [
            el("div", {}, [
              el("strong", { text: st.station_name }),
              el("span", {
                style: "margin-left:6px; font-size:11px; color:var(--ui-ink-muted);",
                text: st.role === "pickup" ? `Pickup · ${st.lane || "All"}` : st.role === "kiosk" ? `Self-Order Kiosk · ${st.lane || "Lane 1"}` : "Packing Bay",
              }),
            ]),
            el("div", { style: "display:flex; align-items:center; gap:6px;" }, [
              el("span", {
                style: `padding:2px 7px; border-radius:999px; font-size:11px; font-weight:700; ${badgeStyle}`,
                text: statusText,
              }),
              el("button", {
                type: "button",
                class: "btn btn-sm",
                text: "Pair QR",
                onClick: () => openStationPairQRModal(st, data.hub_url),
              }),
            ]),
          ]
        );
      })
    );

    const fwResultNote = el("div", {
      style: "font-size:12px; color:var(--ui-ink-secondary); margin-top:6px; display:none;",
    });

    openModal(
      "Booth Wi-Fi Modem LAN & 5-Tablet Setup",
      [
        statusGrid,
        el("div", { style: "display:grid; gap:6px; margin-bottom:10px;" }, [
          el("div", { style: "display:flex; flex-wrap:wrap; align-items:center; justify-content:space-between; gap:8px;" }, [
            el("strong", { style: "font-size:12.5px;", text: "1. Cashier PC ↔ Wi-Fi Modem LAN (Internet + Local Hub)" }),
            el("div", { style: "display:flex; gap:6px;" }, [
              el("button", {
                type: "button",
                class: "btn btn-sm",
                text: "Copy Hub URL",
                onClick: async () => {
                  try {
                    await navigator.clipboard.writeText(data.hub_url);
                    toast(`Copied ${data.hub_url}`);
                  } catch (_) {
                    toast(data.hub_url);
                  }
                },
              }),
              el("a", {
                class: "btn btn-sm",
                href: data.modem_admin_url || "http://192.168.1.1",
                target: "_blank",
                rel: "noopener",
                text: "Modem Admin",
              }),
            ]),
          ]),
          ...adapterRows,
          el("div", {
            style: "font-size:11.5px; color:var(--ui-ink-muted);",
            text: "Tip: Connect Cashier PC to your Wi-Fi Modem via Ethernet LAN cable (preferred) or Wi-Fi. Reserve the PC MAC in Modem Admin (Static DHCP) so the Hub IP never changes.",
          }),
        ]),
        el("div", { style: "border-top:1px solid var(--ui-border); padding-top:10px; margin-bottom:10px;" }, [
          el("strong", { style: "font-size:12.5px; display:block; margin-bottom:6px;", text: "2. Wi-Fi Modem & LAN Listener Settings" }),
          el("label", { style: "display:flex; align-items:center; gap:8px; font-size:12.5px; font-weight:700; margin-bottom:8px;" }, [
            lanEnabledCb,
            "Enable Multi-Station LAN Mode on startup (0.0.0.0 — required for 5 tablets)",
          ]),
          el("div", { style: "display:grid; grid-template-columns:repeat(auto-fit, minmax(175px, 1fr)); gap:8px;" }, [
            el("label", { style: "font-size:11.5px; font-weight:700;" }, ["Booth Wi-Fi Name (SSID)", ssidIn]),
            el("label", { style: "font-size:11.5px; font-weight:700;" }, ["Wi-Fi Password", passIn]),
            el("label", { style: "font-size:11.5px; font-weight:700;" }, ["Wi-Fi Security", secSel]),
            el("label", { style: "font-size:11.5px; font-weight:700;" }, ["Modem Gateway IP", gwIn]),
            el("label", { style: "font-size:11.5px; font-weight:700;" }, ["Preferred Hub IP (optional)", hubIpIn]),
            el("label", { style: "font-size:11.5px; font-weight:700;" }, ["LAN Port", portIn]),
          ]),
          fwResultNote,
        ]),
        el("div", { style: "border-top:1px solid var(--ui-border); padding-top:10px;" }, [
          el("strong", { style: "font-size:12.5px; display:block; margin-bottom:6px;", text: "3. Connect 5 Android Tablets (Packing 1/2 + Pickup Lane 1/2/Walkup)" }),
          el("div", { style: "display:grid; grid-template-columns:minmax(185px, 210px) 1fr; gap:10px; align-items:start;" }, [
            wifiQRBox,
            stationList,
          ]),
        ]),
      ],
      [
        el("button", {
          type: "button",
          class: "btn btn-sm",
          text: "Test Internet",
          onClick: () => openBoothNetworkModal(true),
        }),
        el("button", {
          type: "button",
          class: "btn btn-sm",
          text: "Online 4G Bridge",
          onClick: () => openCloudSyncModal(),
        }),
        el("button", {
          type: "button",
          class: "btn btn-sm",
          text: "Allow Firewall 8787",
          onClick: () => {
            requireAdminAction(async () => {
              try {
                const res = await api.applyNetworkFirewall();
                fwResultNote.style.display = "block";
                fwResultNote.textContent = res.message || (res.ok ? "Firewall rule applied" : "Run setup-booth-network.bat as Administrator");
                toast(res.message || (res.ok ? "Firewall rule applied" : "Admin needed for Firewall"), !res.ok);
              } catch (err) {
                toast(err.message, true);
              }
            }, ["ADMIN", "MANAGER"]);
          },
        }),
        el("button", {
          type: "button",
          class: "btn btn-sm btn-primary",
          text: "Save Wi-Fi & LAN",
          onClick: () => {
            requireAdminAction(async () => {
              try {
                const res = await api.updateNetworkConfig({
                  lan_enabled: lanEnabledCb.checked,
                  wifi_ssid: ssidIn.value.trim(),
                  wifi_password: passIn.value,
                  wifi_security: secSel.value,
                  modem_gateway_ip: gwIn.value.trim(),
                  preferred_hub_ip: hubIpIn.value.trim(),
                  lan_port: Math.max(1024, Math.min(65535, Number(portIn.value) || 8787)),
                });
                const restartNote = res.restart_required ? " Restart agry.exe to apply LAN binding." : "";
                toast(`Booth Wi-Fi & LAN saved.${restartNote}`);
                await openBoothNetworkModal(false);
              } catch (err) {
                toast(err.message, true);
              }
            }, ["ADMIN", "MANAGER"]);
          },
        }),
      ]
    );
  }

  $("btn-send-packing").addEventListener("click", () => submitDraftOrder(null));
  $("btn-pay-send").addEventListener("click", () => openPaymentModal({ mode: "draft" }));
  if ($("btn-booth-network")) $("btn-booth-network").addEventListener("click", () => openBoothNetworkModal(true));
  if ($("btn-admin-auth")) $("btn-admin-auth").addEventListener("click", openAdminAccountMenu);
  $("btn-lan-pin").addEventListener("click", openLanPinModal);
  function readAndResizeQRImage(file) {
    return new Promise((resolve, reject) => {
      const reader = new FileReader();
      reader.onerror = () => reject(new Error("Failed to read selected image file"));
      reader.onload = () => {
        const img = new Image();
        img.onerror = () => reject(new Error("Selected file is not a valid image"));
        img.onload = () => {
          const maxDim = 720;
          let w = img.naturalWidth || img.width;
          let h = img.naturalHeight || img.height;
          if (w > maxDim || h > maxDim) {
            const ratio = Math.min(maxDim / w, maxDim / h);
            w = Math.max(1, Math.round(w * ratio));
            h = Math.max(1, Math.round(h * ratio));
          }
          const canvas = document.createElement("canvas");
          canvas.width = w;
          canvas.height = h;
          const ctx = canvas.getContext("2d");
          ctx.fillStyle = "#ffffff";
          ctx.fillRect(0, 0, w, h);
          ctx.drawImage(img, 0, 0, w, h);
          const dataUrl = canvas.toDataURL("image/jpeg", 0.9);
          if (dataUrl.length > 620000) {
            resolve(canvas.toDataURL("image/jpeg", 0.78));
          } else {
            resolve(dataUrl);
          }
        };
        img.src = String(reader.result || "");
      };
      reader.readAsDataURL(file);
    });
  }

  async function openPaymentQREditorModal(onSavedCallback = null) {
    let qr = state.paymentQR || {};
    try {
      qr = await api.getPaymentQR();
      state.paymentQR = qr;
    } catch (_) {}

    let pendingDataURL = "";
    let clearCustom = false;

    const previewImg = el("img", {
      src: qr.image_url || "/assets/gcash-qr-default.jpg",
      alt: "Active GCash QR Preview",
      style: "max-width: 220px; max-height: 280px; width: 100%; height: auto; object-fit: contain; border-radius: 10px; background: #ffffff; padding: 6px; border: 1.5px solid var(--ui-border-strong); margin: 0 auto; display: block;",
    });
    const imgStatusText = el("div", {
      style: "font-size: 11.5px; color: var(--ui-ink-muted); text-align: center;",
      text: qr.has_custom_image
        ? "Using custom uploaded QR image"
        : "Using bundled default GCash QR (MA***U D.)",
    });

    const fileInput = el("input", {
      type: "file",
      accept: "image/png,image/jpeg,image/webp",
      class: "input",
    });
    fileInput.addEventListener("change", async () => {
      const f = fileInput.files && fileInput.files[0];
      if (!f) return;
      try {
        const resized = await readAndResizeQRImage(f);
        pendingDataURL = resized;
        clearCustom = false;
        previewImg.src = resized;
        imgStatusText.textContent = `New QR staged (${Math.round(resized.length / 1024)} KB) — click Save GCash QR to sync everywhere`;
      } catch (err) {
        toast(err.message, true);
      }
    });

    const enabledCb = el("input", { type: "checkbox" });
    enabledCb.checked = qr.enabled !== false;
    const testModeCb = el("input", { type: "checkbox" });
    testModeCb.checked = Boolean(qr.test_payment_enabled);

    const labelIn = el("input", {
      class: "input",
      type: "text",
      maxlength: "64",
      value: qr.provider_label || "GCash / InstaPay QR Ph",
      placeholder: "GCash / InstaPay QR Ph",
    });
    const acctIn = el("input", {
      class: "input",
      type: "text",
      maxlength: "64",
      value: qr.account_name || "",
      placeholder: "e.g. MA***U D.",
    });
    const mobileIn = el("input", {
      class: "input",
      type: "text",
      maxlength: "48",
      value: qr.mobile_mask || "",
      placeholder: "e.g. +63 945 889 ••••",
    });
    const instrIn = el("textarea", {
      class: "input",
      rows: "3",
      maxlength: "320",
      style: "resize: vertical;",
    });
    instrIn.value = qr.instructions || "";

    openModal(
      "GCash / Payment QR Editor (Synced to Online App & Cashier)",
      [
        el("div", { style: "display:grid; grid-template-columns:minmax(200px, 240px) 1fr; gap:14px; align-items:start;" }, [
          el("div", { style: "display:grid; gap:8px;" }, [
            previewImg,
            imgStatusText,
            el("label", { style: "font-size:11.5px; font-weight:700;" }, ["Upload New GCash / Maya QR Image", fileInput]),
          ]),
          el("div", { style: "display:grid; gap:8px;" }, [
            el("label", { style: "display:flex; align-items:center; gap:8px; font-size:12.5px; font-weight:700;" }, [
              enabledCb,
              "Enable Merchant GCash QR Payment (Online App & Cashier POS)",
            ]),
            el("label", { style: "display:flex; align-items:center; gap:8px; font-size:12.5px; font-weight:700; color:var(--ui-primary);" }, [
              testModeCb,
              "Enable Test Payment Mode (Demo — uncheck when going live!)",
            ]),
            el("label", { style: "font-size:11.5px; font-weight:700;" }, ["QR Payment Title", labelIn]),
            el("label", { style: "font-size:11.5px; font-weight:700;" }, ["Account Display Name", acctIn]),
            el("label", { style: "font-size:11.5px; font-weight:700;" }, ["Mobile / Account Hint", mobileIn]),
            el("label", { style: "font-size:11.5px; font-weight:700;" }, ["Customer Instructions", instrIn]),
          ]),
        ]),
      ],
      [
        el("button", {
          type: "button",
          class: "btn btn-sm",
          text: "Reset Default QR",
          onClick: () => {
            requireAdminAction(async () => {
              try {
                const reset = await api.resetPaymentQR();
                state.paymentQR = reset;
                pendingDataURL = "";
                clearCustom = false;
                previewImg.src = reset.image_url || "/assets/gcash-qr-default.jpg";
                imgStatusText.textContent = "Restored bundled default GCash QR";
                toast("Restored default GCash QR image");
              } catch (err) {
                toast(err.message, true);
              }
            }, ["ADMIN", "MANAGER"]);
          },
        }),
        el("button", {
          type: "button",
          class: "btn btn-sm btn-primary",
          text: "Save GCash QR",
          onClick: () => {
            requireAdminAction(async () => {
              try {
                const saved = await api.updatePaymentQR({
                  enabled: enabledCb.checked,
                  provider_label: labelIn.value.trim(),
                  account_name: acctIn.value.trim(),
                  mobile_mask: mobileIn.value.trim(),
                  instructions: instrIn.value.trim(),
                  test_payment_enabled: testModeCb.checked,
                  custom_qr_data_url: pendingDataURL,
                  clear_custom_image: clearCustom,
                });
                state.paymentQR = saved;
                toast("GCash QR updated & synced to Online App and Cashier POS");
                closeModal();
                if (typeof onSavedCallback === "function") onSavedCallback();
              } catch (err) {
                toast(err.message, true);
              }
            }, ["ADMIN", "MANAGER"]);
          },
        }),
      ],
      { wide: true }
    );
  }

  function readAndResizeSplashImage(file) {
    return new Promise((resolve, reject) => {
      if (!file || !file.type || !file.type.startsWith("image/")) {
        reject(new Error("Please choose a PNG, JPEG, or WebP promo banner image."));
        return;
      }
      const reader = new FileReader();
      reader.onerror = () => reject(new Error("Failed to read selected banner image."));
      reader.onload = () => {
        const img = new Image();
        img.onerror = () => reject(new Error("Selected file is not a valid image."));
        img.onload = () => {
          const maxDim = 960;
          let w = img.naturalWidth || img.width;
          let h = img.naturalHeight || img.height;
          if (w > maxDim || h > maxDim) {
            const ratio = Math.min(maxDim / w, maxDim / h);
            w = Math.max(1, Math.round(w * ratio));
            h = Math.max(1, Math.round(h * ratio));
          }
          const canvas = document.createElement("canvas");
          canvas.width = w;
          canvas.height = h;
          const ctx = canvas.getContext("2d");
          ctx.fillStyle = "#264638";
          ctx.fillRect(0, 0, w, h);
          ctx.drawImage(img, 0, 0, w, h);
          let out = canvas.toDataURL("image/jpeg", 0.84);
          if (out.length > 460 * 1024) {
            out = canvas.toDataURL("image/jpeg", 0.68);
          }
          if (out.length > 475 * 1024) {
            reject(new Error("Banner image is still too large after compression. Try a smaller poster image."));
            return;
          }
          resolve(out);
        };
        img.src = String(reader.result || "");
      };
      reader.readAsDataURL(file);
    });
  }

  async function openSplashEditorModal() {
    let sp = { ...getDefaultSplashData(), ...(state.splash || {}) };
    try {
      sp = await api.getSplash();
      state.splash = sp;
    } catch (_) {}

    let pendingImageDataURL = "";
    let clearCustomImage = false;

    const previewImg = el("img", {
      src: splashHeroImageUrl(sp),
      alt: "Launch Splash Banner Preview",
      style: "width: 100%; max-height: 170px; object-fit: cover; border-radius: 10px; background: #264638; border: 1.5px solid var(--ui-border-strong); display: block;",
    });
    const imgStatusText = el("div", {
      style: "font-size: 11.5px; color: var(--ui-ink-muted);",
      text: sp.has_custom_image
        ? "Using custom uploaded ad/promo poster"
        : "Using built-in Farm-to-Car Drive-Thru promo poster",
    });

    const fileInput = el("input", {
      type: "file",
      accept: "image/png,image/jpeg,image/webp",
      class: "input",
    });
    fileInput.addEventListener("change", async () => {
      const f = fileInput.files && fileInput.files[0];
      if (!f) return;
      try {
        const resized = await readAndResizeSplashImage(f);
        pendingImageDataURL = resized;
        clearCustomImage = false;
        previewImg.src = resized;
        imgStatusText.textContent = `New promo banner staged (${Math.round(resized.length / 1024)} KB) — click Save Splash`;
      } catch (err) {
        toast(err.message, true);
      }
    });

    const enabledCb = el("input", { type: "checkbox" });
    enabledCb.checked = sp.enabled !== false;

    const showOnlineCb = el("input", { type: "checkbox" });
    showOnlineCb.checked = sp.show_on_online !== false;
    const showKioskCb = el("input", { type: "checkbox" });
    showKioskCb.checked = sp.show_on_kiosk !== false;
    const showStaffCb = el("input", { type: "checkbox" });
    showStaffCb.checked = sp.show_on_staff !== false;

    const badgeIn = el("input", {
      class: "input",
      type: "text",
      maxlength: "40",
      value: sp.badge || "",
      placeholder: "e.g. FRESH HARVEST PROMO",
    });
    const titleIn = el("input", {
      class: "input",
      type: "text",
      maxlength: "96",
      value: sp.title || "",
      placeholder: "Welcome to Agri Drive Thru!",
    });
    const subtitleIn = el("textarea", {
      class: "input",
      rows: "2",
      maxlength: "260",
      style: "resize: vertical;",
      placeholder: "Short advertisement or daily fresh harvest highlight...",
    });
    subtitleIn.value = sp.subtitle || "";

    const noticeIn = el("input", {
      class: "input",
      type: "text",
      maxlength: "200",
      value: sp.notification_text || "",
      placeholder: "Store hours, cut-off times, or payment notice...",
    });

    const remindersIn = el("textarea", {
      class: "input",
      rows: "4",
      maxlength: "900",
      style: "resize: vertical;",
      placeholder: "One reminder per line (up to 6 bullets)...",
    });
    remindersIn.value = Array.isArray(sp.reminders) ? sp.reminders.join("\n") : "";

    const ctaIn = el("input", {
      class: "input",
      type: "text",
      maxlength: "36",
      value: sp.cta_label || "Start Ordering →",
      placeholder: "Start Ordering →",
    });
    const durIn = el("input", {
      class: "input num",
      type: "number",
      min: "2",
      max: "20",
      value: String(sp.duration_sec || 5),
    });

    const collectDraft = () => ({
      enabled: enabledCb.checked,
      badge: badgeIn.value.trim(),
      title: titleIn.value.trim(),
      subtitle: subtitleIn.value.trim(),
      notification_text: noticeIn.value.trim(),
      reminders: remindersIn.value
        .split(/\r?\n/)
        .map((s) => s.trim())
        .filter(Boolean)
        .slice(0, 6),
      cta_label: ctaIn.value.trim() || "Start Ordering →",
      duration_sec: Math.max(2, Math.min(20, Number(durIn.value) || 5)),
      show_on_online: showOnlineCb.checked,
      show_on_kiosk: showKioskCb.checked,
      show_on_staff: showStaffCb.checked,
      image_url: clearCustomImage ? "" : pendingImageDataURL || sp.image_url || "",
      custom_image_data_url: pendingImageDataURL,
      clear_custom_image: clearCustomImage,
    });

    const applyPreset = (preset) => {
      badgeIn.value = preset.badge;
      titleIn.value = preset.title;
      subtitleIn.value = preset.subtitle;
      noticeIn.value = preset.notice;
      remindersIn.value = preset.reminders.join("\n");
      ctaIn.value = preset.cta;
      durIn.value = String(preset.dur);
      toast(`Loaded "${preset.label}" preset — edit or click Save`);
    };

    const presets = [
      {
        label: "🌿 Harvest Promo",
        badge: "FRESH HARVEST PROMO",
        title: "Fresh Morning Harvest Now Ready!",
        subtitle: "Farm-fresh Benguet veggies, rice, eggs & quality meat — packed fast for your drive-thru pickup.",
        notice: "Open Daily 6:00 AM – 7:00 PM · GCash QR & Cash accepted",
        reminders: [
          "Keep your Pickup Code (AG-XXXX) ready at the window",
          "Weighted items (kg) adjust to exact packed scale weight",
        ],
        cta: "Shop Now →",
        dur: 5,
      },
      {
        label: "🕒 Store Notice",
        badge: "STORE ADVISORY",
        title: "Today's Drive-Thru Schedule",
        subtitle: "Pre-order ahead on your phone and pick up at Lane 1 or Lane 2 without waiting in line.",
        notice: "Cut-off for same-day pre-orders: 6:30 PM",
        reminders: [
          "Show your Claim Code at the Pickup Window",
          "For bulk sack orders, allow 5–10 mins packing time",
        ],
        cta: "Got It →",
        dur: 5,
      },
      {
        label: "📱 GCash Notice",
        badge: "FAST GCASH PICKUP",
        title: "Pay Easily with GCash QR",
        subtitle: "Skip cash change — tap Open GCash App at checkout to save our QR & copy your exact total.",
        notice: "Paste your GCash Reference # so Cashier verifies faster",
        reminders: [
          "Merchant QR auto-saves to Pictures/AgriDriveThru",
          "Cash payment is always available at the Cashier window",
        ],
        cta: "Start Ordering →",
        dur: 5,
      },
      {
        label: "📋 Staff Reminder",
        badge: "SHIFT REMINDER",
        title: "Daily Quality & Packing Checklist",
        subtitle: "Double-check scale weights, verify Claim Code before release, and keep produce cool.",
        notice: "Open Shift (F8) before starting cashier transactions",
        reminders: [
          "Verify actual scale weight on all kg items",
          "Confirm PAID status before handing over bags",
        ],
        cta: "Start Shift →",
        dur: 4,
      },
    ];

    const presetRow = el(
      "div",
      { style: "display:flex; flex-wrap:wrap; gap:6px; margin-bottom:2px;" },
      presets.map((pr) =>
        el("button", {
          type: "button",
          class: "btn btn-sm",
          text: pr.label,
          onClick: () => applyPreset(pr),
        })
      )
    );

    openModal(
      "Splash Screen Editor — Promos, Notifications & Reminders",
      [
        el("div", { style: "display:grid; grid-template-columns:minmax(220px, 260px) 1fr; gap:14px; align-items:start;" }, [
          el("div", { style: "display:grid; gap:8px;" }, [
            previewImg,
            imgStatusText,
            el("label", { style: "font-size:11.5px; font-weight:700;" }, ["Promo Poster Image", fileInput]),
            el("div", { style: "padding:10px; border-radius:10px; background:var(--ui-surface-2); border:1px solid var(--ui-border); display:grid; gap:6px;" }, [
              el("div", { style: "font-size:11.5px; font-weight:800; color:var(--ui-ink);" }, ["Show When Opening:"]),
              el("label", { style: "display:flex; align-items:center; gap:7px; font-size:12px; font-weight:600;" }, [showOnlineCb, "Agri Order (Online APK)"]),
              el("label", { style: "display:flex; align-items:center; gap:7px; font-size:12px; font-weight:600;" }, [showKioskCb, "Agri Order Kiosk"]),
              el("label", { style: "display:flex; align-items:center; gap:7px; font-size:12px; font-weight:600;" }, [showStaffCb, "Cashier / Packing / Pickup"]),
            ]),
          ]),
          el("div", { style: "display:grid; gap:8px;" }, [
            el("label", { style: "display:flex; align-items:center; gap:8px; font-size:12.5px; font-weight:700; color:var(--ui-primary);" }, [
              enabledCb,
              "Show Launch Splash Screen on App Open",
            ]),
            presetRow,
            el("div", { style: "display:grid; grid-template-columns:1fr 100px; gap:8px;" }, [
              el("label", { style: "font-size:11.5px; font-weight:700;" }, ["Badge", badgeIn]),
              el("label", { style: "font-size:11.5px; font-weight:700;" }, ["Skip (sec)", durIn]),
            ]),
            el("label", { style: "font-size:11.5px; font-weight:700;" }, ["Headline", titleIn]),
            el("label", { style: "font-size:11.5px; font-weight:700;" }, ["Promo / Ad Message", subtitleIn]),
            el("label", { style: "font-size:11.5px; font-weight:700;" }, ["🔔 Notification Strip", noticeIn]),
            el("label", { style: "font-size:11.5px; font-weight:700;" }, ["✓ Reminders (1 per line, max 6)", remindersIn]),
            el("label", { style: "font-size:11.5px; font-weight:700;" }, ["Button Text", ctaIn]),
          ]),
        ]),
      ],
      [
        el("button", {
          type: "button",
          class: "btn btn-sm",
          text: "Preview",
          onClick: () => {
            showSplashOverlay(collectDraft(), { force: true, surface: "online" });
          },
        }),
        el("button", {
          type: "button",
          class: "btn btn-sm",
          text: "Reset",
          onClick: () => {
            requireAdminAction(async () => {
              try {
                const reset = await api.resetSplash();
                state.splash = reset;
                pendingImageDataURL = "";
                clearCustomImage = false;
                toast("Restored default splash");
                closeModal();
                openSplashEditorModal();
              } catch (err) {
                toast(err.message, true);
              }
            }, ["ADMIN", "MANAGER"]);
          },
        }),
        el("button", {
          type: "button",
          class: "btn btn-sm btn-primary",
          text: "Save & Sync",
          onClick: () => {
            requireAdminAction(async () => {
              try {
                const draft = collectDraft();
                const saved = await api.updateSplash(draft);
                state.splash = saved;
                try {
                  localStorage.setItem("agry_launch_splash_cache_v1", JSON.stringify(saved));
                } catch (_) {}
                let cloudMsg = "";
                if (state.cloudSync && state.cloudSync.enabled) {
                  try {
                    await api.pushCloudCatalogAndQR();
                    cloudMsg = " + synced to Online Store!";
                  } catch (_) {
                    cloudMsg = " (local saved; push to Cloud in Online Sync when online)";
                  }
                }
                toast(`Splash saved${cloudMsg}`);
                closeModal();
              } catch (err) {
                toast(err.message, true);
              }
            }, ["ADMIN", "MANAGER"]);
          },
        }),
      ],
      { wide: true }
    );
  }

  if ($("btn-hardware-setup")) $("btn-hardware-setup").addEventListener("click", () => openHardwareModal());
  if ($("btn-receipt-editor")) $("btn-receipt-editor").addEventListener("click", () => openReceiptEditorModal());
  if ($("btn-gcash-qr-editor")) $("btn-gcash-qr-editor").addEventListener("click", () => openPaymentQREditorModal());
  if ($("btn-preorders-gcash-qr")) $("btn-preorders-gcash-qr").addEventListener("click", () => openPaymentQREditorModal());
  if ($("btn-splash-editor")) $("btn-splash-editor").addEventListener("click", () => openSplashEditorModal());
  if ($("btn-preorders-splash-editor")) $("btn-preorders-splash-editor").addEventListener("click", () => openSplashEditorModal());
  if ($("btn-manage-staff")) $("btn-manage-staff").addEventListener("click", () => requireAdminAction(() => openStaffManagementModal(), ["ADMIN"]));
  if ($("btn-security-audit")) $("btn-security-audit").addEventListener("click", () => requireAdminAction(() => openSecurityAuditModal(), ["ADMIN", "MANAGER"]));
  if ($("btn-sync-backups")) $("btn-sync-backups").addEventListener("click", () => openSyncAndBackupsModal());
  if ($("sync-status")) {
    $("sync-status").style.cursor = "pointer";
    $("sync-status").addEventListener("click", () => openSyncAndBackupsModal());
  }
  if ($("lan-banner")) {
    $("lan-banner").style.cursor = "pointer";
    $("lan-banner").addEventListener("click", () => openSyncAndBackupsModal());
  }
  if ($("btn-suppliers-po")) $("btn-suppliers-po").addEventListener("click", () => requireAdminAction(() => openSuppliersPOModal(), ["ADMIN", "MANAGER"]));
  if ($("btn-inventory-lots")) $("btn-inventory-lots").addEventListener("click", () => openLotsModal(false));
  if ($("btn-record-wastage")) $("btn-record-wastage").addEventListener("click", () => requireAdminAction(() => openWastageModal(null), ["ADMIN", "MANAGER"]));
  if ($("btn-stocktake")) $("btn-stocktake").addEventListener("click", () => requireAdminAction(() => openStocktakeModal(), ["ADMIN", "MANAGER"]));
  if ($("btn-inventory-valuation")) $("btn-inventory-valuation").addEventListener("click", () => openInventoryValuationModal());
  if ($("btn-business-report")) $("btn-business-report").addEventListener("click", () => openBusinessReportModal());
  if ($("btn-receive-stock")) $("btn-receive-stock").addEventListener("click", () => requireAdminAction(() => openReceiveStockModal(), ["ADMIN", "MANAGER"]));
  if ($("btn-stock-log")) $("btn-stock-log").addEventListener("click", openStockLogModal);
  if ($("btn-verify-db")) $("btn-verify-db").addEventListener("click", () => requireAdminAction(() => handleVerifyDB(), ["ADMIN"]));
  $("btn-add-product").addEventListener("click", () => requireAdminAction(() => openProductModal(null), ["ADMIN", "MANAGER"]));
  $("btn-load-report").addEventListener("click", loadDailyReport);
  if ($("btn-payment-reconcile")) $("btn-payment-reconcile").addEventListener("click", () => openPaymentReconciliationModal());
  if ($("btn-offline-payments")) {
    $("btn-offline-payments").addEventListener("click", () =>
      requireAdminAction(async () => {
        const nextOffline = !(state.paymentConfig && state.paymentConfig.offline_mode);
        try {
          const res = await api.setPaymentOfflineMode(nextOffline);
          state.paymentConfig = res;
          renderCatalogTable();
          toast(nextOffline ? "Switched to Offline Cash-Only Mode (online gateways disabled)" : "Online Payment Gateways re-enabled");
        } catch (err) {
          if (!handleAdminAuthError(err)) toast(err.message, true);
        }
      }, ["ADMIN", "MANAGER"])
    );
  }
  $("btn-download-backup").addEventListener("click", () =>
    requireAdminAction(async () => {
      try {
        const { blob, filename } = await api.downloadBackup();
        const url = URL.createObjectURL(blob);
        const a = document.createElement("a");
        a.href = url;
        a.download = filename;
        document.body.appendChild(a);
        a.click();
        a.remove();
        setTimeout(() => URL.revokeObjectURL(url), 1000);
        toast(`Downloaded ${filename}`);
      } catch (err) {
        if (!handleAdminAuthError(err)) toast(err.message, true);
      }
    }, ["ADMIN"])
  );

  $("input-import-csv").addEventListener("change", async (e) => {
    const file = e.target.files?.[0];
    if (!file) return;
    try {
      const text = await file.text();
      const res = await api.importCatalogCSV(text);
      toast(`Imported/updated ${res.imported} products from CSV`);
      await syncAll();
    } catch (err) {
      if (!handleAdminAuthError(err)) {
        toast(`CSV import failed: ${err.message}`, true);
      }
    } finally {
      e.target.value = "";
    }
  });

  $("settings-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    const payload = {
      branch_code: $("set-branch-code") ? $("set-branch-code").value.trim() : "MAIN",
      store_name: $("set-store-name").value.trim(),
      store_address: $("set-store-address").value.trim(),
      currency_code: $("set-currency-code").value.trim(),
      currency_symbol: $("set-currency-symbol").value.trim(),
      tax_rate_bps: Math.round((Number($("set-tax-pct").value) || 0) * 100),
      sla_warn_sec: Math.trunc(Number($("set-sla-warn").value) || 180),
      sla_crit_sec: Math.trunc(Number($("set-sla-crit").value) || 360),
      lanes: $("set-lanes").value.split(",").map((s) => s.trim()).filter(Boolean),
      preorders_enabled: $("set-preorders-enabled") ? $("set-preorders-enabled").checked : true,
      pickup_slots: $("set-pickup-slots")
        ? $("set-pickup-slots").value.split(",").map((s) => s.trim()).filter(Boolean)
        : ["ASAP"],
      receipt_footer: $("set-footer").value.trim(),
    };
    try {
      await api.updateSettings(payload);
      toast("Store settings saved");
      await syncAll();
    } catch (err) {
      if (!handleAdminAuthError(err)) {
        toast(err.message, true);
      }
    }
  });

  if ($("btn-banner-open-shift")) {
    $("btn-banner-open-shift").addEventListener("click", () => openCashierShiftModal());
  }
  if ($("btn-banner-reopen-receipt")) {
    $("btn-banner-reopen-receipt").addEventListener("click", () => {
      if (state.cashRegister && state.cashRegister.orderId) {
        openReceiptModal(state.cashRegister.orderId, null, { cashRegisterFlow: true });
      }
    });
  }
  if ($("btn-banner-close-register")) {
    $("btn-banner-close-register").addEventListener("click", () => closeCashRegisterAndConfirmNext());
  }

  // Prevent accidental popup dismissal when holding mouse down to select text inside a modal
  // and releasing the pointer outside on the backdrop.
  let modalBackdropMouseDown = false;
  $("modal-backdrop").addEventListener("mousedown", (e) => {
    modalBackdropMouseDown = e.target === $("modal-backdrop");
  });
  $("modal-backdrop").addEventListener("click", (e) => {
    const shouldClose = modalBackdropMouseDown && e.target === $("modal-backdrop");
    modalBackdropMouseDown = false;
    if (shouldClose) {
      if (state.modalLocked) {
        toast("Close cash register first to confirm next transaction");
      } else {
        closeModal();
      }
    }
  });

  // POS — Keyboard shortcuts for rapid drive-thru booth operation
  window.addEventListener("keydown", (e) => {
    if (e.key === "Escape" && !$("modal-backdrop").classList.contains("hidden")) {
      if (state.modalLocked) {
        toast("Close cash register first to confirm next transaction");
      } else {
        closeModal();
      }
      return;
    }
    if (!$("modal-backdrop").classList.contains("hidden")) return;
    if (e.key === "F8") {
      e.preventDefault();
      openCashierShiftModal();
      return;
    }
    if (state.view !== "pos") return;
    if (e.key === "F2") {
      e.preventDefault();
      $("pos-search").focus();
      $("pos-search").select();
    } else if (e.key === "F9" && state.draft.items.length > 0) {
      e.preventDefault();
      if (requireOpenShift("submit orders") && requireClosedCashRegister("submit orders")) submitDraftOrder(null);
    } else if (e.key === "F10" && state.draft.items.length > 0) {
      e.preventDefault();
      if (requireOpenShift("process payments") && requireClosedCashRegister("process payments")) openPaymentModal({ mode: "draft" });
    }
  });
}

// Live 1-second tick for KDS SLA elapsed badges without re-rendering full cards
setInterval(() => {
  if (state.view !== "packing") return;
  for (const badge of document.querySelectorAll(".timer-badge[data-created]")) {
    const secs = elapsedSeconds(badge.dataset.created);
    badge.textContent = formatDuration(secs);
    badge.classList.toggle("crit", secs >= state.settings.sla_crit_sec);
    badge.classList.toggle("warn", secs >= state.settings.sla_warn_sec && secs < state.settings.sla_crit_sec);
  }
}, 1000);

initTheme();
restoreCachedCatalog();
restoreDraftFromStorage();
restoreCashRegisterState();
bindEvents();
initLaunchSplash("cashier").then((sp) => {
  if (sp && typeof sp.title === "string") state.splash = sp;
});

window.addEventListener("online", async () => {
  toast("Connection restored — syncing hub & queued orders");
  await flushOfflineOrderQueue({ force: true });
  await syncAll();
});

if ("serviceWorker" in navigator) {
  navigator.serviceWorker.register("/sw.js").catch(() => {});
}

let sseWasOffline = false;
syncAll().finally(() => {
  const syncMode = state.health && state.health.sync_mode === "poll" ? "poll" : "sse";
  connectEvents({
    syncMode,
    pollIntervalMs: 8000,
    onEvent: (evtName) => {
      if (evtName === "preorder.created") {
        toast("New Android customer preorder received!");
      }
      syncAll();
    },
    onStatus: (online) => {
      const pill = $("sync-status");
      pill.classList.toggle("offline", !online);
      $("sync-status-label").textContent = online
        ? syncMode === "poll"
          ? "Cloud Sync"
          : "Live Sync"
        : "Offline";
      if (online && sseWasOffline) {
        sseWasOffline = false;
        toast("Connection restored — syncing latest hub state");
        syncAll();
      } else if (!online) {
        sseWasOffline = true;
      }
    },
  });
});

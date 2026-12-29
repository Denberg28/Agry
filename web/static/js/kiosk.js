// Customer Self-Touch Ordering Kiosk Controller (/kiosk)
// Public least-privilege tablet interface: customers tap items & submit directly
// to the Windows Cashier Hub via POST /api/v1/preorder/orders, then pay at Cashier.

import { computeLineTotalCents, el, formatMilli, formatMoney } from "./format.js";
import { categoryBadgeEmoji, productArtUrl } from "./product-art.js";
import { initLaunchSplash, showSplashOverlay } from "./splash.js";

const $ = (id) => document.getElementById(id);

const state = {
  storeName: "Agri Drive Thru",
  currencySymbol: "₱",
  taxRateBps: 0,
  lanes: ["Lane 1", "Lane 2", "Walk-up"],
  selectedLane: "Lane 1",
  selectedCategory: "All",
  searchQuery: "",
  products: [],
  cart: new Map(), // product_id -> qty_milli
  requestKey: makeRequestKey(),
  submitting: false,
  resetTimer: null,
  countdownTimer: null,
  stationName: "Order Kiosk 1",
};

function makeRequestKey() {
  if (window.crypto && typeof window.crypto.randomUUID === "function") {
    return "kiosk-" + window.crypto.randomUUID();
  }
  return `kiosk-${Date.now()}-${Math.random().toString(16).slice(2, 10)}`;
}

function toast(msg, isErr = false) {
  const stack = $("kiosk-toast-stack");
  if (!stack) return;
  const node = el("div", { class: `k-toast${isErr ? " error" : ""}`, text: msg });
  stack.appendChild(node);
  setTimeout(() => node.remove(), isErr ? 4200 : 2600);
}

function setOnline(online) {
  const pill = $("kiosk-status-pill");
  const txt = $("kiosk-status-text");
  if (!pill || !txt) return;
  pill.classList.toggle("offline", !online);
  txt.textContent = online ? "Ready" : "Reconnecting...";
}

function initKioskIdentity() {
  const params = new URLSearchParams(window.location.search || "");
  let name = params.get("station") || "";
  let lane = params.get("lane") || "";
  if (!name && window.AgriTablet && typeof window.AgriTablet.getStationName === "function") {
    try {
      name = String(window.AgriTablet.getStationName() || "").trim();
    } catch (_) {}
  }
  if (!lane && window.AgriTablet && typeof window.AgriTablet.getDefaultLane === "function") {
    try {
      lane = String(window.AgriTablet.getDefaultLane() || "").trim();
    } catch (_) {}
  }
  if (name) state.stationName = name;
  if (lane && lane !== "All") state.selectedLane = lane;
}

async function sendKioskHeartbeat() {
  // Best-effort heartbeat so Cashier Wi-Fi modal shows Order Kiosk ONLINE on open booth LAN
  try {
    await fetch("/api/v1/network/heartbeat", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        station_name: state.stationName,
        role: "kiosk",
        lane: state.selectedLane,
      }),
    });
  } catch (_) {}
}

let kioskFailCount = 0;

async function loadCatalog() {
  try {
    const res = await fetch("/api/v1/preorder/catalog", { cache: "no-store" });
    if (!res.ok) throw new Error(`Catalog unavailable (${res.status})`);
    const data = await res.json();
    kioskFailCount = 0;
    state.storeName = data.store_name || "Agri Drive Thru";
    state.currencySymbol = data.currency_symbol || "₱";
    state.taxRateBps = Number(data.tax_rate_bps) || 0;
    if (Array.isArray(data.lanes) && data.lanes.length) {
      state.lanes = data.lanes;
      if (!state.lanes.includes(state.selectedLane)) {
        state.selectedLane = state.lanes[0];
      }
    }
    state.products = Array.isArray(data.products) ? data.products : [];
    $("kiosk-store-name").textContent = state.storeName;
    setOnline(true);
    renderCategories();
    renderLaneChips();
    renderGrid();
    renderCart();
  } catch (_) {
    setOnline(false);
    kioskFailCount += 1;
    if (kioskFailCount >= 3 && window.AgriTablet && typeof window.AgriTablet.requestReconnect === "function") {
      kioskFailCount = 0;
      try {
        window.AgriTablet.requestReconnect();
      } catch (_) {}
    }
  }
}

function stepMilliFor(prod) {
  return prod.weighted ? 500 : 1000;
}

function adjustCart(prod, deltaMilli) {
  const avail = Number(prod.available_milli ?? prod.stock_milli ?? 0);
  const cur = state.cart.get(prod.id) || 0;
  let next = cur + deltaMilli;
  if (next <= 0) {
    state.cart.delete(prod.id);
  } else {
    if (next > avail) {
      next = avail;
      toast(`Only ${formatMilli(avail)} ${prod.unit} available for ${prod.name}`, true);
    }
    if (next > 0) state.cart.set(prod.id, next);
  }
  renderGrid();
  renderCart();
}

function setCartExact(prod, qtyMilli) {
  const avail = Number(prod.available_milli ?? prod.stock_milli ?? 0);
  if (qtyMilli <= 0) {
    state.cart.delete(prod.id);
  } else {
    const capped = Math.min(qtyMilli, avail);
    if (capped < qtyMilli) {
      toast(`Only ${formatMilli(avail)} ${prod.unit} available for ${prod.name}`, true);
    }
    if (capped > 0) state.cart.set(prod.id, capped);
  }
  renderGrid();
  renderCart();
}

function renderCategories() {
  const wrap = $("kiosk-categories");
  if (!wrap) return;
  const cats = ["All", ...Array.from(new Set(state.products.map((p) => p.category).filter(Boolean)))];
  if (!cats.includes(state.selectedCategory)) state.selectedCategory = "All";
  wrap.replaceChildren(
    ...cats.map((cat) =>
      el("button", {
        type: "button",
        class: `k-cat-btn${state.selectedCategory === cat ? " active" : ""}`,
        text: `${categoryBadgeEmoji(cat)} ${cat}`,
        onClick: () => {
          state.selectedCategory = cat;
          renderCategories();
          renderGrid();
        },
      })
    )
  );
}

function renderLaneChips() {
  const wrap = $("kiosk-lane-chips");
  if (!wrap) return;
  wrap.replaceChildren(
    ...state.lanes.map((lane) =>
      el("button", {
        type: "button",
        class: `k-lane-chip${state.selectedLane === lane ? " active" : ""}`,
        text: lane,
        onClick: () => {
          state.selectedLane = lane;
          renderLaneChips();
        },
      })
    )
  );
}

function renderGrid() {
  const grid = $("kiosk-product-grid");
  if (!grid) return;
  const sym = state.currencySymbol;
  const q = state.searchQuery.trim().toLowerCase();
  const visible = state.products.filter((p) => {
    if (!p.active) return false;
    if (state.selectedCategory !== "All" && p.category !== state.selectedCategory) return false;
    if (!q) return true;
    return (
      (p.name || "").toLowerCase().includes(q) ||
      (p.category || "").toLowerCase().includes(q) ||
      (p.sku || "").toLowerCase().includes(q)
    );
  });

  if (!visible.length) {
    grid.replaceChildren(el("div", { class: "k-cart-empty", text: "No products match your search." }));
    return;
  }

  grid.replaceChildren(
    ...visible.map((p) => {
      const avail = Number(p.available_milli ?? p.stock_milli ?? 0);
      const soldOut = avail <= 0;
      const lowStock = !soldOut && avail <= Number(p.low_stock_milli || 0);
      const inCartQty = state.cart.get(p.id) || 0;
      const step = stepMilliFor(p);

      const quickWeights = p.weighted && !soldOut
        ? el(
            "div",
            { class: "k-quick-weights" },
            [500, 1000, 2000].map((m) =>
              el("button", {
                type: "button",
                text: `${formatMilli(m)} ${p.unit}`,
                onClick: () => setCartExact(p, m),
              })
            )
          )
        : null;

      const qtyRow = soldOut
        ? el("div", { class: "k-qty-controls" }, [
            el("button", { type: "button", class: "k-btn k-btn-add", disabled: true, text: "Out of Stock" }),
          ])
        : inCartQty > 0
        ? el("div", { class: "k-qty-controls" }, [
            el("button", {
              type: "button",
              class: "k-btn k-btn-qty",
              text: "−",
              onClick: () => adjustCart(p, -step),
            }),
            el("div", { class: "k-qty-display num", text: `${formatMilli(inCartQty)} ${p.unit}` }),
            el("button", {
              type: "button",
              class: "k-btn k-btn-primary k-btn-qty",
              text: "+",
              onClick: () => adjustCart(p, step),
            }),
          ])
        : el("div", { class: "k-qty-controls" }, [
            el("button", {
              type: "button",
              class: "k-btn k-btn-primary k-btn-add",
              text: `+ Add (${formatMilli(step)} ${p.unit})`,
              onClick: () => adjustCart(p, step),
            }),
          ]);

      const artWrap = el("div", { class: "k-card-art-wrap" }, [
        el("img", {
          class: "k-card-art",
          src: productArtUrl(p),
          alt: p.name,
          loading: "lazy",
        }),
        inCartQty > 0
          ? el("span", { class: "k-card-qty-badge num", text: `${formatMilli(inCartQty)} ${p.unit}` })
          : null,
      ]);

      return el("article", { class: `k-card${inCartQty > 0 ? " in-cart" : ""}${soldOut ? " sold-out" : ""}` }, [
        artWrap,
        el("div", { class: "k-card-top" }, [
          el("div", {}, [
            el("div", { class: "k-card-cat", text: `${categoryBadgeEmoji(p.category)} ${p.category}` }),
            el("div", { class: "k-card-name", text: p.name }),
          ]),
          el("div", { style: "text-align:right;" }, [
            el("div", { class: "k-card-price num", text: formatMoney(p.price_cents, sym) }),
            el("div", { class: "k-card-unit", text: `per ${p.unit}` }),
          ]),
        ]),
        el("span", {
          class: `k-stock-pill${soldOut ? " out" : lowStock ? " low" : ""}`,
          text: soldOut ? "Sold Out" : lowStock ? `Low · ${formatMilli(avail)} ${p.unit}` : `In Stock · ${formatMilli(avail)} ${p.unit}`,
        }),
        quickWeights,
        qtyRow,
      ]);
    })
  );
}

function renderCart() {
  const list = $("kiosk-cart-list");
  const sym = state.currencySymbol;
  const prodById = new Map(state.products.map((p) => [p.id, p]));

  const entries = [];
  let subtotal = 0;
  for (const [pid, qtyMilli] of state.cart.entries()) {
    const p = prodById.get(pid);
    if (!p || qtyMilli <= 0) continue;
    const lineTotal = computeLineTotalCents(p.price_cents, qtyMilli);
    subtotal += lineTotal;
    entries.push({ p, qtyMilli, lineTotal });
  }
  const tax = state.taxRateBps > 0 ? Math.round((subtotal * state.taxRateBps) / 10000) : 0;
  const total = subtotal + tax;

  if (!entries.length) {
    list.replaceChildren(
      el("div", {
        class: "k-cart-empty",
        text: "Tap items on the left to add to your order.",
      })
    );
  } else {
    list.replaceChildren(
      ...entries.map(({ p, qtyMilli, lineTotal }) =>
        el("div", { class: "k-cart-row" }, [
          el("div", {}, [
            el("div", { class: "k-cart-name", text: p.name }),
            el("div", { class: "k-cart-sub num", text: `${formatMilli(qtyMilli)} ${p.unit} × ${formatMoney(p.price_cents, sym)}` }),
          ]),
          el("div", { class: "k-cart-right" }, [
            el("span", { class: "k-cart-line-total num", text: formatMoney(lineTotal, sym) }),
            el("button", {
              type: "button",
              class: "k-btn k-btn-sm",
              text: "×",
              title: "Remove item",
              onClick: () => setCartExact(p, 0),
            }),
          ]),
        ])
      )
    );
  }

  $("kiosk-item-count").textContent = String(entries.length);
  $("kiosk-total-amount").textContent = formatMoney(total, sym);
  $("btn-kiosk-submit").disabled = entries.length === 0 || state.submitting;
  $("btn-kiosk-submit").textContent = state.submitting
    ? "Sending Order to Cashier..."
    : entries.length
    ? `Place Order (${formatMoney(total, sym)}) — Pay at Cashier`
    : "Place Order — Pay at Cashier";
}

function resetKioskForNextCustomer() {
  clearTimeout(state.resetTimer);
  clearInterval(state.countdownTimer);
  state.cart.clear();
  state.requestKey = makeRequestKey();
  state.searchQuery = "";
  if ($("kiosk-search")) $("kiosk-search").value = "";
  if ($("kiosk-customer-name")) $("kiosk-customer-name").value = "";
  if ($("kiosk-vehicle-tag")) $("kiosk-vehicle-tag").value = "";
  $("kiosk-confirm-overlay").classList.add("hidden");
  renderGrid();
  renderCart();
  loadCatalog();
}

function showConfirmationTicket(orderView) {
  const sym = state.currencySymbol;
  $("confirm-queue-number").textContent = orderView.queue_number || `#${orderView.id}`;
  $("confirm-claim-code").textContent = orderView.claim_code || "—";
  $("confirm-total-due").textContent = formatMoney(orderView.total_cents || 0, sym);

  const itemsWrap = $("confirm-items-summary");
  itemsWrap.replaceChildren(
    ...(orderView.items || []).map((it) =>
      el("div", { style: "display:flex; justify-content:space-between; gap:10px;" }, [
        el("span", { text: `${formatMilli(it.qty_milli)} ${it.unit}  ${it.product_name}` }),
        el("strong", { class: "num", text: formatMoney(it.line_total_cents, sym) }),
      ])
    )
  );

  let secs = 20;
  $("confirm-countdown").textContent = String(secs);
  $("kiosk-confirm-overlay").classList.remove("hidden");

  clearInterval(state.countdownTimer);
  state.countdownTimer = setInterval(() => {
    secs -= 1;
    $("confirm-countdown").textContent = String(Math.max(0, secs));
    if (secs <= 0) {
      resetKioskForNextCustomer();
    }
  }, 1000);
}

async function submitKioskOrder() {
  if (state.submitting || state.cart.size === 0) return;
  state.submitting = true;
  renderCart();

  const items = [];
  for (const [pid, qtyMilli] of state.cart.entries()) {
    if (qtyMilli > 0) items.push({ product_id: pid, qty_milli: qtyMilli });
  }

  const rawName = ($("kiosk-customer-name").value || "").trim();
  const rawPlate = ($("kiosk-vehicle-tag").value || "").trim();
  const payload = {
    client_request_id: state.requestKey,
    customer_name: rawName || `Kiosk (${state.selectedLane})`,
    vehicle_tag: rawPlate,
    pickup_slot: "Pay at Cashier",
    payment_preferred: "CASH",
    notes: `[SELF-ORDER KIOSK · ${state.stationName} · ${state.selectedLane}] Pay at Cashier`,
    items,
  };

  try {
    const res = await fetch("/api/v1/preorder/orders", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(payload),
    });
    const data = await res.json();
    if (!res.ok) {
      throw new Error((data && data.error) || `Order failed (${res.status})`);
    }
    state.submitting = false;
    showConfirmationTicket(data);
  } catch (err) {
    state.submitting = false;
    renderCart();
    toast(err.message || "Unable to place order. Please try again.", true);
    loadCatalog();
  }
}

function bindEvents() {
  $("kiosk-search").addEventListener("input", (e) => {
    state.searchQuery = e.target.value;
    renderGrid();
  });
  $("btn-kiosk-clear").addEventListener("click", () => {
    state.cart.clear();
    renderGrid();
    renderCart();
  });
  $("btn-kiosk-submit").addEventListener("click", submitKioskOrder);
  $("btn-kiosk-new-order").addEventListener("click", resetKioskForNextCustomer);

  // Staff-only hidden trigger: press & hold the store logo for 3 seconds to open Hub Setup in APK
  let holdTimer = null;
  const brand = $("kiosk-brand");
  const startHold = () => {
    clearTimeout(holdTimer);
    holdTimer = setTimeout(() => {
      if (window.AgriTablet && typeof window.AgriTablet.openHubConfig === "function") {
        window.AgriTablet.openHubConfig();
      }
    }, 3000);
  };
  const cancelHold = () => clearTimeout(holdTimer);
  brand.addEventListener("pointerdown", startHold);
  brand.addEventListener("pointerup", cancelHold);
  brand.addEventListener("pointerleave", cancelHold);
  brand.addEventListener("pointercancel", cancelHold);
}

initKioskIdentity();
bindEvents();
loadCatalog();
sendKioskHeartbeat();
let latestKioskSplash = null;
initLaunchSplash("kiosk").then((sp) => {
  latestKioskSplash = sp;
});
if ($("btn-kiosk-splash")) {
  $("btn-kiosk-splash").addEventListener("click", async () => {
    try {
      const res = await fetch("/api/v1/splash", { cache: "no-store" });
      if (res.ok) latestKioskSplash = await res.json();
    } catch (_) {}
    showSplashOverlay(latestKioskSplash, { force: true, surface: "kiosk" });
  });
}
setInterval(() => {
  if (document.visibilityState === "visible" && navigator.onLine !== false) loadCatalog();
}, 15000);
setInterval(() => {
  if (document.visibilityState === "visible" && navigator.onLine !== false) sendKioskHeartbeat();
}, 15000);
document.addEventListener("visibilitychange", () => {
  if (document.visibilityState === "visible" && navigator.onLine !== false) {
    loadCatalog();
    sendKioskHeartbeat();
  }
});

import { makeIdempotencyKey } from "./api.js";
import { computeLineTotalCents, computeTicketTotals, el, formatMilli, formatMoney } from "./format.js";
import { categoryBadgeEmoji, productArtUrl } from "./product-art.js";
import { initLaunchSplash, showSplashOverlay } from "./splash.js";

// ==========================================================================
// Android Mobile Customer Preorder Storefront & Live Order Tracker
// ==========================================================================
const LAST_BASKET_KEY = "agry_android_last_basket";
const ACTIVE_TRACK_KEY = "agry_android_active_track";
const PROFILE_KEY = "agry_android_profile";

const state = {
  view: "shop", // shop | checkout | tracker
  storeName: "Agri Drive Thru",
  storeAddress: "Fresh Farm-to-Car • Online Order",
  symbol: "₱",
  taxRateBps: 0,
  preordersEnabled: true,
  pickupSlots: ["ASAP"],
  selectedSlot: "ASAP",
  selectedCategory: "All",
  search: "",
  products: [],
  cart: [], // { product_id, name, unit, weighted, price_cents, qty_milli }
  requestKey: makeIdempotencyKey(),
  submitting: false,
  activeTrack: null, // { id, token }
  trackedOrder: null,
  paymentQR: {
    enabled: true,
    provider_label: "GCash / InstaPay QR Ph",
    account_name: "MA***U D.",
    mobile_mask: "+63 945 889 ••••",
    instructions: "Scan with GCash, Maya, or any InstaPay app and enter the exact Order Total.",
    test_payment_enabled: true,
    image_url: "/assets/gcash-qr-default.jpg",
  },
};

const $ = (id) => document.getElementById(id);

function showToast(msg, isError = false) {
  const area = $("m-toast-area");
  const node = el("div", { class: `m-toast ${isError ? "error" : ""}`, text: msg });
  area.replaceChildren(node);
  setTimeout(() => { if (node.parentNode) node.remove(); }, isError ? 4000 : 2500);
}

async function fetchJSON(url, options = {}) {
  const headers = new Headers(options.headers || {});
  if (options.body && typeof options.body === "object") {
    headers.set("Content-Type", "application/json");
    options = { ...options, body: JSON.stringify(options.body) };
  }
  const res = await fetch(url, { ...options, headers });
  const data = await res.json().catch(() => ({}));
  if (!res.ok) {
    throw new Error(data.error || `Request failed (${res.status})`);
  }
  return data;
}

function setView(view) {
  state.view = view;
  $("m-view-shop").classList.toggle("hidden", view !== "shop");
  $("m-view-checkout").classList.toggle("hidden", view !== "checkout");
  $("m-view-tracker").classList.toggle("hidden", view !== "tracker");
  if ($("m-search-wrap")) $("m-search-wrap").classList.toggle("hidden", view !== "shop");
  renderBasketBar();
  window.scrollTo({ top: 0, behavior: "smooth" });
}

async function loadPaymentQR() {
  try {
    const qr = await fetchJSON("/api/v1/payment-qr");
    if (qr && qr.image_url) {
      state.paymentQR = qr;
      renderCheckoutGCashQR();
      renderTracker();
    }
  } catch (_) {}
}

function openQRZoom(amountText) {
  const qr = state.paymentQR || {};
  $("m-qr-zoom-title").textContent = qr.provider_label || "GCash / InstaPay QR";
  $("m-qr-zoom-img").src = qr.image_url || "/assets/gcash-qr-default.jpg";
  $("m-qr-zoom-sub").textContent = [qr.account_name, qr.mobile_mask, amountText ? `Amount: ${amountText}` : ""]
    .filter(Boolean)
    .join(" · ");
  $("m-qr-zoom-overlay").classList.remove("hidden");
}

function savePaymentQRImage() {
  const qr = state.paymentQR || {};
  const src = qr.image_url || "/assets/gcash-qr-default.jpg";
  if (window.AgriTablet && typeof window.AgriTablet.savePaymentQR === "function") {
    window.AgriTablet.savePaymentQR(src);
    return;
  }
  const a = document.createElement("a");
  a.href = src;
  a.download = "AgriDriveThru-GCash-QR.jpg";
  document.body.appendChild(a);
  a.click();
  a.remove();
  showToast("GCash QR downloaded — upload it in the GCash app.");
}

const WALLET_META = {
  GCASH: { label: "GCash", pkg: "com.globe.gcash.android", scheme: "gcash", method: "GCASH", btnCls: "" },
  MAYA: { label: "Maya", pkg: "com.paymaya", scheme: "paymaya", method: "EWALLET", btnCls: "wallet-maya" },
  MARIBANK: { label: "MariBank", pkg: "ph.seabank.seabank", scheme: "seabank", method: "QRPH", btnCls: "wallet-maribank" },
};

function getSelectedWallet() {
  const raw = ($("m-pay-pref") && $("m-pay-pref").value) || "GCASH";
  const up = String(raw).toUpperCase();
  if (up === "MAYA" || up === "MARIBANK" || up === "CASH") return up;
  return "GCASH";
}

function setSelectedWallet(wallet) {
  const clean = ["GCASH", "MAYA", "MARIBANK", "CASH"].includes(wallet) ? wallet : "GCASH";
  if ($("m-pay-pref")) $("m-pay-pref").value = clean;
  for (const btn of document.querySelectorAll("#m-wallet-grid .m-wallet-btn")) {
    btn.classList.toggle("active", btn.dataset.wallet === clean);
  }
  state.selectedWallet = clean;
  renderCheckoutGCashQR();
}

function openWalletPaymentApp(wallet, amountText, noteText = "", checkoutUrl = "") {
  const code = WALLET_META[wallet] ? wallet : "GCASH";
  const meta = WALLET_META[code];
  const qr = state.paymentQR || {};
  const src = qr.image_url || "/assets/gcash-qr-default.jpg";
  const cleanAmount = String(amountText || "").replace(/[^0-9.]/g, "");

  // Native Android APK bridge: live gateway checkout_url -> wallet Payment Confirm,
  // or free Merchant QR Ph -> copy exact amount + save QR + direct ACTION_SEND to GCash/Maya/MariBank!
  if (window.AgriTablet && typeof window.AgriTablet.openWalletPayment === "function") {
    window.AgriTablet.openWalletPayment(code, checkoutUrl || "", cleanAmount, src, noteText);
    return;
  }
  if (checkoutUrl && (checkoutUrl.startsWith("https://") || checkoutUrl.startsWith("http://"))) {
    window.location.href = checkoutUrl;
    return;
  }
  if (code === "GCASH" && window.AgriTablet && typeof window.AgriTablet.openGCash === "function") {
    window.AgriTablet.openGCash(cleanAmount, src, noteText);
    return;
  }

  // Mobile Chrome / Web fallback: copy amount & trigger Android Intent URI for chosen wallet
  if (cleanAmount && navigator.clipboard && navigator.clipboard.writeText) {
    navigator.clipboard.writeText(cleanAmount).catch(() => {});
  }
  showToast(cleanAmount ? `Copied ${amountText} — Opening ${meta.label}...` : `Opening ${meta.label}...`);
  const fallback = encodeURIComponent(`https://play.google.com/store/apps/details?id=${meta.pkg}`);
  window.location.href = `intent://#Intent;scheme=${meta.scheme};package=${meta.pkg};S.browser_fallback_url=${fallback};end`;
}

async function launchWalletConfirmForOrder(ord, trackerToken, walletCode) {
  const code = WALLET_META[walletCode] ? walletCode : "GCASH";
  const meta = WALLET_META[code];
  const totalText = formatMoney(ord.total_cents, state.symbol);
  const returnUrl = `${window.location.origin}/preorder?paid=1`;

  try {
    const sess = await fetchJSON(`/api/v1/preorder/orders/${ord.id}/checkout-session`, {
      method: "POST",
      headers: { "X-Agry-Tracker-Token": trackerToken },
      body: {
        tracker_token: trackerToken,
        wallet: code,
        return_url: returnUrl,
      },
    });
    if (sess && sess.mode === "already_paid") {
      showToast("This order is already paid!");
      refreshTracker();
      return;
    }
    if (sess && sess.mode === "gateway" && sess.checkout_url) {
      showToast(`Opening ${meta.label} Payment Confirm (${totalText})...`);
      openWalletPaymentApp(code, totalText, ord.claim_code || "", sess.checkout_url);
      return;
    }
    if (sess && sess.gateway_notice) {
      showToast(sess.gateway_notice);
    }
  } catch (_) {
    // Graceful fallback to local Merchant QR Ph wallet handoff
  }
  openWalletPaymentApp(code, totalText, ord.claim_code || "", "");
}

function renderCheckoutGCashQR() {
  const box = $("m-gcash-qr-box");
  if (!box) return;
  const qr = state.paymentQR || {};
  const wallet = getSelectedWallet();
  const isWallet = wallet !== "CASH";
  const show = Boolean(qr.enabled) && isWallet;
  box.classList.toggle("hidden", !show);

  const meta = WALLET_META[wallet] || WALLET_META.GCASH;
  const hasLiveGw = Boolean(qr.live_gateway && qr.live_gateway.available);
  const submitBtn = $("btn-submit-preorder");
  const testChecked = Boolean($("m-test-pay-check") && $("m-test-pay-check").checked);
  const totalText = $("m-checkout-total") ? $("m-checkout-total").textContent : "";

  if (submitBtn) {
    if (show && !testChecked) {
      submitBtn.textContent = totalText
        ? `Pay with ${meta.label} (${totalText}) →`
        : `Proceed to ${meta.label} Payment Confirm`;
    } else if (show && testChecked) {
      submitBtn.textContent = `Submit & Demo Test Pay (${meta.label})`;
    } else {
      submitBtn.textContent = "Submit Order · Pay Cash at Window";
    }
  }
  if (!show) return;

  $("m-qr-provider").textContent = hasLiveGw
    ? `${meta.label} Direct Payment Confirm (${String(qr.live_gateway.primary_provider || "").toUpperCase()})`
    : `${meta.label} · ${qr.provider_label || "QR Ph / InstaPay"}`;
  $("m-qr-account").textContent = [qr.account_name, qr.mobile_mask].filter(Boolean).join(" · ");
  $("m-qr-img").src = qr.image_url || "/assets/gcash-qr-default.jpg";
  $("m-qr-instructions").textContent = hasLiveGw
    ? `Tap Pay with ${meta.label} below to go straight to ${meta.label} Payment Confirm with exact total pre-filled.`
    : qr.instructions || `Tap below to send QR Ph & exact total to ${meta.label}, then confirm payment.`;
  const openBtn = $("btn-m-open-gcash");
  if (openBtn) {
    openBtn.className = `m-btn m-btn-gcash ${meta.btnCls}`.trim();
    openBtn.textContent = totalText
      ? `Proceed to ${meta.label} Payment Confirm (${totalText})`
      : `Proceed to ${meta.label} Payment Confirm`;
  }
  const testWrap = $("m-test-pay-wrap");
  if (testWrap) {
    testWrap.classList.toggle("hidden", !qr.test_payment_enabled);
  }
}

async function loadCatalog() {
  try {
    const [data] = await Promise.all([fetchJSON("/api/v1/preorder/catalog"), loadPaymentQR()]);
    state.storeName = data.store_name || "Agri Drive Thru";
    state.storeAddress = data.store_address || "Fresh Farm-to-Car • Online Order";
    state.symbol = data.currency_symbol || "₱";
    state.taxRateBps = data.tax_rate_bps || 0;
    state.preordersEnabled = Boolean(data.preorders_enabled);
    state.pickupSlots = (data.pickup_slots && data.pickup_slots.length) ? data.pickup_slots : ["ASAP"];
    if (!state.pickupSlots.includes(state.selectedSlot)) {
      state.selectedSlot = state.pickupSlots[0];
    }
    state.products = data.products || [];

    $("m-store-name").textContent = state.storeName;
    $("m-store-sub").textContent = state.storeAddress;
    $("m-closed-banner").classList.toggle("hidden", state.preordersEnabled);

    renderCategories();
    renderProducts();
    renderSlots();
    renderReorderBanner();
    renderBasketBar();
  } catch (err) {
    showToast(`Cannot reach store: ${err.message}`, true);
  }
}

function renderCategories() {
  const cats = ["All", ...new Set(state.products.map((p) => p.category))];
  $("m-cats").replaceChildren(
    ...cats.map((c) =>
      el("button", {
        type: "button",
        class: `m-cat ${state.selectedCategory === c ? "active" : ""}`,
        onClick: () => {
          state.selectedCategory = c;
          renderCategories();
          renderProducts();
        },
      }, [
        el("span", { "aria-hidden": "true", text: categoryBadgeEmoji(c) }),
        el("span", { text: c }),
      ])
    )
  );
}

function getCartQty(productId) {
  const found = state.cart.find((c) => c.product_id === productId);
  return found ? found.qty_milli : 0;
}

function adjustCart(product, deltaMilli) {
  if (!state.preordersEnabled || product.stock_milli <= 0) return;
  const idx = state.cart.findIndex((c) => c.product_id === product.id);
  if (idx < 0) {
    if (deltaMilli <= 0) return;
    state.cart.push({
      product_id: product.id,
      name: product.name,
      unit: product.unit,
      weighted: product.weighted,
      price_cents: product.price_cents,
      qty_milli: deltaMilli,
    });
  } else {
    state.cart[idx].qty_milli += deltaMilli;
    if (state.cart[idx].qty_milli <= 0) {
      state.cart.splice(idx, 1);
    }
  }
  renderProducts();
  renderBasketBar();
}

function renderProducts() {
  const list = $("m-product-list");
  const q = state.search.trim().toLowerCase();
  const filtered = state.products.filter((p) => {
    if (state.selectedCategory !== "All" && p.category !== state.selectedCategory) return false;
    if (!q) return true;
    return p.name.toLowerCase().includes(q) || p.category.toLowerCase().includes(q) || p.sku.toLowerCase().includes(q);
  });

  if ($("m-catalog-meta")) {
    $("m-catalog-meta").textContent = `${state.selectedCategory === "All" ? "All Fresh Items" : state.selectedCategory} • ${filtered.length} product${filtered.length === 1 ? "" : "s"}`;
  }

  if (!filtered.length) {
    list.replaceChildren(el("div", { class: "m-section-card", style: "grid-column: 1 / -1; text-align: center;", text: "No produce items found." }));
    return;
  }

  list.replaceChildren(
    ...filtered.map((p) => {
      const out = p.stock_milli <= 0;
      const low = !out && p.stock_milli <= p.low_stock_milli;
      const stockText = out ? "Sold Out" : low ? `Low • ${formatMilli(p.stock_milli)} ${p.unit}` : "In Stock";
      const stockCls = out ? "out" : low ? "low" : "";
      const inCart = getCartQty(p.id);
      const step = p.weighted ? 500 : 1000;

      const footerActions = inCart > 0
        ? el("div", { class: "m-qty-pill" }, [
            el("button", { class: "m-qty-pill-btn minus", type: "button", text: "−", "aria-label": `Decrease ${p.name}`, onClick: () => adjustCart(p, -step) }),
            el("span", { class: "m-qty-badge num", text: `${formatMilli(inCart)} ${p.unit}` }),
            el("button", { class: "m-qty-pill-btn", type: "button", text: "+", "aria-label": `Increase ${p.name}`, onClick: () => adjustCart(p, step) }),
          ])
        : el("div", { class: "m-card-actions" }, [
            p.weighted
              ? el("button", {
                  class: "m-btn m-btn-soft m-btn-xs",
                  type: "button",
                  text: "+0.5",
                  disabled: out || !state.preordersEnabled,
                  onClick: () => adjustCart(p, 500),
                })
              : null,
            el("button", {
              class: "m-btn m-btn-primary m-btn-xs",
              type: "button",
              style: "flex: 1;",
              text: out ? "Sold Out" : "+ Add",
              disabled: out || !state.preordersEnabled,
              onClick: () => adjustCart(p, 1000),
            }),
          ]);

      return el("article", { class: `m-shop-card ${inCart > 0 ? "in-cart" : ""} ${out ? "sold-out" : ""}`, "data-sku": p.sku }, [
        el("div", { class: "m-card-media" }, [
          el("img", { class: "m-card-img", src: productArtUrl(p), alt: p.name, loading: "lazy" }),
          el("span", { class: `m-stock ${stockCls}`, text: stockText }),
          inCart > 0
            ? el("span", { class: "m-card-qty-chip num", text: `${formatMilli(inCart)} ${p.unit}` })
            : el("button", {
                class: "m-fab-add",
                type: "button",
                text: "+",
                "aria-label": `Add ${p.name}`,
                disabled: out || !state.preordersEnabled,
                onClick: () => adjustCart(p, 1000),
              }),
        ]),
        el("div", { class: "m-card-body" }, [
          el("div", {}, [
            el("div", { class: "m-prod-name", text: p.name }),
            el("div", { class: "m-prod-meta", text: p.weighted ? `${p.category} • Weighed` : p.category }),
          ]),
          el("div", { class: "m-price-row" }, [
            el("div", { class: "m-price money" }, [
              formatMoney(p.price_cents, state.symbol) + " ",
              el("span", { text: `/ ${p.unit}` }),
            ]),
          ]),
          footerActions,
        ]),
      ]);
    })
  );
}

function renderBasketBar() {
  const bar = $("m-basket-bar");
  const show = state.view === "shop" && state.cart.length > 0 && state.preordersEnabled;
  bar.classList.toggle("hidden", !show);
  if (!show) return;

  const totals = computeTicketTotals(state.cart, "NONE", 0, state.taxRateBps);
  $("m-basket-count").textContent = `${state.cart.length} item${state.cart.length === 1 ? "" : "s"} in basket`;
  $("m-basket-total").textContent = formatMoney(totals.total, state.symbol);
}

function renderSlots() {
  $("m-pickup-slots").replaceChildren(
    ...state.pickupSlots.map((slot) =>
      el("button", {
        type: "button",
        class: `m-slot ${state.selectedSlot === slot ? "active" : ""}`,
        text: slot,
        onClick: () => {
          state.selectedSlot = slot;
          renderSlots();
        },
      })
    )
  );
}

function renderCheckout() {
  const totals = computeTicketTotals(state.cart, "NONE", 0, state.taxRateBps);
  $("m-checkout-items").replaceChildren(
    ...state.cart.map((it) =>
      el("li", {}, [
        el("span", { text: `${formatMilli(it.qty_milli)} ${it.unit} ${it.name}` }),
        el("span", { class: "money", text: formatMoney(computeLineTotalCents(it.price_cents, it.qty_milli), state.symbol) }),
      ])
    )
  );
  $("m-checkout-total").textContent = formatMoney(totals.total, state.symbol);
  renderSlots();
  renderCheckoutGCashQR();

  // Restore saved Android customer profile for 1-tap repeat preorders
  try {
    const saved = JSON.parse(localStorage.getItem(PROFILE_KEY) || "{}");
    if (saved.name && !$("m-cust-name").value) $("m-cust-name").value = saved.name;
    if (saved.phone && !$("m-cust-phone").value) $("m-cust-phone").value = saved.phone;
    if (saved.vehicle && !$("m-cust-vehicle").value) $("m-cust-vehicle").value = saved.vehicle;
  } catch (_) {}
}

function renderReorderBanner() {
  try {
    const last = JSON.parse(localStorage.getItem(LAST_BASKET_KEY) || "null");
    const show = Array.isArray(last) && last.length > 0 && state.cart.length === 0 && state.preordersEnabled;
    $("m-reorder-banner").classList.toggle("hidden", !show);
    if (show) {
      $("m-reorder-label").textContent = `Reorder your last basket (${last.length} item${last.length === 1 ? "" : "s"})?`;
    }
  } catch (_) {
    $("m-reorder-banner").classList.add("hidden");
  }
}

async function runTrackerTestPayment() {
  if (!state.activeTrack || !state.activeTrack.id) return;
  const btn = $("btn-t-test-pay");
  if (btn) btn.disabled = true;
  try {
    const updated = await fetchJSON(`/api/v1/preorder/orders/${state.activeTrack.id}/test-pay`, {
      method: "POST",
      headers: { "X-Agry-Tracker-Token": state.activeTrack.token },
      body: { tracker_token: state.activeTrack.token },
    });
    state.trackedOrder = updated;
    renderTracker();
    showToast("Test GCash payment recorded (Demo)!");
  } catch (err) {
    showToast(err.message || "Test payment failed", true);
  } finally {
    if (btn) btn.disabled = false;
  }
}

async function submitPreorder() {
  if (state.submitting || state.cart.length === 0) return;
  const name = $("m-cust-name").value.trim();
  const phone = $("m-cust-phone").value.trim();
  const vehicle = $("m-cust-vehicle").value.trim();
  const rawNotes = $("m-cust-notes").value.trim();
  const gcashRef = $("m-gcash-ref") ? $("m-gcash-ref").value.trim() : "";
  const wallet = getSelectedWallet();
  const isWallet = wallet !== "CASH";
  const payPref = isWallet ? (WALLET_META[wallet] ? WALLET_META[wallet].method : "GCASH") : "CASH";
  const runTestAfter =
    Boolean(state.paymentQR && state.paymentQR.test_payment_enabled) &&
    isWallet &&
    Boolean($("m-test-pay-check") && $("m-test-pay-check").checked);

  if (!name) {
    showToast("Please enter your name", true);
    $("m-cust-name").focus();
    return;
  }

  const notesParts = [];
  if (isWallet && wallet !== "GCASH") notesParts.push(`[WALLET: ${wallet}]`);
  if (gcashRef) notesParts.push(`[${wallet} REF: ${gcashRef}]`);
  if (rawNotes) notesParts.push(rawNotes);

  state.submitting = true;
  $("btn-submit-preorder").disabled = true;
  try {
    let res = await fetchJSON("/api/v1/preorder/orders", {
      method: "POST",
      body: {
        client_request_id: state.requestKey,
        customer_name: name,
        customer_phone: phone,
        vehicle_tag: vehicle,
        pickup_slot: state.selectedSlot,
        payment_preferred: payPref,
        notes: notesParts.join(" "),
        items: state.cart.map((it) => ({ product_id: it.product_id, qty_milli: it.qty_milli })),
      },
    });

    // Save repeat profile, preferred wallet & last basket locally on Android phone
    localStorage.setItem(PROFILE_KEY, JSON.stringify({ name, phone, vehicle }));
    localStorage.setItem(LAST_BASKET_KEY, JSON.stringify(state.cart.map((c) => ({ product_id: c.product_id, qty_milli: c.qty_milli }))));
    state.activeTrack = { id: res.id, token: res.tracker_token, wallet };
    localStorage.setItem(ACTIVE_TRACK_KEY, JSON.stringify(state.activeTrack));

    if (runTestAfter && res.tracker_token) {
      try {
        res = await fetchJSON(`/api/v1/preorder/orders/${res.id}/test-pay`, {
          method: "POST",
          headers: { "X-Agry-Tracker-Token": res.tracker_token },
          body: { tracker_token: res.tracker_token },
        });
      } catch (tpErr) {
        showToast(`Order placed, test pay skipped: ${tpErr.message}`, true);
      }
    }

    state.trackedOrder = res;
    state.cart = [];
    state.requestKey = makeIdempotencyKey();
    if ($("m-gcash-ref")) $("m-gcash-ref").value = "";
    if ($("m-test-pay-check")) $("m-test-pay-check").checked = false;
    $("btn-view-tracker").classList.remove("hidden");
    renderTracker();
    setView("tracker");
    showToast(res.payment_status === "PAID" ? `Order ${res.claim_code} paid (Demo Test)!` : `Order ${res.claim_code} sent!`);

    // Proceed immediately to GCash / Maya / MariBank Payment Confirm (live gateway checkout or direct QR handoff)
    const shouldAutoProceedWallet =
      isWallet &&
      res.payment_status !== "PAID" &&
      !gcashRef &&
      Boolean(state.paymentQR && state.paymentQR.enabled);
    if (shouldAutoProceedWallet) {
      setTimeout(() => {
        launchWalletConfirmForOrder(res, res.tracker_token, wallet);
      }, 250);
    }
  } catch (err) {
    showToast(err.message, true);
  } finally {
    state.submitting = false;
    $("btn-submit-preorder").disabled = false;
  }
}

async function refreshTracker() {
  if (!state.activeTrack) return;
  try {
    const ord = await fetchJSON(`/api/v1/preorder/orders/${state.activeTrack.id}`, {
      headers: { "X-Agry-Tracker-Token": state.activeTrack.token },
    });
    state.trackedOrder = ord;
    renderTracker();
  } catch (err) {
    showToast(`Tracker sync: ${err.message}`, true);
  }
}

function renderTracker() {
  const ord = state.trackedOrder;
  if (!ord) return;
  $("t-claim-code").textContent = ord.claim_code || ord.queue_number;
  $("t-queue-sub").textContent = `Queue ${ord.queue_number} • Pickup: ${ord.pickup_slot || "ASAP"}${ord.vehicle_tag ? " • " + ord.vehicle_tag : ""}`;

  const banner = $("t-status-banner");
  const statusMap = {
    PREORDER: { text: "Order sent! Waiting for the drive-thru booth to confirm.", cls: "" },
    QUEUED: { text: "Accepted! Your produce order is queued for packing.", cls: "" },
    PACKING: { text: "Packing & weighing your fresh produce right now...", cls: "" },
    READY: { text: `Ready! Pull up to the Pickup Window and show code ${ord.claim_code}.`, cls: "" },
    COMPLETED: { text: "Order completed! Thank you for supporting local farmers.", cls: "" },
    CANCELLED: { text: `Preorder declined/cancelled${ord.void_reason ? ": " + ord.void_reason : "."}`, cls: "closed" },
    VOIDED: { text: "Order voided.", cls: "closed" },
  };
  const info = statusMap[ord.status] || { text: ord.status, cls: "" };
  banner.className = `m-banner ${info.cls}`;
  banner.textContent = info.text;

  const orderRank = { PREORDER: 0, QUEUED: 1, PACKING: 2, READY: 3, COMPLETED: 4 };
  const rank = orderRank[ord.status] ?? -1;
  const ids = ["step-preorder", "step-queued", "step-packing", "step-ready"];
  ids.forEach((id, idx) => {
    const node = $(id);
    node.classList.remove("done", "current");
    if (rank > idx || ord.status === "COMPLETED") node.classList.add("done");
    else if (rank === idx) node.classList.add("current");
  });

  $("t-items").replaceChildren(
    ...(ord.items || []).map((it) =>
      el("li", {}, [
        el("span", { text: `${formatMilli(it.qty_milli)} ${it.unit} ${it.product_name}` }),
        el("span", { class: "money", text: formatMoney(it.line_total_cents, state.symbol) }),
      ])
    )
  );
  const isPaid = ord.payment_status === "PAID";
  const totalFormatted = formatMoney(ord.total_cents, state.symbol);
  $("t-total-label").textContent = isPaid ? "Paid (Verified)" : "Total Due";
  $("t-total").textContent = totalFormatted;

  const tQrBox = $("t-gcash-box");
  if (tQrBox) {
    const qr = state.paymentQR || {};
    const terminal = ord.status === "CANCELLED" || ord.status === "VOIDED" || ord.status === "COMPLETED";
    const showQr = !isPaid && !terminal && Boolean(qr.enabled);
    tQrBox.classList.toggle("hidden", !showQr);
    if (showQr) {
      const activeWallet = (state.activeTrack && WALLET_META[state.activeTrack.wallet]) ? state.activeTrack.wallet : "GCASH";
      const meta = WALLET_META[activeWallet];
      const hasLiveGw = Boolean(qr.live_gateway && qr.live_gateway.available);
      $("t-qr-provider").textContent = hasLiveGw
        ? `Confirm ${meta.label} Payment`
        : `Pay via ${qr.provider_label || "GCash / Maya / MariBank QR Ph"}`;
      $("t-qr-account").textContent = [qr.account_name, qr.mobile_mask].filter(Boolean).join(" · ");
      $("t-qr-img").src = qr.image_url || "/assets/gcash-qr-default.jpg";
      $("t-qr-instructions").textContent = hasLiveGw
        ? `Tap ${meta.label} below to jump directly to Payment Confirm (${totalFormatted}).`
        : qr.instructions || "Tap your wallet below to send the QR & copy exact total, then confirm payment.";
      const mainBtn = $("btn-t-open-gcash");
      if (mainBtn) {
        mainBtn.className = `m-btn m-btn-gcash ${meta.btnCls}`.trim();
        mainBtn.textContent = `Proceed to ${meta.label} Payment Confirm (${totalFormatted})`;
      }
      $("btn-t-test-pay").classList.toggle("hidden", !qr.test_payment_enabled);
    }
  }
}

// ==========================================================================
// Bind Events & Live Polling Sync
// ==========================================================================
$("m-search").addEventListener("input", (e) => {
  state.search = e.target.value;
  renderProducts();
});

$("btn-open-checkout").addEventListener("click", () => {
  renderCheckout();
  setView("checkout");
});

for (const btn of document.querySelectorAll("#m-wallet-grid .m-wallet-btn")) {
  btn.addEventListener("click", () => setSelectedWallet(btn.dataset.wallet));
}
if ($("m-test-pay-check")) {
  $("m-test-pay-check").addEventListener("change", renderCheckoutGCashQR);
}
if ($("btn-m-open-gcash")) {
  $("btn-m-open-gcash").addEventListener("click", () => {
    const wallet = getSelectedWallet();
    if (state.cart.length > 0 && ($("m-cust-name").value || "").trim()) {
      submitPreorder();
    } else {
      openWalletPaymentApp(wallet, $("m-checkout-total").textContent, "Checkout", "");
    }
  });
}
if ($("btn-t-open-gcash")) {
  $("btn-t-open-gcash").addEventListener("click", () => {
    const wallet = (state.activeTrack && state.activeTrack.wallet) || "GCASH";
    if (state.trackedOrder && state.activeTrack) {
      launchWalletConfirmForOrder(state.trackedOrder, state.activeTrack.token, wallet);
    } else {
      openWalletPaymentApp(wallet, $("t-total").textContent, "", "");
    }
  });
}
for (const [btnId, wCode] of [
  ["btn-t-pay-gcash", "GCASH"],
  ["btn-t-pay-maya", "MAYA"],
  ["btn-t-pay-maribank", "MARIBANK"],
]) {
  if ($(btnId)) {
    $(btnId).addEventListener("click", () => {
      if (state.activeTrack) {
        state.activeTrack.wallet = wCode;
        localStorage.setItem(ACTIVE_TRACK_KEY, JSON.stringify(state.activeTrack));
      }
      if (state.trackedOrder && state.activeTrack) {
        launchWalletConfirmForOrder(state.trackedOrder, state.activeTrack.token, wCode);
      } else {
        openWalletPaymentApp(wCode, $("t-total").textContent, "", "");
      }
    });
  }
}
if ($("btn-m-save-qr")) {
  $("btn-m-save-qr").addEventListener("click", savePaymentQRImage);
}
if ($("btn-t-save-qr")) {
  $("btn-t-save-qr").addEventListener("click", savePaymentQRImage);
}
if ($("btn-m-zoom-qr")) {
  $("btn-m-zoom-qr").addEventListener("click", () => openQRZoom($("m-checkout-total").textContent));
}
if ($("btn-t-zoom-qr")) {
  $("btn-t-zoom-qr").addEventListener("click", () => openQRZoom($("t-total").textContent));
}
if ($("btn-close-qr-zoom")) {
  $("btn-close-qr-zoom").addEventListener("click", () => $("m-qr-zoom-overlay").classList.add("hidden"));
}
if ($("btn-t-test-pay")) {
  $("btn-t-test-pay").addEventListener("click", runTrackerTestPayment);
}

$("btn-back-shop").addEventListener("click", () => setView("shop"));
$("btn-submit-preorder").addEventListener("click", submitPreorder);
$("btn-refresh-tracker").addEventListener("click", refreshTracker);

$("btn-view-tracker").addEventListener("click", () => {
  refreshTracker();
  setView("tracker");
});

$("btn-new-preorder").addEventListener("click", () => {
  setView("shop");
  loadCatalog();
});

$("btn-reorder-last").addEventListener("click", () => {
  try {
    const last = JSON.parse(localStorage.getItem(LAST_BASKET_KEY) || "[]");
    let added = 0;
    for (const item of last) {
      const prod = state.products.find((p) => p.id === item.product_id && p.stock_milli > 0);
      if (prod && item.qty_milli > 0) {
        adjustCart(prod, item.qty_milli);
        added++;
      }
    }
    renderReorderBanner();
    showToast(added ? `Loaded ${added} item${added === 1 ? "" : "s"} from last basket` : "Last basket items are currently sold out");
  } catch (_) {}
});

// Hidden 3-second brand long-press opens Server/Hub Setup inside the Online Ordering APK
const brandEl = document.querySelector(".m-brand");
if (brandEl) {
  let holdTimer = null;
  const startHold = () => {
    clearTimeout(holdTimer);
    holdTimer = setTimeout(() => {
      if (window.AgriTablet && typeof window.AgriTablet.openHubConfig === "function") {
        window.AgriTablet.openHubConfig();
      }
    }, 3000);
  };
  const cancelHold = () => clearTimeout(holdTimer);
  brandEl.addEventListener("pointerdown", startHold);
  brandEl.addEventListener("pointerup", cancelHold);
  brandEl.addEventListener("pointerleave", cancelHold);
  brandEl.addEventListener("pointercancel", cancelHold);
}

// Restore saved active tracker on Android reload (and open Tracker directly when returning from ?paid=1 gateway redirect)
try {
  const savedTrack = JSON.parse(localStorage.getItem(ACTIVE_TRACK_KEY) || "null");
  if (savedTrack && savedTrack.id && savedTrack.token) {
    state.activeTrack = savedTrack;
    $("btn-view-tracker").classList.remove("hidden");
    refreshTracker();
    if (new URLSearchParams(window.location.search).get("paid") === "1") {
      setView("tracker");
      showToast("Returned from wallet payment — refreshing order status...");
    }
  }
} catch (_) {}

loadCatalog();
let latestSplash = null;
initLaunchSplash("online").then((sp) => {
  latestSplash = sp;
});
if ($("btn-show-splash")) {
  $("btn-show-splash").addEventListener("click", async () => {
    try {
      const fresh = await fetchJSON("/api/v1/splash");
      latestSplash = fresh;
    } catch (_) {}
    showSplashOverlay(latestSplash, { force: true, surface: "online" });
  });
}
// Lightweight background refresh when customer is watching an active (non-terminal) order
setInterval(() => {
  if (state.view !== "tracker" || !state.activeTrack) return;
  if (document.visibilityState !== "visible") return;
  const st = state.trackedOrder && state.trackedOrder.status;
  if (st === "COMPLETED" || st === "CANCELLED" || st === "VOIDED") return;
  refreshTracker();
}, 6000);

if ("serviceWorker" in navigator) {
  navigator.serviceWorker.register("/sw.js").catch(() => {});
}

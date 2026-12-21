import { api, connectEvents } from "./api.js";
import { el } from "./format.js";

// Customer Display — High-visibility live queue renderer for secondary monitor / LAN laptop
const preparingEl = document.getElementById("cust-preparing");
const readyEl = document.getElementById("cust-ready");
const storeNameEl = document.getElementById("cust-store-name");
const storeSubEl = document.getElementById("cust-store-sub");
const clockEl = document.getElementById("cust-clock");

function updateClock() {
  const now = new Date();
  clockEl.textContent = now.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", second: "2-digit" });
}

function renderColumn(container, orders, emptyText) {
  container.replaceChildren();
  if (!orders.length) {
    container.appendChild(el("div", { style: "color: var(--ui-ink-muted); font-size: 1rem;", text: emptyText }));
    return;
  }
  for (const ord of orders) {
    container.appendChild(
      el("div", { class: "cust-ticket" }, [
        el("div", { class: "cust-num", text: ord.queue_number }),
        el("div", { class: "cust-meta", text: ord.vehicle_tag ? `${ord.lane} • ${ord.vehicle_tag}` : ord.lane }),
      ])
    );
  }
}

async function refresh() {
  try {
    const [settings, ordRes] = await Promise.all([api.getSettings(), api.listOrders({ active: true })]);
    storeNameEl.textContent = settings.store_name || "Agry Drive-Thru Market";
    storeSubEl.textContent = settings.store_address || "Drive-Thru Order Status";

    const orders = ordRes.orders || [];
    const preparing = orders.filter((o) => o.status === "QUEUED" || o.status === "PACKING");
    const ready = orders.filter((o) => o.status === "READY");
    renderColumn(preparingEl, preparing, "No vehicles currently packing.");
    renderColumn(readyEl, ready, "No orders waiting at pickup window.");
  } catch (err) {
    console.error("customer display refresh failed:", err);
  }
}

updateClock();
setInterval(updateClock, 1000);
refresh();

api
  .health()
  .then((h) => {
    const syncMode = h && h.sync_mode === "poll" ? "poll" : "sse";
    connectEvents({
      syncMode,
      pollIntervalMs: 10000,
      onEvent: () => refresh(),
      onStatus: () => {},
    });
  })
  .catch(() => {
    setInterval(refresh, 12000);
  });

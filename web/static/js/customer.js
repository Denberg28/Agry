import { api, connectEvents } from "./api.js";
import { el } from "./format.js";

// Customer Display — High-contrast lane-aware live queue renderer (zero PII / financials)
const preparingEl = document.getElementById("cust-preparing");
const readyEl = document.getElementById("cust-ready");
const preparingCountEl = document.getElementById("cust-preparing-count");
const readyCountEl = document.getElementById("cust-ready-count");
const laneBarEl = document.getElementById("cust-lane-bar");
const storeNameEl = document.getElementById("cust-store-name");
const storeSubEl = document.getElementById("cust-store-sub");
const clockEl = document.getElementById("cust-clock");

let activeLane = new URLSearchParams(window.location.search).get("lane") || "";

function updateClock() {
  const now = new Date();
  clockEl.textContent = now.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", second: "2-digit" });
}

function renderLaneBar(summary) {
  if (!laneBarEl) return;
  const totalAll = (summary || []).reduce((acc, s) => acc + (s.total || 0), 0);
  const pills = [
    el("button", {
      type: "button",
      class: `cust-lane-pill ${!activeLane ? "active" : ""}`,
      text: `All Lanes (${totalAll})`,
      onClick: () => {
        activeLane = "";
        updateLaneQueryParam("");
        refresh();
      },
    }),
    ...(summary || []).map((s) =>
      el("button", {
        type: "button",
        class: `cust-lane-pill ${activeLane.toLowerCase() === s.lane.toLowerCase() ? "active" : ""}`,
        text: `${s.lane} • ${s.ready} ready / ${s.total} active`,
        onClick: () => {
          activeLane = s.lane;
          updateLaneQueryParam(s.lane);
          refresh();
        },
      })
    ),
  ];
  laneBarEl.replaceChildren(...pills);
}

function updateLaneQueryParam(lane) {
  try {
    const u = new URL(window.location.href);
    if (lane) u.searchParams.set("lane", lane);
    else u.searchParams.delete("lane");
    window.history.replaceState({}, "", u.toString());
  } catch (_) {}
}

function renderColumn(container, orders, emptyText) {
  container.replaceChildren();
  if (!orders.length) {
    container.appendChild(el("div", { style: "grid-column: 1 / -1; color: var(--ui-ink-muted); font-size: 1.05rem;", text: emptyText }));
    return;
  }
  for (const ord of orders) {
    container.appendChild(
      el("div", { class: "cust-ticket" }, [
        el("div", { class: "cust-num", text: ord.queue_number }),
        el("div", { class: "cust-lane-tag", text: ord.lane || "Lane 1" }),
        ord.vehicle_tag ? el("div", { class: "cust-meta", text: ord.vehicle_tag }) : null,
      ])
    );
  }
}

async function refresh() {
  try {
    const data = await api.displayQueue(activeLane);
    storeNameEl.textContent = (data && data.store_name) || "Agri Drive Thru";
    const subBase = (data && data.store_address) || "Order Status";
    storeSubEl.textContent = activeLane ? `${subBase} • ${activeLane}` : subBase;

    renderLaneBar((data && data.lane_summary) || []);

    const fallbackOrders = (data && data.orders) || [];
    const preparing = Array.isArray(data && data.preparing)
      ? data.preparing
      : fallbackOrders.filter((o) => o.status === "QUEUED" || o.status === "PACKING");
    const ready = Array.isArray(data && data.ready)
      ? data.ready
      : fallbackOrders.filter((o) => o.status === "READY");

    if (preparingCountEl) preparingCountEl.textContent = String(preparing.length);
    if (readyCountEl) readyCountEl.textContent = String(ready.length);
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
    setInterval(() => {
      if (document.visibilityState === "visible" && navigator.onLine !== false) refresh();
    }, 12000);
  });

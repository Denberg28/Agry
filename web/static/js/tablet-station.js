// Tablet Station Controller — Dedicated Touchscreen Packing Bay & Pickup Window
// Syncs live with the Windows Cashier Hub (agry.exe) via SSE (/api/v1/events) + polling fallback.

import { api, connectEvents, getStoredPin, setStoredPin, setAdminToken } from "./api.js";
import { initLaunchSplash, showSplashOverlay } from "./splash.js";

(() => {
  const station = document.body.dataset.station === "pickup" ? "pickup" : "packing";
  const $ = (id) => document.getElementById(id);

  const STATION_NAME_KEY = `agry_station_name_${station}`;
  const DEFAULT_LANE_KEY = `agry_default_lane_${station}`;

  const state = {
    settings: { store_name: "Agri Drive Thru", currency_symbol: "₱", lanes: ["Lane 1", "Lane 2", "Walk-up"], sla_warn_sec: 180, sla_crit_sec: 360 },
    health: null,
    admin: { authenticated: false, username: "", role: "" },
    shift: null,
    orders: [],
    todayOrders: [],
    stationName: station === "pickup" ? "Pickup Lane 1" : "Packing 1",
    defaultLane: station === "pickup" ? "Lane 1" : "All",
    selectedLane: "All",
    mineOnly: false,
    searchQuery: "",
    soundOn: true,
    knownQueueIds: new Set(),
    initialLoaded: false,
    syncTimer: null,
  };

  function el(tag, attrs = {}, children = []) {
    const node = document.createElement(tag);
    for (const [k, v] of Object.entries(attrs)) {
      if (v === null || v === undefined || v === false) continue;
      if (k === "text") node.textContent = String(v);
      else if (k === "class") node.className = v;
      else if (k.startsWith("on") && typeof v === "function") node.addEventListener(k.slice(2).toLowerCase(), v);
      else if (k === "disabled" && v) node.disabled = true;
      else node.setAttribute(k, String(v));
    }
    for (const c of children) {
      if (c === null || c === undefined || c === false) continue;
      node.appendChild(typeof c === "string" ? document.createTextNode(c) : c);
    }
    return node;
  }

  function toast(msg, isErr = false) {
    const stack = $("t-toast-stack");
    const node = el("div", { class: `t-toast${isErr ? " error" : ""}`, text: msg });
    stack.appendChild(node);
    setTimeout(() => node.remove(), isErr ? 4500 : 2800);
  }

  function formatMoney(cents, sym = "₱") {
    const sign = cents < 0 ? "-" : "";
    const abs = Math.abs(Math.trunc(Number(cents) || 0));
    return `${sign}${sym}${(abs / 100).toFixed(2)}`;
  }

  function formatMilli(milli) {
    const abs = Math.abs(Math.trunc(Number(milli) || 0));
    const s = `${Math.floor(abs / 1000)}.${String(abs % 1000).padStart(3, "0")}`.replace(/\.?0+$/, "");
    return milli < 0 ? `-${s}` : s;
  }

  function parseDecimalToMilli(raw) {
    const n = Number(String(raw || "").trim());
    if (!Number.isFinite(n) || n <= 0) return 0;
    return Math.round(n * 1000);
  }

  function parseDecimalToCents(raw) {
    const n = Number(String(raw || "").trim());
    if (!Number.isFinite(n) || n < 0) return 0;
    return Math.round(n * 100);
  }

  function elapsedSec(iso) {
    const t = Date.parse(iso || "");
    if (!Number.isFinite(t)) return 0;
    return Math.max(0, Math.floor((Date.now() - t) / 1000));
  }

  function fmtDur(secs) {
    const m = Math.floor(secs / 60);
    const s = secs % 60;
    return `${m}:${String(s).padStart(2, "0")}`;
  }

  function playAlertTone() {
    if (!state.soundOn) return;
    try {
      const AC = window.AudioContext || window.webkitAudioContext;
      if (!AC) return;
      const ctx = new AC();
      const osc = ctx.createOscillator();
      const gain = ctx.createGain();
      osc.type = "sine";
      osc.frequency.setValueAtTime(740, ctx.currentTime);
      osc.frequency.exponentialRampToValueAtTime(988, ctx.currentTime + 0.14);
      gain.gain.setValueAtTime(0.12, ctx.currentTime);
      gain.gain.exponentialRampToValueAtTime(0.001, ctx.currentTime + 0.35);
      osc.connect(gain);
      gain.connect(ctx.destination);
      osc.start();
      osc.stop(ctx.currentTime + 0.36);
      setTimeout(() => ctx.close().catch(() => {}), 500);
    } catch (_) {}
  }

  function openModal(title, bodyNodes, actionNodes = []) {
    const panel = $("t-modal-panel");
    const children = [
      el("div", { class: "t-modal-head" }, [
        el("h2", { text: title }),
        el("button", { class: "t-btn t-btn-sm", type: "button", text: "Close", onClick: closeModal }),
      ]),
      ...bodyNodes.filter(Boolean),
    ];
    if (actionNodes.length) {
      children.push(el("div", { class: "t-actions", style: "justify-content: flex-end;" }, actionNodes));
    }
    panel.replaceChildren(...children);
    $("t-modal-backdrop").classList.remove("hidden");
  }

  function closeModal() {
    $("t-modal-backdrop").classList.add("hidden");
    $("t-modal-panel").replaceChildren();
  }

  function setSyncState(online, label) {
    const pill = $("sync-pill");
    const txt = $("sync-pill-text");
    if (!pill || !txt) return;
    pill.classList.toggle("t-pill-live", online);
    pill.classList.toggle("t-pill-offline", !online);
    txt.textContent = label || (online ? "Live" : "Offline");
  }

  function renderTopBar() {
    const storeName = (state.settings && state.settings.store_name) || "Agri Drive Thru";
    $("station-title").textContent = station === "packing" ? `${storeName} — ${state.stationName}` : `${storeName} — ${state.stationName}`;

    const stBtn = $("btn-tablet-station");
    if (stBtn) {
      stBtn.textContent =
        station === "pickup" && state.defaultLane && state.defaultLane !== "All"
          ? `${state.stationName} (${state.defaultLane})`
          : state.stationName;
    }

    const authBtn = $("btn-tablet-auth");
    if (authBtn) {
      authBtn.textContent = state.admin.authenticated ? `${state.admin.username} (${state.admin.role})` : "Staff";
    }
    const pinBtn = $("btn-tablet-pin");
    if (pinBtn) {
      const needPin = Boolean(state.health && state.health.lan_pin_required);
      pinBtn.style.display = needPin ? "" : "none";
      pinBtn.textContent = (getStoredPin() || localStorage.getItem("agry_lan_pin")) ? "PIN ✓" : "Set PIN";
    }
    const hubBtn = $("btn-tablet-hub");
    if (hubBtn && window.AgriTablet && typeof window.AgriTablet.openHubConfig === "function") {
      hubBtn.style.display = "";
    }
    if (station === "pickup" && $("shift-pill")) {
      const open = Boolean(state.shift && state.shift.status === "OPEN");
      $("shift-pill").classList.toggle("t-pill-open", open);
      $("shift-pill").classList.toggle("t-pill-closed", !open);
      $("shift-pill-text").textContent = open ? `Shift: ${state.shift.cashier_username}` : "Shift: Closed";
    }
  }

  function renderLaneChips() {
    const wrap = $("tablet-lane-chips");
    if (!wrap) return;
    const lanes = ["All", ...(state.settings.lanes || ["Lane 1", "Lane 2", "Walk-up"])];
    wrap.replaceChildren(
      ...lanes.map((lane) => {
        const count =
          lane === "All"
            ? state.orders.length
            : state.orders.filter((o) => o.lane === lane).length;
        const lockedMark = station === "pickup" && state.defaultLane === lane && lane !== "All" ? " ★" : "";
        return el("button", {
          type: "button",
          class: `lane-chip${state.selectedLane === lane ? " active" : ""}`,
          text: `${lane}${lockedMark} (${count})`,
          onClick: () => {
            state.selectedLane = lane;
            renderLaneChips();
            renderStation();
          },
        });
      })
    );
  }

  function actorName() {
    if (state.admin && state.admin.authenticated && state.admin.username) return state.admin.username;
    return state.stationName || (station === "packing" ? "Packing 1" : "Pickup Lane 1");
  }

  async function doTransition(ord, nextStatus, reason = "") {
    try {
      await api.transitionOrder(ord.id, {
        status: nextStatus,
        expected_version: ord.version,
        actor: actorName(),
        reason,
      });
      toast(`${ord.queue_number} → ${nextStatus}`);
      await syncAll();
    } catch (err) {
      toast(err.message, true);
      await syncAll();
    }
  }

  // Atomic Packing 1 vs Packing 2 Claim Lock: assigns station with expected_version first,
  // preventing two packing tablets from accidentally double-packing the same order.
  async function startPackingWithClaim(ord) {
    try {
      const assigned = await api.assignOrder(ord.id, {
        assigned_packer: state.stationName,
        expected_version: ord.version,
        actor: actorName(),
      });
      await api.transitionOrder(ord.id, {
        status: "PACKING",
        expected_version: assigned.version,
        actor: actorName(),
      });
      toast(`${ord.queue_number} claimed by ${state.stationName}`);
      await syncAll();
    } catch (err) {
      const msg = String(err.message || "");
      if (msg.toLowerCase().includes("conflict") || msg.toLowerCase().includes("modified")) {
        toast("Already claimed by another packing station — refreshing...", true);
      } else {
        toast(msg, true);
      }
      await syncAll();
    }
  }

  async function takeOverPackingOrder(ord) {
    try {
      await api.assignOrder(ord.id, {
        assigned_packer: state.stationName,
        expected_version: ord.version,
        actor: actorName(),
      });
      toast(`${ord.queue_number} reassigned to ${state.stationName}`);
      await syncAll();
    } catch (err) {
      toast(err.message, true);
      await syncAll();
    }
  }

  // ========================================================================
  // Packing Station — Touch Weight Modal & 3-Column KDS
  // ========================================================================
  function openTouchWeightModal(ord, item) {
    let curMilli = Number(item.qty_milli || 1000);
    const input = el("input", {
      class: "t-input",
      type: "number",
      step: item.weighted ? "0.05" : "1",
      min: "0.01",
      value: formatMilli(curMilli),
      style: "font-size: 1.6rem; text-align: center;",
    });
    const deltas = item.weighted ? [-0.25, -0.05, 0.05, 0.25, 0.5, 1] : [-1, 1, 2, 5, 10, 20];
    const chips = el(
      "div",
      { class: "t-chip-grid" },
      deltas.map((d) =>
        el("button", {
          type: "button",
          class: "t-btn",
          text: d > 0 ? `+${d}` : String(d),
          onClick: () => {
            const next = Math.max(0.05, Number(input.value || 0) + d);
            input.value = String(Number(next.toFixed(3)));
          },
        })
      )
    );

    const readScaleBtn = el("button", {
      type: "button",
      class: "t-btn t-btn-info t-btn-grow",
      text: "Read Hub Scale",
      onClick: async () => {
        try {
          const r = await api.readScale();
          if (r && r.weight_milli > 0 && r.stable && !r.stale) {
            input.value = formatMilli(r.weight_milli);
            toast(`Scale: ${formatMilli(r.weight_milli)} kg (stable)`);
          } else {
            toast("Scale reading unstable or stale — retry or tap amount", true);
          }
        } catch (err) {
          toast(err.message, true);
        }
      },
    });

    openModal(
      `Weigh — ${item.product_name}`,
      [
        el("div", { style: "font-size: 14px; color: var(--ui-ink-muted);", text: `Order ${ord.queue_number} · Ordered: ${formatMilli(item.ordered_qty_milli || item.qty_milli)} ${item.unit}` }),
        input,
        chips,
      ],
      [
        item.weighted ? readScaleBtn : null,
        el("button", {
          type: "button",
          class: "t-btn t-btn-primary t-btn-grow",
          text: "Save Weight",
          onClick: async () => {
            const milli = parseDecimalToMilli(input.value);
            if (milli <= 0) {
              toast("Enter a valid weight > 0", true);
              return;
            }
            try {
              await api.updateWeight(ord.id, item.id, {
                qty_milli: milli,
                expected_version: ord.version,
                actor: actorName(),
              });
              closeModal();
              toast(`Verified ${formatMilli(milli)} ${item.unit}`);
              await syncAll();
            } catch (err) {
              toast(err.message, true);
            }
          },
        }),
      ]
    );
  }

  function renderPackingStation() {
    const sym = state.settings.currency_symbol || "₱";
    const laneFiltered = state.orders.filter((o) => state.selectedLane === "All" || o.lane === state.selectedLane);
    const filtered = state.mineOnly
      ? laneFiltered.filter((o) => o.status === "QUEUED" || !o.assigned_packer || o.assigned_packer === state.stationName)
      : laneFiltered;
    $("packing-summary").textContent = `${filtered.length} active order${filtered.length === 1 ? "" : "s"}`;
    if ($("btn-my-orders")) {
      $("btn-my-orders").classList.toggle("active", state.mineOnly);
      $("btn-my-orders").textContent = state.mineOnly ? `Mine (${state.stationName})` : "Mine Only";
    }

    const groups = {
      QUEUED: filtered.filter((o) => o.status === "QUEUED"),
      PACKING: filtered.filter((o) => o.status === "PACKING"),
      READY: filtered.filter((o) => o.status === "READY"),
    };
    $("count-queued").textContent = String(groups.QUEUED.length);
    $("count-packing").textContent = String(groups.PACKING.length);
    $("count-ready").textContent = String(groups.READY.length);

    const renderColumn = (targetId, stage, list) => {
      const col = $(targetId);
      if (!list.length) {
        col.replaceChildren(el("div", { class: "t-empty", text: `No ${stage.toLowerCase()} orders.` }));
        return;
      }
      col.replaceChildren(
        ...list.map((ord) => {
          const secs = elapsedSec(ord.created_at);
          const slaClass = secs >= (state.settings.sla_crit_sec || 360) ? "sla-crit" : secs >= (state.settings.sla_warn_sec || 180) ? "sla-warn" : "";
          const unweighed = (ord.items || []).filter((it) => it.weighted && !it.weight_verified).length;
          const assigned = String(ord.assigned_packer || "").trim();
          const isMine = assigned !== "" && assigned === state.stationName;
          const isOther = assigned !== "" && assigned !== state.stationName;

          const itemNodes = (ord.items || []).map((it) =>
            el("li", { class: "t-item-row" }, [
              el("div", {}, [
                el("div", { class: "t-item-name", text: it.product_name }),
                el("div", {
                  class: "t-item-qty",
                  text: `${formatMilli(it.qty_milli)} ${it.unit}${it.weighted ? (it.weight_verified ? " · Weighed ✓" : " · Needs Scale") : ""}`,
                }),
              ]),
              stage !== "READY"
                ? el("button", {
                    type: "button",
                    class: `t-btn t-btn-sm ${it.weighted && !it.weight_verified ? "t-btn-info" : ""}`,
                    text: it.weight_verified ? "Re-weigh" : "Weigh",
                    onClick: () => openTouchWeightModal(ord, it),
                  })
                : el("span", { style: "font-weight: 800;", text: formatMoney(it.line_total_cents, sym) }),
            ])
          );

          const actions = [];
          if (stage === "QUEUED") {
            actions.push(
              el("button", {
                type: "button",
                class: "t-btn t-btn-primary t-btn-grow",
                text: `Claim & Start (${state.stationName})`,
                onClick: () => startPackingWithClaim(ord),
              })
            );
          } else if (stage === "PACKING") {
            if (isOther) {
              actions.push(
                el("button", {
                  type: "button",
                  class: "t-btn t-btn-warn t-btn-grow",
                  text: `Take Over from ${assigned}`,
                  onClick: () => takeOverPackingOrder(ord),
                })
              );
            } else {
              actions.push(
                el("button", {
                  type: "button",
                  class: "t-btn t-btn-primary t-btn-grow",
                  text: unweighed > 0 ? `Mark Ready (${unweighed} scale)` : "Mark Ready",
                  onClick: () => doTransition(ord, "READY"),
                }),
                el("button", {
                  type: "button",
                  class: "t-btn t-btn-sm",
                  text: "Recall",
                  onClick: () => doTransition(ord, "QUEUED", "Recalled from packing tablet"),
                })
              );
            }
          } else {
            actions.push(
              el("button", {
                type: "button",
                class: "t-btn t-btn-sm t-btn-grow",
                text: "Recall to Packing",
                onClick: () => doTransition(ord, "PACKING", "Recalled for repack"),
              })
            );
          }

          return el("article", { class: `t-card${stage === "READY" ? " is-ready" : ""}${isOther && stage === "PACKING" ? " is-claimed-other" : ""}` }, [
            el("div", { class: "t-card-head" }, [
              el("div", {}, [
                el("div", { class: "t-queue", text: ord.queue_number }),
                el("div", { class: "t-badges" }, [
                  el("span", { class: "t-badge", text: ord.lane }),
                  el("span", { class: `t-badge ${ord.payment_status === "PAID" ? "paid" : "unpaid"}`, text: ord.payment_status }),
                  isMine ? el("span", { class: "t-badge mine", text: `Mine: ${assigned}` }) : null,
                  isOther ? el("span", { class: "t-badge claimed-other", text: `Claimed: ${assigned}` }) : null,
                  ord.claim_code ? el("span", { class: "t-badge", text: `CLAIM ${ord.claim_code}` }) : null,
                ]),
              ]),
              el("span", {
                class: `t-badge ${slaClass}`,
                "data-created": ord.created_at,
                text: fmtDur(secs),
              }),
            ]),
            ord.vehicle_tag || ord.customer_name
              ? el("div", { class: "t-vehicle", text: [ord.customer_name, ord.vehicle_tag].filter(Boolean).join(" • ") })
              : null,
            ord.notes ? el("div", { class: "t-note", text: `Note: ${ord.notes}` }) : null,
            el("ul", { class: "t-items" }, itemNodes),
            el("div", { class: "t-actions" }, actions),
          ]);
        })
      );
    };

    renderColumn("col-queued", "QUEUED", groups.QUEUED);
    renderColumn("col-packing", "PACKING", groups.PACKING);
    renderColumn("col-ready", "READY", groups.READY);
  }

  // ========================================================================
  // Pickup Station — Touch Payment, Verification & Hub Thermal Reprint
  // ========================================================================
  function openTouchPayModal(ord) {
    const sym = state.settings.currency_symbol || "₱";
    const total = Number(ord.total_cents || 0);
    const tenderedInput = el("input", {
      class: "t-input",
      type: "number",
      step: "0.01",
      min: "0",
      value: (total / 100).toFixed(2),
      style: "font-size: 1.5rem; text-align: center;",
    });
    const methodSel = el("select", { class: "t-input" }, [
      el("option", { value: "CASH", text: "Cash" }),
      el("option", { value: "GCASH", text: "GCash (Confirmed)" }),
      el("option", { value: "QRPH", text: "QR Ph (Confirmed)" }),
      el("option", { value: "VOUCHER", text: "Voucher" }),
    ]);
    const refInput = el("input", { class: "t-input", type: "text", placeholder: "Reference # (optional)" });
    const changeBox = el("div", {
      style: "font-size: 1.4rem; font-weight: 900; text-align: center; color: var(--ui-primary);",
      text: `Change: ${formatMoney(0, sym)}`,
    });

    const updateChange = () => {
      const diff = parseDecimalToCents(tenderedInput.value) - total;
      if (diff < 0) {
        changeBox.style.color = "#dc2626";
        changeBox.textContent = `Short by ${formatMoney(-diff, sym)}`;
      } else {
        changeBox.style.color = "var(--ui-primary)";
        changeBox.textContent = `Change: ${formatMoney(diff, sym)}`;
      }
    };
    tenderedInput.addEventListener("input", updateChange);

    const bills = [
      { label: "Exact", val: total },
      { label: `${sym}100`, val: 10000 },
      { label: `${sym}500`, val: 50000 },
      { label: `${sym}1000`, val: 100000 },
      { label: `${sym}2000`, val: 200000 },
      { label: `${sym}5000`, val: 500000 },
    ];
    const billGrid = el(
      "div",
      { class: "t-chip-grid" },
      bills.map((b) =>
        el("button", {
          type: "button",
          class: "t-btn",
          text: b.label,
          onClick: () => {
            tenderedInput.value = (b.val / 100).toFixed(2);
            updateChange();
          },
        })
      )
    );

    openModal(
      `Collect Payment — ${ord.queue_number}`,
      [
        el("div", { style: "font-size: 1.35rem; font-weight: 900; text-align: center;", text: `Total Due: ${formatMoney(total, sym)}` }),
        methodSel,
        tenderedInput,
        billGrid,
        changeBox,
        refInput,
      ],
      [
        el("button", {
          type: "button",
          class: "t-btn t-btn-primary t-btn-grow",
          text: ord.status === "READY" ? "Confirm Pay & Release" : "Confirm Payment",
          onClick: async () => {
            const tendered = parseDecimalToCents(tenderedInput.value);
            if (methodSel.value === "CASH" && tendered < total) {
              toast("Amount tendered is less than total", true);
              return;
            }
            try {
              const paid = await api.payOrder(ord.id, {
                payment_method: methodSel.value,
                payment_ref: refInput.value.trim(),
                amount_tendered_cents: methodSel.value === "CASH" ? tendered : total,
                expected_version: ord.version,
                complete_order: ord.status === "READY",
                actor: actorName(),
              });
              closeModal();
              await syncAll();
              if (methodSel.value === "CASH") {
                const change = Math.max(0, (paid && typeof paid.change_cents === "number" ? paid.change_cents : tendered - total));
                openModal(
                  `Cash Payment Recorded — ${ord.queue_number}`,
                  [
                    el("div", {
                      style: "padding:12px; border-radius:10px; border:2px solid #d97706; background:#fffbeb; color:#92400e; text-align:center;",
                    }, [
                      el("div", { style: "font-size:12px; font-weight:800; text-transform:uppercase;", text: "Cash Register Open" }),
                      el("div", { style: "font-size:1.6rem; font-weight:900; margin-top:4px; color:#1b5e3a;", text: `Change Due: ${formatMoney(change, sym)}` }),
                      el("div", { style: "font-size:13px; margin-top:4px;", text: `Due: ${formatMoney(total, sym)} · Tendered: ${formatMoney(tendered, sym)}` }),
                      el("div", { style: "font-size:12px; margin-top:6px; opacity:0.9;", text: "Receipts print exclusively at the Cashier Area." }),
                    ]),
                  ],
                  [
                    el("button", {
                      type: "button",
                      class: "t-btn t-btn-primary t-btn-grow",
                      text: "Close Cash Register — Next Transaction",
                      onClick: () => {
                        closeModal();
                        toast("Cash register closed — ready for next transaction");
                      },
                    }),
                  ]
                );
              } else {
                toast(`Paid ${ord.queue_number}`);
              }
            } catch (err) {
              toast(err.message, true);
            }
          },
        }),
      ]
    );
  }

  function openTouchVerifyModal(ord) {
    let method = ord.claim_code ? "CLAIM_CODE" : "QUEUE_TICKET";
    const methods = [
      ["QUEUE_TICKET", "Queue Ticket"],
      ["VEHICLE_PLATE", "Vehicle Plate"],
      ["CLAIM_CODE", "Claim Code"],
      ["CUSTOMER_NAME", "Customer Name"],
    ];
    const noteInput = el("input", { class: "t-input", type: "text", placeholder: "Optional pickup note" });
    const btns = [];
    const methodGrid = el(
      "div",
      { class: "t-chip-grid", style: "grid-template-columns: repeat(2, minmax(0, 1fr));" },
      methods.map(([code, label]) => {
        const b = el("button", {
          type: "button",
          class: `t-btn${code === method ? " t-btn-primary" : ""}`,
          text: label,
          onClick: () => {
            method = code;
            btns.forEach(([c, node]) => node.classList.toggle("t-btn-primary", c === method));
          },
        });
        btns.push([code, b]);
        return b;
      })
    );

    openModal(
      `Verify & Release — ${ord.queue_number}`,
      [
        el("div", { style: "font-size: 14px; color: var(--ui-ink-secondary);", text: [ord.lane, ord.customer_name, ord.vehicle_tag, ord.claim_code ? `Claim: ${ord.claim_code}` : ""].filter(Boolean).join(" • ") }),
        methodGrid,
        noteInput,
      ],
      [
        el("button", {
          type: "button",
          class: "t-btn t-btn-primary t-btn-grow",
          text: "Confirm Release",
          onClick: async () => {
            try {
              await api.verifyPickup(ord.id, {
                verification_method: method,
                claim_code: ord.claim_code || "",
                notes: noteInput.value.trim(),
                expected_version: ord.version,
                complete_order: true,
                actor: actorName(),
              });
              closeModal();
              toast(`Released ${ord.queue_number}`);
              await syncAll();
            } catch (err) {
              toast(err.message, true);
            }
          },
        }),
      ]
    );
  }

  function renderPickupStation() {
    const sym = state.settings.currency_symbol || "₱";
    const q = state.searchQuery.trim().toLowerCase();
    const filtered = state.orders
      .filter((o) => {
        if (state.selectedLane !== "All" && o.lane !== state.selectedLane) return false;
        if (!q) return true;
        return (
          (o.queue_number || "").toLowerCase().includes(q) ||
          (o.vehicle_tag || "").toLowerCase().includes(q) ||
          (o.customer_name || "").toLowerCase().includes(q) ||
          (o.claim_code || "").toLowerCase().includes(q)
        );
      })
      .sort((a, b) => {
        const rank = { READY: 0, PACKING: 1, QUEUED: 2 };
        return (rank[a.status] ?? 9) - (rank[b.status] ?? 9) || a.id - b.id;
      });

    const grid = $("pickup-grid");
    if (!filtered.length) {
      grid.replaceChildren(el("div", { class: "t-empty", text: "No active drive-thru orders matching filter." }));
    } else {
      grid.replaceChildren(
        ...filtered.map((ord) => {
          const actions = [];
          if (ord.payment_status !== "PAID") {
            actions.push(
              el("button", {
                type: "button",
                class: "t-btn t-btn-primary t-btn-grow",
                text: ord.status === "READY" ? "Collect & Release" : "Collect Payment",
                onClick: () => openTouchPayModal(ord),
              })
            );
          } else if (ord.status === "READY") {
            actions.push(
              el("button", {
                type: "button",
                class: "t-btn t-btn-primary t-btn-grow",
                text: "Verify & Release",
                onClick: () => openTouchVerifyModal(ord),
              })
            );
          }
          actions.push(
            el("button", {
              type: "button",
              class: "t-btn t-btn-info",
              text: "Print Receipt",
              onClick: () => printOnWindowsHub(ord),
            })
          );
          if (ord.status === "READY") {
            actions.push(
              el("button", {
                type: "button",
                class: "t-btn t-btn-sm",
                text: "Recall",
                onClick: () => doTransition(ord, "PACKING", "Recalled from pickup tablet"),
              })
            );
          }

          return el("article", { class: `t-card${ord.status === "READY" ? " is-ready" : ""}` }, [
            el("div", { class: "t-card-head" }, [
              el("div", {}, [
                el("div", { class: "t-queue", text: `${ord.queue_number} · ${ord.status}` }),
                el("div", { class: "t-badges" }, [
                  el("span", { class: "t-badge", text: ord.lane }),
                  el("span", { class: `t-badge ${ord.payment_status === "PAID" ? "paid" : "unpaid"}`, text: ord.payment_status }),
                  ord.claim_code ? el("span", { class: "t-badge", text: `CLAIM ${ord.claim_code}` }) : null,
                ]),
              ]),
              el("div", { style: "font-size: 1.35rem; font-weight: 900;", text: formatMoney(ord.total_cents, sym) }),
            ]),
            ord.vehicle_tag || ord.customer_name
              ? el("div", { class: "t-vehicle", text: [ord.customer_name, ord.vehicle_tag].filter(Boolean).join(" • ") })
              : null,
            el(
              "ul",
              { class: "t-items" },
              (ord.items || []).map((it) =>
                el("li", { class: "t-item-row" }, [
                  el("span", { class: "t-item-name", text: `${formatMilli(it.qty_milli)} ${it.unit} ${it.product_name}` }),
                  el("span", { style: "font-weight: 700;", text: formatMoney(it.line_total_cents, sym) }),
                ])
              )
            ),
            el("div", { class: "t-actions" }, actions),
          ]);
        })
      );
    }

    const done = state.todayOrders.filter((o) => o.status === "COMPLETED");
    $("completed-summary").textContent = `Completed Today (${done.length})`;
    $("completed-list").replaceChildren(
      ...done.slice(0, 20).map((ord) =>
        el("div", { class: "completed-row" }, [
          el("div", {}, [
            el("strong", { text: ord.queue_number }),
            el("span", { style: "margin-left: 8px; color: var(--ui-ink-muted);", text: `${ord.lane} · ${formatMoney(ord.total_cents, sym)}` }),
          ]),
          el("span", {
            style: "font-size: 12px; color: var(--ui-ink-muted); font-weight: 600;",
            text: "Printed at Cashier",
          }),
        ])
      )
    );
  }

  function renderStation() {
    if (station === "packing") renderPackingStation();
    else renderPickupStation();
  }

  // ========================================================================
  // Tablet Staff Login & LAN PIN Modals
  // ========================================================================
  function openStaffModal() {
    if (state.admin.authenticated) {
      openModal(
        `Signed In — ${state.admin.username}`,
        [el("div", { style: "font-size: 14px;", text: `Role: ${state.admin.role}` })],
        [
          el("button", {
            type: "button",
            class: "t-btn t-btn-danger t-btn-grow",
            text: "Sign Out",
            onClick: async () => {
              try {
                await api.adminLogout();
              } catch (_) {}
              setAdminToken("");
              state.admin = { authenticated: false, username: "", role: "" };
              renderTopBar();
              closeModal();
              toast("Signed out");
            },
          }),
        ]
      );
      return;
    }
    const uIn = el("input", { class: "t-input", type: "text", placeholder: "Username", autocomplete: "username" });
    const pIn = el("input", { class: "t-input", type: "password", placeholder: "Password", autocomplete: "current-password" });
    openModal(
      "Staff Sign-In",
      [uIn, pIn],
      [
        el("button", {
          type: "button",
          class: "t-btn t-btn-primary t-btn-grow",
          text: "Sign In",
          onClick: async () => {
            try {
              const res = await api.adminLogin(uIn.value.trim(), pIn.value);
              if (res && res.token) setAdminToken(res.token);
              state.admin = { authenticated: true, username: res.username, role: res.role };
              renderTopBar();
              closeModal();
              toast(`Signed in as ${res.username}`);
              await syncAll();
            } catch (err) {
              toast(err.message, true);
            }
          },
        }),
      ]
    );
  }

  function openPinModal() {
    const pinIn = el("input", {
      class: "t-input",
      type: "password",
      inputmode: "numeric",
      placeholder: "Enter Cashier Hub LAN PIN",
      value: getStoredPin() || localStorage.getItem("agry_lan_pin") || "",
    });
    openModal(
      "Station LAN PIN",
      [pinIn],
      [
        el("button", {
          type: "button",
          class: "t-btn t-btn-primary t-btn-grow",
          text: "Save PIN",
          onClick: () => {
            const nextPin = pinIn.value.trim();
            if (nextPin) localStorage.setItem("agry_lan_pin", nextPin);
            else localStorage.removeItem("agry_lan_pin");
            setStoredPin(nextPin);
            renderTopBar();
            closeModal();
            toast("LAN PIN updated");
            syncAll();
            sendHeartbeat();
          },
        }),
      ]
    );
  }

  function sendHeartbeat() {
    const lane = station === "pickup" ? state.defaultLane || state.selectedLane || "All" : "All";
    return api
      .sendStationHeartbeat({
        station_name: state.stationName,
        role: station,
        lane,
      })
      .catch(() => {});
  }

  function initStationIdentity() {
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
    if (!name) name = localStorage.getItem(STATION_NAME_KEY) || (station === "pickup" ? "Pickup Lane 1" : "Packing 1");
    if (!lane) lane = localStorage.getItem(DEFAULT_LANE_KEY) || (station === "pickup" ? "Lane 1" : "All");

    state.stationName = name;
    state.defaultLane = lane;
    if (station === "pickup" && lane && lane !== "All") {
      state.selectedLane = lane;
    }
  }

  function openStationConfigModal() {
    const nameIn = el("input", {
      class: "t-input",
      type: "text",
      placeholder: station === "pickup" ? "Pickup Lane 1" : "Packing 1",
      value: state.stationName,
    });
    const laneSel = el(
      "select",
      { class: "t-input" },
      ["All", ...(state.settings.lanes || ["Lane 1", "Lane 2", "Walk-up"])].map((l) => {
        const opt = el("option", { value: l, text: l === "All" ? "All Lanes (Unlocked)" : `Sticky Lock: ${l}` });
        if (l === state.defaultLane) opt.selected = true;
        return opt;
      })
    );

    const presets =
      station === "pickup"
        ? [
            { label: "Pickup Lane 1", lane: "Lane 1" },
            { label: "Pickup Lane 2", lane: "Lane 2" },
            { label: "Pickup Walkup", lane: "Walk-up" },
          ]
        : [
            { label: "Packing 1", lane: "All" },
            { label: "Packing 2", lane: "All" },
          ];

    const presetRow = el(
      "div",
      { class: "t-chip-grid" },
      presets.map((p) =>
        el("button", {
          type: "button",
          class: "t-btn t-btn-sm",
          text: p.label,
          onClick: () => {
            nameIn.value = p.label;
            laneSel.value = p.lane;
          },
        })
      )
    );

    const body = [
      el("div", { style: "font-size: 13px; color: var(--ui-ink-muted);", text: "Quick 5-Tablet Booth Preset:" }),
      presetRow,
      el("div", { style: "font-size: 13px; font-weight: 700;", text: "Station Name" }),
      nameIn,
    ];
    if (station === "pickup") {
      body.push(el("div", { style: "font-size: 13px; font-weight: 700;", text: "Sticky Default Lane" }), laneSel);
    }

    openModal("Tablet Station Role", body, [
      el("button", {
        type: "button",
        class: "t-btn t-btn-primary t-btn-grow",
        text: "Save Station Role",
        onClick: () => {
          const nextName = nameIn.value.trim() || (station === "pickup" ? "Pickup Lane 1" : "Packing 1");
          const nextLane = station === "pickup" ? laneSel.value || "All" : "All";
          state.stationName = nextName;
          state.defaultLane = nextLane;
          localStorage.setItem(STATION_NAME_KEY, nextName);
          localStorage.setItem(DEFAULT_LANE_KEY, nextLane);
          if (station === "pickup") {
            state.selectedLane = nextLane;
          }
          renderTopBar();
          renderLaneChips();
          renderStation();
          closeModal();
          sendHeartbeat();
          toast(`Station set: ${nextName}${station === "pickup" && nextLane !== "All" ? ` (${nextLane})` : ""}`);
        },
      }),
    ]);
  }

  let consecutiveSyncFailures = 0;

  function openStationMenuModal() {
    const isDark = (document.documentElement.getAttribute("data-theme") || "light") === "dark";
    const needPin = Boolean(state.health && state.health.lan_pin_required);
    const hasNativeBridge = Boolean(window.AgriTablet && typeof window.AgriTablet.openHubConfig === "function");

    const rows = [
      el("button", {
        type: "button",
        class: "t-btn t-btn-primary",
        style: "width:100%; justify-content:space-between;",
        text: state.admin.authenticated
          ? `Staff: ${state.admin.username} (${state.admin.role})`
          : "Staff Sign-In",
        onClick: () => {
          closeModal();
          openStaffModal();
        },
      }),
      el("button", {
        type: "button",
        class: "t-btn",
        style: "width:100%;",
        text: `Station Role: ${state.stationName}`,
        onClick: () => {
          closeModal();
          openStationConfigModal();
        },
      }),
      el("button", {
        type: "button",
        class: "t-btn",
        style: "width:100%;",
        text: state.soundOn ? "🔔 Alert Sound: ON" : "🔕 Alert Sound: OFF",
        onClick: () => {
          state.soundOn = !state.soundOn;
          if (state.soundOn) playAlertTone();
          closeModal();
          openStationMenuModal();
        },
      }),
      el("button", {
        type: "button",
        class: "t-btn",
        style: "width:100%;",
        text: isDark ? "☀ Switch to Daylight Theme" : "🌙 Switch to Night Theme",
        onClick: () => {
          const next = isDark ? "light" : "dark";
          document.documentElement.setAttribute("data-theme", next);
          localStorage.setItem("agry_theme", next);
          closeModal();
          openStationMenuModal();
        },
      }),
    ];

    if (needPin) {
      rows.push(
        el("button", {
          type: "button",
          class: "t-btn",
          style: "width:100%;",
          text: (getStoredPin() || localStorage.getItem("agry_lan_pin")) ? "🔑 LAN PIN: Saved (Edit)" : "🔑 Set LAN Write PIN",
          onClick: () => {
            closeModal();
            openPinModal();
          },
        })
      );
    }

    if (hasNativeBridge) {
      rows.push(
        el("button", {
          type: "button",
          class: "t-btn",
          style: "width:100%;",
          text: "📡 Scan & Reconnect Cashier PC",
          onClick: () => {
            closeModal();
            if (typeof window.AgriTablet.requestReconnect === "function") {
              window.AgriTablet.requestReconnect();
            } else {
              window.AgriTablet.openHubConfig();
            }
          },
        }),
        el("button", {
          type: "button",
          class: "t-btn",
          style: "width:100%;",
          text: "⚙ Hub IP & Setup",
          onClick: () => {
            closeModal();
            window.AgriTablet.openHubConfig();
          },
        })
      );
    }

    openModal("Station Menu", [el("div", { style: "display:grid; gap:10px;" }, rows)], [
      el("button", {
        type: "button",
        class: "t-btn t-btn-grow",
        text: "Refresh Now",
        onClick: () => {
          closeModal();
          syncAll();
          sendHeartbeat();
        },
      }),
    ]);
  }

  async function syncAll() {
    try {
      const today = new Date(Date.now() + 8 * 3600 * 1000).toISOString().slice(0, 10);
      const calls = [
        api.health(),
        api.getSettings(),
        api.listOrders({ active: true }),
        api.adminStatus().catch(() => ({ authenticated: false })),
      ];
      if (station === "pickup") {
        calls.push(api.listOrders({ date: today, limit: 80 }).catch(() => ({ orders: [] })));
        calls.push(api.currentShift().catch(() => ({ shift: null })));
      }
      const res = await Promise.all(calls);
      consecutiveSyncFailures = 0;
      state.health = res[0];
      if (res[1]) state.settings = res[1];
      state.orders = (res[2] && res[2].orders) || [];
      if (res[3]) state.admin = res[3];
      if (station === "pickup") {
        state.todayOrders = (res[4] && res[4].orders) || [];
        state.shift = res[5] ? res[5].shift : null;
      }

      // Chime when a new order enters QUEUED (packing) or READY in this tablet's active lane (pickup)
      const watchStatus = station === "packing" ? "QUEUED" : "READY";
      const watched = state.orders.filter(
        (o) => o.status === watchStatus && (state.selectedLane === "All" || o.lane === state.selectedLane)
      );
      if (state.initialLoaded) {
        const hasNew = watched.some((o) => !state.knownQueueIds.has(o.id));
        if (hasNew) playAlertTone();
      }
      state.knownQueueIds = new Set(watched.map((o) => o.id));
      state.initialLoaded = true;

      setSyncState(true, "Live");
      renderTopBar();
      renderLaneChips();
      renderStation();
    } catch (err) {
      consecutiveSyncFailures += 1;
      setSyncState(false, "Reconnecting...");
      // If Cashier PC restarted with a new DHCP IP, ask native APK bridge to auto-discover and reconnect!
      if (consecutiveSyncFailures >= 3 && window.AgriTablet && typeof window.AgriTablet.requestReconnect === "function") {
        consecutiveSyncFailures = 0;
        try {
          window.AgriTablet.requestReconnect();
        } catch (_) {}
      }
    }
  }

  function initTheme() {
    const saved = localStorage.getItem("agry_theme") || "light";
    document.documentElement.setAttribute("data-theme", saved);
    if ($("btn-tablet-theme")) $("btn-tablet-theme").textContent = saved === "dark" ? "Light" : "Night";
  }

  function bindEvents() {
    let savedPin = localStorage.getItem("agry_lan_pin") || "";
    if (window.AgriTablet && typeof window.AgriTablet.getPin === "function") {
      try {
        const nativePin = window.AgriTablet.getPin();
        if (nativePin) {
          savedPin = nativePin;
          localStorage.setItem("agry_lan_pin", nativePin);
        }
      } catch (_) {}
    }
    if (savedPin) setStoredPin(savedPin);

    initStationIdentity();

    if ($("btn-tablet-station")) {
      $("btn-tablet-station").addEventListener("click", openStationConfigModal);
    }
    if ($("btn-tablet-menu")) {
      $("btn-tablet-menu").addEventListener("click", openStationMenuModal);
    }
    if ($("sync-pill")) {
      $("sync-pill").addEventListener("click", () => {
        syncAll();
        sendHeartbeat();
      });
    }
    if ($("btn-my-orders")) {
      $("btn-my-orders").addEventListener("click", () => {
        state.mineOnly = !state.mineOnly;
        renderPackingStation();
      });
    }

    if ($("btn-sound")) {
      $("btn-sound").addEventListener("click", () => {
        state.soundOn = !state.soundOn;
        $("btn-sound").textContent = state.soundOn ? "Sound: ON" : "Sound: OFF";
        if (state.soundOn) playAlertTone();
      });
    }
    if ($("btn-tablet-auth")) $("btn-tablet-auth").addEventListener("click", openStaffModal);
    if ($("btn-tablet-pin")) $("btn-tablet-pin").addEventListener("click", openPinModal);
    if ($("btn-tablet-hub")) {
      $("btn-tablet-hub").addEventListener("click", () => {
        if (window.AgriTablet && typeof window.AgriTablet.openHubConfig === "function") {
          window.AgriTablet.openHubConfig();
        }
      });
    }
    if ($("btn-tablet-refresh")) {
      $("btn-tablet-refresh").addEventListener("click", () => {
        syncAll();
        sendHeartbeat();
      });
    }
    if ($("btn-tablet-theme")) {
      $("btn-tablet-theme").addEventListener("click", () => {
        const cur = document.documentElement.getAttribute("data-theme") || "light";
        const next = cur === "dark" ? "light" : "dark";
        document.documentElement.setAttribute("data-theme", next);
        localStorage.setItem("agry_theme", next);
        $("btn-tablet-theme").textContent = next === "dark" ? "Light" : "Night";
      });
    }
    if ($("pickup-search")) {
      $("pickup-search").addEventListener("input", (e) => {
        state.searchQuery = e.target.value;
        renderPickupStation();
      });
    }

    // Prevent modal exit on drag-select release outside modal window
    let backdropDown = false;
    $("t-modal-backdrop").addEventListener("mousedown", (e) => {
      backdropDown = e.target === $("t-modal-backdrop");
    });
    $("t-modal-backdrop").addEventListener("click", (e) => {
      const ok = backdropDown && e.target === $("t-modal-backdrop");
      backdropDown = false;
      if (ok) closeModal();
    });
  }

  initTheme();
  bindEvents();
  let latestTabletSplash = null;
  initLaunchSplash(station).then((sp) => {
    latestTabletSplash = sp;
  });
  if ($("btn-tablet-splash")) {
    $("btn-tablet-splash").addEventListener("click", async () => {
      try {
        latestTabletSplash = await api.getSplash();
      } catch (_) {}
      showSplashOverlay(latestTabletSplash, { force: true, surface: station });
    });
  }
  syncAll().then(() => sendHeartbeat());
  setInterval(() => {
    if (document.visibilityState === "visible" && navigator.onLine !== false) sendHeartbeat();
  }, 15000);

  // Live SSE sync on local Windows hub with resilient 4s polling fallback
  connectEvents({
    onEvent: () => {
      clearTimeout(state.syncTimer);
      state.syncTimer = setTimeout(() => syncAll(), 150);
    },
    onStatus: (connected) => {
      setSyncState(connected, connected ? "Live" : "Reconnecting...");
      if (!connected) {
        consecutiveSyncFailures += 1;
        if (consecutiveSyncFailures >= 3 && window.AgriTablet && typeof window.AgriTablet.requestReconnect === "function") {
          consecutiveSyncFailures = 0;
          try {
            window.AgriTablet.requestReconnect();
          } catch (_) {}
        }
      } else {
        consecutiveSyncFailures = 0;
      }
    },
    syncMode: "sse",
    pollIntervalMs: 4000,
  });

  if (station === "packing") {
    setInterval(() => {
      if (document.visibilityState !== "visible") return;
      for (const b of document.querySelectorAll("[data-created]")) {
        const s = elapsedSec(b.dataset.created);
        b.textContent = fmtDur(s);
        b.classList.toggle("sla-crit", s >= (state.settings.sla_crit_sec || 360));
        b.classList.toggle("sla-warn", s >= (state.settings.sla_warn_sec || 180) && s < (state.settings.sla_crit_sec || 360));
      }
    }, 1000);
  }
})();

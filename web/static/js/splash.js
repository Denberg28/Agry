// UI — Unified Lazada / Shopee Style Launch Splash Screen (Ads, Notifications & Reminders)
// Shared across Online Order APK (/preorder), Self-Order Kiosk (/kiosk), Packing/Pickup Tablets,
// Customer Queue Display, and Windows Cashier POS.

const SPLASH_CACHE_KEY = "agry_launch_splash_cache_v1";

function defaultSplashBannerSVG() {
  const svg = `
    <svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 640 360">
      <defs>
        <linearGradient id="g1" x1="0" y1="0" x2="1" y2="1">
          <stop offset="0%" stop-color="#264638"/>
          <stop offset="55%" stop-color="#3c7359"/>
          <stop offset="100%" stop-color="#69a888"/>
        </linearGradient>
      </defs>
      <rect width="640" height="360" fill="url(#g1)"/>
      <circle cx="530" cy="70" r="130" fill="#ffffff" opacity="0.09"/>
      <circle cx="95" cy="310" r="145" fill="#d9f5e6" opacity="0.12"/>
      <g transform="translate(380,75)">
        <rect x="10" y="96" width="186" height="104" rx="22" fill="#d9a462" stroke="#8f622f" stroke-width="5"/>
        <circle cx="62" cy="86" r="34" fill="#e6392e"/>
        <circle cx="114" cy="74" r="38" fill="#4ba865"/>
        <circle cx="164" cy="88" r="32" fill="#f7b500"/>
        <path d="M40 96 C40 24 166 24 166 96" stroke="#f5e6cf" stroke-width="9" fill="none" stroke-linecap="round"/>
      </g>
      <text x="42" y="138" font-family="system-ui,-apple-system,sans-serif" font-size="38" font-weight="800" fill="#ffffff">FARM TO CAR</text>
      <text x="42" y="182" font-family="system-ui,-apple-system,sans-serif" font-size="38" font-weight="800" fill="#c9f3dc">DRIVE-THRU</text>
      <text x="42" y="224" font-family="system-ui,-apple-system,sans-serif" font-size="18" font-weight="600" fill="#ebf7f0" opacity="0.92">Fresh Produce • Quality Meat • Rice &amp; Eggs</text>
      <rect x="42" y="252" width="212" height="36" rx="18" fill="#ffffff" opacity="0.18"/>
      <text x="148" y="276" text-anchor="middle" font-family="system-ui,-apple-system,sans-serif" font-size="15" font-weight="800" fill="#ffffff">GCash QR &amp; Fast Pickup</text>
    </svg>`;
  return `data:image/svg+xml;charset=utf-8,${encodeURIComponent(svg.replace(/\s+/g, " ").trim())}`;
}

export function getDefaultSplashData() {
  return {
    enabled: true,
    badge: "FRESH HARVEST PROMO",
    title: "Welcome to Agri Drive Thru!",
    subtitle: "Fresh farm produce, Benguet veggies, rice & quality meat — packed fast for your drive-thru pickup.",
    notification_text: "Same-day Drive-Thru Pickup open daily · Pay via GCash QR or Cash at Window",
    reminders: [
      "Keep your Pickup Code (AG-XXXX) ready at the Drive-Thru Window",
      "Weighted produce & meat (kg) adjust to exact packed scale weight",
      "Tap Open GCash App to save our QR to Gallery & copy exact order total",
    ],
    cta_label: "Start Ordering →",
    duration_sec: 5,
    show_on_online: true,
    show_on_kiosk: true,
    show_on_staff: true,
    image_url: "",
    has_custom_image: false,
  };
}

export function splashHeroImageUrl(cfg) {
  const raw = cfg && typeof cfg.image_url === "string" ? cfg.image_url.trim() : "";
  return raw || defaultSplashBannerSVG();
}

function shouldShowForSurface(cfg, surface) {
  if (!cfg || !cfg.enabled) return false;
  if (surface === "online") return cfg.show_on_online !== false;
  if (surface === "kiosk") return cfg.show_on_kiosk !== false;
  if (surface === "staff" || surface === "cashier" || surface === "packing" || surface === "pickup") {
    return cfg.show_on_staff !== false;
  }
  return true;
}

export function showSplashOverlay(rawCfg, options = {}) {
  const cfg = { ...getDefaultSplashData(), ...(rawCfg || {}) };
  const force = Boolean(options.force);
  const surface = options.surface || "online";
  if (!force && !shouldShowForSurface(cfg, surface)) return;

  const existing = document.getElementById("agry-launch-splash");
  if (existing) existing.remove();

  let remaining = Math.max(2, Math.min(20, Number(cfg.duration_sec) || 5));
  let timer = null;

  const overlay = document.createElement("div");
  overlay.id = "agry-launch-splash";
  overlay.className = "agry-splash-overlay";
  overlay.setAttribute("role", "dialog");
  overlay.setAttribute("aria-modal", "true");
  overlay.setAttribute("aria-label", cfg.title || "Agri Drive Thru Announcement");

  const closeOverlay = () => {
    if (timer) {
      clearInterval(timer);
      timer = null;
    }
    overlay.classList.add("agry-splash-closing");
    setTimeout(() => {
      if (overlay.parentNode) overlay.remove();
    }, 200);
  };

  // Top bar (Brand + Skip countdown pill)
  const top = document.createElement("div");
  top.className = "agry-splash-top";

  const brand = document.createElement("div");
  brand.className = "agry-splash-brand";
  brand.innerHTML = `<div class="agry-splash-mark" aria-hidden="true">AD</div>
    <div>
      <div class="agry-splash-brand-name">Agri Drive Thru</div>
      <div class="agry-splash-brand-sub">Farm-Fresh Drive-Thru POS</div>
    </div>`;

  const skipBtn = document.createElement("button");
  skipBtn.type = "button";
  skipBtn.className = "agry-splash-skip";
  skipBtn.textContent = `Skip (${remaining}s)`;
  skipBtn.addEventListener("click", closeOverlay);

  top.append(brand, skipBtn);

  // Main Lazada/Shopee promo + reminders card
  const card = document.createElement("div");
  card.className = "agry-splash-card";

  const media = document.createElement("div");
  media.className = "agry-splash-media";
  const img = document.createElement("img");
  img.src = splashHeroImageUrl(cfg);
  img.alt = cfg.title || "Agri Drive Thru Promotion";
  media.appendChild(img);

  if (cfg.badge) {
    const badge = document.createElement("span");
    badge.className = "agry-splash-badge";
    badge.textContent = cfg.badge;
    media.appendChild(badge);
  }

  const body = document.createElement("div");
  body.className = "agry-splash-body";

  const titleEl = document.createElement("h2");
  titleEl.className = "agry-splash-title";
  titleEl.textContent = cfg.title || "Welcome to Agri Drive Thru!";
  body.appendChild(titleEl);

  if (cfg.subtitle) {
    const subEl = document.createElement("p");
    subEl.className = "agry-splash-sub";
    subEl.textContent = cfg.subtitle;
    body.appendChild(subEl);
  }

  if (cfg.notification_text) {
    const notice = document.createElement("div");
    notice.className = "agry-splash-notice";
    const icon = document.createElement("span");
    icon.textContent = "🔔";
    icon.setAttribute("aria-hidden", "true");
    const txt = document.createElement("span");
    txt.textContent = cfg.notification_text;
    notice.append(icon, txt);
    body.appendChild(notice);
  }

  const reminders = Array.isArray(cfg.reminders) ? cfg.reminders.filter((r) => String(r || "").trim()) : [];
  if (reminders.length > 0) {
    const remWrap = document.createElement("div");
    remWrap.className = "agry-splash-reminders";
    const remHead = document.createElement("div");
    remHead.className = "agry-splash-rem-head";
    remHead.textContent = "Reminders & Store Info";
    const ul = document.createElement("ul");
    ul.className = "agry-splash-rem-list";
    for (const line of reminders) {
      const li = document.createElement("li");
      const chk = document.createElement("span");
      chk.className = "agry-splash-rem-check";
      chk.textContent = "✓";
      const sp = document.createElement("span");
      sp.textContent = line;
      li.append(chk, sp);
      ul.appendChild(li);
    }
    remWrap.append(remHead, ul);
    body.appendChild(remWrap);
  }

  const cta = document.createElement("button");
  cta.type = "button";
  cta.className = "agry-splash-cta";
  cta.textContent = cfg.cta_label || "Start Ordering →";
  cta.addEventListener("click", closeOverlay);
  body.appendChild(cta);

  card.append(media, body);

  const foot = document.createElement("div");
  foot.className = "agry-splash-foot";
  foot.textContent = "Tap button or Skip to continue";

  overlay.append(top, card, foot);
  document.body.appendChild(overlay);

  timer = setInterval(() => {
    remaining -= 1;
    if (remaining <= 0) {
      closeOverlay();
    } else {
      skipBtn.textContent = `Skip (${remaining}s)`;
    }
  }, 1000);
}

export async function initLaunchSplash(surface = "online") {
  const sessionKey = `agry_splash_seen_${surface}`;
  let cached = null;
  try {
    cached = JSON.parse(localStorage.getItem(SPLASH_CACHE_KEY) || "null");
  } catch (_) {}

  let latestCfg = cached || getDefaultSplashData();
  window.AgriShowSplash = async () => {
    try {
      const res = await fetch("/api/v1/splash", { cache: "no-store" });
      if (res.ok) {
        latestCfg = await res.json();
        try {
          localStorage.setItem(SPLASH_CACHE_KEY, JSON.stringify(latestCfg));
        } catch (_) {}
      }
    } catch (_) {}
    if (shouldShowForSurface(latestCfg, surface)) {
      showSplashOverlay(latestCfg, { force: true, surface });
    }
  };

  let shown = false;
  const alreadySeen = sessionStorage.getItem(sessionKey) === "1";

  // Show cached config immediately on fresh app open for instant 0ms Shopee/Lazada launch feel
  if (!alreadySeen && cached && shouldShowForSurface(cached, surface)) {
    sessionStorage.setItem(sessionKey, "1");
    showSplashOverlay(cached, { surface });
    shown = true;
  }

  // Always refresh latest splash config in background so newly edited promos appear promptly
  try {
    const res = await fetch("/api/v1/splash", { cache: "no-store" });
    if (res.ok) {
      const live = await res.json();
      latestCfg = live;
      try {
        localStorage.setItem(SPLASH_CACHE_KEY, JSON.stringify(live));
      } catch (_) {}
      if (!alreadySeen && !shown && shouldShowForSurface(live, surface)) {
        sessionStorage.setItem(sessionKey, "1");
        showSplashOverlay(live, { surface });
      }
      return live;
    }
  } catch (_) {}

  // Offline first-ever launch fallback
  if (!alreadySeen && !shown) {
    const def = getDefaultSplashData();
    latestCfg = def;
    if (shouldShowForSurface(def, surface)) {
      sessionStorage.setItem(sessionKey, "1");
      showSplashOverlay(def, { surface });
    }
    return def;
  }
  return latestCfg;
}

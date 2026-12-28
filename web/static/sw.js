// Agry — Minimal App-Shell Service Worker for Android PWA Installability & Offline Resilience
// Caches static HTML/CSS/JS/icons only. Never caches /api/* requests so live stock,
// orders, and auth state are always authoritative from the local hub or Cloudflare D1.

const CACHE_NAME = "agry-shell-v6";
const SHELL_ASSETS = [
  "/",
  "/preorder",
  "/customer",
  "/manifest.webmanifest",
  "/css/tokens.css",
  "/css/app.css",
  "/css/preorder.css",
  "/css/splash.css",
  "/js/api.js",
  "/js/app.js",
  "/js/format.js",
  "/js/product-art.js",
  "/js/splash.js",
  "/js/preorder.js",
  "/js/customer.js",
  "/assets/gcash-qr-default.jpg",
  "/icons/icon-192.png",
  "/icons/icon-512.png",
];

self.addEventListener("install", (event) => {
  event.waitUntil(
    caches
      .open(CACHE_NAME)
      .then((cache) => cache.addAll(SHELL_ASSETS))
      .catch(() => {})
      .then(() => self.skipWaiting())
  );
});

self.addEventListener("activate", (event) => {
  event.waitUntil(
    caches
      .keys()
      .then((keys) =>
        Promise.all(keys.filter((k) => k !== CACHE_NAME).map((k) => caches.delete(k)))
      )
      .then(() => self.clients.claim())
  );
});

self.addEventListener("fetch", (event) => {
  const req = event.request;
  if (req.method !== "GET") return;
  const url = new URL(req.url);
  if (url.origin !== self.location.origin) return;
  if (url.pathname.startsWith("/api/")) return;

  // Network-first with offline cache fallback so updates arrive promptly while staying usable offline.
  event.respondWith(
    fetch(req)
      .then((res) => {
        if (res && res.ok) {
          const copy = res.clone();
          caches.open(CACHE_NAME).then((cache) => cache.put(req, copy)).catch(() => {});
        }
        return res;
      })
      .catch(() => caches.match(req))
  );
});

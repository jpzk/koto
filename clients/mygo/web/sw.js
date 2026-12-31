// koto service worker. Hand-written, no build step beyond build-web.sh
// substituting the version and the hashed asset names.
//
// Caches only the app shell. Never touches the paths in NEVER and what is below
// them (/video/ticket): those are live, authenticated or private, and are always
// left to the network.
"use strict";

const VERSION = "__VERSION__";
const CACHE = "koto-shell-" + VERSION;
const SHELL = ["./", "index.html", "__WASM_EXEC__", "__APP_WASM__",
  "__OPUS_WORKER__", "__OPUS_WASM__",
  "manifest.webmanifest", "icon-192.png", "icon-512.png", "icon-maskable-512.png"];
const NEVER = ["/ws", "/auth", "/file", "/video", "/voice", "/logout"];

function scopePath(p) {
  return new URL(p, self.registration.scope).pathname;
}

function excluded(url) {
  if (url.origin !== self.location.origin) return true;
  for (const p of NEVER) {
    const s = scopePath("." + p);
    if (url.pathname === s || url.pathname.startsWith(s + "/")) return true;
  }
  return false;
}

self.addEventListener("install", (e) => {
  e.waitUntil(caches.open(CACHE).then((c) => c.addAll(SHELL)).then(() => self.skipWaiting()));
});

self.addEventListener("activate", (e) => {
  e.waitUntil(caches.keys()
    .then((keys) => Promise.all(keys.filter((k) => k.startsWith("koto-shell-") && k !== CACHE)
      .map((k) => caches.delete(k))))
    .then(() => self.clients.claim()));
});

self.addEventListener("fetch", (e) => {
  const req = e.request;
  if (req.method !== "GET") return;
  const url = new URL(req.url);
  if (excluded(url)) return; // network only, never cached
  if (req.mode === "navigate") {
    // network first so a new deploy is picked up; shell when offline
    e.respondWith(fetch(req).catch(() => caches.match("index.html", { cacheName: CACHE })));
    return;
  }
  // shell assets: cache first (hashed names, immutable)
  e.respondWith(caches.match(req, { cacheName: CACHE }).then((hit) => hit || fetch(req)));
});

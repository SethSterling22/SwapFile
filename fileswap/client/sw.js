// FileSwap service worker: keeps the app shell so the interface opens fast
// and without a connection. The server writes the app version below, so a new
// index.html means a new worker, which replaces the old cache.
const VERSION = '__FILESWAP_VERSION__';
const CACHE = `fileswap-${VERSION}`;
const SHELL = [
  '/', '/vendor/qrcode.min.js', '/manifest.webmanifest', '/favicon.ico',
  '/icon-192.png', '/icon-512.png', '/icon-maskable-512.png', '/apple-touch-icon.png',
];
const PAGES = new Set(['/', '/es', '/en']);
// Live data and files for search engines are always left to the network
const SKIP = /^\/(ws|health|robots\.txt|sitemap\.xml|sw\.js|s\/)/;

self.addEventListener('install', (e) => {
  e.waitUntil(caches.open(CACHE).then(c => c.addAll(SHELL)).then(() => self.skipWaiting()));
});

self.addEventListener('activate', (e) => {
  e.waitUntil(caches.keys()
    .then(keys => Promise.all(keys.filter(k => k.startsWith('fileswap-') && k !== CACHE).map(k => caches.delete(k))))
    .then(() => self.clients.claim()));
});

self.addEventListener('fetch', (e) => {
  const req = e.request;
  if (req.method !== 'GET') return;
  const url = new URL(req.url);
  if (url.origin !== location.origin || SKIP.test(url.pathname)) return;
  if (req.mode === 'navigate') { e.respondWith(page(e, url)); return; }
  e.respondWith(caches.match(req).then(hit => hit || fetch(req)));
});

// Pages: network first, so an update is never hidden by the cache; the cached
// copy (pairing links like /?pair=… use /) only when there is no connection
async function page(e, url) {
  const path = url.pathname.replace(/\/+$/, '') || '/';
  try {
    const res = await fetch(e.request);
    if (res.ok && PAGES.has(path)) {
      const copy = res.clone();
      e.waitUntil(caches.open(CACHE).then(c => c.put(path, copy)));
    }
    return res;
  } catch (err) {
    if (!PAGES.has(path)) throw err;
    return (await caches.match(path)) || (await caches.match('/')) || Promise.reject(err);
  }
}

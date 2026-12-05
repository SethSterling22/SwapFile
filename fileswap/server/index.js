/**
 * FileSwap — Signaling Server
 *
 * Responsibilities:
 *  1. Serve the client static files (client/)
 *  2. Relay WebRTC SDP / ICE messages between paired devices
 *  3. Broadcast real-time presence (online / offline) to paired devices
 *  4. Enforce: max message size, rate limiting, pairing verification
 *
 * The server NEVER sees file content. Max message size is MAX_MSG_BYTES,
 * which is enough for SDP/ICE but not for any real payload.
 */

'use strict';

const http    = require('http');
const path    = require('path');
const fs      = require('fs');
const crypto  = require('crypto');
const { WebSocketServer } = require('ws');
const metrics = require('./metrics');

// ─── Config ────────────────────────────────────────────────────────────────
const PORT            = parseInt(process.env.PORT            ?? '3000',  10);
const SESSION_TTL_MS  = parseInt(process.env.SESSION_TTL_MS  ?? '1800000', 10); // 30 min
const MAX_MSG_BYTES   = parseInt(process.env.MAX_MSG_BYTES   ?? '16384',  10); // 16 KB
const MAX_SESSIONS    = parseInt(process.env.MAX_SESSIONS    ?? '50000',  10);
const RATE_LIMIT      = parseInt(process.env.RATE_LIMIT_PER_MIN ?? '120', 10);
// How often each socket is pinged; one that misses a ping is dropped (dead connection)
const HEARTBEAT_MS    = Math.max(100, parseInt(process.env.HEARTBEAT_MS ?? '30000', 10) || 30000);
// The web client is served from this same server, so no CORS header is needed;
// set CORS_ORIGIN only if another site must read /health.
const CORS_ORIGIN     = process.env.CORS_ORIGIN ?? '';
// Extra origins allowed to open the WebSocket besides this site itself (comma-separated)
const ALLOWED_ORIGINS = (process.env.ALLOWED_ORIGINS ?? '').split(',').map(s => s.trim()).filter(Boolean);
// Behind a reverse proxy (Caddy…): take the client IP from X-Forwarded-For and
// send HSTS when the proxy says the request was HTTPS. Only enable it when a
// proxy really sits in front, or clients could fake their IP.
const TRUST_PROXY     = ['1', 'true', 'yes'].includes(String(process.env.TRUST_PROXY ?? '').toLowerCase());
const MAX_CONN_PER_IP = parseInt(process.env.MAX_CONN_PER_IP ?? '20', 10);
// Public address of the web app, e.g. https://www.fileswap.zip. Enables the
// sitemap and the absolute links search engines and link previews need
// (canonical URL, preview image); empty keeps the server address-agnostic.
const PUBLIC_URL      = /^https?:\/\/[^\s/]+$/i.test((process.env.PUBLIC_URL ?? '').replace(/\/+$/, ''))
  ? process.env.PUBLIC_URL.replace(/\/+$/, '') : '';
// IndexNow key (8–128 letters, digits or dashes): with PUBLIC_URL, the server
// serves it at /<key>.txt and, on start, tells Bing, Yandex, Seznam… that the
// pages may have changed. Google does not use IndexNow.
const INDEXNOW_KEY    = PUBLIC_URL && /^[A-Za-z0-9-]{8,128}$/.test(process.env.INDEXNOW_KEY ?? '') ? process.env.INDEXNOW_KEY : '';
// The project's profiles elsewhere (X, LinkedIn, Reddit…), comma-separated
// https URLs: listed with the GitHub repository in the structured data, so
// search engines tie them to this site. Anything else is ignored.
const SAME_AS         = (process.env.SAME_AS ?? '').split(',').map(s => s.trim())
  .filter(u => /^https:\/\/[^\s"'<>\\]+$/i.test(u));
// TURN relay for devices that cannot reach each other directly (symmetric NAT).
// With TURN_URLS and TURN_SECRET (coturn's static-auth-secret), every device
// gets temporary credentials when it registers (coturn's REST scheme), renewed
// before they expire. The relay only ever carries end-to-end encrypted traffic.
const TURN_URLS       = (process.env.TURN_URLS ?? '').split(',').map(s => s.trim())
  .filter(u => /^turns?:[^\s"'<>\\]+$/i.test(u));
const TURN_SECRET     = TURN_URLS.length ? process.env.TURN_SECRET ?? '' : '';
const TURN_TTL_S      = Math.max(600, parseInt(process.env.TURN_TTL ?? '43200', 10) || 43200); // 12 h
// Anonymous usage counters for Prometheus, on their own port (off when empty).
// Never publish it through the reverse proxy; METRICS_TOKEN adds a bearer token.
const METRICS_PORT    = parseInt(process.env.METRICS_PORT ?? '', 10);
const METRICS_TOKEN   = process.env.METRICS_TOKEN ?? '';

const MAX_PENDING     = 20; // max unanswered pair-requests queued per device

// Close codes sent to the client
const CLOSE_REPLACED  = 4001; // same device opened a newer connection (e.g. another tab)
const CLOSE_EXPIRED   = 4002; // no messages for SESSION_TTL_MS

// ─── In-memory device registry ─────────────────────────────────────────────
// Map<deviceId, DeviceEntry>
// DeviceEntry = { ws, name, kind, client, pairedIds: Set<string>, pendingFrom: Set<string>, _ttl }
//   client      — 'browser' or 'cli' (browsers send an Origin header), for the metrics
//   pairedIds   — devices this device has consented to (from its own localStorage
//                 or a completed handshake). A link is only valid if it is mutual.
//   pendingFrom — devices that sent a pair-request we have not answered yet
const devices = new Map();

// ─── Device identity ───────────────────────────────────────────────────────
// The client keeps a random 256-bit secret in localStorage and sends it on
// register. The public deviceId (shown in the QR) is derived from it, so
// knowing a deviceId is not enough to impersonate that device.
const SECRET_RE = /^[0-9a-f]{64}$/;
// Device kinds a client may announce (shown as an icon by the other devices)
const KINDS = new Set(['phone', 'tablet', 'laptop', 'desktop', 'server']);
const ID_RE     = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;
// v2 end-to-end keys (docs/protocol.md §6): the server only relays them, it is not trusted with them
const KEY_RE   = /^[A-Za-z0-9_-]{87}$/;
const PROOF_RE = /^[0-9a-f]{64}$/;

function idFromSecret(secret) {
  const h = crypto.createHash('sha256').update(secret).digest('hex');
  return `${h.slice(0, 8)}-${h.slice(8, 12)}-${h.slice(12, 16)}-${h.slice(16, 20)}-${h.slice(20, 32)}`;
}

// How a device is described to its peers (`key` only when it registered one)
const peerInfo = (id, d) => ({ id, name: d.name, kind: d.kind, key: d.key || undefined });
const card     = (id, d) => ({ deviceId: id, name: d.name, kind: d.kind, key: d.key || undefined });

function isMutualPair(idA, idB) {
  const a = devices.get(idA);
  const b = devices.get(idB);
  return !!a && !!b && a.pairedIds.has(idB) && b.pairedIds.has(idA);
}

// Online devices that are mutually paired with `id`
function* mutualPeers(id) {
  const entry = devices.get(id);
  if (!entry) return;
  for (const pairedId of entry.pairedIds) {
    if (isMutualPair(id, pairedId)) yield [pairedId, devices.get(pairedId)];
  }
}

// ─── Minimal HTTP server (serves client + handles health check) ─────────────
const CLIENT_DIR = path.join(__dirname, '..', 'client');

const MIME = {
  '.html': 'text/html; charset=utf-8',
  '.js':   'application/javascript; charset=utf-8',
  '.css':  'text/css; charset=utf-8',
  '.ico':  'image/x-icon',
  '.png':  'image/png',
  '.svg':  'image/svg+xml',
  '.json': 'application/json',
  '.txt':  'text/plain; charset=utf-8',
  '.xml':  'application/xml; charset=utf-8',
  '.webmanifest': 'application/manifest+json',
};

const escapeHtml = (s) => String(s).replace(/[&<>"]/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[c]));

// The page in each language: / follows the visitor's browser (x-default) and
// is in Spanish without JavaScript; /es and /en always show that language.
const PAGE_LANGS = { '/': 'es', '/es': 'es', '/en': 'en' };

// The English page's <head> (index.html carries the Spanish one)
const HEAD_EN = {
  title: 'FileSwap — Send files between your devices, P2P and without an account',
  description: 'Send files and texts between your phone, your computer and your servers, straight from device to device (P2P). No account, nothing uploaded to the cloud, and free.',
  ogTitle: 'FileSwap — Send files between your devices',
  ogDescription: 'Straight from device to device (P2P), without an account and free. In the browser or with a CLI for Linux servers.',
  ogImageAlt: 'FileSwap: send files between your phone, your computer and your servers, peer to peer',
  twDescription: 'Straight from device to device (P2P), without an account and free.',
};

function englishHead(html) {
  const attr = (v) => escapeHtml(v);
  return html
    .replace('<html lang="es">', '<html lang="en">')
    .replace(/<title>[^<]*<\/title>/, `<title>${attr(HEAD_EN.title)}</title>`)
    .replace(/(<meta name="description" content=")[^"]*/, `$1${attr(HEAD_EN.description)}`)
    .replace(/(<meta property="og:title" content=")[^"]*/, `$1${attr(HEAD_EN.ogTitle)}`)
    .replace(/(<meta property="og:description" content=")[^"]*/, `$1${attr(HEAD_EN.ogDescription)}`)
    .replace(/(<meta name="twitter:title" content=")[^"]*/, `$1${attr(HEAD_EN.ogTitle)}`)
    .replace(/(<meta property="og:image:alt" content=")[^"]*/, `$1${attr(HEAD_EN.ogImageAlt)}`)
    .replace(/(<meta name="twitter:description" content=")[^"]*/, `$1${attr(HEAD_EN.twDescription)}`)
    .replace(/(<meta property="og:locale" content=")[^"]*/, '$1en_US')
    .replace(/(<meta property="og:locale:alternate" content=")[^"]*/, '$1es_ES');
}

const REPO_URL = 'https://github.com/SethSterling22/SwapFile';

// Tags that need the app's absolute address, put where index.html has the
// __FILESWAP_SEO__ placeholder
function seoTags(pagePath) {
  if (!PUBLIC_URL) return '';
  const lang = PAGE_LANGS[pagePath];
  const url = escapeHtml(PUBLIC_URL + pagePath);
  const image = escapeHtml(PUBLIC_URL + '/og-image.png');
  const home = PUBLIC_URL + '/';
  const ld = JSON.stringify({
    '@context': 'https://schema.org',
    '@graph': [
      {
        '@type': 'WebApplication',
        '@id': `${home}#app`,
        name: 'FileSwap',
        alternateName: 'FileSwap.zip',
        url: PUBLIC_URL + pagePath,
        image: PUBLIC_URL + '/og-image.png',
        description: lang === 'en'
          ? 'Send files and texts between your devices, directly and without an account: peer to peer and end-to-end encrypted, in the browser or with a CLI for Linux servers.'
          : 'Pasa archivos y textos entre tus dispositivos, directo y sin cuenta: peer to peer y cifrado de extremo a extremo, en el navegador o con un CLI para servidores Linux.',
        applicationCategory: 'UtilitiesApplication',
        operatingSystem: 'Any (web browser), Linux (CLI)',
        inLanguage: ['es', 'en'],
        isAccessibleForFree: true,
        featureList: lang === 'en'
          ? ['Peer-to-peer transfers, nothing uploaded to the cloud', 'End-to-end encryption with keys pinned at pairing', 'Files and folders of several GB', 'Shared clipboard for 24 hours', 'Pairing with a QR code, no account', 'Installable app (PWA) and a CLI for Linux servers', 'Open source and self-hostable']
          : ['Transferencias P2P, sin subir nada a la nube', 'Cifrado de extremo a extremo con claves fijadas al vincular', 'Archivos y carpetas de varios GB', 'Clipboard compartido durante 24 horas', 'Vinculación con código QR, sin cuenta', 'App instalable (PWA) y CLI para servidores Linux', 'Código abierto y autoalojable'],
        screenshot: PUBLIC_URL + '/og-image.png',
        offers: { '@type': 'Offer', price: '0', priceCurrency: 'USD' },
        publisher: { '@id': `${home}#org` },
      },
      {
        '@type': 'SoftwareApplication',
        '@id': `${home}#cli`,
        name: 'FileSwap CLI',
        description: lang === 'en'
          ? 'Command-line FileSwap node for Linux servers: receives files in the background into a folder and sends them from the terminal, to and from your paired browsers and servers.'
          : 'Nodo de FileSwap por línea de comandos para servidores Linux: recibe archivos en segundo plano en una carpeta y los envía desde la terminal, desde y hacia tus navegadores y servidores vinculados.',
        applicationCategory: 'UtilitiesApplication',
        operatingSystem: 'Linux',
        downloadUrl: `${REPO_URL}/releases/latest`,
        isAccessibleForFree: true,
        offers: { '@type': 'Offer', price: '0', priceCurrency: 'USD' },
        publisher: { '@id': `${home}#org` },
      },
      { '@type': 'WebSite', '@id': `${home}#site`, name: 'FileSwap', alternateName: ['FileSwap.zip', 'fileswap.zip'], url: home, inLanguage: ['es', 'en'], publisher: { '@id': `${home}#org` } },
      { '@type': 'Organization', '@id': `${home}#org`, name: 'FileSwap', alternateName: 'FileSwap.zip', url: home, logo: PUBLIC_URL + '/icon-512.png', sameAs: [REPO_URL, ...SAME_AS] },
    ],
  }).replace(/</g, '\\u003c');
  return [
    `<link rel="canonical" href="${url}" />`,
    `<link rel="alternate" hreflang="es" href="${escapeHtml(PUBLIC_URL + '/es')}" />`,
    `<link rel="alternate" hreflang="en" href="${escapeHtml(PUBLIC_URL + '/en')}" />`,
    `<link rel="alternate" hreflang="x-default" href="${escapeHtml(home)}" />`,
    `<meta property="og:url" content="${url}" />`,
    `<meta property="og:image" content="${image}" />`,
    '<meta property="og:image:width" content="1200" />',
    '<meta property="og:image:height" content="630" />',
    `<meta name="twitter:image" content="${image}" />`,
    `<script type="application/ld+json">${ld}</script>`,
  ].join('\n  ');
}

// index.html is read again when it changes on disk. Its hash is the app
// version: injected into the page and sent on register, so open tabs can tell
// they are outdated after an update.
let indexCache = { mtimeMs: -1, pages: {}, version: '' };
function loadIndex() {
  const file = path.join(CLIENT_DIR, 'index.html');
  const { mtimeMs } = fs.statSync(file);
  if (mtimeMs !== indexCache.mtimeMs) {
    const raw = fs.readFileSync(file, 'utf8');
    const version = crypto.createHash('sha256').update(raw).digest('hex').slice(0, 12);
    const base = raw.replace('__FILESWAP_VERSION__', version);
    const pages = {};
    for (const [pagePath, lang] of Object.entries(PAGE_LANGS)) {
      const html = base.replace('<!-- __FILESWAP_SEO__ -->', seoTags(pagePath));
      pages[pagePath] = lang === 'en' ? englishHead(html) : html;
    }
    // The page's inline scripts are allowed by hash, so no 'unsafe-inline' for
    // scripts (the same in every language: only the <head> text changes)
    const scriptHashes = [...pages['/'].matchAll(/<script>([\s\S]*?)<\/script>/g)]
      .map(m => `'sha256-${crypto.createHash('sha256').update(m[1], 'utf8').digest('base64')}'`);
    indexCache = { mtimeMs, pages, version, scriptHashes, updated: new Date(mtimeMs).toISOString().slice(0, 10) };
  }
  return indexCache;
}

// TURN credentials for one device, valid until `expires` (Unix seconds). The
// user name carries a hash of the device code, so the relay's logs never show it.
function turnCredentials(deviceId) {
  const expires = Math.floor(Date.now() / 1000) + TURN_TTL_S;
  const username = `${expires}:${crypto.createHash('sha256').update(deviceId).digest('hex').slice(0, 16)}`;
  const credential = crypto.createHmac('sha1', TURN_SECRET).update(username).digest('base64');
  return { expires, ice: [{ urls: TURN_URLS, username, credential }] };
}

function appVersion() {
  try { return loadIndex().version; } catch { return ''; }
}

function clientIp(req) {
  if (TRUST_PROXY) {
    // The proxy appends the address it saw last; earlier entries come from the client
    const parts = String(req.headers['x-forwarded-for'] ?? '').split(',').map(s => s.trim()).filter(Boolean);
    if (parts.length) return parts[parts.length - 1];
  }
  return req.socket.remoteAddress;
}

function setSecurityHeaders(req, res) {
  res.setHeader('X-Content-Type-Options', 'nosniff');
  res.setHeader('X-Frame-Options', 'DENY');
  res.setHeader('Referrer-Policy', 'no-referrer');
  res.setHeader('Cross-Origin-Opener-Policy', 'same-origin');
  res.setHeader('Permissions-Policy', 'camera=(), microphone=(), geolocation=(), payment=()');
  if (TRUST_PROXY && req.headers['x-forwarded-proto'] === 'https') {
    res.setHeader('Strict-Transport-Security', 'max-age=31536000');
  }
}

function robotsTxt() {
  const lines = ['User-agent: *', 'Allow: /', 'Disallow: /ws', 'Disallow: /health'];
  if (PUBLIC_URL) lines.push('', `Sitemap: ${PUBLIC_URL}/sitemap.xml`);
  return lines.join('\n') + '\n';
}

function sitemapXml() {
  const { updated } = loadIndex();
  const alternates = [['es', '/es'], ['en', '/en'], ['x-default', '/']]
    .map(([lang, p]) => `<xhtml:link rel="alternate" hreflang="${lang}" href="${escapeHtml(PUBLIC_URL + p)}"/>`).join('');
  const urls = Object.keys(PAGE_LANGS)
    .map(p => `  <url><loc>${escapeHtml(PUBLIC_URL + p)}</loc><lastmod>${updated}</lastmod>${alternates}</url>`).join('\n');
  return `<?xml version="1.0" encoding="UTF-8"?>
<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9" xmlns:xhtml="http://www.w3.org/1999/xhtml">
${urls}
</urlset>
`;
}

const NOT_FOUND_PAGE = `<!DOCTYPE html>
<html lang="es"><head><meta charset="UTF-8" /><meta name="viewport" content="width=device-width, initial-scale=1.0" />
<meta name="robots" content="noindex" /><title>404 — FileSwap</title>
<style>body{font-family:Georgia,serif;background:#eee7d3;color:#2b2418;display:grid;place-items:center;min-height:100vh;margin:0;text-align:center}a{color:#b53b2c}</style>
</head><body><main><h1>404</h1><p>Esta página no existe · This page does not exist</p><p><a href="/">FileSwap →</a></p></main></body></html>
`;

function sendText(res, status, type, body) {
  res.writeHead(status, { 'Content-Type': type, 'Cache-Control': 'public, max-age=3600' });
  res.end(body);
}

// The service worker carries the app version, so it changes (and its cache is
// replaced) with every new index.html. Never cached: browsers must see updates.
function sendServiceWorker(res) {
  fs.readFile(path.join(CLIENT_DIR, 'sw.js'), 'utf8', (err, js) => {
    if (err) { res.writeHead(404); res.end(); return; }
    res.writeHead(200, { 'Content-Type': MIME['.js'], 'Cache-Control': 'no-cache' });
    res.end(js.replace('__FILESWAP_VERSION__', appVersion()));
  });
}

function sendIndex(req, res, pagePath = '/') {
  let page;
  try { page = loadIndex(); } catch { res.writeHead(404); res.end('Not found'); return; }
  const host = String(req.headers.host ?? '').replace(/[^\w.:\[\]-]/g, '');
  res.setHeader('Content-Security-Policy', [
    "default-src 'self'",
    `script-src 'self' ${page.scriptHashes.join(' ')}`,
    "style-src 'self' 'unsafe-inline'",
    "img-src 'self' data: blob:",
    `connect-src 'self' ws://${host} wss://${host}`,
    "media-src 'self' blob:",
    "worker-src 'self'",
    "manifest-src 'self'",
    "object-src 'none'",
    "base-uri 'none'",
    "form-action 'self'",
    "frame-ancestors 'none'",
  ].join('; '));
  res.setHeader('Cache-Control', 'no-cache'); // always revalidate: updates show up on reload
  res.writeHead(200, { 'Content-Type': MIME['.html'] });
  res.end(page.pages[pagePath]);
}

const server = http.createServer((req, res) => {
  if (CORS_ORIGIN) {
    res.setHeader('Access-Control-Allow-Origin', CORS_ORIGIN);
    res.setHeader('Access-Control-Allow-Methods', 'GET, OPTIONS');
  }
  setSecurityHeaders(req, res);

  if (req.method === 'OPTIONS') { res.writeHead(204); res.end(); return; }
  if (req.method !== 'GET' && req.method !== 'HEAD') { res.writeHead(405); res.end(); return; }

  // Health check
  if (req.url === '/health') {
    res.writeHead(200, { 'Content-Type': 'application/json' });
    res.end(JSON.stringify({ status: 'ok', devices: devices.size, version: appVersion() }));
    return;
  }

  // Static file serving
  const urlPath = req.url.split('?')[0];
  if (urlPath === '/' || urlPath === '/index.html') { sendIndex(req, res); return; }
  const langPath = urlPath.replace(/\/+$/, '');
  if (langPath in PAGE_LANGS && langPath !== '') { sendIndex(req, res, langPath); return; }
  if (INDEXNOW_KEY && urlPath === `/${INDEXNOW_KEY}.txt`) { sendText(res, 200, MIME['.txt'], INDEXNOW_KEY); return; }
  if (urlPath === '/sw.js') { sendServiceWorker(res); return; }
  if (urlPath === '/robots.txt') { sendText(res, 200, MIME['.txt'], robotsTxt()); return; }
  if (urlPath === '/sitemap.xml') {
    if (PUBLIC_URL) sendText(res, 200, MIME['.xml'], sitemapXml());
    else { res.writeHead(404); res.end(); }
    return;
  }
  const filePath = path.join(CLIENT_DIR, urlPath);

  // Prevent directory traversal
  if (!filePath.startsWith(CLIENT_DIR + path.sep)) {
    res.writeHead(403); res.end(); return;
  }

  fs.readFile(filePath, (err, data) => {
    // The app lives at / (pairing links are /?pair=…); anything else is a real
    // 404, so search engines don't index copies of the page
    if (err) { sendText(res, 404, MIME['.html'], NOT_FOUND_PAGE); return; }
    const ext = path.extname(filePath);
    res.writeHead(200, { 'Content-Type': MIME[ext] ?? 'application/octet-stream' });
    res.end(data);
  });
});

// ─── WebSocket server ───────────────────────────────────────────────────────
// Browsers always send Origin: it must be this site (same host as the request)
// or one of ALLOWED_ORIGINS, so other websites cannot use this server through a
// visitor's browser. Non-browser clients such as the CLI send no Origin.
function originAllowed(req) {
  const origin = req.headers.origin;
  if (!origin) return true;
  if (ALLOWED_ORIGINS.includes(origin)) return true;
  try { return new URL(origin).host === req.headers.host; } catch { return false; }
}

const connsPerIp = new Map(); // ip → open WebSockets

const wss = new WebSocketServer({
  server,
  path: '/ws',
  maxPayload: MAX_MSG_BYTES,
  verifyClient: ({ req }, done) => {
    if (!originAllowed(req)) { metrics.rejected('origin'); return done(false, 403, 'Origin not allowed'); }
    if ((connsPerIp.get(clientIp(req)) ?? 0) >= MAX_CONN_PER_IP) { metrics.rejected('ip_limit'); return done(false, 429, 'Too many connections'); }
    done(true);
  },
});

wss.on('connection', (ws, req) => {
  let deviceId = null;
  let msgCount = 0;
  let resetAt  = Date.now() + 60_000;
  let iceExpires = 0; // when the TURN credentials last sent to this socket expire
  const ip = clientIp(req);
  const client = req.headers.origin ? 'browser' : 'cli';
  connsPerIp.set(ip, (connsPerIp.get(ip) ?? 0) + 1);
  metrics.connection(client);
  ws.isAlive = true;
  ws.on('pong', () => { ws.isAlive = true; });

  // ── Helpers ──────────────────────────────────────────────────────────────
  function sendSelf(payload)  { send(ws, payload); }

  // Registry entry owned by THIS socket, or null if never registered,
  // expired, or taken over by a newer connection of the same device.
  function self() {
    const entry = deviceId ? devices.get(deviceId) : null;
    return entry && entry.ws === ws ? entry : null;
  }

  // Rate limit is per socket, so it also applies before register
  function rateOk() {
    const now = Date.now();
    if (now > resetAt) { msgCount = 0; resetAt = now + 60_000; }
    msgCount++;
    return msgCount <= RATE_LIMIT;
  }

  // New TURN credentials for this device (nothing when TURN is not configured)
  function iceFields() {
    if (!TURN_SECRET) return {};
    const { expires, ice } = turnCredentials(deviceId);
    iceExpires = expires;
    return { ice };
  }

  // (Re)start the idle timer. On expiry the socket is closed, which cleans up
  // the entry through the normal close path and lets the client reconnect.
  function touch(entry) {
    clearTimeout(entry._ttl);
    entry._ttl = setTimeout(() => ws.close(CLOSE_EXPIRED, 'Session expired'), SESSION_TTL_MS);
    entry._ttl.unref?.();
  }

  // ── Message handler ───────────────────────────────────────────────────────
  ws.on('message', (raw) => {
    // Size guard (ws maxPayload already handles binary, but double-check string)
    if (raw.length > MAX_MSG_BYTES) {
      metrics.rejected('too_big');
      sendSelf({ type: 'error', code: 'MSG_TOO_LARGE', message: 'Message exceeds size limit' });
      return;
    }

    let msg;
    try { msg = JSON.parse(raw); }
    catch { sendSelf({ type: 'error', code: 'INVALID_JSON', message: 'Invalid JSON' }); return; }

    if (!msg || typeof msg !== 'object') {
      sendSelf({ type: 'error', code: 'INVALID_JSON', message: 'Invalid JSON' });
      return;
    }

    if (!rateOk()) {
      metrics.rejected('rate_limit');
      sendSelf({ type: 'error', code: 'RATE_LIMITED', message: 'Too many messages' });
      return;
    }

    // A bug in one handler must never take the whole server down
    try {
      handleMessage(msg);
      // Long-lived connections (a CLI node pings for days) get new TURN
      // credentials once half the lifetime of the current ones has gone by
      if (TURN_SECRET && self() && iceExpires - Date.now() / 1000 < TURN_TTL_S / 2) {
        sendSelf({ type: 'ice', ...iceFields() });
      }
    } catch (err) {
      console.error(`[ws] ${ip} error handling ${msg.type}:`, err);
      sendSelf({ type: 'error', code: 'INTERNAL', message: 'Error interno del servidor' });
    }
  });

  function handleMessage(msg) {
    const me = self();
    if (me) touch(me);

    switch (msg.type) {

      // ── register ─────────────────────────────────────────────────────────
      // Client sends this on connect (and again when its name changes)
      case 'register': {
        if (typeof msg.secret !== 'string' || !SECRET_RE.test(msg.secret)) {
          sendSelf({ type: 'error', code: 'INVALID_SECRET', message: 'Identidad de dispositivo inválida' });
          return;
        }
        const id = idFromSecret(msg.secret);

        // A socket cannot switch identities once registered
        if (deviceId && deviceId !== id) {
          sendSelf({ type: 'error', code: 'ALREADY_REGISTERED', message: 'Conexión ya registrada' });
          return;
        }

        let entry = devices.get(id);
        if (entry && entry.ws !== ws) {
          // Same device reconnecting (or a second tab): the newest socket wins.
          // The old socket's close handler won't clean up, since it no longer owns the entry.
          const oldWs = entry.ws;
          entry.ws = ws;
          oldWs.close(CLOSE_REPLACED, 'Replaced by a newer connection');
        } else if (!entry) {
          if (devices.size >= MAX_SESSIONS) {
            metrics.rejected('capacity');
            sendSelf({ type: 'error', code: 'CAPACITY', message: 'Server at capacity' });
            ws.close(); return;
          }
          entry = {
            ws,
            name: 'Dispositivo',
            kind: '',
            key: '',
            client,
            pairedIds: new Set(),
            pendingFrom: new Set(),
          };
          devices.set(id, entry);
        }
        const firstRegister = !deviceId; // register is sent again when the name changes
        deviceId = id;

        if (msg.name) entry.name = String(msg.name).slice(0, 60);
        if (KINDS.has(msg.kind)) entry.kind = msg.kind;
        entry.key = typeof msg.key === 'string' && KEY_RE.test(msg.key) ? msg.key : '';
        entry.client = client;
        if (firstRegister) metrics.registered(id, client, entry.kind);

        // The client's localStorage is the source of truth for its own consent
        if (Array.isArray(msg.pairedIds)) {
          entry.pairedIds = new Set(msg.pairedIds.filter(p => typeof p === 'string' && ID_RE.test(p) && p !== id));
        }

        // `app` lets web clients notice that a newer version is being served
        sendSelf({ type: 'registered', deviceId, app: appVersion(), ...iceFields() });

        // Exchange presence only with devices that also list us as paired
        for (const [pairedId, peer] of mutualPeers(deviceId)) {
          send(peer.ws, { type: 'presence', ...card(deviceId, entry), online: true });
          sendSelf({ type: 'presence', ...card(pairedId, peer), online: true });
        }

        touch(entry);
        break;
      }

      // ── pair-request ─────────────────────────────────────────────────────
      // Device B wants to pair with Device A (A is online, B scanned A's QR)
      case 'pair-request': {
        if (!me) { sendSelf({ type: 'error', code: 'NOT_REGISTERED' }); return; }
        if (msg.to === deviceId) return;
        const target = devices.get(msg.to);
        if (!target) {
          sendSelf({ type: 'error', code: 'DEVICE_OFFLINE', message: 'El dispositivo no está conectado' });
          return;
        }
        if (target.pendingFrom.size >= MAX_PENDING && !target.pendingFrom.has(deviceId)) {
          sendSelf({ type: 'error', code: 'TOO_MANY_REQUESTS', message: 'El dispositivo tiene demasiadas solicitudes pendientes' });
          return;
        }
        target.pendingFrom.add(deviceId);
        metrics.pairing('requested');
        const proof = typeof msg.proof === 'string' && PROOF_RE.test(msg.proof) ? msg.proof : undefined;
        send(target.ws, { type: 'pair-request', from: peerInfo(deviceId, me), proof });
        break;
      }

      // ── pair-accept ───────────────────────────────────────────────────────
      // Only valid as an answer to a pair-request the other device actually sent
      case 'pair-accept': {
        if (!me) return;
        if (!me.pendingFrom.delete(msg.to)) {
          sendSelf({ type: 'error', code: 'NO_PENDING_REQUEST', message: 'No hay solicitud pendiente de ese dispositivo' });
          return;
        }
        const target = devices.get(msg.to);
        if (!target) return;

        // Record pairing on server side
        me.pairedIds.add(msg.to);
        target.pairedIds.add(deviceId);
        metrics.pairing('accepted');

        send(target.ws, { type: 'pair-accepted', from: peerInfo(deviceId, me) });
        // Mutual presence notification
        send(target.ws, { type: 'presence', ...card(deviceId, me), online: true });
        sendSelf({ type: 'presence', ...card(msg.to, target), online: true });
        break;
      }

      // ── pair-reject ───────────────────────────────────────────────────────
      case 'pair-reject': {
        if (!me) return;
        if (!me.pendingFrom.delete(msg.to)) return;
        metrics.pairing('rejected');
        const target = devices.get(msg.to);
        if (target) send(target.ws, { type: 'pair-rejected', from: { id: deviceId } });
        break;
      }

      // ── unpair ────────────────────────────────────────────────────────────
      case 'unpair': {
        if (!me) return;
        if (me.pairedIds.delete(msg.with)) metrics.pairing('unpaired');
        const peer = devices.get(msg.with);
        if (peer) {
          peer.pairedIds.delete(deviceId);
          send(peer.ws, { type: 'unpaired', by: deviceId });
        }
        break;
      }

      // ── signal ────────────────────────────────────────────────────────────
      // WebRTC SDP offer / answer / ICE candidate relay
      case 'signal': {
        if (!me) return;

        // Security: only relay between mutually paired devices
        if (!devices.has(msg.to)) {
          if (me.pairedIds.has(msg.to)) {
            sendSelf({ type: 'error', code: 'DEVICE_OFFLINE', message: 'El dispositivo receptor no está conectado' });
          } else {
            sendSelf({ type: 'error', code: 'NOT_PAIRED', message: 'Dispositivos no vinculados' });
          }
          return;
        }
        if (!isMutualPair(deviceId, msg.to)) {
          sendSelf({ type: 'error', code: 'NOT_PAIRED', message: 'Dispositivos no vinculados' });
          return;
        }

        metrics.signal(msg.data);
        send(devices.get(msg.to).ws, { type: 'signal', from: deviceId, data: msg.data });
        break;
      }

      // ── ping ──────────────────────────────────────────────────────────────
      case 'ping':
        sendSelf({ type: 'pong', ts: Date.now() });
        break;

      default:
        sendSelf({ type: 'error', code: 'UNKNOWN_TYPE', message: `Unknown message type: ${msg.type}` });
    }
  }

  // ── Disconnect ─────────────────────────────────────────────────────────
  // Only clean up if this socket still owns the entry (not replaced by a reconnect)
  ws.on('close', () => {
    const n = (connsPerIp.get(ip) ?? 1) - 1;
    if (n > 0) connsPerIp.set(ip, n); else connsPerIp.delete(ip);
    if (self()) cleanup(deviceId);
  });
  ws.on('error', (err) => {
    if (err.code === 'WS_ERR_UNSUPPORTED_MESSAGE_LENGTH') metrics.rejected('too_big');
    console.error(`[ws] ${ip} error:`, err.message);
  });
});

// Heartbeat: a connection can die without a close (a phone asleep, a mobile
// network dropping an idle connection), and messages to it just vanish. Sockets
// that miss a ping are terminated, so their pairs see them go offline
setInterval(() => {
  for (const ws of wss.clients) {
    if (!ws.isAlive) { ws.terminate(); continue; }
    ws.isAlive = false;
    ws.ping();
  }
}, HEARTBEAT_MS).unref();

function send(targetWs, payload) {
  if (targetWs.readyState === 1 /* OPEN */) {
    targetWs.send(JSON.stringify(payload));
  }
}

function cleanup(id) {
  const entry = devices.get(id);
  if (!entry) return;
  clearTimeout(entry._ttl);
  // Notify pairs
  for (const [, peer] of mutualPeers(id)) {
    send(peer.ws, { type: 'presence', deviceId: id, name: entry.name, online: false });
  }
  devices.delete(id);
}

// ─── Start ─────────────────────────────────────────────────────────────────
metrics.setup({
  devices: function* () { for (const d of devices.values()) yield { client: d.client, kind: d.kind || 'unknown' }; },
  appVersion,
});
const metricsServer = Number.isInteger(METRICS_PORT) && METRICS_PORT > 0 ? metrics.listen(METRICS_PORT, METRICS_TOKEN) : null;

// Tells IndexNow search engines about the pages (no user data: only our own URLs)
async function pingIndexNow() {
  try {
    const res = await fetch('https://api.indexnow.org/indexnow', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json; charset=utf-8' },
      body: JSON.stringify({
        host: new URL(PUBLIC_URL).host,
        key: INDEXNOW_KEY,
        keyLocation: `${PUBLIC_URL}/${INDEXNOW_KEY}.txt`,
        urlList: Object.keys(PAGE_LANGS).map(p => PUBLIC_URL + p),
      }),
      signal: AbortSignal.timeout(15_000),
    });
    console.log(`IndexNow: ${res.status}`);
  } catch (err) {
    console.warn(`IndexNow: ${err.message}`);
  }
}

server.listen(PORT, () => {
  console.log(`\n✅  FileSwap server listening on http://localhost:${PORT}`);
  console.log(`   WebSocket endpoint: ws://localhost:${PORT}/ws`);
  console.log(`   Health check:       http://localhost:${PORT}/health`);
  if (metricsServer) console.log(`   Metrics:            http://localhost:${METRICS_PORT}/metrics (not on the public port)`);
  console.log('');
  if (INDEXNOW_KEY) setTimeout(pingIndexNow, 30_000).unref(); // once the proxy can reach us
});

process.on('SIGTERM', () => { server.close(); process.exit(0); });
process.on('SIGINT',  () => { server.close(); process.exit(0); });

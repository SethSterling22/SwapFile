'use strict';

// Integration tests: spawn the real server on a free port and talk to it over WebSocket.
// Run with: npm test

const { test, before, after } = require('node:test');
const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const crypto = require('node:crypto');
const path = require('node:path');
const WebSocket = require('ws');

const SERVER = path.join(__dirname, '..', 'index.js');

function startServer(env = {}) {
  return new Promise((resolve, reject) => {
    const port = 20000 + Math.floor(Math.random() * 20000);
    const proc = spawn(process.execPath, [SERVER], {
      env: { ...process.env, PORT: String(port), ...env },
      stdio: ['ignore', 'pipe', 'pipe'],
    });
    proc.stderrText = '';
    proc.stderr.on('data', d => { proc.stderrText += d; });
    proc.stdout.on('data', d => { if (String(d).includes('listening')) resolve({ proc, port }); });
    proc.on('exit', code => reject(new Error(`server exited (${code}): ${proc.stderrText}`)));
  });
}

const secret = () => crypto.randomBytes(32).toString('hex');
const wait = ms => new Promise(r => setTimeout(r, ms));

// Connects, registers and resolves once the server confirms with `registered`
function device(port, { secret: s = secret(), name = 'dev', pairedIds = [], kind, key, headers, autoPong = true } = {}) {
  return new Promise((resolve, reject) => {
    const ws = new WebSocket(`ws://localhost:${port}/ws`, { headers, autoPong });
    ws.msgs = [];
    ws.secret = s;
    ws.on('message', m => {
      const msg = JSON.parse(m);
      ws.msgs.push(msg);
      if (msg.type === 'registered') { ws.id = msg.deviceId; resolve(ws); }
      if (msg.type === 'error' && !ws.id) reject(new Error(msg.code));
    });
    ws.on('open', () => ws.json({ type: 'register', secret: s, name, pairedIds, kind, key }));
    ws.on('error', reject);
    ws.json = obj => ws.send(JSON.stringify(obj));
  });
}

const got = (ws, pred) => ws.msgs.some(pred);

async function pair(a, b) {
  b.json({ type: 'pair-request', to: a.id });
  await wait(50);
  a.json({ type: 'pair-accept', to: b.id });
  await wait(50);
}

let srv;
before(async () => { srv = await startServer(); });
after(() => srv.proc.kill());

test('deviceId is derived from the secret and stable across reconnects', async () => {
  const s = secret();
  const a1 = await device(srv.port, { secret: s });
  const a2 = await device(srv.port, { secret: s });
  const other = await device(srv.port);
  assert.equal(a1.id, a2.id);
  assert.notEqual(a1.id, other.id);
  assert.match(a1.id, /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/);
  [a1, a2, other].forEach(w => w.close());
});

test('the device kind travels with pairing and presence; unknown kinds are dropped', async () => {
  const a = await device(srv.port, { name: 'A', kind: 'server' });
  const b = await device(srv.port, { name: 'B', kind: 'rocket' });
  await pair(a, b);
  assert.ok(got(a, m => m.type === 'pair-request' && m.from.id === b.id && m.from.kind === ''));
  assert.ok(got(b, m => m.type === 'pair-accepted' && m.from.kind === 'server'));
  assert.ok(got(b, m => m.type === 'presence' && m.deviceId === a.id && m.kind === 'server'));
  a.close(); b.close();
});

test('v2 signing keys and pairing proofs are relayed as they are; malformed ones are dropped', async () => {
  const key = crypto.randomBytes(65).toString('base64url');
  const proof = crypto.randomBytes(32).toString('hex');
  const a = await device(srv.port, { name: 'A', key });
  const b = await device(srv.port, { name: 'B', key: 'not-a-key' });
  b.json({ type: 'pair-request', to: a.id, proof });
  await wait(50);
  a.json({ type: 'pair-accept', to: b.id });
  await wait(50);
  assert.ok(got(a, m => m.type === 'pair-request' && m.proof === proof && !('key' in m.from)));
  assert.ok(got(b, m => m.type === 'pair-accepted' && m.from.key === key));
  assert.ok(got(b, m => m.type === 'presence' && m.deviceId === a.id && m.key === key));
  assert.ok(got(a, m => m.type === 'presence' && m.deviceId === b.id && !('key' in m)));

  const c = await device(srv.port, { name: 'C', key });
  c.json({ type: 'pair-request', to: a.id, proof: 'short' });
  await wait(50);
  assert.ok(got(a, m => m.type === 'pair-request' && m.from.id === c.id && m.from.key === key && !('proof' in m)));
  [a, b, c].forEach(w => w.close());
});

test('register without a valid secret is rejected', async () => {
  await assert.rejects(device(srv.port, { secret: 'not-a-secret' }), /INVALID_SECRET/);
});

test('knowing a deviceId does not let you register as that device', async () => {
  const a = await device(srv.port);
  const ws = new WebSocket(`ws://localhost:${srv.port}/ws`);
  const reply = await new Promise(r => {
    ws.on('open', () => ws.send(JSON.stringify({ type: 'register', deviceId: a.id, name: 'evil' })));
    ws.on('message', m => r(JSON.parse(m)));
  });
  assert.equal(reply.code, 'INVALID_SECRET');
  ws.close(); a.close();
});

test('pair request + accept lets devices relay signals both ways', async () => {
  const a = await device(srv.port, { name: 'A' });
  const b = await device(srv.port, { name: 'B' });
  await pair(a, b);
  assert.ok(got(a, m => m.type === 'pair-request' && m.from.id === b.id));
  assert.ok(got(b, m => m.type === 'pair-accepted' && m.from.id === a.id));

  b.json({ type: 'signal', to: a.id, data: { type: 'offer', sdp: 'x' } });
  a.json({ type: 'signal', to: b.id, data: { type: 'answer', sdp: 'y' } });
  await wait(50);
  assert.ok(got(a, m => m.type === 'signal' && m.from === b.id));
  assert.ok(got(b, m => m.type === 'signal' && m.from === a.id));
  a.close(); b.close();
});

test('claiming a pairing in register is not enough to relay signals or see presence', async () => {
  const a = await device(srv.port, { name: 'A' });
  const x = await device(srv.port, { name: 'X', pairedIds: [a.id] });
  x.json({ type: 'signal', to: a.id, data: { type: 'offer', sdp: 'evil' } });
  await wait(50);
  assert.ok(!got(a, m => m.type === 'signal'));
  assert.ok(!got(a, m => m.type === 'presence' && m.deviceId === x.id));
  assert.ok(!got(x, m => m.type === 'presence' && m.deviceId === a.id));
  assert.ok(got(x, m => m.type === 'error' && m.code === 'NOT_PAIRED'));
  a.close(); x.close();
});

test('pair-accept without a matching pair-request does not pair', async () => {
  const a = await device(srv.port);
  const x = await device(srv.port);
  x.json({ type: 'pair-accept', to: a.id });
  await wait(50);
  x.json({ type: 'signal', to: a.id, data: { type: 'offer', sdp: 'evil' } });
  await wait(50);
  assert.ok(got(x, m => m.code === 'NO_PENDING_REQUEST'));
  assert.ok(!got(a, m => m.type === 'pair-accepted' || m.type === 'signal'));
  a.close(); x.close();
});

test('pairing survives reconnects when both sides list each other', async () => {
  const a = await device(srv.port);
  const b = await device(srv.port);
  await pair(a, b);
  b.close();
  await wait(50);
  const b2 = await device(srv.port, { secret: b.secret, pairedIds: [a.id] });
  await wait(50);
  assert.ok(got(b2, m => m.type === 'presence' && m.deviceId === a.id && m.online));
  b2.json({ type: 'signal', to: a.id, data: { type: 'offer', sdp: 'x' } });
  await wait(50);
  assert.ok(got(a, m => m.type === 'signal' && m.from === b.id));
  a.close(); b2.close();
});

test('a newer connection replaces the old one and closing the old one does not crash the server', async () => {
  const a = await device(srv.port);
  const b = await device(srv.port);
  await pair(a, b);

  const closed = new Promise(r => b.on('close', code => r(code)));
  const b2 = await device(srv.port, { secret: b.secret, pairedIds: [a.id] });
  assert.equal(await closed, 4001);

  // Previously this crashed the process (TypeError on a deleted entry)
  b2.json({ type: 'signal', to: a.id, data: { type: 'offer', sdp: 'x' } });
  await wait(100);
  assert.equal(srv.proc.exitCode, null, srv.proc.stderrText);
  assert.ok(got(a, m => m.type === 'signal' && m.from === b2.id));
  assert.ok(!got(a, m => m.type === 'presence' && m.deviceId === b.id && m.online === false));
  a.close(); b2.close();
});

test('idle sessions are closed (not silently dropped) after SESSION_TTL_MS', async () => {
  const short = await startServer({ SESSION_TTL_MS: '200' });
  try {
    const a = await device(short.port);
    const code = await new Promise(r => a.on('close', c => r(c)));
    assert.equal(code, 4002);
    // Server keeps working and the device can register again
    const again = await device(short.port, { secret: a.secret });
    assert.equal(again.id, a.id);
    again.close();
  } finally {
    short.proc.kill();
  }
});

test('a connection that stops answering pings is dropped and its pairs see it go offline', async () => {
  const fast = await startServer({ HEARTBEAT_MS: '150' });
  try {
    const a = await device(fast.port);
    const dead = await device(fast.port, { autoPong: false });
    await pair(a, dead);
    const code = await new Promise(r => dead.on('close', c => r(c)));
    assert.equal(code, 1006); // terminated, no close frame: as a dead connection would be
    await wait(50);
    assert.ok(got(a, m => m.type === 'presence' && m.deviceId === dead.id && m.online === false));
    // A connection that answers stays open
    await wait(400);
    assert.equal(a.readyState, WebSocket.OPEN);
    a.close();
  } finally {
    fast.proc.kill();
  }
});

test('TURN: registered devices get temporary credentials only when TURN is configured', async () => {
  const a = await device(srv.port);
  assert.equal(a.msgs.find(m => m.type === 'registered').ice, undefined, 'no TURN configured');
  a.close();

  const s = await startServer({
    TURN_URLS: 'turn:turn.example.org:3478, turns:turn.example.org:5349,http://nope,turn:"bad"',
    TURN_SECRET: 'test-secret',
    TURN_TTL: '3600',
  });
  try {
    const b = await device(s.port);
    const [ice] = b.msgs.find(m => m.type === 'registered').ice;
    assert.deepEqual(ice.urls, ['turn:turn.example.org:3478', 'turns:turn.example.org:5349']);
    const [expires, user] = ice.username.split(':');
    const left = Number(expires) - Date.now() / 1000;
    assert.ok(left > 3590 && left <= 3600, `expires in ${left} s`);
    // The user name hides the device code; the password is coturn's HMAC-SHA1 of it
    assert.equal(user, crypto.createHash('sha256').update(b.id).digest('hex').slice(0, 16));
    assert.ok(!ice.username.includes(b.id));
    assert.equal(ice.credential, crypto.createHmac('sha1', 'test-secret').update(ice.username).digest('base64'));
    // Fresh credentials are not resent on every message, only when they get old
    b.json({ type: 'ping' });
    await wait(50);
    assert.ok(got(b, m => m.type === 'pong'));
    assert.ok(!got(b, m => m.type === 'ice'));
    b.close();
  } finally {
    s.proc.kill();
  }
});

test('health endpoint responds', async () => {
  const res = await fetch(`http://localhost:${srv.port}/health`);
  assert.equal(res.status, 200);
  assert.equal((await res.json()).status, 'ok');
});

// Opens a raw WebSocket and resolves with 'open' or the HTTP status of the refusal
function tryConnect(port, headers = {}) {
  return new Promise(resolve => {
    const ws = new WebSocket(`ws://localhost:${port}/ws`, { headers });
    ws.on('open', () => resolve({ ok: true, ws }));
    ws.on('unexpected-response', (_req, res) => resolve({ ok: false, status: res.statusCode }));
    ws.on('error', () => {});
  });
}

test('the WebSocket refuses other websites but not the CLI (no Origin)', async () => {
  const own = await tryConnect(srv.port, { Origin: `http://localhost:${srv.port}` });
  assert.ok(own.ok, 'same-site origin accepted');
  own.ws.close();
  const cli = await tryConnect(srv.port);
  assert.ok(cli.ok, 'no Origin (CLI) accepted');
  cli.ws.close();
  const evil = await tryConnect(srv.port, { Origin: 'https://evil.example' });
  assert.equal(evil.status, 403);
});

test('connections per IP are limited; behind a proxy the last X-Forwarded-For hop counts', async () => {
  const s = await startServer({ MAX_CONN_PER_IP: '2', TRUST_PROXY: '1' });
  try {
    const a = await tryConnect(s.port, { 'X-Forwarded-For': '203.0.113.9, 198.51.100.1' });
    const b = await tryConnect(s.port, { 'X-Forwarded-For': '198.51.100.1' });
    const c = await tryConnect(s.port, { 'X-Forwarded-For': '10.0.0.5, 198.51.100.1' });
    assert.ok(a.ok && b.ok);
    assert.equal(c.status, 429, 'third connection from the same client IP refused');
    const other = await tryConnect(s.port, { 'X-Forwarded-For': '198.51.100.2' });
    assert.ok(other.ok, 'another IP still accepted');
    a.ws.close(); b.ws.close(); other.ws.close();
    await wait(100);
    const again = await tryConnect(s.port, { 'X-Forwarded-For': '198.51.100.1' });
    assert.ok(again.ok, 'slots are released when connections close');
    again.ws.close();
  } finally {
    s.proc.kill();
  }
});

test('the page has security headers, a CSP that allows its own inline scripts, and its version', async () => {
  const res = await fetch(`http://localhost:${srv.port}/`);
  const html = await res.text();
  const csp = res.headers.get('content-security-policy');
  assert.match(csp, /frame-ancestors 'none'/);
  assert.match(csp, /script-src 'self' 'sha256-/);
  assert.doesNotMatch(csp, /script-src[^;]*unsafe-inline/);
  assert.equal(res.headers.get('x-frame-options'), 'DENY');
  assert.equal(res.headers.get('x-content-type-options'), 'nosniff');
  const health = await (await fetch(`http://localhost:${srv.port}/health`)).json();
  assert.match(health.version, /^[0-9a-f]{12}$/);
  assert.ok(html.includes(`content="${health.version}"`), 'version injected in the page');
  for (const [, body] of html.matchAll(/<script>([\s\S]*?)<\/script>/g)) {
    const h = crypto.createHash('sha256').update(body, 'utf8').digest('base64');
    assert.ok(csp.includes(`'sha256-${h}'`), 'every inline script is allowed by hash');
  }
  const a = await device(srv.port);
  assert.ok(got(a, m => m.type === 'registered' && m.app === health.version));
  a.close();
});

test('PWA: the manifest, its icons and a service worker that carries the app version', async () => {
  const base = `http://localhost:${srv.port}`;
  const res = await fetch(`${base}/`);
  const html = await res.text();
  assert.match(html, /<link rel="manifest" href="\/manifest\.webmanifest" \/>/);
  const csp = res.headers.get('content-security-policy');
  assert.match(csp, /worker-src 'self'/);
  assert.match(csp, /manifest-src 'self'/);
  const man = await fetch(`${base}/manifest.webmanifest`);
  assert.equal(man.headers.get('content-type'), 'application/manifest+json');
  const manifest = await man.json();
  assert.equal(manifest.start_url, '/');
  assert.equal(manifest.display, 'standalone');
  assert.ok(manifest.icons.some(i => i.purpose === 'maskable'));
  for (const icon of manifest.icons) {
    assert.equal((await fetch(base + icon.src)).status, 200, icon.src);
  }
  const sw = await fetch(`${base}/sw.js`);
  assert.equal(sw.status, 200);
  assert.match(sw.headers.get('content-type'), /javascript/);
  assert.equal(sw.headers.get('cache-control'), 'no-cache');
  const { version } = await (await fetch(`${base}/health`)).json();
  assert.match(await sw.text(), new RegExp(`const VERSION = '${version}'`));
});

// ─── Metrics ────────────────────────────────────────────────────────────────

const scrape = async (port, headers) => {
  const res = await fetch(`http://localhost:${port}/metrics`, { headers });
  return { status: res.status, text: await res.text() };
};
const sample = (text, series) => {
  const line = text.split('\n').find(l => l.startsWith(series + ' '));
  return line ? Number(line.slice(series.length + 1)) : undefined;
};

test('metrics count usage on their own port, without device codes, names or IPs', async () => {
  const mport = 40000 + Math.floor(Math.random() * 10000);
  const s = await startServer({ METRICS_PORT: String(mport) });
  try {
    const origin = { Origin: `http://localhost:${s.port}` };
    const a = await device(s.port, { name: 'Laptop de Ana', kind: 'laptop', headers: origin });
    const b0 = await device(s.port, { name: 'office-server', kind: 'server' });
    const b = await device(s.port, { secret: b0.secret, name: 'office-server', kind: 'server' }); // reconnect: same device
    await pair(a, b);
    a.json({ type: 'signal', to: b.id, data: { type: 'offer', sdp: 'x', tid: 't1' } });
    a.json({ type: 'signal', to: b.id, data: { type: 'candidate', tid: 't1' } });
    b.json({ type: 'signal', to: a.id, data: { type: 'offer', sdp: 'x', tid: 't2', kind: 'clip' } });
    a.json({ type: 'signal', to: b.id, data: { type: 'abort', tid: 't1' } });
    await tryConnect(s.port, { Origin: 'https://evil.example' });
    await wait(100);

    const { status, text } = await scrape(mport);
    assert.equal(status, 200);
    assert.equal(sample(text, 'fileswap_ws_connections_total{client="browser"}'), 1);
    assert.equal(sample(text, 'fileswap_ws_connections_total{client="cli"}'), 2);
    assert.equal(sample(text, 'fileswap_registrations_total{client="cli",kind="server"}'), 2);
    assert.equal(sample(text, 'fileswap_devices_online{client="browser",kind="laptop"}'), 1);
    assert.equal(sample(text, 'fileswap_devices_online{client="cli",kind="server"}'), 1);
    assert.equal(sample(text, 'fileswap_devices_unique{period="day"}'), 2, 'a reconnect is the same device');
    assert.equal(sample(text, 'fileswap_pairings_total{event="requested"}'), 1);
    assert.equal(sample(text, 'fileswap_pairings_total{event="accepted"}'), 1);
    assert.equal(sample(text, 'fileswap_transfers_started_total{type="file"}'), 1);
    assert.equal(sample(text, 'fileswap_transfers_started_total{type="clip_list"}'), 1);
    assert.equal(sample(text, 'fileswap_transfers_aborted_total'), 1);
    assert.equal(sample(text, 'fileswap_ws_rejected_total{reason="origin"}'), 1);
    assert.equal(sample(text, 'fileswap_pairings_total{event="unpaired"}'), 0, 'known series start at 0');

    // Nothing that identifies a user
    assert.doesNotMatch(text, /[0-9a-f]{8}-[0-9a-f]{4}-/, 'no device codes');
    assert.doesNotMatch(text, /\d+\.\d+\.\d+\.\d+|::1/, 'no IP addresses');
    assert.doesNotMatch(text, /Ana|office-server/, 'no device names');

    // And not on the public port
    const pub = await fetch(`http://localhost:${s.port}/metrics`);
    assert.doesNotMatch(await pub.text(), /# TYPE fileswap_/);
    a.close(); b.close();
  } finally {
    s.proc.kill();
  }
});

test('METRICS_TOKEN protects the metrics endpoint', async () => {
  const mport = 40000 + Math.floor(Math.random() * 10000);
  const s = await startServer({ METRICS_PORT: String(mport), METRICS_TOKEN: 's3cret' });
  try {
    assert.equal((await scrape(mport)).status, 401);
    assert.equal((await scrape(mport, { Authorization: 'Bearer nope' })).status, 401);
    assert.equal((await scrape(mport, { Authorization: 'Bearer s3cret' })).status, 200);
  } finally {
    s.proc.kill();
  }
});

test('distinct devices are forgotten when the day ends', () => {
  const { PeriodUniques } = require('../metrics');
  const u = new PeriodUniques(d => d.toDateString());
  const day1 = new Date(2026, 10, 27, 23, 59), day2 = new Date(2026, 10, 28, 0, 1);
  u.add('a', day1); u.add('b', day1); u.add('a', day1);
  assert.equal(u.count(day1), 2);
  assert.equal(u.count(day2), 0);
  u.add('a', day2);
  assert.equal(u.count(day2), 1);
});

// ─── Search engines and link previews ───────────────────────────────────────

test('without PUBLIC_URL: robots.txt allows the app, no sitemap, and unknown paths are a real 404', async () => {
  const robots = await fetch(`http://localhost:${srv.port}/robots.txt`);
  assert.equal(robots.status, 200);
  assert.match(robots.headers.get('content-type'), /text\/plain/);
  const text = await robots.text();
  assert.match(text, /^User-agent: \*\nAllow: \/\n/);
  assert.doesNotMatch(text, /Sitemap:/);
  assert.equal((await fetch(`http://localhost:${srv.port}/sitemap.xml`)).status, 404);
  const missing = await fetch(`http://localhost:${srv.port}/no-such-page`);
  assert.equal(missing.status, 404);
  assert.match(await missing.text(), /noindex/);
  const html = await (await fetch(`http://localhost:${srv.port}/?pair=x`)).text();
  assert.match(html, /<meta name="description"/);
  assert.doesNotMatch(html, /rel="canonical"|__FILESWAP_SEO__/);
});

test('with PUBLIC_URL: sitemap, canonical URL, preview image and structured data', async () => {
  const s = await startServer({
    PUBLIC_URL: 'https://www.example.org/',
    SAME_AS: 'https://x.com/example, javascript:alert(1),https://www.linkedin.com/company/example,https://bad.example/"x',
  });
  try {
    const base = `http://localhost:${s.port}`;
    assert.match(await (await fetch(`${base}/robots.txt`)).text(), /Sitemap: https:\/\/www\.example\.org\/sitemap\.xml/);
    const sitemap = await fetch(`${base}/sitemap.xml`);
    assert.match(sitemap.headers.get('content-type'), /application\/xml/);
    const map = await sitemap.text();
    for (const p of ['/', '/es', '/en']) {
      assert.match(map, new RegExp(`<loc>https://www\\.example\\.org${p}</loc><lastmod>\\d{4}-\\d\\d-\\d\\d</lastmod>`));
    }
    assert.match(map, /<xhtml:link rel="alternate" hreflang="en" href="https:\/\/www\.example\.org\/en"\/>/);
    const res = await fetch(`${base}/`);
    const html = await res.text();
    assert.match(html, /<link rel="canonical" href="https:\/\/www\.example\.org\/" \/>/);
    assert.match(html, /<meta property="og:image" content="https:\/\/www\.example\.org\/og-image\.png" \/>/);
    assert.match(html, /<link rel="alternate" hreflang="x-default" href="https:\/\/www\.example\.org\/" \/>/);
    const ld = JSON.parse(html.match(/<script type="application\/ld\+json">(.*?)<\/script>/)[1]);
    const app = ld['@graph'].find(n => n['@type'] === 'WebApplication');
    assert.equal(app.url, 'https://www.example.org/');
    // The brand's other name, the CLI, and only the valid profiles from SAME_AS
    const org = ld['@graph'].find(n => n['@type'] === 'Organization');
    assert.deepEqual(org.sameAs, ['https://github.com/SethSterling22/SwapFile', 'https://x.com/example', 'https://www.linkedin.com/company/example']);
    assert.equal(org.logo, 'https://www.example.org/icon-512.png');
    assert.deepEqual(ld['@graph'].find(n => n['@type'] === 'WebSite').alternateName, ['FileSwap.zip', 'fileswap.zip']);
    assert.equal(app.alternateName, 'FileSwap.zip');
    assert.ok(app.featureList.length > 0);
    const cli = ld['@graph'].find(n => n['@type'] === 'SoftwareApplication');
    assert.equal(cli.operatingSystem, 'Linux');
    assert.equal(cli.downloadUrl, 'https://github.com/SethSterling22/SwapFile/releases/latest');
    // The structured data is not a script the CSP has to allow, and the app scripts still are
    const csp = res.headers.get('content-security-policy');
    for (const [, body] of html.matchAll(/<script>([\s\S]*?)<\/script>/g)) {
      assert.ok(csp.includes(`'sha256-${crypto.createHash('sha256').update(body, 'utf8').digest('base64')}'`));
    }
    // /en: the same app with an English <head>, its own canonical URL, and the same CSP
    const en = await fetch(`${base}/en/`);
    const enHtml = await en.text();
    assert.equal(en.status, 200);
    assert.match(enHtml, /<html lang="en">/);
    assert.match(enHtml, /<title>FileSwap — Send files between your devices/);
    assert.match(enHtml, /<link rel="canonical" href="https:\/\/www\.example\.org\/en" \/>/);
    assert.match(enHtml, /<meta property="og:locale" content="en_US" \/>/);
    assert.match(enHtml, /<meta property="og:image:alt" content="FileSwap: send files/);
    assert.equal(en.headers.get('content-security-policy'), csp);
    const es = await (await fetch(`${base}/es`)).text();
    assert.match(es, /<html lang="es">/);
    assert.match(es, /<link rel="canonical" href="https:\/\/www\.example\.org\/es" \/>/);
    assert.equal((await fetch(`${base}/fr`)).status, 404);
    const img = await fetch(`${base}/og-image.png`);
    assert.equal(img.status, 200);
    assert.equal(img.headers.get('content-type'), 'image/png');
  } finally {
    s.proc.kill();
  }
});

test('IndexNow: the key file is served only with PUBLIC_URL and a valid key', async () => {
  const s = await startServer({ PUBLIC_URL: 'https://www.example.org', INDEXNOW_KEY: 'abc123-key-0001' });
  try {
    const res = await fetch(`http://localhost:${s.port}/abc123-key-0001.txt`);
    assert.equal(res.status, 200);
    assert.equal(await res.text(), 'abc123-key-0001');
  } finally {
    s.proc.kill();
  }
  const bad = await startServer({ PUBLIC_URL: 'https://www.example.org', INDEXNOW_KEY: 'x/../y' });
  try {
    assert.equal((await fetch(`http://localhost:${bad.port}/x/../y.txt`)).status, 404);
  } finally {
    bad.proc.kill();
  }
});

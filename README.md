# FileSwap

> Peer-to-peer anonymous file transfer between devices — no accounts, no cloud storage, no file content ever touches the server.

**Use it now: [www.fileswap.zip](https://www.fileswap.zip)** ([English](https://www.fileswap.zip/en) · [Español](https://www.fileswap.zip/es)) — open it on two devices, scan the QR code and send. Linux servers: `curl -fsSL https://raw.githubusercontent.com/SethSterling22/SwapFile/main/fileswap-cli/install.sh | sh`, then `fileswap init` and `fileswap start`.

FileSwap connects two browser sessions directly using WebRTC DataChannels. The server's only job is to broker the initial handshake (WebRTC signaling). Once the connection is established, the server is out of the picture entirely.

---

## How It Works

1. **Device A** opens the app and enters a device name. It gets a unique **device code** (a UUID) — the name is only a label and can repeat; the code is what identifies the device.
2. On **"Vincular nuevo dispositivo"**, Device A shows its code as a QR, as text, and as a shareable link.
3. **Device B** pairs by any of these:
   - scanning the QR or opening the link, or
   - typing (or pasting) Device A's code into **"Código del otro dispositivo"** — handy for two computers.
4. Device A sees a pairing request with B's name **and code**, and accepts it. Both devices are now linked.
5. The pairing is saved to `localStorage` — next time both devices come online, they recognize each other automatically.
6. When a paired device shows a **green indicator** (live session), click it to send a file.
7. The file travels directly from browser to browser. The receiver gets a download button.

If a paired device is offline (grey indicator), sending is blocked — there is nowhere for the file to go.

Each device also has a **clipboard**: texts (links, commands, notes) and files that its paired devices can see, copy and download while it is online — items last 24 h, up to 500 MB, and the last list seen stays visible (greyed out) while the device is offline.

There is also a **command-line node** for Linux servers — see [FileSwap CLI](#fileswap-cli-for-servers) below. Install it with:

```bash
curl -fsSL https://raw.githubusercontent.com/SethSterling22/SwapFile/main/fileswap-cli/install.sh | sh
```

and follow the [CLI install guide](docs/install-cli.md).

The interface is available in **Spanish and English**. It follows the browser's language (any `es-*` → Spanish, otherwise English) until the user picks one with the **ES/EN** button in the header; the choice is saved per browser. Light/dark mode works the same way with the ☾/☀ button.

---

## Architecture

```
┌─────────────────────────────────────────────────────────────────┐
│                        FileSwap Server                          │
│                                                                 │
│  HTTP  ──▶  Serves client/index.html (SPA)                      │
│  WS    ──▶  Signaling relay (SDP / ICE only, max 16 KB/msg)     │
│             In-memory device registry  •  Presence broadcasts   │
│             Rate limiting  •  Pairing verification              │
│                                                                 │
│  ✗  Never sees file content                                     │
│  ✗  No database  •  No accounts  •  No logs                     │
└───────────────────────┬─────────────────────────────────────────┘
                        │  WebSocket (signaling only)
          ┌─────────────┴──────────────┐
          │                            │
   ┌──────▼──────┐              ┌──────▼──────┐
   │  Device A   │              │  Device B   │
   │  (Browser)  │◀────────────▶│  (Browser)  │
   └─────────────┘   WebRTC     └─────────────┘
                   DataChannel
                (direct P2P, no relay)
```

### Pairing Handshake

```
Device A                  Server                  Device B
   │                        │                        │
   │──── register ─────────▶│                        │
   │◀─── registered ────────│                        │
   │                        │◀────── register ───────│
   │                        │─────── registered ────▶│
   │                        │                        │
   │  (A shows QR; B scans and opens the pair URL)   │
   │                        │                        │
   │                        │◀── pair-request(A.id) ─│
   │◀─── pair-request ──────│                        │
   │                        │                        │
   │──── pair-accept ──────▶│                        │
   │                        │──── pair-accepted ────▶│
   │◀─── presence(B, online)│                        │
   │                        │── presence(A, online) ▶│
```

### WebRTC File Transfer

Each transfer opens its own connection; the full message format is in [docs/protocol.md](docs/protocol.md).

```
Sender                    Server                  Receiver
   │                        │                        │
   │── signal(SDP offer) ──▶│── relay ──────────────▶│
   │                        │◀── signal(SDP answer) ─│
   │◀─────────────── relay ─│                        │
   │── signal(ICE ×N) ─────▶│── relay ──────────────▶│
   │◀─────────────── relay ─│◀── signal(ICE ×N) ─────│
   │                        │                        │
   │◀══════════════ P2P DataChannel open ════════════▶│
   │                        │                        │
   │═══ [metadata frame] ══════════════════════════▶ │
   │═══ [16 KB chunk × N] ════════════════════════▶  │
   │═══ [end frame] ══════════════════════════════▶  │
   │◀══ [ack: ok, size, sha256] ═════════════════════ │
   │                        │              [download link rendered]
```

---

## Project Structure

```
docs/
├── install-cli.md          # Step-by-step CLI install guide (also linked from every release)
└── protocol.md             # Signaling + transfer protocol shared by web and CLI
fileswap-cli/               # Command-line node for Linux servers (Go) — see its README
fileswap/
├── client/
│   └── index.html          # Full SPA — HTML, CSS, and JS in a single file
│                           # No build step, no framework dependencies
├── server/
│   ├── index.js            # Signaling server (Node.js + ws + express-like HTTP)
│   ├── metrics.js          # Anonymous usage counters for Prometheus (own port)
│   ├── package.json
│   ├── .env.example
│   └── Dockerfile
├── monitoring/             # Grafana dashboard + Prometheus setup for the metrics
├── docker-compose.yml
└── README.md
```

### Client modules (all inside `index.html`)

| Module | Responsibility |
|---|---|
| **State / Persistence** | Generates and restores `deviceSecret`, `deviceId`, `deviceName`, and `pairs[]` from `localStorage` |
| **SignalingClient** | WebSocket wrapper — register, pair, relay SDP/ICE, receive presence events |
| **PeerConnection** | `RTCPeerConnection` lifecycle — offer, answer, ICE exchange, connection state |
| **FileStreamer** | Reads file in 16 KB chunks via `FileReader`, sends over `RTCDataChannel` with backpressure |
| **FileReceiver** | Accumulates chunks, assembles `Blob`, creates `URL.createObjectURL` download link |
| **UI** | Screen management, device cards, QR rendering, progress bar, toasts — plain DOM, no framework |

### Server responsibilities

| Concern | Implementation |
|---|---|
| Static file serving | Minimal built-in HTTP; the app at `/`, `/es` and `/en` (pairing links are `/?pair=…`), `robots.txt`, `sitemap.xml` with `PUBLIC_URL`, real 404 elsewhere |
| Device registry | `Map<deviceId, {ws, name, pairedIds, pendingFrom}>` — in-memory, no persistence. `deviceId` is derived from a client secret (SHA-256) |
| Presence | On connect: notifies paired devices online. On disconnect: broadcasts offline |
| Pairing | Relays `pair-request` / `pair-accept` / `pair-reject` between devices |
| Signal relay | Forwards SDP and ICE messages only between mutually paired devices |
| Security | Max message size 16 KB · Rate limit 120 msg/min per socket · Max 50 000 sessions · Handler errors never crash the process |
| Metrics | Optional anonymous counters (devices online / distinct per day, connections, pairings, started transfers, refusals) on a separate port — see [monitoring](fileswap/monitoring/README.md) |

---

## Running Locally

**Requirements:** Node.js 18+

```bash
cd fileswap/server
npm install
npm start
```

Open `http://localhost:3000` on your computer and `http://<YOUR-LOCAL-IP>:3000` on your phone (same Wi-Fi network).

Find your local IP:
- **macOS / Linux:** `ifconfig` or `ip a`
- **Windows:** `ipconfig`

---

### Tests

```bash
cd fileswap/server
npm test
```

Integration tests (`node:test`) spawn the real server and exercise registration, pairing, signal relay, reconnection and idle expiry over WebSocket.

---

## FileSwap CLI (for servers)

[`fileswap-cli/`](fileswap-cli/README.md) is a single static binary that joins the same network as the web app, so files can go **from a browser straight to a Linux server** (or back, or between servers) from the terminal:

```bash
fileswap init                            # named after the host, on www.fileswap.zip (--server for your own)
fileswap start                           # online in the background, no open ports
fileswap sync <browser-code>             # pair; accept it in the browser
fileswap tfr laptop ./backup.tar.gz      # send to a paired device; received files land in ~/FileSwap
```

Install or update it with one command (Debian/Ubuntu, Arch or any Linux, amd64/arm64):

```bash
curl -fsSL https://raw.githubusercontent.com/SethSterling22/SwapFile/main/fileswap-cli/install.sh | sh
```

`.deb`, Arch packages and plain binaries are also on [GitHub Releases](https://github.com/SethSterling22/SwapFile/releases) (every release starts with these install commands) — see the [install guide](docs/install-cli.md) and the CLI README's [Install](fileswap-cli/README.md#install) for manual commands. It is in early development; see its [roadmap](fileswap-cli/README.md#roadmap). The web app's transfers can be cancelled from either side, and fail fast (with a reason) when the other device disconnects, stops making progress or has no space.

---

## Deployment

The server is stateless — everything lives in memory. Any Node.js host works.

### Docker

```bash
# Using docker compose (from fileswap/) — serves on http://localhost:7341
docker compose up --build -d

# Use another host port
FILESWAP_PORT=8080 docker compose up --build -d

# Or directly
docker build -f server/Dockerfile -t fileswap .
docker run -p 7341:3000 fileswap
```

### TURN relay

Some networks (corporate, hotel, some mobile carriers) use symmetric NAT, where a direct connection between two devices is not possible. A TURN relay passes the traffic along instead. It only sees DTLS packets: what goes through it stays end-to-end encrypted. `docker-compose.yml` has a `turn` service ([coturn](https://github.com/coturn/coturn)) that only starts when `.env` turns it on:

1. In `fileswap/`, copy `.env.example` to `.env` and fill it in: `COMPOSE_PROFILES=turn`, `TURN_SECRET` (`openssl rand -hex 32`), `TURN_URLS` (this machine's public name, port 3478, UDP and TCP) and `TURN_PRIVATE_IP` (its LAN address; coturn listens and relays only there, and without it uses the public address, as on a VPS).
2. In the router, forward to that machine **3478/udp, 3478/tcp and 49160–49200/udp** (the relay ports).
3. `sudo docker compose up --build -d`, then check `docker compose logs turn`.

coturn runs on the host network, finds the public address on start (restart it if that address changes) and **refuses to relay into private networks** (LAN, Tailscale's 100.64.0.0/10, loopback), so the relay cannot be used to reach the machines behind it. Bandwidth is capped per connection and in total (`TURN_MAX_BPS`, `TURN_TOTAL_BPS`, bytes per second). To test it, open the web app with `?relay` (e.g. `https://www.fileswap.zip/?relay`) on both devices, or run the CLI with `FILESWAP_FORCE_RELAY=1`: every connection then goes through the relay, and the transfer window says so.

### Railway

```bash
railway init
railway up
```

### Render

1. New service → **Web Service**
2. Root directory: `server`
3. Build command: `npm install`
4. Start command: `node index.js`

### Fly.io

```bash
fly launch --dockerfile server/Dockerfile
fly deploy
```

---

## About, Terms and Privacy

The footer links to **Terms of use**, **Privacy** and **About**, each opening in a modal (also reachable directly at `/#terms`, `/#privacy`, `/#about`).

Edit the `ABOUT` object near the top of the script in `fileswap/client/index.html` with your own details:

| Field | Used for |
|---|---|
| `name`, `role`, `bio` | About section (`role`/`bio` have `es` and `en` versions) |
| `email`, `website` | Links in About, and the contact shown in Terms/Privacy (falls back to `source`) |
| `source` | "Source code" link |
| `donate` | Your donation link (e.g. Buy Me a Coffee) — the donation box and its QR code are generated from it. Leave empty to hide the box |

The legal texts live in the `LEGAL` object in the same file and describe what the code actually does (P2P transfer, in-memory signaling, Google STUN, the TURN relay). If you change that behavior, update them and `LEGAL_UPDATED`. They are a starting point, not legal advice.

---

## Environment Variables

Copy `server/.env.example` → `server/.env`.

| Variable | Default | Description |
|---|---|---|
| `PORT` | `3000` | HTTP server port |
| `SESSION_TTL_MS` | `1800000` | Idle timeout in ms (30 min). Refreshed on every message; on expiry the socket is closed and the client reconnects |
| `MAX_MSG_BYTES` | `16384` | Max WebSocket message size — signaling only (16 KB) |
| `MAX_SESSIONS` | `50000` | Max concurrent devices in memory |
| `RATE_LIMIT_PER_MIN` | `120` | Max WebSocket messages per minute per device |
| `HEARTBEAT_MS` | `30000` | Milliseconds between pings to each connection; one that doesn't answer is closed, so paired devices see it go offline |
| `CORS_ORIGIN` | *(empty)* | CORS origin for the HTTP endpoints; empty sends no CORS header (the web app is served from the same origin and doesn't need one) |
| `ALLOWED_ORIGINS` | *(empty)* | Extra comma-separated origins whose pages may open the WebSocket. The server's own host is always allowed, and so are clients without an `Origin` (the CLI); any other website is refused with `403` |
| `TRUST_PROXY` | *(off)* | Set to `1` behind Caddy/nginx: the client IP is taken from the last `X-Forwarded-For` hop, and HSTS is sent on HTTPS. Leave it off if the port is reachable directly, or anyone could fake their IP |
| `MAX_CONN_PER_IP` | `20` | Max simultaneous WebSocket connections from one IP (`429` beyond it) |
| `METRICS_PORT` | *(off)* | Port for anonymous Prometheus metrics at `/metrics`, on its own listener. Keep it private (LAN/VPN), never behind the public proxy. See [monitoring](fileswap/monitoring/README.md) |
| `METRICS_TOKEN` | *(empty)* | Optional bearer token required on `/metrics` |
| `TZ` | system | Time zone for when "today" and "this week" start in the distinct-device counts |
| `PUBLIC_URL` | *(empty)* | Public address of the app, e.g. `https://www.fileswap.zip`: enables `/sitemap.xml` and puts the canonical URL, the `hreflang` alternates, the link-preview image (`og-image.png`) and structured data in the page |
| `INDEXNOW_KEY` | *(empty)* | With `PUBLIC_URL`: an [IndexNow](https://www.indexnow.org) key (8–128 letters, digits or dashes), served at `/<key>.txt`. On start the server announces `/`, `/es` and `/en` to IndexNow search engines (Bing, Yandex, Seznam…). It is public by design: `openssl rand -hex 16` |
| `TURN_URLS` | *(empty)* | TURN relay for devices that cannot connect directly (symmetric NAT): comma-separated `turn:` / `turns:` URLs, e.g. `turn:www.fileswap.zip:3478?transport=udp,turn:www.fileswap.zip:3478?transport=tcp`. See [TURN relay](#turn-relay) |
| `TURN_SECRET` | *(empty)* | With `TURN_URLS`: the secret shared with coturn (`static-auth-secret`). Registered devices get temporary credentials signed with it, never the secret |
| `TURN_TTL` | `43200` | Lifetime of those credentials in seconds (12 h; at least 600). Connected devices get new ones before they expire |
| `SAME_AS` | *(empty)* | With `PUBLIC_URL`: the project's profiles on other sites (X, LinkedIn, Reddit…), comma-separated `https://` URLs. They go next to the GitHub repository in the structured data (`sameAs`), so search engines tie them to the site |

**Search engines:** the page has a title, description and Open Graph / Twitter tags for link previews, and the first screen explains what FileSwap is, with a short FAQ, as plain HTML. `/` follows the visitor's language (`x-default`); `/es` and `/en` always show Spanish or English, each with its own `<head>` and canonical URL, linked with `hreflang`. `/robots.txt` allows the app (and, with `PUBLIC_URL`, points to the sitemap, which lists the three). Structured data describes the web app, the CLI, the site (also known as FileSwap.zip) and the project, linked to the GitHub repository and the profiles in `SAME_AS`. The app is only at `/`, `/es` and `/en` — pairing links are `/?pair=…` — so any other path is a real `404`.

Every page is served with a Content-Security-Policy (inline scripts allowed only by their SHA-256), `X-Frame-Options: DENY`, `nosniff`, `Referrer-Policy: no-referrer` and `Permissions-Policy`. No third-party script is loaded: the QR library is self-hosted in [`client/vendor/`](fileswap/client/vendor/README.md) with Subresource Integrity.

---

## Security Model

| Threat | Mitigation |
|---|---|
| Server reads file content | Impossible — max message size is 16 KB (SDP/ICE only). Any larger message is rejected. |
| Server in the middle of a transfer | End-to-end encryption ([protocol §6](docs/protocol.md#6-end-to-end-encryption-v2)): each device signs its SDP — which carries the DTLS fingerprint — with an ECDSA P-256 key that never leaves it, and its peers check it against the key pinned when pairing. The pairing link and QR carry the key's fingerprint and a pairing token after `#`, which browsers never send to the server, so pairing through them is verified both ways; otherwise a 12-digit safety code can be compared. A key that changes blocks transfers until the user accepts it. |
| Unauthorized signal relay | Server only forwards signals between devices that list each other as paired. `pair-accept` is only honored as the answer to a real `pair-request`. The receiver also ignores signals from unknown devices. |
| QR link interception | The attacker needs the target device to be online and accept the pairing request. |
| Impersonation / session hijack | Each device keeps a random 256-bit `deviceSecret` in `localStorage`; the public `deviceId` (shown in the QR) is `SHA-256(secret)`. Knowing a `deviceId` is not enough to register as it. A newer connection with the same secret replaces the old one (close code `4001`). |
| Abuse of a public server | Other websites cannot open the WebSocket (Origin check), connections per IP and messages per device are limited, and the page can't be framed (clickjacking). |
| Usage statistics | Only aggregate counters with fixed labels: no device codes, names, IPs or file data. Distinct devices per day/week are counted with a salt thrown away when the period ends. A test fails if a device code, name or IP shows up in `/metrics`. |
| Server-side data leakage | No database, no logs of content or file metadata. Server only knows device names and pairing relationships. |

> **Note:** Files and clipboard items are encrypted by WebRTC's DTLS layer, and end-to-end authentication makes that DTLS session only readable by the two devices. Devices without a key (older versions, and browsers on plain HTTP, which have no Web Crypto) still work, shown as *not end-to-end encrypted*. A browser always runs the page the server serves, so whoever controls the server could serve a modified page; the CLI does not have this limit. FileSwap is still not meant for regulated data such as patient records.

---

## Roadmap

- [x] **v1.1** — End-to-end encryption: every DTLS connection is authenticated with per-device ECDSA P-256 keys pinned at pairing (verified through the link/QR or a safety code), web app and CLI
- [x] **v1.1** — Several files and folders (pick or drag & drop), sent as one ZIP built on the sending device
- [x] **v1.1** — Clipboard per device: texts and files (24 h, 500 MB) that paired devices can see, copy and download; last seen list shown greyed out while offline
- [x] **v1.1** — Bidirectional transfer (one WebRTC connection per transfer, receipt ack + SHA-256)
- [x] **v1.2** — CLI node for Linux servers ([fileswap-cli](fileswap-cli/README.md))
- [x] **v1.2** — Image preview before download on receiver side: received images get a thumbnail and a viewer (up to 60 MB, 25 MB on phones)
- [x] **v1.3** — TURN relay for symmetric NAT (corporate, hotel and mobile networks): coturn in `docker-compose.yml`, temporary credentials from the server, web app and CLI, still end-to-end encrypted
- [x] **v1.3** — Installable app (PWA): manifest and a service worker that keeps the interface, so it opens fast and without a connection; updates still show the reload notice
- [x] **v1.1** — Large files in the browser: written to disk (Origin Private File System) while receiving instead of kept in memory; browsers without it refuse files over 1.5 GB (512 MB on phones) up front
- [x] **v1.1** — Hardened public server (Origin check, per-IP limit, CSP and security headers, self-hosted QR library) and a "new version, reload" notice
- [ ] **v2.0** — One-to-many (broadcast to multiple paired devices simultaneously)
- [ ] **v2.0** — Encrypted inode-based virtual drive (compressed, ephemeral)

---

## License

[GPL-3.0](LICENSE)

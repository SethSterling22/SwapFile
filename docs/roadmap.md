# Roadmap: v1.3 – v2.0

Plan for the next features, in the order they should land. Each section is one PR (two for public links) and lists what changes in the server, the web app, the CLI and the protocol, plus what has to be done by hand on Ocra.

The encrypted virtual drive is left out for now.

| # | Feature | Version | Effort | Depends on |
|---|---|---|---|---|
| 1 | PWA ✅ | v1.3 | Low | — |
| 2 | TURN relay for symmetric NAT | v1.3 | Medium | Ocra: coturn, ports, DNS |
| 3 | Public links for clipboard items (download limit, password) | v1.4 | Medium–high | TURN (guests are on any network) |
| 4 | Resume interrupted transfers (CLI) | v1.5 | Medium | — |
| 5 | Send to several devices at once | v2.0 | Medium | — |

PWA goes first because it is small and helps with installs and visibility. TURN comes before public links because a link is opened from networks we know nothing about, where a direct connection fails more often.

---

## 1. PWA *(v1.3, done)*

Installable on phones and desktops; the interface opens without a connection and says it is offline.

**Server**
- Serve `manifest.webmanifest` (name, short_name, `start_url: "/"`, `display: standalone`, theme and background colours, 192/512 px icons, one maskable) and `sw.js` (`Cache-Control: no-cache` so updates are picked up).
- CSP: add `worker-src 'self'` and `manifest-src 'self'`.
- `<link rel="manifest">`, `apple-touch-icon` and `theme-color` in every page head (`/`, `/es`, `/en`).

**Service worker**
- App shell cached on install: the page, the QR library, icons.
- Page requests: network first, cache as fallback (so a new version is never hidden by the cache). Static files: cache first.
- Never touches `/ws`, `/sitemap.xml`, `/robots.txt`, the IndexNow key or future `/s/*` links.
- A new service worker shows the existing "new version, reload" notice instead of reloading on its own.

**Web app**
- "Install app" button when the browser fires `beforeinstallprompt`; a short hint for iOS (Share → Add to Home Screen).
- Offline state: the UI loads, the connection badge says offline and reconnects when the network comes back.

**Tests**: manifest and `sw.js` served with the right type and headers; CSP contains the new directives.

---

## 2. TURN relay *(v1.3)*

When both devices are behind symmetric NAT (corporate networks, some mobile carriers, hotel wifi), the direct connection fails. A TURN server relays the traffic; thanks to E2E (§6 of the protocol) it only sees DTLS ciphertext.

**Ocra (by hand)**
- coturn container in `fileswap/docker-compose.yml`, with `use-auth-secret` / `static-auth-secret=${TURN_SECRET}`, `realm=fileswap.zip`, a small relay port range (e.g. 49160–49200/udp), `no-cli`, `no-multicast-peers`.
- **Block relaying into private networks**: `denied-peer-ip` for 10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16, 100.64.0.0/10 (Tailscale), 127.0.0.0/8 and the IPv6 equivalents. Without this, anyone with credentials could reach the LAN and the tailnet through Ocra.
- Bandwidth caps: `max-bps`, `user-quota`, `total-quota`, so relayed transfers cannot saturate Ocra's upload.
- Router: forward 3478/udp+tcp, 5349/tcp (TURN over TLS) and the relay range. DNS: `turn.fileswap.zip` → the same public address as `www`.
- TLS for 5349: reuse the certificate Caddy gets for `turn.fileswap.zip` (mount Caddy's data directory read-only).
- Later, if networks that only allow 443 are a problem: TURN on 443 needs SNI routing in front of Caddy (caddy-l4). Not in the first version.

**Server**
- Env: `TURN_URLS` (comma-separated, e.g. `turn:turn.fileswap.zip:3478,turns:turn.fileswap.zip:5349`), `TURN_SECRET`, `TURN_TTL` (default 12 h). Without them nothing changes.
- The `registered` reply gains `ice: [{urls, username, credential}]` with temporary credentials: `username = "<expiry unix>:<deviceId>"`, `credential = base64(HMAC-SHA1(TURN_SECRET, username))` (coturn's REST scheme). New credentials on every `register`.
- Credentials only go to registered devices; the existing per-IP limits apply.

**Web app and CLI**
- `iceServers` = the STUN servers + `registered.ice`.
- Show when a transfer is relayed (selected candidate pair of type `relay`, from `getStats()` / pion's stats): "🔁 relayed through the server, still end-to-end encrypted".
- Testing switch to force relay: `?relay=1` on localhost in the web app, `--relay` in the CLI (`iceTransportPolicy: relay`).

**Protocol**: `registered.ice` in §2; a note in §3 and §6 that relayed traffic is still end-to-end encrypted.

**Tests**: credential format and expiry; no `ice` without config; a web ↔ CLI transfer with relay forced.

---

## 3. Public links for clipboard items *(v1.4)*

Share a clipboard item (file and/or text) with someone who is not paired, through a link. **The file is downloaded from the owner's device**, as with everything else in FileSwap: the server stores nothing and only relays signaling. The link only works while the owner's device is online.

**Options when creating a link**
- Maximum downloads: 1, 5, 10 or unlimited (until it expires).
- Optional password.
- Expiry: at most the item's own (24 h). Revoking the link, removing the item or reaching the limit closes it.
- Before creating it, a warning: anyone with the link can download the file; **do not use it for patient data or other regulated information**.

**Link**
`https://www.fileswap.zip/s/<linkId>#k=<owner fingerprint>&t=<link secret>`
- `linkId`: 16 random bytes in hex, known to the server.
- `k` and `t` go after the `#`, so they never reach the server (same idea as the pairing link).

**Server**
- Owner → server: `link-open {id}` (on creation and again after every reconnect) and `link-close {id}`. The server keeps `linkId → owner socket` in memory only; it forgets it when the owner disconnects.
- Guest → server: `guest {link}` instead of `register`. A guest has no device code, cannot pair, and can only `signal` the owner of that link. Tighter limits: guests per IP, at most 3 guests per link at a time, short idle timeout.
- `GET /s/<id>`: serves the guest page (`noindex`, excluded in `robots.txt`, `Referrer-Policy: no-referrer`). If the link is not open, the page says the device sharing it is offline or the link has expired.

**Security**
- The owner signs its SDP as in §6; the guest checks it against `k`, so it knows it is talking to the real owner.
- The guest proves it has the link secret: `proof = HMAC-SHA256(t, "fileswap-link-v1\n" + linkId + "\n" + guest DTLS fingerprint + "\n" + owner DTLS fingerprint)`. Binding it to both DTLS fingerprints makes a proof relayed by a man in the middle useless.
- Password: the owner keeps only `PBKDF2-SHA256(password, salt = linkId)`. The guest sends the password over the already-authenticated, encrypted DataChannel; the owner compares in constant time. After 5 wrong attempts the link is closed.
- Downloads are counted by the owner: a slot is reserved when a transfer starts, released if it fails, consumed on a successful ack. So aborting halfway cannot get around the limit, and parallel guests cannot go over it.

**Guest page**
- File name, size, the owner's device name, "🔒 end-to-end encrypted", password field when needed, Download button, the text if the item has one.
- Reuses the receive path: OPFS for large files, SHA-256 check, image preview.

**Owner UI**
- On each clipboard item: "🔗 Public link" → options → copy link / QR.
- The item shows "3/5 downloads · expires in 5 h" and a revoke button.
- The tab has to stay open (the PWA helps). For always-on sharing, the CLI is the natural host.

**CLI** (second PR): `fileswap share <file> [--downloads N] [--password] [--expires 6h]` adds the file to the clipboard and prints the link and a QR; `fileswap share --list` / `--revoke <id>`. Needs `fileswap start` running.

**Protocol**: new §7 "Public links" (messages, proof, password, counting). Terms and Privacy: what a public link exposes and the PHI warning.

**Tests**: the server only routes guest signals to the link's owner; limits; link closes when the owner disconnects; the owner rejects a bad proof, a wrong password and downloads over the limit.

---

## 4. Resume interrupted transfers *(v1.5, CLI)*

A large file that is cut off continues from where it stopped instead of starting over. CLI ↔ CLI first; the web app can follow later (OPFS supports it).

**Protocol**
- Devices announce capabilities: `register.caps: ["resume"]`, forwarded in `presence.caps`. Only between two peers that both announce it does the sender wait for an offset; with anyone else nothing changes.
- `meta.rid`: resume id = SHA-256 of sender device id + absolute path + size + modification time (a different file or a changed file never resumes).
- After `meta`, the receiver answers `{"__start": true, "offset": N}`: N is the size of the partial file it has for that `rid`, or 0. The sender seeks to N and sends from there.
- The final `sha256` still covers the **whole** file: the receiver hashes the part it already has before appending.

**CLI**
- Receiver: `<name>.fileswap-part` plus a small sidecar with the `rid`, in the swap folder; renamed when the ack is OK; parts older than 7 days are removed.
- Sender: on a dropped connection, retries automatically with backoff (e.g. 5 attempts over ~2 min) and prints "resuming at 1.2 GB of 4 GB".
- Only single files. A folder is a ZIP built while sending and is not byte-for-byte reproducible, so it starts over.

**Tests**: cut a transfer halfway (kill the receiver), restart, check it resumes at the right offset and the hash matches; a changed file does not resume; an old peer gets a normal transfer.

---

## 5. Send to several devices at once *(v2.0)*

Send the same file(s) to several paired devices in one go. Internally one connection per target, as today.

**Web app**
- "Send to…" with a checkbox per online device and "All".
- At most 3 transfers at the same time; the rest wait in a queue.
- Progress and result per device; cancelling one does not stop the others; a summary at the end ("sent to 3 of 4, the phone ran out of space").
- Several files / folders: build the ZIP **once** (into OPFS when available) and send that file to every target, instead of zipping again for each one.

**CLI**: `fileswap tfr laptop,phone <files>` and `fileswap tfr --all <files>`; exit code non-zero if any target failed, with a line per target.

**Protocol**: no changes.

**Tests**: three CLI nodes, one of them offline; the ZIP is built once.

# FileSwap protocol

This is the contract between every FileSwap node — the web client (`fileswap/client/index.html`) and the CLI (`fileswap-cli/`) — and the signaling server (`fileswap/server/index.js`). A node that follows it can pair and exchange files with any other node.

There are two layers:

1. **Signaling** — JSON over a WebSocket to the server. Identity, pairing, presence, and relaying WebRTC offers/answers/candidates. The server never sees file content.
2. **Transfer** — frames over a WebRTC DataChannel, directly between the two nodes.

Protocol version: **2**. Changes from version 0 (the original web client) are marked *v1*, and end-to-end authentication ([§6](#6-end-to-end-encryption-v2)) is marked *v2*; nodes of every version interoperate as described in [Compatibility](#compatibility).

---

## 1. Identity

Each node generates a random **secret** once: 32 bytes, encoded as 64 lowercase hex characters. It is private and is stored only on the node (`localStorage` in the browser, `~/.config/fileswap/identity.json` in the CLI).

The public **device code** is derived from it:

```
h    = hex(SHA-256(utf8(secret)))          # hash of the 64-char hex string, not of the raw bytes
code = h[0:8] "-" h[8:12] "-" h[12:16] "-" h[16:20] "-" h[20:32]
```

Example: secret `0123456789abcdef` × 4 → code `a8ae6e6e-e929-abea-3afc-fc5258c8ccd6`.

The code is shown to users, put in QR codes and pairing links, and used to address devices. The server derives it from the secret on `register`, so knowing a code is not enough to impersonate a device.

The **name** is a free label (max 60 characters on the server). Names can repeat; codes cannot.

**Pairing link:** `http(s)://<server>/?pair=<code>&pname=<url-encoded name>` opens the web app and asks to pair with `<code>`. *v2:* nodes with a signing key append `#k=<fingerprint>&t=<pairing token>` ([§6](#6-end-to-end-encryption-v2)). The part after `#` never reaches the server: browsers do not send it.

*v2:* each node also has a **signing key** (ECDSA P-256) and a **pairing token**, both private and never sent to the server — see [§6](#6-end-to-end-encryption-v2).

---

## 2. Signaling (WebSocket)

Endpoint: `ws://<host>:<port>/ws` (or `wss://` behind TLS). Every message is a JSON object with a `type`. Limits: 16 KB per message, 120 messages per minute per socket (both configurable on the server). Idle sockets are closed after 30 minutes (`SESSION_TTL_MS`); any message, including `ping`, resets the timer. The server also sends a WebSocket ping frame every 30 seconds (`HEARTBEAT_MS`) and drops a socket that hasn't answered the previous one, so a dead connection goes offline for its pairs instead of silently losing messages. The web app sends `ping` every 25 seconds and when the tab becomes visible again; with no answer in 10 seconds it opens a new connection.

### Client → server

| `type` | Fields | Meaning |
|---|---|---|
| `register` | `secret`, `name`, `pairedIds: [code]`, `kind` (optional), `key` *(v2, optional)* | Sent first, and again when the name, kind or pairs change. `pairedIds` is the node's own list of paired codes; the server trusts it as the node's consent. `kind` is one of `laptop`, `desktop`, `phone`, `tablet`, `server` (others are ignored) — other devices show it as an icon. `key` is the node's public signing key ([§6](#6-end-to-end-encryption-v2)) |
| `pair-request` | `to`, `proof` *(v2, optional)* | Ask device `to` (must be online) to pair. `proof` shows that the requester got `to`'s pairing link or QR ([§6](#6-end-to-end-encryption-v2)) |
| `pair-accept` | `to` | Accept a pending request from `to`. Only valid after a real `pair-request` from `to` |
| `pair-reject` | `to` | Reject a pending request from `to` |
| `unpair` | `with` | Remove the pairing with `with` on both sides |
| `signal` | `to`, `data` | Relay `data` (see §3) to `to`. Only between mutually paired, online devices |
| `ping` | — | Keep-alive; answered with `pong` |

### Server → client

| `type` | Fields | Meaning |
|---|---|---|
| `registered` | `deviceId`, `app`, `ice` *(optional)* | Registration accepted; `deviceId` is this node's code. `app` is the version of the web app the server serves now (a hash of `index.html`): a browser tab whose page has another version offers to reload. `ice`: TURN servers with temporary credentials, when the server has a relay ([§3](#3-webrtc-setup-signaldata)) |
| `ice` | `ice` | New TURN credentials, sent once half the lifetime of the previous ones has gone by (long-lived connections, like a CLI node). Replace the old ones; connections already open keep working |
| `presence` | `deviceId`, `name`, `kind`, `online`, `key` *(v2)* | A mutually paired device came online / went offline (also sent for each online peer right after `register`). `key` comes with `online: true` when the device registered one |
| `pair-request` | `from: {id, name, kind, key}`, `proof` | Someone wants to pair with this node. `key` *(v2)* and `proof` *(v2)* only when the requester sent them |
| `pair-accepted` | `from: {id, name, kind, key}` | Our request was accepted. Add `from.id` to the local pairs and re-`register` |
| `pair-rejected` | `from: {id}` | Our request was rejected |
| `unpaired` | `by` | `by` removed the pairing |
| `signal` | `from`, `data` | Relayed from a paired device |
| `pong` | `ts` | Answer to `ping` |
| `error` | `code`, `message` | See below |

Error codes: `INVALID_SECRET`, `ALREADY_REGISTERED`, `NOT_REGISTERED`, `DEVICE_OFFLINE`, `NOT_PAIRED`, `NO_PENDING_REQUEST`, `TOO_MANY_REQUESTS`, `RATE_LIMITED`, `CAPACITY`, `MSG_TOO_LARGE`, `INVALID_JSON`, `UNKNOWN_TYPE`, `INTERNAL`. Clients should translate known codes and fall back to `message`.

### Close codes

| Code | Meaning | Client should |
|---|---|---|
| `4001` | Replaced: another connection registered with the same secret | Not reconnect (the other tab/process owns the identity) |
| `4002` | Idle session expired | Reconnect and `register` again |
| other | Network / server restart | Reconnect with backoff and `register` again |

### Pairing flow

```
B → server: pair-request {to: A}
server → A: pair-request {from: {id: B, name}}
A → server: pair-accept {to: B}                 (or pair-reject)
server → B: pair-accepted {from: {id: A, name}}
server → A, B: presence {online: true}
A and B: store the pair locally, then register again with the updated pairedIds
```

Pairing survives reconnects because each node sends its `pairedIds` on every `register`; the server only relays between devices that list **each other**.

---

## 3. WebRTC setup (`signal.data`)

Each transfer uses **its own `RTCPeerConnection`**, identified by a transfer id *(v1)*. The sender creates the connection and the DataChannel; the receiver answers.

| `data.type` | Fields | Direction |
|---|---|---|
| `offer` | `sdp`, `tid`, `sig` *(v2)* | sender → receiver |
| `answer` | `sdp`, `tid`, `sig` *(v2)* | receiver → sender |
| `candidate` | `candidate` (`RTCIceCandidateInit`), `tid` | both, trickled |
| `abort` *(v1)* | `tid`, `reason` | either side: the transfer is over, close it |

- `tid` *(v1)*: 16 random bytes as 32 hex characters, chosen by the sender. The receiver echoes it in its `answer` and candidates. A `tid` belongs to one peer: signals from another device with the same `tid` are ignored.
- Candidates that arrive before the remote description is set must be **queued** and added after `setRemoteDescription` (they used to be dropped).
- ICE servers: `stun:stun.l.google.com:19302`, `stun:stun1.l.google.com:19302`, plus the TURN servers in `registered.ice` / `ice` when the server has a relay.
- **TURN relay**: when the two devices cannot reach each other directly (symmetric NAT), ICE falls back to the relay. `ice` is `[{urls: ["turn:host:3478?transport=udp", …], username, credential}]`, an `RTCIceServer` list. The credentials follow coturn's REST scheme: `username` is `<expiry, Unix seconds>:<16 hex characters of SHA-256(device code)>` (the relay never sees the code) and `credential` is base64 HMAC-SHA1 of `username` with the secret the server shares with the relay; they last `TURN_TTL` (12 h by default). The relay only carries DTLS packets, so what goes through it stays end-to-end encrypted ([§6](#6-end-to-end-encryption-v2)). Clients show when a transfer is relayed (it is slower): the web app in the transfer window, the CLI with a 🔁 line. To test the relay, force it: `?relay` in the web app's address, `FILESWAP_FORCE_RELAY=1` for the CLI.
- Receivers must ignore signals from devices they are not paired with, even though the server already filters them.
- A connection is closed when its transfer ends; it is never reused for another transfer.
- `abort` ends a transfer early so the other side does not wait for a timeout. `reason` is one of `CANCELLED` (the user cancelled), `BUSY` (too many transfers at once; the CLI accepts 4), `NOT_RECEIVING` (the node is not online to receive — `fileswap start` is not running —, e.g. a one-shot `fileswap peers`), `E2E_FAILED` *(v2: a missing or wrong signature, or a device whose key changed — [§6](#6-end-to-end-encryption-v2))*, `ERROR`. The receiver discards partial data. An abort is not sent to a device the server reports offline.

---

## 4. Transfer (DataChannel)

The sender opens one DataChannel per transfer: label `fileswap-file`, `ordered: true` (reliable). Text frames are JSON; binary frames are file data.

```
sender → receiver   text    meta    {"v":2,"name":"report.pdf","size":48213,"type":"application/pdf"}
sender → receiver   binary  chunk × N   (≤ 16 KB each, in order)
sender → receiver   text    end     {"__end":true,"sha256":"<64 hex>"}
receiver → sender   text    ack     {"__ack":true,"ok":true,"received":48213,"sha256":"<64 hex>"}
```

| Frame | Fields |
|---|---|
| meta | `name` (string), `size` (bytes, integer ≥ 0, or `-1` when not known yet — a ZIP built while sending), `type` (MIME, default `application/octet-stream`), `v` *(v1)* protocol version, `approx` (with `size: -1`: the bytes of the files being zipped, an upper bound used for the free-space check and progress), `items` (number of files in a ZIP, informative) |
| chunk | Raw bytes, at most 16 384. Senders should apply backpressure (the web client waits while `bufferedAmount` > 256 KB) |
| end | `__end: true`; `size` — total bytes sent (required when `meta.size` was `-1`); `sha256` *(v1, optional)* — lowercase hex SHA-256 of the whole file |
| ack *(v1)* | `__ack: true`; `ok`; `received` (bytes); `sha256` (optional, as computed by the receiver); `error` when `ok` is false: `SIZE_MISMATCH`, `HASH_MISMATCH`, `WRITE_FAILED`, `NO_SPACE`, `TOO_LARGE` (a browser that cannot write to disk while receiving and would have to hold the file in memory) |

Rules:

- The receiver checks `received == meta.size` (or `== end.size` when `meta.size` was `-1`, and `end.size` must match what arrived whenever it is sent). If both sides have a hash (end's `sha256` and its own), they must match. The result goes in the ack.
- The sender treats the transfer as done **only after `ack.ok == true`**, then closes the connection. The CLI exits non-zero on `ok: false` or a missing ack.
- An ack can come **before** `end`: a receiver that cannot take the file (e.g. `NO_SPACE`, checked against free disk space — or the browser's storage quota — as soon as `meta` arrives, `TOO_LARGE`, or more bytes than announced) acks `ok: false` right away and the sender stops.
- `sha256` is optional because browsers have no Web Crypto on plain HTTP (only on HTTPS or `localhost`), and the web client only hashes files up to 512 MB. The CLI always sends and checks it.
- **Receivers must never use `meta.name` as a path.** The CLI keeps only the last path component, removes control characters and leading dots, and never overwrites an existing file (`name (1).ext`). Browsers hand the name to the download attribute, which the browser sanitizes.

Timeouts (web client and CLI):

| What | Limit | Then |
|---|---|---|
| DataChannel opens after the offer | 30 s | fail, `abort` `ERROR` |
| No bytes sent or received while transferring | 30 s (5 s once the server reports the other device offline) | fail, `abort` `ERROR` |
| Connection `disconnected` | 10 s | fail (connection lost) |
| Connection `failed` / `closed`, or DataChannel closed before the ack | — | fail at once |
| Ack after `end` | 60 s | web: assume an old receiver and report success; CLI: fail |

The CLI receiver writes into a hidden `.fileswap-*.part` file in the swap folder and renames it to the final name only after the size and hash check, so an interrupted transfer never leaves a truncated file under the real name. Leftover `.part` files older than an hour are removed when the node starts.

---

### Several files and folders

Several files, or a folder, are sent as **one ZIP that the sending device builds while it sends** — the server never sees files, it only relays signaling. The DataChannel framing is unchanged: `meta` announces `name: "<folder>.zip"` (one folder) or `"fileswap-<date>-<time>.zip"`, `size: -1`, `type: "application/zip"`, `approx` and `items`; the chunks are the ZIP as it is written; `end` carries the real `size`.

The ZIP is written as a stream: every entry uses a data descriptor (CRC and sizes after the data, general-purpose flag bit 3) and UTF-8 names (bit 11); ZIP64 extra fields, 8-byte descriptors and the ZIP64 end records are used past 4 GB. Entries are deflated, except formats that are already compressed (photos, video, audio, archives, PDF, Office/ODF documents…), which are stored. Entry names keep the folder structure (`folder/sub/file`), are relative (no `/`, `.` or `..` components) and unique (`a.txt`, `a (1).txt`).

Receivers save the `.zip` as any other file and do not extract it (no path-traversal risk on receive).

## 5. Clipboard

Every device has a **clipboard**: items that its paired devices can see and take while it is online. An item has a `text` (a link, a command, a note — up to 64 KB), an attached file, or both. Items are independent (adding one never replaces another), each one is removed **24 h** after it was added, and a clipboard holds at most **500 MB** and 100 items. The web client keeps it in IndexedDB; the CLI in `<swap folder>/Clipboard` (files copied there by hand become items).

Browsing and requests use their own connection: the viewer sends an offer with `kind: "clip"` (in `signal.data`, next to `tid`) and opens a DataChannel **`fileswap-clip`**, then sends one JSON request and closes the connection after the reply:

| Request | Reply |
|---|---|
| `{"op":"list"}` | `{"op":"list","items":[…],"used":<bytes>,"limit":<bytes>}` |
| `{"op":"get","id":"<item id>"}` | `{"op":"ok"}`, then the owner sends the attachment as a **normal transfer** (§3–4) with `meta.clip: "<item id>"`; or `{"op":"error","code":"NO_ITEM"}` |

An item in `items`: `id` (8 hex characters), `text` (optional), `file: {name, size, type}` (optional), `created` and `expires` (milliseconds since the epoch). Texts travel in the list; files only when requested. A device that does not share a clipboard (a CLI not running `fileswap start`) answers the offer with `abort` reason `NO_CLIPBOARD`.

Viewers may keep the last list they received and show it while the owner is offline — read-only: texts can be copied, files cannot be requested. Nothing is stored on the server: lists, texts and files only travel peer to peer.

## 6. End-to-end encryption *(v2)*

Every DataChannel is already encrypted by DTLS (AES-GCM with an ephemeral key exchange). But each side learns the other's DTLS certificate fingerprint from the SDP, which travels through the signaling server, so a server that rewrote SDP could sit in the middle of every transfer. In v2 each node **signs its SDP with a key that never leaves it**, and its peers check that signature against the key they pinned when pairing. The server cannot forge it, so the DTLS session — and everything sent over it, files and clipboard — is only readable by the two devices.

### Keys

| | |
|---|---|
| Signing key | ECDSA P-256, generated once per node and kept private: a non-extractable `CryptoKey` in IndexedDB in the browser, `sign_key` in the CLI's `identity.json`. Starting over (the web app's reset, `fileswap init --force`) makes a new one |
| `key` | The public key: the 65-byte uncompressed point (`04 ‖ X ‖ Y`) in base64url without padding — 87 characters |
| Fingerprint | First 16 bytes of `SHA-256(public key point)`, lowercase hex — 32 characters |
| Pairing token | 16 random bytes, lowercase hex — 32 characters. Private: it only appears in the node's own pairing link and QR, after the `#` |
| Signature | ECDSA with SHA-256, as `r ‖ s` (32 bytes each, IEEE P1363 — what Web Crypto produces) in base64url without padding — 86 characters |

Browsers only have Web Crypto on HTTPS and `localhost`. A browser on plain HTTP (a LAN server) has no key: it registers without one and its peers show it as not end-to-end encrypted.

### Pairing

The pairing link and QR carry the fingerprint and the pairing token: `…/?pair=<code>&pname=<name>#k=<fingerprint>&t=<token>`. A device that opens it (B) checks both directions:

```
B → server: pair-request {to: A, proof}            proof = HMAC-SHA256(token, "fileswap-pair-v1\n" + B + "\n" + A + "\n" + B.key)
server → A: pair-request {from: {id: B, …, key}, proof}
            A recomputes proof with its own token: if it matches, B.key is verified
A → server: pair-accept {to: B}
server → B: pair-accepted {from: {id: A, …, key}}
            B checks that A.key has the fingerprint from the link: if not, B does not add the pair, sends unpair and warns
```

The HMAC key is the token's 16 raw bytes; `proof` is lowercase hex (64 characters). B and A are device codes. Only someone who saw A's link or QR knows the token, so the server can neither swap B's key on its way to A, nor A's on its way to B.

When a code is typed by hand (or with an old link without `#`), there is nothing to check against: each side **pins the first key it sees** (*trust on first use*) and marks the pairing *unverified*. Pairs from before v2 also pin the key from the first `presence` that carries one.

**Safety code**, to verify by hand: `SHA-256("fileswap-safety-v1\n" ‖ lower ‖ higher)`, where lower and higher are the two public key points (65 raw bytes each) in byte order; the first 8 bytes as a big-endian unsigned integer, modulo 10¹², as 12 decimal digits in three groups of four (`0412 9930 2741`). Both devices show the same code; if it matches, the user marks the pairing verified.

### Pinned keys

A node keeps, for each pair, the pinned `key` (if any) and whether it is verified. Whenever a `presence` (`online: true`) or `pair-accepted` arrives for a pair:

| Pinned | Received | Then |
|---|---|---|
| none | none | Not end-to-end encrypted: transfers work as in v1 and the device is shown as such |
| none | a key | Pin it, unverified |
| a key | the same key | Nothing changes |
| a key | another key, or none | **Key changed**: no transfers with that device, either way, until the user accepts the new key (after comparing the safety code for it, so it is pinned verified) or unpairs. A device that now has no key can only be unpaired. A key is never silently replaced or dropped |
| a key, in *key changed* | the pinned key again | Back to normal: the pinned key was never in doubt, and one forged `presence` should not block a pair for good |

### Signed offers and answers

Every `offer` and `answer` from a node with a key carries `sig`, the signature of

```
"fileswap-sdp-v1\n" + type + "\n" + tid + "\n" + from + "\n" + to + "\n" + sdp
```

in UTF-8, where `type` is `offer` or `answer`, `from` the signing node's code and `to` the other's, and `sdp` exactly the string sent. Binding the codes and the `tid` stops a signature from being replayed to another device or transfer.

- A node that has a key pinned for the peer verifies `sig` **before** `setRemoteDescription`. Missing or wrong: it does not connect, sends `abort` `E2E_FAILED` and tells the user.
- A node with no key pinned for the peer ignores `sig`.
- A node whose pair is in *key changed* sends no offers to it and answers its offers with `abort` `E2E_FAILED`.

ICE candidates are not signed: they only say where to connect, and DTLS refuses any certificate other than the one in the signed SDP.

### What it does not cover

- **The web app's own code.** A browser runs the `index.html` that the server serves. Whoever controls the server could serve a page that leaks keys or files. The CLI is not affected: its code is on the machine.
- **Metadata.** The server still sees which devices are paired, when they are online and when a transfer starts — never names of files, sizes or content. When a transfer goes through the TURN relay, the relay sees both devices' IP addresses and how many bytes pass, never the content.

## Compatibility

v0 is the web client before this document: no `tid`, no `v`, no ack, no hash, and one connection per peer reused across transfers.

- **v1 receiver, v0 sender:** signals without `tid` are handled as a single transfer per peer (`legacy:<peer>`); a new offer replaces the previous connection. The missing hash is skipped.
- **v1 sender, v0 receiver:** the v0 receiver ignores unknown fields but answers without `tid`, so the connection does not open and the v1 sender gives up after 30 s. Reloading the old tab (the server always serves the current client) fixes it.
- **No ack within 60 s** after `end`: the web sender assumes an old receiver and reports success. The CLI reports failure instead.
- **v2 and nodes without a key** (v0/v1 nodes, and browsers on plain HTTP, which have no Web Crypto): they pair and transfer as before, unauthenticated, and v2 nodes show them as *not end-to-end encrypted*. A peer that once had a key is never accepted without one ([§6](#6-end-to-end-encryption-v2)). v1 nodes ignore `key`, `proof`, `sig` and the link's `#…`.

Unknown fields must be ignored, so future versions can add them.

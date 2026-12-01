package cli

import (
	"fmt"
	"net/url"
	"strings"
)

// DefaultServer is the public FileSwap server, used by `init` when --server is
// not given and the node has no server yet. Change it with `init --server`.
const DefaultServer = "wss://www.fileswap.zip/ws"

// NormalizeServer accepts the forms people actually type — "host:7341",
// "http://host:7341", "https://example.com", "ws://host:7341/ws" — and
// returns the WebSocket signaling URL (ws:// or wss://, path /ws).
func NormalizeServer(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", fmt.Errorf(t("err.badServer"), raw)
	}
	if !strings.Contains(s, "://") {
		s = "ws://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf(t("err.badServer"), raw)
	}
	switch u.Scheme {
	case "ws", "http":
		u.Scheme = "ws"
	case "wss", "https":
		u.Scheme = "wss"
	default:
		return "", fmt.Errorf(t("err.badServer"), raw)
	}
	u.Path = "/ws"
	u.RawQuery, u.Fragment, u.User = "", "", nil
	return u.String(), nil
}

// PairLink is the web link that opens the app and asks to pair with this node,
// the same one the browser client puts in its QR code. With a key fingerprint
// and pairing token (protocol v2) it ends in #k=<fingerprint>&t=<token>: the
// fragment never reaches the server, and lets the device that opens the link
// check this node's key and prove it got the link (docs/protocol.md §6).
func PairLink(server, deviceID, name, fingerprint, token string) string {
	u, err := url.Parse(server)
	if err != nil {
		return ""
	}
	if u.Scheme == "wss" {
		u.Scheme = "https"
	} else {
		u.Scheme = "http"
	}
	u.Path = "/"
	q := url.Values{}
	q.Set("pair", deviceID)
	q.Set("pname", name)
	u.RawQuery = q.Encode()
	if fingerprint != "" && token != "" {
		u.Fragment = "k=" + fingerprint + "&t=" + token
	}
	return u.String()
}

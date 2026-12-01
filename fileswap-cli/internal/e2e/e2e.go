// Package e2e implements the end-to-end authentication of protocol v2
// (docs/protocol.md §6): the ECDSA P-256 signing key, its fingerprint, the
// signatures that go with offers and answers, the pairing proof and the
// safety code. Everything here is byte for byte what the web client does.
//
// Public keys travel as strings: the 65-byte uncompressed point
// (04 ‖ X ‖ Y) in base64url without padding.
package e2e

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"regexp"
	"strings"
)

// Domain separation prefixes of what is signed or hashed.
const (
	sdpPrefix    = "fileswap-sdp-v1\n"
	pairPrefix   = "fileswap-pair-v1\n"
	safetyPrefix = "fileswap-safety-v1\n"
)

const (
	pointLen = 65 // 04 ‖ X ‖ Y
	sigLen   = 64 // r ‖ s
)

var (
	curve = elliptic.P256()
	b64   = base64.RawURLEncoding

	fingerprintRE = regexp.MustCompile(`^[0-9a-f]{32}$`)
	tokenRE       = regexp.MustCompile(`^[0-9a-f]{32}$`)
	proofRE       = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// ─── Keys ─────────────────────────────────────────────────────────────────

// GenerateKey creates a new signing key.
func GenerateKey() (*ecdsa.PrivateKey, error) {
	return ecdsa.GenerateKey(curve, rand.Reader)
}

// EncodePrivate serializes a signing key for identity.json: PKCS#8 DER in
// base64url without padding.
func EncodePrivate(k *ecdsa.PrivateKey) (string, error) {
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		return "", err
	}
	return b64.EncodeToString(der), nil
}

// DecodePrivate is the inverse of EncodePrivate.
func DecodePrivate(s string) (*ecdsa.PrivateKey, error) {
	der, err := b64.DecodeString(s)
	if err != nil {
		return nil, fmt.Errorf("sign_key: %w", err)
	}
	k, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return nil, fmt.Errorf("sign_key: %w", err)
	}
	ec, ok := k.(*ecdsa.PrivateKey)
	if !ok || ec.Curve != curve {
		return nil, errors.New("sign_key: not an ECDSA P-256 key")
	}
	return ec, nil
}

// PublicString is the public key as sent to the server: the uncompressed
// point in base64url without padding (87 characters).
func PublicString(k *ecdsa.PublicKey) string {
	return b64.EncodeToString(elliptic.Marshal(curve, k.X, k.Y))
}

// decodePoint returns the raw 65-byte point of a public key string, checking
// that it is on the curve.
func decodePoint(key string) ([]byte, *ecdsa.PublicKey, error) {
	raw, err := b64.DecodeString(key)
	if err != nil || len(raw) != pointLen {
		return nil, nil, errors.New("bad public key")
	}
	x, y := elliptic.Unmarshal(curve, raw)
	if x == nil {
		return nil, nil, errors.New("public key is not on the curve")
	}
	return raw, &ecdsa.PublicKey{Curve: curve, X: x, Y: y}, nil
}

// ValidKey reports whether key is a well-formed public key string.
func ValidKey(key string) bool {
	_, _, err := decodePoint(key)
	return err == nil
}

// Fingerprint is the first 16 bytes of SHA-256 of the public key point, as
// 32 lowercase hex characters. It is "" for an invalid key.
func Fingerprint(key string) string {
	raw, _, err := decodePoint(key)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:16])
}

// ValidFingerprint reports whether s looks like a fingerprint.
func ValidFingerprint(s string) bool { return fingerprintRE.MatchString(s) }

// FingerprintMatches reports whether key has the given fingerprint.
func FingerprintMatches(key, fingerprint string) bool {
	fp := Fingerprint(key)
	return fp != "" && subtle.ConstantTimeCompare([]byte(fp), []byte(strings.ToLower(fingerprint))) == 1
}

// ─── Pairing token and proof ──────────────────────────────────────────────

// GenerateToken returns a pairing token: 16 random bytes as 32 lowercase hex.
func GenerateToken() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate pairing token: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// ValidToken reports whether s looks like a pairing token.
func ValidToken(s string) bool { return tokenRE.MatchString(s) }

// PairProof is the proof that the requester got the pairing link of `to`:
// hex HMAC-SHA256 keyed with the token's 16 raw bytes over
// "fileswap-pair-v1\n" + from + "\n" + to + "\n" + fromKey, where from and to
// are device codes and fromKey is the requester's `key` string as registered.
func PairProof(token, from, to, fromKey string) (string, error) {
	k, err := hex.DecodeString(token)
	if err != nil || len(k) != 16 {
		return "", errors.New("bad pairing token")
	}
	m := hmac.New(sha256.New, k)
	m.Write([]byte(pairPrefix + from + "\n" + to + "\n" + fromKey))
	return hex.EncodeToString(m.Sum(nil)), nil
}

// CheckProof reports whether proof is the right PairProof for this token.
func CheckProof(token, from, to, fromKey, proof string) bool {
	want, err := PairProof(token, from, to, fromKey)
	return err == nil && proofRE.MatchString(proof) && hmac.Equal([]byte(want), []byte(proof))
}

// ─── Signatures ───────────────────────────────────────────────────────────

// sdpMessage is what an offer or answer signs.
func sdpMessage(typ, tid, from, to, sdp string) []byte {
	return []byte(sdpPrefix + typ + "\n" + tid + "\n" + from + "\n" + to + "\n" + sdp)
}

// SignSDP signs an offer or answer (typ "offer" or "answer"): from is the
// signing node's code, to the other's. The signature is r ‖ s (IEEE P1363,
// what Web Crypto produces) in base64url without padding.
func SignSDP(k *ecdsa.PrivateKey, typ, tid, from, to, sdp string) (string, error) {
	h := sha256.Sum256(sdpMessage(typ, tid, from, to, sdp))
	r, s, err := ecdsa.Sign(rand.Reader, k, h[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, sigLen)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return b64.EncodeToString(sig), nil
}

// VerifySDP checks the signature of an offer or answer against a pinned
// public key string.
func VerifySDP(key, typ, tid, from, to, sdp, sig string) bool {
	_, pub, err := decodePoint(key)
	if err != nil {
		return false
	}
	raw, err := b64.DecodeString(sig)
	if err != nil || len(raw) != sigLen {
		return false
	}
	h := sha256.Sum256(sdpMessage(typ, tid, from, to, sdp))
	return ecdsa.Verify(pub, h[:], new(big.Int).SetBytes(raw[:32]), new(big.Int).SetBytes(raw[32:]))
}

// ─── Safety code ──────────────────────────────────────────────────────────

// SafetyCode is the code two users compare to check each other's keys:
// SHA-256("fileswap-safety-v1\n" ‖ lower ‖ higher) of the two public key
// points in byte order, the first 8 bytes as a big-endian integer modulo 10¹²,
// as 12 digits in three groups of four ("0412 9930 2741"). It is the same on
// both devices whatever the order of the arguments.
func SafetyCode(keyA, keyB string) (string, error) {
	a, _, err := decodePoint(keyA)
	if err != nil {
		return "", err
	}
	b, _, err := decodePoint(keyB)
	if err != nil {
		return "", err
	}
	if bytes.Compare(a, b) > 0 {
		a, b = b, a
	}
	h := sha256.New()
	h.Write([]byte(safetyPrefix))
	h.Write(a)
	h.Write(b)
	n := binary.BigEndian.Uint64(h.Sum(nil)[:8]) % 1_000_000_000_000
	d := fmt.Sprintf("%012d", n)
	return d[0:4] + " " + d[4:8] + " " + d[8:12], nil
}

// ─── Pairing links ────────────────────────────────────────────────────────

// Link is what a pairing link says about the device it points to:
// …/?pair=<code>&pname=<name>#k=<fingerprint>&t=<token>.
type Link struct {
	Code        string
	Name        string
	Fingerprint string // from #k=, "" in links without it
	Token       string // from #t=, "" in links without it
}

// ParseLink reads a pairing link. isCode tells whether a string is a valid
// device code. Links from before v2 have no fragment; a fragment with a
// malformed k or t is an error, because it cannot be checked.
func ParseLink(raw string, isCode func(string) bool) (Link, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return Link{}, errors.New("not a pairing link")
	}
	q := u.Query()
	l := Link{Code: strings.ToLower(q.Get("pair")), Name: q.Get("pname")}
	if !isCode(l.Code) {
		return Link{}, errors.New("the link has no valid device code")
	}
	frag, err := url.ParseQuery(u.Fragment)
	if err != nil {
		return Link{}, errors.New("malformed link fragment")
	}
	if k := strings.ToLower(frag.Get("k")); k != "" {
		if !ValidFingerprint(k) {
			return Link{}, errors.New("the link has a malformed key fingerprint")
		}
		l.Fingerprint = k
	}
	if tk := strings.ToLower(frag.Get("t")); tk != "" {
		if !ValidToken(tk) {
			return Link{}, errors.New("the link has a malformed pairing token")
		}
		l.Token = tk
	}
	return l, nil
}

// Package identity stores this node's FileSwap identity: the private device
// secret, the public device code derived from it, and the paired devices.
//
// The device code is derived exactly like the signaling server does
// (fileswap/server/index.js, idFromSecret): SHA-256 of the hex secret,
// formatted as a UUID. Only the secret is persisted; the code is recomputed.
package identity

import (
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/SethSterling22/SwapFile/fileswap-cli/internal/e2e"
)

// FileName is the identity file inside the config directory.
const FileName = "identity.json"

var (
	secretRE = regexp.MustCompile(`^[0-9a-f]{64}$`)
	idRE     = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

	// ErrNotInitialized means there is no identity file yet (run `fileswap init`).
	ErrNotInitialized = errors.New("identity not initialized")
)

// Pair is a device this node is paired with.
type Pair struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind,omitempty"` // as the device announces itself, see Kinds

	// Key is the device's pinned public key (protocol v2), "" while none is known.
	Key string `json:"key,omitempty"`
	// Verified is set once the key came from the pairing link (or its proof) or
	// the user compared the safety codes.
	Verified bool `json:"verified,omitempty"`
	// Changed means the device later presented another key, or none: nothing is
	// exchanged with it until the user accepts the new key or unpairs. NewKey is
	// the last key it presented ("" if none).
	Changed bool   `json:"key_changed,omitempty"`
	NewKey  string `json:"new_key,omitempty"`
}

// Key states of a pair, as shown to the user (docs/protocol.md §6, "Pinned keys").
const (
	KeyNone       = "none"       // no key: not end-to-end authenticated (v1 device)
	KeyUnverified = "unverified" // key pinned on first use, not compared yet
	KeyVerified   = "verified"   // key checked through the link, its proof or the safety code
	KeyChanged    = "changed"    // another key than the pinned one: blocked
)

// KeyState is one of KeyNone, KeyUnverified, KeyVerified, KeyChanged.
func (p Pair) KeyState() string {
	switch {
	case p.Changed:
		return KeyChanged
	case p.Key == "":
		return KeyNone
	case p.Verified:
		return KeyVerified
	}
	return KeyUnverified
}

// Kinds are the device kinds a node can announce; other devices show them as icons.
var Kinds = []string{"server", "desktop", "laptop", "phone", "tablet"}

// DefaultKind is what a CLI node announces unless init --kind says otherwise.
const DefaultKind = "server"

// ValidKind reports whether k is one of Kinds.
func ValidKind(k string) bool {
	for _, v := range Kinds {
		if v == k {
			return true
		}
	}
	return false
}

// Identity is the persisted state of this node.
type Identity struct {
	Version int    `json:"version"`
	Secret  string `json:"secret"`
	Name    string `json:"name"`
	Server  string `json:"server"`
	Pairs   []Pair `json:"pairs"`
	// Allow lists device codes whose pairing requests `listen` accepts without asking.
	Allow []string `json:"allow"`
	// Dir is the swap folder where `listen` saves received files ("" = DefaultInbox).
	Dir string `json:"dir,omitempty"`
	// Kind is the device kind this node announces ("" = DefaultKind).
	Kind string `json:"kind,omitempty"`
	// SignKey is the node's ECDSA P-256 signing key (PKCS#8 in base64url) and
	// PairToken its pairing token (32 hex): protocol v2, docs/protocol.md §6.
	// Both are private; Load fills them in for identities from before v2.
	SignKey   string `json:"sign_key,omitempty"`
	PairToken string `json:"pair_token,omitempty"`
}

// EnsureKeys generates the signing key and the pairing token if missing and
// reports whether it did.
func (id *Identity) EnsureKeys() (bool, error) {
	changed := false
	if id.SignKey == "" {
		k, err := e2e.GenerateKey()
		if err != nil {
			return false, fmt.Errorf("generate signing key: %w", err)
		}
		if id.SignKey, err = e2e.EncodePrivate(k); err != nil {
			return false, err
		}
		changed = true
	}
	if id.PairToken == "" {
		tok, err := e2e.GenerateToken()
		if err != nil {
			return false, err
		}
		id.PairToken = tok
		changed = true
	}
	return changed, nil
}

// SigningKey parses the signing key.
func (id *Identity) SigningKey() (*ecdsa.PrivateKey, error) { return e2e.DecodePrivate(id.SignKey) }

// PublicKey is this node's public key as registered with the server ("" if
// the signing key is unusable).
func (id *Identity) PublicKey() string {
	k, err := id.SigningKey()
	if err != nil {
		return ""
	}
	return e2e.PublicString(&k.PublicKey)
}

// Fingerprint is the fingerprint of this node's public key.
func (id *Identity) Fingerprint() string { return e2e.Fingerprint(id.PublicKey()) }

// KindOrDefault is the kind this node announces.
func (id *Identity) KindOrDefault() string {
	if ValidKind(id.Kind) {
		return id.Kind
	}
	return DefaultKind
}

// DefaultInboxName is the swap folder inside the home directory.
const DefaultInboxName = "FileSwap"

// Inbox returns the swap folder: Dir, else ~/FileSwap (/home/$USER/FileSwap).
func (id *Identity) Inbox() (string, error) {
	if id.Dir != "" {
		return id.Dir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, DefaultInboxName), nil
}

// New creates an identity with a fresh random 256-bit secret.
func New(name, server string) (*Identity, error) {
	secret, err := GenSecret()
	if err != nil {
		return nil, err
	}
	id := &Identity{Version: 1, Secret: secret, Name: name, Server: server, Pairs: []Pair{}, Allow: []string{}}
	if _, err := id.EnsureKeys(); err != nil {
		return nil, err
	}
	return id, nil
}

// GenSecret returns 32 random bytes as lowercase hex, the format the server expects.
func GenSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate secret: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// DeviceID derives the public device code from a secret.
func DeviceID(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	h := hex.EncodeToString(sum[:])
	return fmt.Sprintf("%s-%s-%s-%s-%s", h[0:8], h[8:12], h[12:16], h[16:20], h[20:32])
}

// ID returns this node's public device code.
func (id *Identity) ID() string { return DeviceID(id.Secret) }

// IsDeviceID reports whether s is a well-formed device code.
func IsDeviceID(s string) bool { return idRE.MatchString(s) }

// ErrAmbiguous is returned by Find when a prefix or name matches several pairs.
type ErrAmbiguous struct {
	Query   string
	Matches []Pair
}

func (e *ErrAmbiguous) Error() string {
	return fmt.Sprintf("%q matches %d paired devices; use a longer code", e.Query, len(e.Matches))
}

// Find resolves a node reference (full code, code prefix, or exact name) to a pair.
// It returns nil, nil when nothing matches.
func (id *Identity) Find(query string) (*Pair, error) {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return nil, nil
	}
	var byID, byName []Pair
	for _, p := range id.Pairs {
		if p.ID == q {
			p := p
			return &p, nil
		}
		if strings.HasPrefix(p.ID, q) {
			byID = append(byID, p)
		}
		if strings.EqualFold(p.Name, strings.TrimSpace(query)) {
			byName = append(byName, p)
		}
	}
	for _, m := range [][]Pair{byID, byName} {
		switch len(m) {
		case 0:
			continue
		case 1:
			return &m[0], nil
		default:
			return nil, &ErrAmbiguous{Query: query, Matches: m}
		}
	}
	return nil, nil
}

// Validate checks the fields loaded from disk.
func (id *Identity) Validate() error {
	if !secretRE.MatchString(id.Secret) {
		return errors.New("invalid secret in identity file")
	}
	if strings.TrimSpace(id.Name) == "" {
		return errors.New("empty device name in identity file")
	}
	if _, err := id.SigningKey(); err != nil {
		return fmt.Errorf("invalid sign_key in identity file: %w", err)
	}
	if !e2e.ValidToken(id.PairToken) {
		return errors.New("invalid pair_token in identity file")
	}
	for _, p := range id.Pairs {
		if !IsDeviceID(p.ID) {
			return fmt.Errorf("invalid paired device code %q in identity file", p.ID)
		}
	}
	return nil
}

// Load reads the identity from dir. An identity from before protocol v2 gets
// its signing key and pairing token now and is saved with them.
func Load(dir string) (*Identity, error) {
	id, added, err := read(dir)
	if err != nil {
		return nil, err
	}
	if added {
		// Under the lock, so two processes loading an old identity at once
		// end up with the same key
		return Update(dir, func(*Identity) error { return nil })
	}
	return id, nil
}

// read loads and validates identity.json, generating missing keys in memory.
func read(dir string) (id *Identity, addedKeys bool, err error) {
	data, err := os.ReadFile(filepath.Join(dir, FileName))
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, ErrNotInitialized
	}
	if err != nil {
		return nil, false, err
	}
	var v Identity
	if err := json.Unmarshal(data, &v); err != nil {
		return nil, false, fmt.Errorf("read %s: %w", FileName, err)
	}
	if v.Pairs == nil {
		v.Pairs = []Pair{}
	}
	if v.Allow == nil {
		v.Allow = []string{}
	}
	if addedKeys, err = v.EnsureKeys(); err != nil {
		return nil, false, err
	}
	if err := v.Validate(); err != nil {
		return nil, false, err
	}
	return &v, addedKeys, nil
}

// Save writes the identity to dir atomically. The file holds the device
// secret, so the directory is 0700 and the file 0600.
func (id *Identity) Save(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(id, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, FileName+".*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, FileName))
}

// DefaultDir returns $FILESWAP_CONFIG, else $XDG_CONFIG_HOME/fileswap, else ~/.config/fileswap.
func DefaultDir() (string, error) {
	if d := os.Getenv("FILESWAP_CONFIG"); d != "" {
		return d, nil
	}
	if d := os.Getenv("XDG_CONFIG_HOME"); d != "" {
		return filepath.Join(d, "fileswap"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "fileswap"), nil
}

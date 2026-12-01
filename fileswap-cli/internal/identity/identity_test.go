package identity

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SethSterling22/SwapFile/fileswap-cli/internal/e2e"
)

// Vector computed with the server's idFromSecret (fileswap/server/index.js).
func TestDeviceIDMatchesServer(t *testing.T) {
	secret := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	if got, want := DeviceID(secret), "a8ae6e6e-e929-abea-3afc-fc5258c8ccd6"; got != want {
		t.Fatalf("DeviceID = %s, want %s", got, want)
	}
}

func TestNewSecretFormat(t *testing.T) {
	id, err := New("srv", "ws://localhost:7341/ws")
	if err != nil {
		t.Fatal(err)
	}
	if err := id.Validate(); err != nil {
		t.Fatal(err)
	}
	if !IsDeviceID(id.ID()) {
		t.Fatalf("bad device id %q", id.ID())
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "fileswap")
	if _, err := Load(dir); !errors.Is(err, ErrNotInitialized) {
		t.Fatalf("Load on empty dir: %v, want ErrNotInitialized", err)
	}
	id, _ := New("srv", "ws://localhost:7341/ws")
	id.Pairs = append(id.Pairs, Pair{ID: "a8ae6e6e-e929-abea-3afc-fc5258c8ccd6", Name: "Cell"})
	if err := id.Save(dir); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	if perm := st.Mode().Perm(); perm != 0o600 {
		t.Fatalf("identity file mode %o, want 600", perm)
	}
	got, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID() != id.ID() || len(got.Pairs) != 1 || got.Pairs[0].Name != "Cell" {
		t.Fatalf("round trip mismatch: %+v", got)
	}
}

func TestFind(t *testing.T) {
	id := &Identity{Pairs: []Pair{
		{ID: "a8ae6e6e-e929-abea-3afc-fc5258c8ccd6", Name: "Cell"},
		{ID: "a8b00000-0000-4000-8000-000000000000", Name: "Laptop"},
		{ID: "cd84b9ef-1111-2222-3333-444455556666", Name: "laptop"},
	}}
	cases := []struct {
		q, want   string
		ambiguous bool
	}{
		{q: "a8ae6e6e-e929-abea-3afc-fc5258c8ccd6", want: "Cell"},
		{q: "A8AE", want: "Cell"},
		{q: "cell", want: "Cell"},
		{q: "cd84", want: "laptop"},
		{q: "a8", ambiguous: true},
		{q: "Laptop", ambiguous: true},
		{q: "nope"},
	}
	for _, c := range cases {
		p, err := id.Find(c.q)
		var amb *ErrAmbiguous
		switch {
		case c.ambiguous:
			if !errors.As(err, &amb) {
				t.Errorf("Find(%q): err %v, want ambiguous", c.q, err)
			}
		case c.want == "":
			if p != nil || err != nil {
				t.Errorf("Find(%q) = %v, %v; want no match", c.q, p, err)
			}
		default:
			if err != nil || p == nil || p.Name != c.want {
				t.Errorf("Find(%q) = %v, %v; want %s", c.q, p, err, c.want)
			}
		}
	}
}

func TestNewHasKeys(t *testing.T) {
	id, err := New("srv", "ws://localhost:7341/ws")
	if err != nil {
		t.Fatal(err)
	}
	if len(id.PublicKey()) != 87 || len(id.Fingerprint()) != 32 || !e2e.ValidToken(id.PairToken) {
		t.Fatalf("keys: pub %q fp %q token %q", id.PublicKey(), id.Fingerprint(), id.PairToken)
	}
	other, _ := New("srv", "ws://localhost:7341/ws")
	if other.PublicKey() == id.PublicKey() || other.PairToken == id.PairToken {
		t.Fatal("two identities share keys")
	}
}

// An identity file from before protocol v2 has no keys: Load creates them,
// saves them, and every later Load returns the same ones.
func TestLoadAddsKeysToOldIdentity(t *testing.T) {
	dir := t.TempDir()
	old := `{"version":1,"secret":"` + strings.Repeat("ab", 32) + `","name":"old","server":"ws://localhost:7341/ws",` +
		`"pairs":[{"id":"a8ae6e6e-e929-abea-3afc-fc5258c8ccd6","name":"Cell"}],"allow":[]}`
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	first, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if first.SignKey == "" || first.PairToken == "" || first.PublicKey() == "" {
		t.Fatalf("no keys generated: %+v", first)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, FileName))
	if !strings.Contains(string(raw), `"sign_key"`) || !strings.Contains(string(raw), `"pair_token"`) {
		t.Fatalf("keys were not saved:\n%s", raw)
	}
	second, err := Load(dir)
	if err != nil || second.PublicKey() != first.PublicKey() || second.PairToken != first.PairToken {
		t.Fatalf("keys changed between loads: %v", err)
	}
	if st, _ := os.Stat(filepath.Join(dir, FileName)); st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %o", st.Mode().Perm())
	}
	if len(second.Pairs) != 1 || second.Pairs[0].KeyState() != KeyNone {
		t.Fatalf("pairs: %+v", second.Pairs)
	}
	// Update keeps them as well
	upd, err := Update(dir, func(id *Identity) error { id.Name = "new"; return nil })
	if err != nil || upd.PublicKey() != first.PublicKey() {
		t.Fatalf("Update changed the key: %v", err)
	}
}

func TestCorruptKeysAreRefused(t *testing.T) {
	dir := t.TempDir()
	id, _ := New("srv", "ws://localhost:7341/ws")
	id.SignKey = "AAAA"
	if err := id.Save(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "sign_key") {
		t.Fatalf("Load = %v, want an error about sign_key (a key is never silently replaced)", err)
	}
}

const (
	pCode = "a8ae6e6e-e929-abea-3afc-fc5258c8ccd6"
	key1  = "BGJVxSPjn80FOrpjESia7XqpAv1bQp9z5A1hE817PcIiv7xZycBAt9ZNbcLn2PmOeFHU4RSiGnX_SkaxsXNRqWc"
	key2  = "BIc_nGxKW9OHY1GN1_8iviTv3wPkLM9nxB2aw5b70qhymttvvZGQAeWlcWExyVz6AZmJxNGVGTiGaBs9E-2yNbU"
)

func pairWith(p Pair) *Identity {
	p.ID, p.Name = pCode, "Cell"
	return &Identity{Pairs: []Pair{p}}
}

// The "Pinned keys" table of docs/protocol.md §6.
func TestObserveKey(t *testing.T) {
	cases := []struct {
		name     string
		start    Pair
		received string
		want     Pin
		state    string // after
		pinned   string // key after
	}{
		{"none, none", Pair{}, "", PinUnchanged, KeyNone, ""},
		{"none, a key: pin it, unverified", Pair{}, key1, PinPinned, KeyUnverified, key1},
		{"same key, unverified", Pair{Key: key1}, key1, PinUnchanged, KeyUnverified, key1},
		{"same key, verified stays verified", Pair{Key: key1, Verified: true}, key1, PinUnchanged, KeyVerified, key1},
		{"another key", Pair{Key: key1}, key2, PinChanged, KeyChanged, key1},
		{"another key, verified", Pair{Key: key1, Verified: true}, key2, PinChanged, KeyChanged, key1},
		{"no key any more", Pair{Key: key1, Verified: true}, "", PinChanged, KeyChanged, key1},
		{"changed stays changed with the same new key", Pair{Key: key1, Changed: true, NewKey: key2}, key2, PinUnchanged, KeyChanged, key1},
		{"the pinned key coming back unblocks it", Pair{Key: key1, Changed: true, NewKey: key2}, key1, PinRestored, KeyUnverified, key1},
		{"changed stays changed with no key", Pair{Key: key1, Changed: true, NewKey: key2}, "", PinUnchanged, KeyChanged, key1},
	}
	for _, c := range cases {
		id := pairWith(c.start)
		if got := id.ObserveKey(pCode, c.received); got != c.want {
			t.Errorf("%s: ObserveKey = %v, want %v", c.name, got, c.want)
		}
		p := id.Pairs[0]
		if p.KeyState() != c.state || p.Key != c.pinned {
			t.Errorf("%s: state %s key %.8s, want %s %.8s", c.name, p.KeyState(), p.Key, c.state, c.pinned)
		}
	}
	// A device that is not paired is ignored
	id := pairWith(Pair{})
	if id.ObserveKey("cd84b9ef-1111-4222-8333-444455556666", key1) != PinUnchanged || id.Pairs[0].Key != "" {
		t.Error("an unknown device changed a pair")
	}
}

func TestKeyLifecycle(t *testing.T) {
	id := pairWith(Pair{})

	// Paired through a link or a valid proof: verified from the start
	id.PinKey(pCode, key1, true)
	if p := id.Pairs[0]; p.KeyState() != KeyVerified || p.Key != key1 {
		t.Fatalf("PinKey verified: %+v", p)
	}
	// A pair with no key stays "none" even if verified was asked
	id.PinKey(pCode, "", true)
	if id.Pairs[0].KeyState() != KeyNone {
		t.Fatalf("PinKey without a key: %+v", id.Pairs[0])
	}
	id.PinKey(pCode, key1, false)
	if id.Pairs[0].KeyState() != KeyUnverified || id.SetVerified("nobody") {
		t.Fatalf("unverified: %+v", id.Pairs[0])
	}
	if !id.SetVerified(pCode) || id.Pairs[0].KeyState() != KeyVerified {
		t.Fatalf("SetVerified: %+v", id.Pairs[0])
	}

	// The key changes: blocked, cannot be marked verified, accepting re-pins it
	if id.ObserveKey(pCode, key2) != PinChanged {
		t.Fatal("no change detected")
	}
	if id.SetVerified(pCode) {
		t.Fatal("verified a changed pair without accepting the new key")
	}
	if !id.AcceptNewKey(pCode, false) {
		t.Fatal("AcceptNewKey")
	}
	if p := id.Pairs[0]; p.KeyState() != KeyUnverified || p.Key != key2 || p.NewKey != "" || p.Changed {
		t.Fatalf("after accepting: %+v", p)
	}
	if id.AcceptNewKey(pCode, true) {
		t.Fatal("accepted a new key that was not there")
	}

	// A device that lost its key cannot be accepted, only unpaired
	id.ObserveKey(pCode, "")
	if id.Pairs[0].KeyState() != KeyChanged || id.AcceptNewKey(pCode, true) {
		t.Fatalf("keyless device: %+v", id.Pairs[0])
	}
	if !id.RemovePair(pCode) {
		t.Fatal("RemovePair")
	}
}

func TestPairKeySurvivesSave(t *testing.T) {
	dir := t.TempDir()
	id, _ := New("srv", "ws://localhost:7341/ws")
	id.Pairs = []Pair{{ID: pCode, Name: "Cell", Key: key1, Verified: true, Changed: true, NewKey: key2}}
	if err := id.Save(dir); err != nil {
		t.Fatal(err)
	}
	got, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if p := got.Pairs[0]; p.Key != key1 || !p.Verified || !p.Changed || p.NewKey != key2 || p.KeyState() != KeyChanged {
		t.Fatalf("pair after reload: %+v", p)
	}
}

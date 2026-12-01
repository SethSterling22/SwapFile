package node

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SethSterling22/SwapFile/fileswap-cli/internal/e2e"
	"github.com/SethSterling22/SwapFile/fileswap-cli/internal/identity"
	"github.com/SethSterling22/SwapFile/fileswap-cli/internal/peer"
)

// Pairing and transfers with the v2 end-to-end checks (docs/protocol.md §6),
// against the real signaling server.

func pairOf(t *testing.T, tn *testNode, code string) identity.Pair {
	t.Helper()
	for _, p := range tn.pairs(t) {
		if p.ID == code {
			return p
		}
	}
	t.Fatalf("no pair %s in %s", code, tn.dir)
	return identity.Pair{}
}

// twoNodes starts A (answers requests, allows B) and B, not paired yet.
func twoNodes(t *testing.T) (a, b *testNode) {
	t.Helper()
	srv := testServer(t)
	bID, _ := identity.New("B", srv)
	a = startNode(t, srv, "A", Options{HandleRequests: true}, func(id *identity.Identity) { id.Allow = []string{bID.ID()} })
	bDir := t.TempDir()
	if err := bID.Save(bDir); err != nil {
		t.Fatal(err)
	}
	return a, runNode(t, bDir, Options{})
}

func linkTo(t *testing.T, tn *testNode) PairTarget {
	t.Helper()
	id, err := identity.Load(tn.dir)
	if err != nil {
		t.Fatal(err)
	}
	return PairTarget{Code: id.ID(), Fingerprint: id.Fingerprint(), Token: id.PairToken}
}

func publicKey(t *testing.T, tn *testNode) string {
	t.Helper()
	id, err := identity.Load(tn.dir)
	if err != nil {
		t.Fatal(err)
	}
	return id.PublicKey()
}

// Opening the link pairs both ways verified: B checks A's fingerprint, A the proof.
func TestPairWithLinkIsVerifiedBothWays(t *testing.T) {
	a, b := twoNodes(t)
	if _, err := b.SyncTarget(syncCtx(t), linkTo(t, a)); err != nil {
		t.Fatalf("SyncTarget: %v", err)
	}
	waitFor(t, func() bool { return len(a.pairs(t)) == 1 })
	if p := pairOf(t, b, a.ID()); p.KeyState() != identity.KeyVerified || p.Key != publicKey(t, a) {
		t.Fatalf("B's pair with A: %+v", p)
	}
	if p := pairOf(t, a, b.ID()); p.KeyState() != identity.KeyVerified || p.Key != publicKey(t, b) {
		t.Fatalf("A's pair with B: %+v", p)
	}
	st := b.Status()
	if len(st.Peers) != 1 || st.Peers[0].E2E != identity.KeyVerified {
		t.Fatalf("status: %+v", st.Peers)
	}
}

// A typed code has nothing to check against: each side pins the key it sees.
func TestPairByCodePinsUnverified(t *testing.T) {
	a, b := twoNodes(t)
	if _, err := b.Sync(syncCtx(t), a.ID()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(a.pairs(t)) == 1 })
	if p := pairOf(t, b, a.ID()); p.KeyState() != identity.KeyUnverified || p.Key != publicKey(t, a) {
		t.Fatalf("B's pair with A: %+v", p)
	}
	if p := pairOf(t, a, b.ID()); p.KeyState() != identity.KeyUnverified || p.Key != publicKey(t, b) {
		t.Fatalf("A's pair with B: %+v", p)
	}
}

// A link that names another key than the device that answers has: no pairing,
// and the other side is told to drop it.
func TestPairLinkFingerprintMismatch(t *testing.T) {
	a, b := twoNodes(t)
	target := linkTo(t, a)
	target.Fingerprint = strings.Repeat("0", 32)
	_, err := b.SyncTarget(syncCtx(t), target)
	wantCode(t, err, CodeKeyMismatch)
	if len(b.pairs(t)) != 0 {
		t.Fatalf("B kept the pair: %+v", b.pairs(t))
	}
	waitFor(t, func() bool { return len(a.pairs(t)) == 0 }) // B sent unpair
}

// With the right fingerprint but a token that is not A's, A cannot confirm the
// proof: it still pairs, but its side stays unverified.
func TestWrongTokenLeavesRequesterUnverified(t *testing.T) {
	a, b := twoNodes(t)
	target := linkTo(t, a)
	target.Token = strings.Repeat("a", 32)
	if _, err := b.SyncTarget(syncCtx(t), target); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(a.pairs(t)) == 1 })
	if p := pairOf(t, a, b.ID()); p.KeyState() != identity.KeyUnverified {
		t.Fatalf("A trusted a bad proof: %+v", p)
	}
	if p := pairOf(t, b, a.ID()); p.KeyState() != identity.KeyVerified {
		t.Fatalf("B did not verify A's fingerprint: %+v", p)
	}
}

// A device that registers no key (v0/v1, or a browser on plain HTTP) pairs and
// transfers as before, shown as not end-to-end; once it has shown a key, it
// may not drop it again.
func TestPeerWithoutKeyKeepsWorking(t *testing.T) {
	srv := testServer(t)
	bID, _ := identity.New("B", srv)
	inbox := t.TempDir()
	a := startNode(t, srv, "A", Options{HandleRequests: true, InboxDir: inbox}, func(id *identity.Identity) { id.Allow = []string{bID.ID()} })
	bDir := t.TempDir()
	if err := bID.Save(bDir); err != nil {
		t.Fatal(err)
	}
	bInbox := t.TempDir()
	b := runNodeWith(t, bDir, Options{InboxDir: bInbox}, func(n *Node) { n.client.Key = "" })

	if _, err := b.Sync(syncCtx(t), a.ID()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(a.pairs(t)) == 1 })
	if p := pairOf(t, a, b.ID()); p.KeyState() != identity.KeyNone || p.Key != "" {
		t.Fatalf("A's pair with a keyless B: %+v", p)
	}
	waitFor(t, func() bool { st := a.Status(); return len(st.Peers) == 1 && st.Peers[0].Online })
	if st := a.Status(); st.Peers[0].E2E != identity.KeyNone {
		t.Fatalf("status: %+v", st.Peers)
	}
	if err := sendSmall(t, b, "a"); err != nil {
		t.Fatalf("keyless → keyed: %v", err)
	}
	if err := sendSmall(t, a, "b"); err != nil {
		t.Fatalf("keyed → keyless: %v", err)
	}
	for _, dir := range []string{inbox, bInbox} {
		if got, err := os.ReadFile(filepath.Join(dir, "note.txt")); err != nil || string(got) != "hello" {
			t.Fatalf("%s: %q, %v", dir, got, err)
		}
	}
}

// keyedPair starts two nodes that are paired and have each other's keys
// pinned (verified); tamper may change what A pins for B first.
func keyedPair(t *testing.T, recvInbox bool, tamper func(pinnedByA *identity.Pair)) (a, b *testNode, inbox string) {
	t.Helper()
	srv := testServer(t)
	ai, _ := identity.New("A", srv)
	bi, _ := identity.New("B", srv)
	ai.Pairs = []identity.Pair{{ID: bi.ID(), Name: "B", Key: bi.PublicKey(), Verified: true}}
	bi.Pairs = []identity.Pair{{ID: ai.ID(), Name: "A", Key: ai.PublicKey(), Verified: true}}
	if tamper != nil {
		tamper(&ai.Pairs[0])
	}
	aDir, bDir := t.TempDir(), t.TempDir()
	for dir, id := range map[string]*identity.Identity{aDir: ai, bDir: bi} {
		if err := id.Save(dir); err != nil {
			t.Fatal(err)
		}
	}
	opts := Options{HandleRequests: true}
	if recvInbox {
		inbox = t.TempDir()
		opts.InboxDir = inbox
	}
	a = runNode(t, aDir, opts)
	b = runNode(t, bDir, Options{})
	waitFor(t, func() bool { st := b.Status(); return len(st.Peers) == 1 && st.Peers[0].Online })
	return a, b, inbox
}

func sendSmall(t *testing.T, from *testNode, to string) error {
	t.Helper()
	path := filepath.Join(t.TempDir(), "note.txt")
	if err := os.WriteFile(path, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, err := from.Send(ctx, to, []string{path}, nil)
	return err
}

func TestVerifiedPairTransfers(t *testing.T) {
	a, b, inbox := keyedPair(t, true, nil)
	if err := sendSmall(t, b, "a"); err != nil {
		t.Fatalf("send between verified peers: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(inbox, "note.txt")); err != nil || string(got) != "hello" {
		t.Fatalf("received %q, %v", got, err)
	}
	if p := pairOf(t, a, b.ID()); p.KeyState() != identity.KeyVerified {
		t.Fatalf("pair state %+v", p)
	}
}

// A device that presents another key than the pinned one is blocked in both directions.
func TestKeyChangedBlocksTransfersAndClipboard(t *testing.T) {
	other, _ := identity.New("x", "ws://x/ws")
	a, b, inbox := keyedPair(t, true, func(p *identity.Pair) { p.Key = other.PublicKey() })

	// A noticed B's key is not the one it pinned
	waitFor(t, func() bool { return pairOf(t, a, b.ID()).KeyState() == identity.KeyChanged })
	p := pairOf(t, a, b.ID())
	if p.Key != other.PublicKey() || p.NewKey != publicKey(t, b) {
		t.Fatalf("A's pair after the change: %+v", p)
	}

	// A neither sends to B nor takes its clipboard…
	err := sendSmall(t, a, "b")
	wantCode(t, err, CodeKeyChanged)
	_, _, err = a.ClipboardOf(syncCtx(t), "b")
	wantCode(t, err, CodeKeyChanged)

	// …and B's offers get an E2E_FAILED abort
	err = sendSmall(t, b, "a")
	var ne *Error
	if !errors.As(err, &ne) || ne.Code != CodePeerAborted || ne.Detail != "E2E_FAILED" {
		t.Fatalf("B's send = %v, want PEER_ABORTED E2E_FAILED", err)
	}
	if entries, _ := os.ReadDir(inbox); len(entries) != 0 {
		t.Fatalf("something was received: %v", entries)
	}
	b2 := b.Status()
	if b2.Peers[0].E2E != identity.KeyVerified {
		t.Fatalf("B's own view should be unchanged: %+v", b2.Peers)
	}

	// Accepting the new key unblocks it
	if _, err := identity.Update(a.dir, func(id *identity.Identity) error {
		if !id.AcceptNewKey(b.ID(), true) {
			return errors.New("no new key")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := sendSmall(t, b, "a"); err != nil {
		t.Fatalf("send after accepting the new key: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(inbox, "note.txt")); string(got) != "hello" {
		t.Fatalf("received %q", got)
	}
}

// A signature that does not match the pinned key fails the transfer on the
// receiving side with E2E_FAILED, and on the answering side for the sender.
func TestWrongSignatureIsRefused(t *testing.T) {
	wrong, _ := e2e.GenerateKey()

	// B's offer is signed with a key A did not pin
	a, b, inbox := keyedPair(t, true, nil)
	b.key = wrong
	err := sendSmall(t, b, "a")
	var ne *Error
	if !errors.As(err, &ne) || ne.Code != CodePeerAborted || ne.Detail != "E2E_FAILED" {
		t.Fatalf("send with a wrong signature = %v, want PEER_ABORTED E2E_FAILED", err)
	}
	if entries, _ := os.ReadDir(inbox); len(entries) != 0 {
		t.Fatalf("something was received: %v", entries)
	}

	// A's answer is signed with a key B did not pin: B's send fails at once
	a.key = wrong
	b.key = mustKey(t, b)
	err = sendSmall(t, b, "a")
	wantCode(t, err, CodeE2EFailed)
	a.cancel()
}

func mustKey(t *testing.T, tn *testNode) *ecdsa.PrivateKey {
	t.Helper()
	id, err := identity.Load(tn.dir)
	if err != nil {
		t.Fatal(err)
	}
	k, err := id.SigningKey()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// What a connection accepts, by what is pinned for the peer.
func TestVerifyRules(t *testing.T) {
	srv := "ws://127.0.0.1:1/ws" // never connected to
	me, _ := identity.New("me", srv)
	peerID, _ := identity.New("peer", srv)
	otherKey, _ := e2e.GenerateKey()
	const tid = "00112233445566778899aabbccddeeff"
	sdp := "v=0\r\n"
	good, err := signAs(peerID, "offer", tid, peerID.ID(), me.ID(), sdp)
	if err != nil {
		t.Fatal(err)
	}
	bad, _ := e2e.SignSDP(otherKey, "offer", tid, peerID.ID(), me.ID(), sdp)

	cases := []struct {
		name string
		pair identity.Pair
		sig  string
		ok   bool
	}{
		{"nothing pinned ignores the signature", identity.Pair{}, "", true},
		{"nothing pinned ignores a wrong signature", identity.Pair{}, bad, true},
		{"pinned, valid signature", identity.Pair{Key: peerID.PublicKey()}, good, true},
		{"pinned, no signature", identity.Pair{Key: peerID.PublicKey()}, "", false},
		{"pinned, another key's signature", identity.Pair{Key: peerID.PublicKey()}, bad, false},
		{"pinned, garbage signature", identity.Pair{Key: peerID.PublicKey()}, "AAAA", false},
		{"key changed fails even with a valid signature", identity.Pair{Key: peerID.PublicKey(), Changed: true, NewKey: otherKey2(otherKey)}, good, false},
	}
	for _, c := range cases {
		dir := t.TempDir()
		c.pair.ID, c.pair.Name = peerID.ID(), "peer"
		me.Pairs = []identity.Pair{c.pair}
		if err := me.Save(dir); err != nil {
			t.Fatal(err)
		}
		n, err := New(Options{Dir: dir})
		if err != nil {
			t.Fatal(err)
		}
		conn, err := peer.New(tid, func(peer.Signal) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		n.secure(conn, peerID.ID())
		err = conn.Verify("offer", sdp, c.sig)
		if c.ok != (err == nil) || (!c.ok && !errors.Is(err, peer.ErrSignature)) {
			t.Errorf("%s: Verify = %v, want ok=%v", c.name, err, c.ok)
		}
		// Our own signatures are what the web client would check
		sig, err := conn.Sign("answer", sdp)
		if err != nil || !e2e.VerifySDP(me.PublicKey(), "answer", tid, me.ID(), peerID.ID(), sdp, sig) {
			t.Errorf("%s: own signature: %v", c.name, err)
		}
		conn.Close()
	}
}

func otherKey2(k *ecdsa.PrivateKey) string { return e2e.PublicString(&k.PublicKey) }

func signAs(id *identity.Identity, typ, tid, from, to, sdp string) (string, error) {
	k, err := id.SigningKey()
	if err != nil {
		return "", err
	}
	return e2e.SignSDP(k, typ, tid, from, to, sdp)
}

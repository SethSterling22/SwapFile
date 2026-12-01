package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/SethSterling22/SwapFile/fileswap-cli/internal/e2e"
	"github.com/SethSterling22/SwapFile/fileswap-cli/internal/identity"
	"github.com/SethSterling22/SwapFile/fileswap-cli/internal/node"
)

func TestMessagesCompleteInBothLanguages(t *testing.T) {
	for k := range messages["en"] {
		if _, ok := messages["es"][k]; !ok {
			t.Errorf("message %q has no Spanish text", k)
		}
	}
	for k := range messages["es"] {
		if _, ok := messages["en"][k]; !ok {
			t.Errorf("message %q has no English text", k)
		}
	}
}

func TestIDShowsPairingLinkWithKey(t *testing.T) {
	lang = "en"
	dir := t.TempDir()
	run(t, dir, "init", "--name", "srv", "--server", "192.168.1.10:7341")
	id, err := identity.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := "http://192.168.1.10:7341/?pair=" + id.ID() + "&pname=srv#k=" + id.Fingerprint() + "&t=" + id.PairToken
	for _, args := range [][]string{{"id"}, {"id", "--qr"}} {
		code, out, _ := run(t, dir, args...)
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("%v: %d, link %q not in %q", args, code, want, out)
		}
		if !strings.Contains(out, "Key     "+id.Fingerprint()) {
			t.Fatalf("%v: fingerprint missing in %q", args, out)
		}
	}
	// The QR carries the same link
	if lines, err := qrLines(want); err != nil || len(lines) < 10 {
		t.Fatalf("qrLines: %d, %v", len(lines), err)
	}
	// The link parses back to what was announced
	l, err := e2e.ParseLink(want, identity.IsDeviceID)
	if err != nil || l.Code != id.ID() || l.Fingerprint != id.Fingerprint() || l.Token != id.PairToken || l.Name != "srv" {
		t.Fatalf("ParseLink = %+v, %v", l, err)
	}
}

func TestParseTarget(t *testing.T) {
	lang = "en"
	const code = "a8ae6e6e-e929-abea-3afc-fc5258c8ccd6"
	fp, tok := "00112233445566778899aabbccddeeff", "ffeeddccbbaa99887766554433221100"
	got, err := parseTarget(" " + strings.ToUpper(code) + " ")
	if err != nil || got != (node.PairTarget{Code: code}) {
		t.Fatalf("code: %+v, %v", got, err)
	}
	got, err = parseTarget("http://h:7341/?pair=" + code + "&pname=x#k=" + fp + "&t=" + tok)
	if err != nil || got != (node.PairTarget{Code: code, Fingerprint: fp, Token: tok}) {
		t.Fatalf("link: %+v, %v", got, err)
	}
	got, err = parseTarget("http://h:7341/?pair=" + code) // a link from before v2
	if err != nil || got != (node.PairTarget{Code: code}) {
		t.Fatalf("old link: %+v, %v", got, err)
	}
	for _, bad := range []string{"", "nope", "http://h/", "http://h/?pair=zz", "http://h/?pair=" + code + "#k=12"} {
		if _, err := parseTarget(bad); err == nil {
			t.Errorf("parseTarget(%q) accepted", bad)
		}
	}
}

func TestAllowAcceptsALink(t *testing.T) {
	lang = "en"
	dir := t.TempDir()
	run(t, dir, "init", "--name", "srv")
	const code = "a8ae6e6e-e929-abea-3afc-fc5258c8ccd6"
	link := "http://h:7341/?pair=" + code + "&pname=x#k=00112233445566778899aabbccddeeff&t=ffeeddccbbaa99887766554433221100"
	if c, out, _ := run(t, dir, "allow", link); c != 0 || !strings.Contains(out, code) {
		t.Fatalf("allow link: %d %q", c, out)
	}
	if _, out, _ := run(t, dir, "allow", code); !strings.Contains(out, "already allowed") {
		t.Fatalf("allow code after link: %q", out)
	}
	if c, _, errOut := run(t, dir, "allow", "http://h/?pair=zz"); c != exitError || !strings.Contains(errOut, "pairing link") {
		t.Fatalf("allow bad link: %d %q", c, errOut)
	}
}

func TestVerifyHelp(t *testing.T) {
	for _, l := range []string{"en", "es"} {
		lang = l
		_, usage, _ := run(t, t.TempDir(), "--help")
		_, help, _ := run(t, t.TempDir(), "verify", "--help")
		if !strings.Contains(usage, "verify") || !strings.Contains(help, "fileswap verify <") {
			t.Errorf("%s: usage %q / help %q", l, usage, help)
		}
	}
	lang = "en"
}

// pairedWithKey writes an identity with one paired device, whose state is set by fn.
func pairedWithKey(t *testing.T, fn func(own *identity.Identity, p *identity.Pair, peerKey string)) (dir string, own *identity.Identity, peerKey string) {
	t.Helper()
	dir = t.TempDir()
	own, err := identity.New("srv", "ws://localhost:7341/ws")
	if err != nil {
		t.Fatal(err)
	}
	other, _ := identity.New("laptop", "ws://localhost:7341/ws")
	peerKey = other.PublicKey()
	p := identity.Pair{ID: other.ID(), Name: "laptop", Kind: "laptop"}
	fn(own, &p, peerKey)
	own.Pairs = []identity.Pair{p}
	if err := own.Save(dir); err != nil {
		t.Fatal(err)
	}
	return dir, own, peerKey
}

func verifyEnv(dir, input string, tty bool) (*env, *bytes.Buffer) {
	var out bytes.Buffer
	return &env{dir: dir, version: "test", out: &out, errOut: &out, in: strings.NewReader(input), tty: tty}, &out
}

func pairKeyState(t *testing.T, dir string) identity.Pair {
	t.Helper()
	id, err := identity.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return id.Pairs[0]
}

func TestVerifyMarksVerified(t *testing.T) {
	lang = "en"
	dir, own, peerKey := pairedWithKey(t, func(_ *identity.Identity, p *identity.Pair, k string) { p.Key = k })
	want, _ := e2e.SafetyCode(own.PublicKey(), peerKey)

	// The user says it does not match: nothing changes, exit code 1
	e, out := verifyEnv(dir, "n\n", true)
	err := runVerify(e, []string{"laptop"})
	if x, ok := err.(*errExit); !ok || x.code != exitError {
		t.Fatalf("answer n: %v", err)
	}
	if !strings.Contains(out.String(), want) || pairKeyState(t, dir).KeyState() != identity.KeyUnverified {
		t.Fatalf("after n: %q, %+v", out, pairKeyState(t, dir))
	}

	// Not a terminal: the code is shown, nothing is asked or changed
	e, out = verifyEnv(dir, "y\n", false)
	err = runVerify(e, []string{"laptop"})
	if x, ok := err.(*errExit); !ok || x.code != exitError || !strings.Contains(x.msg, "Not a terminal") {
		t.Fatalf("no tty: %v", err)
	}
	if !strings.Contains(out.String(), want) || pairKeyState(t, dir).KeyState() != identity.KeyUnverified {
		t.Fatalf("no tty: %q, %+v", out, pairKeyState(t, dir))
	}

	// y marks it verified
	e, out = verifyEnv(dir, "y\n", true)
	if err := runVerify(e, []string{"laptop"}); err != nil {
		t.Fatal(err)
	}
	if p := pairKeyState(t, dir); p.KeyState() != identity.KeyVerified || p.Key != peerKey {
		t.Fatalf("after y: %+v", p)
	}
	if !strings.Contains(out.String(), "Verified") {
		t.Fatalf("output: %q", out)
	}

	// Already verified: shows the code, asks nothing
	e, out = verifyEnv(dir, "", false)
	if err := runVerify(e, []string{"laptop"}); err != nil || !strings.Contains(out.String(), want) || !strings.Contains(out.String(), "Already verified") {
		t.Fatalf("again: %v %q", err, out)
	}
}

func TestVerifyAcceptsNewKey(t *testing.T) {
	lang = "en"
	newID, _ := identity.New("laptop", "ws://x/ws")
	dir, own, oldKey := pairedWithKey(t, func(_ *identity.Identity, p *identity.Pair, k string) {
		p.Key, p.Verified, p.Changed, p.NewKey = k, true, true, newID.PublicKey()
	})
	oldCode, _ := e2e.SafetyCode(own.PublicKey(), oldKey)
	newCode, _ := e2e.SafetyCode(own.PublicKey(), newID.PublicKey())

	e, out := verifyEnv(dir, "n\n", true)
	if _, ok := runVerify(e, []string{"laptop"}).(*errExit); !ok {
		t.Fatal("declining did not exit with an error")
	}
	if !strings.Contains(out.String(), newCode) || strings.Contains(out.String(), oldCode) || !strings.Contains(out.String(), "its key changed") {
		t.Fatalf("it must show the code of the NEW key: %q", out)
	}
	if p := pairKeyState(t, dir); p.KeyState() != identity.KeyChanged || p.Key != oldKey {
		t.Fatalf("declined, but %+v", p)
	}

	e, _ = verifyEnv(dir, "yes\n", true)
	if err := runVerify(e, []string{"laptop"}); err != nil {
		t.Fatal(err)
	}
	if p := pairKeyState(t, dir); p.KeyState() != identity.KeyVerified || p.Key != newID.PublicKey() || p.NewKey != "" {
		t.Fatalf("accepted, but %+v", p)
	}
}

func TestVerifyEdgeCases(t *testing.T) {
	lang = "en"
	// No key: nothing to verify
	dir, _, _ := pairedWithKey(t, func(*identity.Identity, *identity.Pair, string) {})
	e, _ := verifyEnv(dir, "y\n", true)
	if err := runVerify(e, []string{"laptop"}); err == nil || !strings.Contains(err.Error(), "nothing to verify") {
		t.Fatalf("no key: %v", err)
	}
	// Key changed to none: cannot be accepted
	dir, _, _ = pairedWithKey(t, func(_ *identity.Identity, p *identity.Pair, k string) { p.Key, p.Changed = k, true })
	e, _ = verifyEnv(dir, "y\n", true)
	if err := runVerify(e, []string{"laptop"}); err == nil || !strings.Contains(err.Error(), "no longer presents a key") {
		t.Fatalf("key gone: %v", err)
	}
	// Unknown device, no argument
	if err := runVerify(e, []string{"nobody"}); err == nil || !strings.Contains(err.Error(), "no paired device") {
		t.Fatalf("unknown: %v", err)
	}
	if err := runVerify(e, nil); err == nil {
		t.Fatal("verify without an argument")
	} else if _, ok := err.(*errUsage); !ok {
		t.Fatalf("usage error expected, got %T", err)
	}
}

func TestPeerTableShowsE2EState(t *testing.T) {
	lang = "en"
	peers := []node.Peer{
		{ID: "a8ae6e6e-e929-abea-3afc-fc5258c8ccd6", Name: "ok", Online: true, E2E: identity.KeyVerified},
		{ID: "b8ae6e6e-e929-abea-3afc-fc5258c8ccd6", Name: "tofu", Online: true, E2E: identity.KeyUnverified},
		{ID: "c8ae6e6e-e929-abea-3afc-fc5258c8ccd6", Name: "old", E2E: identity.KeyNone},
		{ID: "d8ae6e6e-e929-abea-3afc-fc5258c8ccd6", Name: "swapped", Online: true, E2E: identity.KeyChanged},
		{ID: "e8ae6e6e-e929-abea-3afc-fc5258c8ccd6", Name: "older-node"}, // a running node that predates v2 reports no state
	}
	var out bytes.Buffer
	e := &env{out: &out}
	printPeerTable(e, newStyle(e), peers, true)
	want := map[string]string{"ok": "✓ verified", "tofu": "unverified", "old": "not E2E", "swapped": "! key changed", "older-node": "not E2E"}
	for name, state := range want {
		var line string
		for _, l := range strings.Split(out.String(), "\n") {
			if strings.Contains(l, " "+name+" ") {
				line = l
			}
		}
		if line == "" || !strings.Contains(line, state) {
			t.Errorf("%s: want %q in line %q", name, state, line)
		}
	}
	// `grep -w verified` must only match the verified one
	n := 0
	for _, l := range strings.Split(out.String(), "\n") {
		for _, w := range strings.FieldsFunc(l, func(r rune) bool { return r == ' ' }) {
			if w == "verified" {
				n++
			}
		}
	}
	if n != 1 {
		t.Errorf("the word verified appears %d times, want 1:\n%s", n, out.String())
	}
}

func TestE2EErrorMessages(t *testing.T) {
	id := &identity.Identity{Server: "ws://x/ws"}
	for _, l := range []string{"en", "es"} {
		lang = l
		for code, wantSub := range map[string]string{node.CodeKeyMismatch: "laptop", node.CodeKeyChanged: "laptop", node.CodeE2EFailed: "fileswap verify"} {
			err := nodeErr(&node.Error{Code: code, Detail: "laptop"}, id)
			if strings.HasPrefix(err.Error(), code) || !strings.Contains(err.Error(), wantSub) {
				t.Errorf("%s %s: %q", l, code, err)
			}
		}
		if got := reasonMsg("PEER_ABORTED:E2E_FAILED"); strings.Contains(got, "E2E_FAILED") {
			t.Errorf("%s: untranslated abort reason: %q", l, got)
		}
	}
	lang = "en"
}

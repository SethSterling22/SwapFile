package e2e

import (
	"regexp"
	"strings"
	"testing"
)

// Vectors computed with Node's Web Crypto (the same primitives the browser
// client uses): key pairs generated there, offer signed with ECDSA P-256 /
// SHA-256 in IEEE P1363 form, HMAC and safety code with node:crypto.
const (
	keyA = "BGJVxSPjn80FOrpjESia7XqpAv1bQp9z5A1hE817PcIiv7xZycBAt9ZNbcLn2PmOeFHU4RSiGnX_SkaxsXNRqWc"
	keyB = "BIc_nGxKW9OHY1GN1_8iviTv3wPkLM9nxB2aw5b70qhymttvvZGQAeWlcWExyVz6AZmJxNGVGTiGaBs9E-2yNbU"
	fpA  = "22d909ddaa6b5a286d13649360e57f72"
	fpB  = "d33217d083aa6be8bd44c63d596ef2e1"
	idA  = "a8ae6e6e-e929-abea-3afc-fc5258c8ccd6"
	idB  = "cd84b9ef-1111-4222-8333-444455556666"
	tid  = "00112233445566778899aabbccddeeff"
	sdp  = "v=0\r\no=- 4611731400430051336 2 IN IP4 127.0.0.1\r\ns=-\r\na=fingerprint:sha-256 AA:BB:CC\r\n"
	// A's signature of that SDP as an offer to B
	sigOfferAB = "13cD_nmK8CeXdYKpT6b__Ngj30ZUFcSwgpbfk6SDLOhEz5MmmxZGSNroygOkM-Y3ZTTNKSG2AT09qinKEdCsHw"
	token      = "00112233445566778899aabbccddeeff"
	// B's proof for A's link: HMAC(token, "fileswap-pair-v1\n" + B + "\n" + A + "\n" + B.key)
	proofBA = "009bdaf47bcd2c08aa349687cf4fd005a13ced5b31f4a244edc63ba170bf26d9"
	safety  = "8523 7584 5942"
)

func TestFingerprintVectors(t *testing.T) {
	if got := Fingerprint(keyA); got != fpA {
		t.Errorf("Fingerprint(A) = %s, want %s", got, fpA)
	}
	if got := Fingerprint(keyB); got != fpB {
		t.Errorf("Fingerprint(B) = %s, want %s", got, fpB)
	}
	if !FingerprintMatches(keyA, strings.ToUpper(fpA)) || FingerprintMatches(keyA, fpB) || FingerprintMatches("", fpA) {
		t.Error("FingerprintMatches")
	}
	if Fingerprint("not a key") != "" {
		t.Error("fingerprint of garbage")
	}
}

func TestSignatureFromWebCrypto(t *testing.T) {
	if !VerifySDP(keyA, "offer", tid, idA, idB, sdp, sigOfferAB) {
		t.Fatal("the signature made by Web Crypto does not verify")
	}
	// Every field of the signed message is bound
	for name, ok := range map[string]bool{
		"type":  VerifySDP(keyA, "answer", tid, idA, idB, sdp, sigOfferAB),
		"tid":   VerifySDP(keyA, "offer", strings.Replace(tid, "0", "1", 1), idA, idB, sdp, sigOfferAB),
		"from":  VerifySDP(keyA, "offer", tid, idB, idB, sdp, sigOfferAB),
		"to":    VerifySDP(keyA, "offer", tid, idA, idA, sdp, sigOfferAB),
		"sdp":   VerifySDP(keyA, "offer", tid, idA, idB, sdp+"a=x\r\n", sigOfferAB),
		"key":   VerifySDP(keyB, "offer", tid, idA, idB, sdp, sigOfferAB),
		"empty": VerifySDP(keyA, "offer", tid, idA, idB, sdp, ""),
		"short": VerifySDP(keyA, "offer", tid, idA, idB, sdp, sigOfferAB[:80]),
		"junk":  VerifySDP(keyA, "offer", tid, idA, idB, sdp, strings.Repeat("A", 86)),
		"nokey": VerifySDP("", "offer", tid, idA, idB, sdp, sigOfferAB),
	} {
		if ok {
			t.Errorf("signature accepted with a changed %s", name)
		}
	}
}

func TestSignRoundTrip(t *testing.T) {
	k, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	pub := PublicString(&k.PublicKey)
	if len(pub) != 87 || !ValidKey(pub) {
		t.Fatalf("public key %q", pub)
	}
	if fp := Fingerprint(pub); len(fp) != 32 || !ValidFingerprint(fp) {
		t.Fatalf("fingerprint %q", fp)
	}
	for _, typ := range []string{"offer", "answer"} {
		sig, err := SignSDP(k, typ, tid, idA, idB, sdp)
		if err != nil {
			t.Fatal(err)
		}
		if len(sig) != 86 {
			t.Fatalf("signature is %d characters, want 86 (64 bytes, base64url without padding)", len(sig))
		}
		if !VerifySDP(pub, typ, tid, idA, idB, sdp, sig) {
			t.Fatalf("own %s signature does not verify", typ)
		}
		other := "answer"
		if typ == "answer" {
			other = "offer"
		}
		if VerifySDP(pub, other, tid, idA, idB, sdp, sig) {
			t.Fatalf("%s signature accepted as %s", typ, other)
		}
	}
	// The key survives identity.json
	enc, err := EncodePrivate(k)
	if err != nil {
		t.Fatal(err)
	}
	back, err := DecodePrivate(enc)
	if err != nil || PublicString(&back.PublicKey) != pub {
		t.Fatalf("private key round trip: %v", err)
	}
	if _, err := DecodePrivate("AAAA"); err == nil {
		t.Fatal("garbage accepted as a private key")
	}
}

func TestPairProofVector(t *testing.T) {
	got, err := PairProof(token, idB, idA, keyB)
	if err != nil || got != proofBA {
		t.Fatalf("PairProof = %s, %v; want %s", got, err, proofBA)
	}
	if !CheckProof(token, idB, idA, keyB, proofBA) {
		t.Fatal("valid proof rejected")
	}
	for name, ok := range map[string]bool{
		"token":    CheckProof(strings.Replace(token, "0", "1", 1), idB, idA, keyB, proofBA),
		"from":     CheckProof(token, idA, idA, keyB, proofBA),
		"to":       CheckProof(token, idB, idB, keyB, proofBA),
		"key":      CheckProof(token, idB, idA, keyA, proofBA),
		"empty":    CheckProof(token, idB, idA, keyB, ""),
		"upper":    CheckProof(token, idB, idA, keyB, strings.ToUpper(proofBA)),
		"badtoken": CheckProof("zz", idB, idA, keyB, proofBA),
	} {
		if ok {
			t.Errorf("proof accepted with a changed %s", name)
		}
	}
}

func TestSafetyCode(t *testing.T) {
	ab, err := SafetyCode(keyA, keyB)
	if err != nil || ab != safety {
		t.Fatalf("SafetyCode(A,B) = %q, %v; want %q", ab, err, safety)
	}
	ba, _ := SafetyCode(keyB, keyA)
	if ba != ab {
		t.Fatalf("not symmetric: %q vs %q", ab, ba)
	}
	if !regexp.MustCompile(`^\d{4} \d{4} \d{4}$`).MatchString(ab) {
		t.Fatalf("format %q", ab)
	}
	if aa, _ := SafetyCode(keyA, keyA); aa == ab {
		t.Fatal("same code for different key pairs")
	}
	if _, err := SafetyCode(keyA, "nope"); err == nil {
		t.Fatal("garbage key accepted")
	}
	// Fresh keys: symmetric as well
	k1, _ := GenerateKey()
	k2, _ := GenerateKey()
	p1, p2 := PublicString(&k1.PublicKey), PublicString(&k2.PublicKey)
	x, _ := SafetyCode(p1, p2)
	y, _ := SafetyCode(p2, p1)
	if x != y || x == "" {
		t.Fatalf("fresh keys: %q vs %q", x, y)
	}
}

func TestToken(t *testing.T) {
	tok, err := GenerateToken()
	if err != nil || !ValidToken(tok) {
		t.Fatalf("token %q, %v", tok, err)
	}
	if other, _ := GenerateToken(); other == tok {
		t.Fatal("two equal tokens")
	}
}

func TestParseLink(t *testing.T) {
	isCode := func(s string) bool { return s == idA || s == idB }
	cases := []struct {
		in   string
		want Link
		bad  bool
	}{
		{in: "http://h:7341/?pair=" + idA + "&pname=srv+01#k=" + fpA + "&t=" + token, want: Link{idA, "srv 01", fpA, token}},
		{in: " https://fs.example.com/?pair=" + strings.ToUpper(idA) + "&pname=x%20y#t=" + token + "&k=" + strings.ToUpper(fpA) + " ", want: Link{idA, "x y", fpA, token}},
		{in: "http://h/?pair=" + idA, want: Link{Code: idA}},       // link from before v2
		{in: "http://h/?pair=" + idA + "#", want: Link{Code: idA}}, // empty fragment
		{in: "http://h/?pair=" + idA + "#k=" + fpA, want: Link{Code: idA, Fingerprint: fpA}},
		{in: "http://h/?pair=" + idA + "#k=zz&t=" + token, bad: true},
		{in: "http://h/?pair=" + idA + "#k=" + fpA + "&t=12", bad: true},
		{in: "http://h/?pair=nope", bad: true},
		{in: "http://h/", bad: true},
		{in: idA, bad: true},
		{in: "ftp://h/?pair=" + idA, bad: true},
	}
	for _, c := range cases {
		got, err := ParseLink(c.in, isCode)
		if c.bad {
			if err == nil {
				t.Errorf("ParseLink(%q) accepted: %+v", c.in, got)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("ParseLink(%q) = %+v, %v; want %+v", c.in, got, err, c.want)
		}
	}
}

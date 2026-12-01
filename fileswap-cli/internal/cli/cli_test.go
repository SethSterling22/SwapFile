package cli

import (
	"bytes"
	"os"
	"regexp"
	"strings"
	"testing"
)

func run(t *testing.T, dir string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = Run(append([]string{"--config", dir}, args...), "test", &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestHelp(t *testing.T) {
	lang = "en"
	for _, args := range [][]string{{}, {"--help"}, {"-h"}, {"help"}} {
		code, out, _ := run(t, t.TempDir(), args...)
		if code != 0 || !strings.Contains(out, "Commands:") || !strings.Contains(out, "tfr") {
			t.Errorf("%v: code %d, out %q", args, code, out)
		}
	}
	code, out, _ := run(t, t.TempDir(), "help", "-tfr")
	if code != 0 || !strings.HasPrefix(out, "Usage: fileswap tfr") {
		t.Errorf("help -tfr: code %d, out %q", code, out)
	}
	code, out, _ = run(t, t.TempDir(), "init", "--help")
	if code != 0 || !strings.HasPrefix(out, "Usage: fileswap init") {
		t.Errorf("init --help: code %d, out %q", code, out)
	}
}

func TestSpanishHelp(t *testing.T) {
	lang = "es"
	defer func() { lang = "en" }()
	_, out, _ := run(t, t.TempDir(), "--help")
	if !strings.Contains(out, "Comandos:") {
		t.Errorf("spanish help missing: %q", out)
	}
}

func TestUnknownCommand(t *testing.T) {
	lang = "en"
	code, _, errOut := run(t, t.TempDir(), "frobnicate")
	if code != exitUsage || !strings.Contains(errOut, "unknown command") {
		t.Errorf("code %d, stderr %q", code, errOut)
	}
}

func TestInitIDAllow(t *testing.T) {
	lang = "en"
	dir := t.TempDir()

	if code, _, errOut := run(t, dir, "id"); code != exitError || !strings.Contains(errOut, "fileswap init") {
		t.Fatalf("id before init: code %d, stderr %q", code, errOut)
	}
	// With no flags: the host name and the public server
	code, out, errOut := run(t, dir, "init")
	if code != 0 {
		t.Fatalf("init without flags: code %d, stderr %q", code, errOut)
	}
	host := hostName()
	if host == "" || !strings.Contains(out, host) || !strings.Contains(out, "wss://www.fileswap.zip/ws") ||
		!strings.Contains(out, "https://www.fileswap.zip/?pair=") || !strings.Contains(out, "public server") {
		t.Fatalf("init without flags (host %q): %q", host, out)
	}
	code1 := codeLine(t, out)

	// Changing the server keeps the code
	code, out, errOut = run(t, dir, "init", "--name", "srv-01", "--server", "192.168.1.10:7341")
	if code != 0 {
		t.Fatalf("init: code %d, stderr %q", code, errOut)
	}
	if !strings.Contains(out, "ws://192.168.1.10:7341/ws") || !strings.Contains(out, "http://192.168.1.10:7341/?pair=") ||
		strings.Contains(out, "public server") || codeLine(t, out) != code1 {
		t.Fatalf("init output: %q", out)
	}

	// Re-running init keeps the code and the server, and updates the name.
	_, out, _ = run(t, dir, "init", "--name", "srv-02")
	if codeLine(t, out) != code1 || !strings.Contains(out, "srv-02") || !strings.Contains(out, "ws://192.168.1.10:7341/ws") {
		t.Fatalf("re-init changed the code or the server, or kept the name: %q", out)
	}
	// --force makes a new code, on the same server.
	_, out, _ = run(t, dir, "init", "--force")
	if codeLine(t, out) == code1 || !strings.Contains(out, "ws://192.168.1.10:7341/ws") {
		t.Fatalf("init --force kept the same code or lost the server: %q", out)
	}

	if code, _, _ := run(t, dir, "allow", "nope"); code != exitError {
		t.Fatalf("allow bad code: %d", code)
	}
	if code, out, _ := run(t, dir, "allow", "A8AE6E6E-E929-ABEA-3AFC-FC5258C8CCD6"); code != 0 || !strings.Contains(out, "accepted automatically") {
		t.Fatalf("allow: %d %q", code, out)
	}
	if _, out, _ := run(t, dir, "allow", "a8ae6e6e-e929-abea-3afc-fc5258c8ccd6"); !strings.Contains(out, "already allowed") {
		t.Fatalf("allow twice: %q", out)
	}
	if _, out, _ := run(t, dir, "peers"); !strings.Contains(out, "None yet") {
		t.Fatalf("peers: %q", out)
	}
	if code, out, _ := run(t, dir, "status"); code != exitNotRunning || !strings.Contains(out, "Not running") || !strings.Contains(out, "○ offline") {
		t.Fatalf("status: %d %q", code, out)
	}
	if code, out, _ := run(t, dir, "stop"); code != 0 || !strings.Contains(out, "not running") {
		t.Fatalf("stop: %d %q", code, out)
	}
}

func TestSwapFolderAndTfrArgs(t *testing.T) {
	lang = "en"
	dir := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	if code, out, errOut := run(t, dir, "init", "--name", "srv"); code != 0 || !strings.Contains(out, "Folder  ") || !strings.Contains(out, "/FileSwap") {
		t.Fatalf("init default folder: %d %q %q", code, out, errOut)
	}
	inbox := t.TempDir() + "/inbox"
	if code, out, _ := run(t, dir, "init", "--dir", inbox); code != 0 || !strings.Contains(out, "Folder  "+inbox) {
		t.Fatalf("init --dir: %d %q", code, out)
	}
	if code, _, _ := run(t, dir, "tfr", "only-one-arg"); code != exitUsage {
		t.Fatalf("tfr with one arg: %d", code)
	}
	if code, _, errOut := run(t, dir, "tfr", "laptop", "/dev/null"); code != exitError || !strings.Contains(errOut, "not a file or a folder") {
		t.Fatalf("tfr special file: %d %q", code, errOut)
	}
	if code, _, errOut := run(t, dir, "tfr", "laptop", t.TempDir(), t.TempDir()); code != exitError || !strings.Contains(errOut, "no paired device matches") {
		t.Fatalf("tfr folders to unknown node: %d %q", code, errOut)
	}
	f := t.TempDir() + "/a.txt"
	os.WriteFile(f, []byte("x"), 0o600)
	if code, _, errOut := run(t, dir, "-tfr", "laptop", f); code != exitError || !strings.Contains(errOut, "no paired device matches") {
		t.Fatalf("tfr unknown node: %d %q", code, errOut)
	}
}

func TestServiceUnit(t *testing.T) {
	unit := serviceUnit("/opt/my apps/fileswap", "/home/seth/.config/fileswap")
	for _, want := range []string{
		`ExecStart="/opt/my apps/fileswap" --config /home/seth/.config/fileswap start --foreground`,
		"Environment=FILESWAP_DAEMON=1",
		"Restart=on-failure",
		"RestartPreventExitStatus=4",
		"WantedBy=default.target",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("unit missing %q:\n%s", want, unit)
		}
	}
	if !strings.HasPrefix(unit, serviceMarker) {
		t.Error("unit does not start with the marker")
	}
}

func TestIDQR(t *testing.T) {
	lang = "en"
	dir := t.TempDir()
	run(t, dir, "init", "--name", "srv", "--server", "192.168.1.10:7341")
	code, out, _ := run(t, dir, "id", "--qr")
	if code != 0 || !strings.Contains(out, "Scan to pair") {
		t.Fatalf("id --qr: %d %q", code, out)
	}
	lines, err := qrLines("http://192.168.1.10:7341/?pair=x")
	if err != nil || len(lines) < 10 {
		t.Fatalf("qrLines: %d lines, %v", len(lines), err)
	}
	for _, l := range lines {
		if len([]rune(l)) != len([]rune(lines[0])) {
			t.Fatal("QR lines have different widths")
		}
	}
}

var uuidRE = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// codeLine returns the device code shown in the boxed "Device code" block.
func codeLine(t *testing.T, out string) string {
	t.Helper()
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "│") {
			if code := uuidRE.FindString(l); code != "" {
				return code
			}
		}
	}
	t.Fatalf("no boxed device code in %q", out)
	return ""
}

func TestNormalizeServer(t *testing.T) {
	cases := map[string]string{
		"localhost:7341":               "ws://localhost:7341/ws",
		"http://192.168.68.101:7341":   "ws://192.168.68.101:7341/ws",
		"https://fileswap.example.com": "wss://fileswap.example.com/ws",
		"ws://host:7341/ws":            "ws://host:7341/ws",
		"wss://host/other?x=1":         "wss://host/ws",
	}
	for in, want := range cases {
		got, err := NormalizeServer(in)
		if err != nil || got != want {
			t.Errorf("NormalizeServer(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "ftp://host", "http://"} {
		if _, err := NormalizeServer(bad); err == nil {
			t.Errorf("NormalizeServer(%q) accepted", bad)
		}
	}
}

func TestPairLink(t *testing.T) {
	got := PairLink("wss://fs.example.com/ws", "a8ae6e6e-e929-abea-3afc-fc5258c8ccd6", "srv 01", "", "")
	want := "https://fs.example.com/?pair=a8ae6e6e-e929-abea-3afc-fc5258c8ccd6&pname=srv+01"
	if got != want {
		t.Fatalf("PairLink = %q, want %q", got, want)
	}
	// v2: the fingerprint and the pairing token go after the #
	fp, tok := "00112233445566778899aabbccddeeff", "ffeeddccbbaa99887766554433221100"
	got = PairLink("ws://192.168.1.10:7341/ws", "a8ae6e6e-e929-abea-3afc-fc5258c8ccd6", "srv 01", fp, tok)
	want = "http://192.168.1.10:7341/?pair=a8ae6e6e-e929-abea-3afc-fc5258c8ccd6&pname=srv+01#k=" + fp + "&t=" + tok
	if got != want {
		t.Fatalf("PairLink with key = %q, want %q", got, want)
	}
}

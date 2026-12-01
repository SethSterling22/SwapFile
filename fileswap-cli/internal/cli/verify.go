package cli

import (
	"bufio"
	"errors"
	"fmt"
	"strings"

	"github.com/SethSterling22/SwapFile/fileswap-cli/internal/e2e"
	"github.com/SethSterling22/SwapFile/fileswap-cli/internal/identity"
	"github.com/SethSterling22/SwapFile/fileswap-cli/internal/node"
)

// `fileswap verify <peer>`: shows the safety code of this node's key and the
// peer's pinned one (docs/protocol.md §6) and, if the user confirms it matches
// what the other screen shows, marks the pairing verified. For a pair whose key
// changed it shows the code of the new key; confirming re-pins it. This only
// reads and writes identity.json, so it works with or without a running node.

func runVerify(e *env, args []string) error {
	fs := newFlags("verify")
	if err := parse(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return &errUsage{cmd: "verify", msg: t("err.args")}
	}
	ref := fs.Arg(0)
	id, err := loadIdentity(e)
	if err != nil {
		return err
	}
	p, err := id.Find(ref)
	if err != nil {
		return nodeErr(&node.Error{Code: node.CodeAmbiguous, Detail: ref}, id)
	}
	if p == nil {
		return nodeErr(&node.Error{Code: node.CodeNotFound, Detail: ref}, id)
	}

	s := newStyle(e)
	state := p.KeyState()
	key := p.Key // the key whose code is shown
	switch state {
	case identity.KeyNone:
		return errors.New(tf("verify.noKey", p.Name))
	case identity.KeyChanged:
		if p.NewKey == "" {
			return errors.New(tf("verify.keyGone", p.Name))
		}
		key = p.NewKey
	}
	code, err := e2e.SafetyCode(id.PublicKey(), key)
	if err != nil {
		return err
	}

	title := tf("verify.title", p.Name)
	if state == identity.KeyChanged {
		title = tf("verify.titleNew", p.Name)
	}
	fmt.Fprintln(e.out, kindEmoji(p.Kind, p.Name)+" "+s.bold(title))
	fmt.Fprintln(e.out)
	printBox(e, s, code)
	fmt.Fprintln(e.out)
	if state == identity.KeyVerified {
		fmt.Fprintln(e.out, "  "+t("verify.already"))
		return nil
	}
	fmt.Fprintln(e.out, "  "+tf("verify.compare", p.Name))
	if !e.tty {
		return &errExit{code: exitError, msg: "  " + tf("verify.notTerminal", p.Name)}
	}
	ask := "verify.ask"
	if state == identity.KeyChanged {
		ask = "verify.askNew"
	}
	fmt.Fprint(e.out, "\n  "+t(ask)+" ")
	line, _ := bufio.NewReader(e.in).ReadString('\n')
	if !isYes(line) {
		fmt.Fprintln(e.out)
		return &errExit{code: exitError, msg: "  " + t("verify.no")}
	}

	// Mark it only if the key is still the one the user just compared
	if _, err := identity.Update(e.dir, func(id *identity.Identity) error {
		cur := id.GetPair(p.ID)
		switch {
		case cur == nil:
			return errors.New(tf("nerr.NOT_FOUND", ref))
		case state == identity.KeyChanged && cur.Changed && cur.NewKey == key:
			id.AcceptNewKey(p.ID, true)
		case state == identity.KeyUnverified && !cur.Changed && cur.Key == key:
			id.SetVerified(p.ID)
		default:
			return errors.New(t("verify.stale"))
		}
		return nil
	}); err != nil {
		return err
	}
	fmt.Fprintln(e.out)
	if state == identity.KeyChanged {
		fmt.Fprintln(e.out, "  "+tf("verify.accepted", p.Name))
	} else {
		fmt.Fprintln(e.out, "  "+tf("verify.done", p.Name))
	}
	return nil
}

// printBox draws text in a box, bold, like the device code.
func printBox(e *env, s style, text string) {
	bar := strings.Repeat("─", len([]rune(text))+2)
	fmt.Fprintln(e.out, "  ╭"+bar+"╮")
	fmt.Fprintln(e.out, "  │ "+s.bold(text)+" │")
	fmt.Fprintln(e.out, "  ╰"+bar+"╯")
}

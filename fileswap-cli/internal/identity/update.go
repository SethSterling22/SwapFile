package identity

import (
	"os"
	"path/filepath"
	"syscall"
)

// Update loads the identity, applies fn and saves it, holding an exclusive
// lock on identity.lock so a running `listen` and a command like `allow`
// never overwrite each other's changes. fn must not call Update.
func Update(dir string, fn func(*Identity) error) (*Identity, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "identity.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return nil, err
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)

	id, _, err := read(dir) // keys generated for an old identity are saved below
	if err != nil {
		return nil, err
	}
	if err := fn(id); err != nil {
		return nil, err
	}
	if err := id.Save(dir); err != nil {
		return nil, err
	}
	return id, nil
}

// PairIDs returns the codes of the paired devices.
func (id *Identity) PairIDs() []string {
	ids := make([]string, 0, len(id.Pairs))
	for _, p := range id.Pairs {
		ids = append(ids, p.ID)
	}
	return ids
}

// SetPair adds a pair or updates its name. It reports whether anything changed.
func (id *Identity) SetPair(code, name string) bool {
	for i, p := range id.Pairs {
		if p.ID == code {
			if name == "" || p.Name == name {
				return false
			}
			id.Pairs[i].Name = name
			return true
		}
	}
	id.Pairs = append(id.Pairs, Pair{ID: code, Name: name})
	return true
}

// SetPairKind records the kind a paired device announced. It reports whether anything changed.
func (id *Identity) SetPairKind(code, kind string) bool {
	if !ValidKind(kind) {
		return false
	}
	for i, p := range id.Pairs {
		if p.ID == code && p.Kind != kind {
			id.Pairs[i].Kind = kind
			return true
		}
	}
	return false
}

// RemovePair removes a pair. It reports whether it was there.
func (id *Identity) RemovePair(code string) bool {
	for i, p := range id.Pairs {
		if p.ID == code {
			id.Pairs = append(id.Pairs[:i], id.Pairs[i+1:]...)
			return true
		}
	}
	return false
}

// HasPair reports whether code is a paired device.
func (id *Identity) HasPair(code string) bool {
	for _, p := range id.Pairs {
		if p.ID == code {
			return true
		}
	}
	return false
}

// Allowed reports whether code is in the allow list.
func (id *Identity) Allowed(code string) bool {
	for _, a := range id.Allow {
		if a == code {
			return true
		}
	}
	return false
}

// GetPair returns a copy of the pair with that code, or nil.
func (id *Identity) GetPair(code string) *Pair {
	for _, p := range id.Pairs {
		if p.ID == code {
			p := p
			return &p
		}
	}
	return nil
}

// PinKey pins the key a device presented when pairing, replacing whatever the
// pair had: verified when it was checked against the pairing link or proved
// with the pairing token, unverified (trust on first use) otherwise. Use it
// for a pair that was just added; ObserveKey handles known pairs.
func (id *Identity) PinKey(code, key string, verified bool) {
	for i, p := range id.Pairs {
		if p.ID == code {
			id.Pairs[i].Key, id.Pairs[i].Verified = key, verified && key != ""
			id.Pairs[i].Changed, id.Pairs[i].NewKey = false, ""
		}
	}
}

// Pin is what ObserveKey did.
type Pin int

const (
	PinUnchanged Pin = iota // nothing to do
	PinPinned               // first key seen: pinned, unverified
	PinChanged              // another key (or none) than the pinned one: now blocked
	PinNewKey               // already blocked; the key it presents now was remembered
	PinRestored             // was blocked, and the pinned key came back: unblocked
)

// ObserveKey applies the pinned-keys table of docs/protocol.md §6 to the key a
// paired device presented in a presence message (key "" when it had none):
//
//	pinned none, received none → nothing (not end-to-end)
//	pinned none, received key  → pin it, unverified
//	pinned key,  received same → nothing
//	pinned key,  received other or none → key changed
//
// A key is never silently replaced or dropped. Once a pair is in the changed
// state it stays there until AcceptNewKey, an unpair, or the pinned key itself
// comes back (so one forged presence cannot block a pair for good); only the
// key it last presented is kept up to date.
func (id *Identity) ObserveKey(code, key string) Pin {
	for i := range id.Pairs {
		p := &id.Pairs[i]
		if p.ID != code {
			continue
		}
		switch {
		case p.Changed && key != "" && key == p.Key:
			p.Changed, p.NewKey = false, ""
			return PinRestored
		case p.Changed:
			if key != "" && key != p.NewKey {
				p.NewKey = key
				return PinNewKey
			}
			return PinUnchanged
		case p.Key == "" && key == "":
			return PinUnchanged
		case p.Key == "":
			p.Key, p.Verified = key, false
			return PinPinned
		case p.Key == key:
			return PinUnchanged
		}
		p.Changed, p.NewKey = true, key
		return PinChanged
	}
	return PinUnchanged
}

// SetVerified marks a pair's pinned key as verified. It reports whether the
// pair has a key that is not in the changed state.
func (id *Identity) SetVerified(code string) bool {
	for i, p := range id.Pairs {
		if p.ID == code && p.Key != "" && !p.Changed {
			id.Pairs[i].Verified = true
			return true
		}
	}
	return false
}

// AcceptNewKey re-pins the key a changed pair last presented (unverified, or
// verified when the user compared the safety codes). It reports whether there
// was a new key to accept: a device that presents no key at all cannot be accepted.
func (id *Identity) AcceptNewKey(code string, verified bool) bool {
	for i, p := range id.Pairs {
		if p.ID == code && p.Changed && p.NewKey != "" {
			id.Pairs[i].Key, id.Pairs[i].Verified = p.NewKey, verified
			id.Pairs[i].Changed, id.Pairs[i].NewKey = false, ""
			return true
		}
	}
	return false
}

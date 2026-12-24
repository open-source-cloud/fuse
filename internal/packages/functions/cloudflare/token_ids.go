package cloudflare

import (
	"crypto/sha256"
	"sync"
)

// tokenIDs remembers the id of each API token, by a hash of the token.
type tokenIDs struct {
	mu  sync.Mutex
	ids map[[sha256.Size]byte]string
}

func (t *tokenIDs) get(key [sha256.Size]byte) (string, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	id, ok := t.ids[key]
	return id, ok
}

func (t *tokenIDs) put(key [sha256.Size]byte, id string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ids == nil || len(t.ids) >= tokenIDCacheSize {
		t.ids = make(map[[sha256.Size]byte]string)
	}
	t.ids[key] = id
}

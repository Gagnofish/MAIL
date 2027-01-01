package main

import (
	"crypto/rand"
	"encoding/hex"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

// A prepared body contains only sanitized markup and embedded parts. It
// cannot initiate network requests, change flags, or issue picture tickets.
type preparedLetter struct {
	once sync.Once
	data atomic.Pointer[response]
}

const maxPrepared = 512 << 10

// Preloading only needs the immutable parse. Copying the HTML to issue
// a throwaway image ticket would also delay the next body in the batch.
func (b *cachedLetter) prime() *response {
	if b.ready == nil {
		return nil
	}
	var freshlyParsed *response
	b.ready.once.Do(func() {
		r := parseMail(b.raw, false, request{Op: "read"})
		freshlyParsed = &r
		n := len(r.Body)
		if r.View != nil {
			n += len(r.View.HTML)
			for _, pic := range r.View.Images {
				n += len(pic.Data)
			}
			for _, src := range r.View.remote {
				n += len(src.address)
			}
		}
		if n <= maxPrepared && r.Error == "" {
			b.ready.data.Store(&r)
		}
	})
	return freshlyParsed
}

func (b *cachedLetter) prepare() response {
	if b.ready != nil {
		fresh := b.prime()
		if r := b.ready.data.Load(); r != nil {
			return r.freshView()
		}
		if fresh != nil {
			return *fresh
		}
	}
	return parseMail(b.raw, false, request{Op: "read"})
}

// Re-key the view for each open. A later request cannot reuse a ticket
// from a previous selection. The byte slices themselves are immutable.
func (r response) freshView() response {
	if r.View == nil {
		return r
	}
	v := *r.View
	var nonce [16]byte
	rand.Read(nonce[:])
	previous := v.Ticket
	v.Ticket = hex.EncodeToString(nonce[:])
	renew := func(s string) string { return strings.ReplaceAll(s, previous, v.Ticket) }
	v.HTML = renew(v.HTML)
	v.Images = slices.Clone(v.Images)
	for i := range v.Images {
		v.Images[i].Key = renew(v.Images[i].Key)
	}
	v.Remote = slices.Clone(v.Remote)
	v.remote = slices.Clone(v.remote)
	for i := range v.Remote {
		v.Remote[i] = renew(v.Remote[i])
	}
	for i := range v.remote {
		v.remote[i].key = renew(v.remote[i].key)
	}
	r.View = &v
	return r
}

// Prepare immutable snapshots off the click path. A click can run its
// own decoding first. The shared sync.Once prevents duplicate work.
func prepareRecent(recent []cachedLetter) {
	if len(recent) == 0 {
		return
	}
	go func() {
		for _, b := range recent {
			b.prime()
		}
	}()
}

package main

import (
	"crypto/rand"
	"encoding/hex"
	"slices"
	"strings"
	"sync"
)

// A prepared body contains only sanitized markup and embedded parts. It
// cannot initiate network requests, change flags, or issue picture tickets.
type preparedLetter struct {
	once sync.Once
	data *response
}

const maxPrepared = 512 << 10

func (b *cachedLetter) prepare() response {
	decode := func() response {
		return parseMail(b.raw, false, request{Op: "read"})
	}
	if b.ready == nil {
		return decode()
	}
	var freshlyParsed *response
	b.ready.once.Do(func() {
		r := decode()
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
			b.ready.data = &r
		}
	})
	if b.ready.data != nil {
		return b.ready.data.freshView()
	}
	if freshlyParsed != nil {
		return *freshlyParsed
	}
	return decode()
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

// Prepare in list order after the IMAP batch arrives, off the UI path.
// Snapshot the entries, never the live mailbox or credentials. A click on
// any other entry can prepare it immediately without waiting for the batch.
func (m *mailbox) prepareRecent(ids []uint32) {
	var recent []cachedLetter
	for _, id := range ids {
		if b := m.cache.find(id); b != nil && b.ready != nil {
			recent = append(recent, *b)
		}
	}
	if len(recent) == 0 {
		return
	}
	go func() {
		for _, b := range recent {
			b.prepare()
		}
	}()
}

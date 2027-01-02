package main

import (
	"context"
	"time"

	"github.com/emersion/go-imap/v2"
)

// One optional, read-only IMAP connection per active window. It never
// changes flags or opens external images. Jobs are bound to the primary
// session and UIDVALIDITY and share the primary's bounded memory cache.
type readSpare struct {
	primary   *mailbox
	folder    string
	validity  uint32
	ready     chan struct{}
	cancel    context.CancelFunc
	idle      *time.Timer
	used      time.Time
	fastUntil time.Time // only touched while exclusively borrowed by a download
	box       *mailbox  // immutable after ready closes
}

const spareIdle = 45 * time.Second

func (r *readerState) release() {
	if s := r.other; s != nil {
		s.idle.Stop()
		s.cancel()
		r.other = nil
	}
}
func (r *readerState) backOff() {
	r.release()
	r.retry = time.Now().Add(5 * time.Minute)
}
func (r *readerState) ready(m *mailbox) *mailbox {
	s := r.other
	if s == nil {
		return nil
	}
	if s.primary != m || m.cache.folder != s.folder || m.cache.validity != s.validity {
		r.release()
		return nil
	}
	if !completed(s.ready) {
		return nil
	}
	if s.box == nil || completed(s.box.c.Closed()) || s.box.c.Mailbox() == nil {
		r.backOff()
		return nil
	}
	s.used = time.Now()
	s.idle.Reset(spareIdle)
	return s.box
}

// Start after the list is usable, never add a login round trip to opening
// MAIL. A slow, refused or disconnected helper cannot stall the main inbox.
func (a *app) startSpare(m *mailbox, c credential) <-chan struct{} {
	if !m.cacheableFolder(m.cache.folder) {
		return nil
	}
	return a.startReader(m, c)
}

// An explicit attachment click may also need a reader in a custom
// folder. Background previews remain limited to cacheable mailboxes.
func (a *app) startReader(m *mailbox, c credential) <-chan struct{} {
	r := &a.reads
	if r.file != nil && r.file.spare != nil {
		if completed(r.file.done) {
			return nil
		}
		return r.file.done
	}
	if a.connect == nil || time.Now().Before(r.retry) || m.cache.folder == "" || m.cache.validity == 0 {
		return nil
	}
	if s := r.other; s != nil {
		return s.ready
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &readSpare{primary: m, folder: m.cache.folder, validity: m.cache.validity, ready: make(chan struct{}), cancel: cancel}
	r.other = s
	s.used = time.Now()
	s.idle = time.AfterFunc(spareIdle, func() {
		a.Lock()
		defer a.Unlock()
		if r.other == s {
			if left := spareIdle - time.Since(s.used); left > 0 {
				s.idle.Reset(left)
				return
			}
			r.release()
		}
	})
	dial := a.connect
	go func() {
		defer close(s.ready)
		limit, stop := context.WithTimeout(ctx, timeout)
		defer stop()
		box, err := dial(limit, c)
		if err != nil {
			return
		}
		other, ok := box.(*mailbox)
		if !ok || other == m {
			if box != nil && box != m {
				box.close()
			}
			return
		}
		closeConn := func() { other.conn.Close() }
		context.AfterFunc(ctx, closeConn)
		cancelSelect := context.AfterFunc(limit, closeConn)
		selected, err := other.c.Select(s.folder, &imap.SelectOptions{ReadOnly: true}).Wait()
		if !cancelSelect() || err != nil || selected.UIDValidity != s.validity || !other.selectedName(s.folder) || ctx.Err() != nil {
			other.close()
			return
		}
		s.box = other
	}()
	return s.ready
}

// Called under the owner lock. Never start a connection for a stale hint,
// an empty page or a request from an older client.
func (s *readSpare) busy() bool {
	return completed(s.ready) && s.box != nil && s.box.direct != nil && !completed(s.box.direct.task.done)
}

func (a *app) prefetchSource(m *mailbox, c credential, q request) *mailbox {
	if !m.selected(q) || !m.cacheableFolder(q.Folder) ||
		q.filtered() || q.Op == "hint" && (m.cache.sizes[q.UID] == 0 || len(q.UIDs) > 5) ||
		q.Op == "ahead" && m.cache.page.offset != q.Offset {
		return m
	}
	useHelper := q.Background && len(m.cache.sizes) >= 4
	if spare := a.reads.ready(m); spare != nil {
		if spare.direct != nil {
			if !completed(spare.direct.task.done) {
				// A previous hint can arrive after its click. Do not
				// duplicate a foreground download on the primary.
				return nil
			}
			if m.cache.page.helperPeek == spare.direct.task.done {
				m.keepPrevious(spare.direct)
			}
			spare.finishClick()
		}
		if useHelper {
			return spare
		}
		return m
	}
	if !useHelper {
		return m
	}
	for uid, size := range m.cache.sizes {
		if size > 0 && (size <= hintLimit || sectionCost(m.cache.plans[uid]) > 0) && m.cache.find(uid) == nil {
			a.startSpare(m, c)
			break
		}
	}
	return m
}

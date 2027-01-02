package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-message"
	"github.com/emersion/go-message/mail"
)

// One authenticated POST can carry a whole requested file. These fields are
// set only by the HTTP handler. The filename never goes in a URL.
type fileTarget struct {
	w       http.ResponseWriter
	started bool
}

type attachmentJob struct {
	spare         *readSpare
	done          chan struct{}
	cancel        context.CancelFunc
	vault         vault
	connect       func(context.Context, credential) (inbox, error)
	email, folder string
	generation    int64
	uid, validity uint32
	part          sectionPart
}

// Use the MIME header for the exact leaf in the displayed message. A
// cached display has empty placeholders for the deferred files. If that
// display has expired, retrieve just the matching header from iCloud.
func attachmentHeader(raw []byte, index int) (message.Header, string, error) {
	r, err := mail.CreateReader(bytes.NewReader(raw))
	if r == nil || err != nil {
		return message.Header{}, "", errMissing
	}
	defer r.Close()
	for j := 0; j <= index; j++ {
		leaf, err := r.NextPart()
		if err != nil || leaf == nil {
			break
		}
		if j != index {
			continue
		}
		name, ok := filePart(leaf.Header)
		if !ok {
			break
		}
		switch h := leaf.Header.(type) {
		case *mail.AttachmentHeader:
			return h.Header, name, nil
		case *mail.InlineHeader:
			return h.Header, name, nil
		}
	}
	return message.Header{}, "", errMissing
}

func (j *attachmentJob) header(ctx context.Context, src *mailbox, raw []byte, index int) (message.Header, string, error) {
	if len(raw) != 0 {
		return attachmentHeader(raw, index)
	}
	abort := func() { src.conn.Close() }
	stop := context.AfterFunc(ctx, abort)
	defer stop()
	stall := time.AfterFunc(timeout, abort)
	defer stall.Stop()
	part := section(j.part.path, imap.PartSpecifierMIME, mimeLimit)
	item, err := src.getSections(imap.UID(j.uid), []*imap.FetchItemBodySection{part})
	if err != nil {
		return message.Header{}, "", err
	}
	header := item.FindBodySection(part)
	if parseSectionHeader(header, mimeLimit) == nil {
		return message.Header{}, "", errMissing
	}
	return attachmentHeader(header, 0)
}

// Overlap the optional read-only login with time spent viewing a
// message. Never fetch a deferred file before an explicit click.
func (a *app) prepareFileReader(c credential, files []file) {
	for _, f := range files {
		if f.Part > sectionOffset && max(f.Approx, f.Size) >= splitThreshold {
			if m, ok := a.box.(*mailbox); ok && a.reads.ready(m) == nil {
				a.startSpare(m, c)
			}
			return
		}
	}
}

// Claim an idle read-only connection for the entire download. It may
// still be logging in, or finishing a preview requested by the inbox.
// Holding the slot keeps navigation from canceling a file in progress.
func (a *app) fileConnection(ctx context.Context, m *mailbox, job *attachmentJob, q request) *mailbox {
	s := a.reads.ready(m)
	if s != nil && m.warmSource == s {
		m.finishTransfers()
		s = a.reads.ready(m)
	}
	if s != nil && s.direct != nil && completed(s.direct.task.done) {
		if m.cache.page.helperPeek == s.direct.task.done {
			m.keepPrevious(s.direct)
		}
		s.finishClick()
	}
	if spare := a.reads.other; spare != nil && (s == nil || s.direct == nil) {
		job.spare, a.reads.other = spare, nil
		spare.idle.Stop()
		if !completed(spare.ready) {
			wait := time.Second
			if job.part.size >= adaptiveFile {
				wait = 3 * time.Second
			}
			a.Unlock()
			select {
			case <-spare.ready:
			case <-time.After(wait):
			case <-ctx.Done():
			}
			a.Lock()
		}
		if ctx.Err() != nil || a.reads.file != job {
			return nil
		}
		if completed(spare.ready) && spare.box != nil && !completed(spare.box.c.Closed()) {
			return spare.box
		}
		// A provider may refuse or throttle extra connections. Use the
		// same streaming protocol on the original session in that case.
		spare.cancel()
		job.spare = nil
		a.reads.backOff()
	}
	if a.box != m || !m.selected(q) || ctx.Err() != nil {
		return nil
	}
	m.finish()
	if ctx.Err() != nil || !m.selected(q) {
		return nil
	}
	m.pending = &imapTask{done: job.done}
	return m
}

func (a *app) streamAttachment(ctx context.Context, m *mailbox, c credential, q request) (response, bool) {
	if q.Part <= sectionOffset {
		return response{}, false
	}
	// Never accept a section path, transfer encoding or file length
	// supplied by the page. All three come from this UID's IMAP snapshot.
	index := q.Part - sectionOffset - 1
	parts := m.cache.plans[q.UID]
	var raw []byte
	if b := m.cache.find(q.UID); b != nil && len(b.parts) != 0 {
		parts, raw = b.parts, b.raw
	}
	if index >= len(parts) {
		return response{}, false
	}
	p := parts[index]
	if !p.deferFile || p.size <= 0 || p.size > rawLimit || len(p.path) == 0 {
		return response{}, false
	}
	if a.reads.file != nil {
		return fail("attachment"), true
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	job := &attachmentJob{
		done: make(chan struct{}), cancel: cancel, vault: a.vault, connect: a.connect,
		email: c.email, generation: c.version, folder: q.Folder, uid: q.UID, validity: q.Validity, part: p,
	}
	// Reading a message for more than spareIdle can retire its reader.
	// Recreate it on demand, still respecting a previous refusal.
	if p.size >= adaptiveFile && a.reads.ready(m) == nil {
		a.startReader(m, c)
	}
	a.reads.file = job
	src := a.fileConnection(ctx, m, job, q)
	a.Unlock()
	// The IO loop must not acquire the app lock. Navigation can wait for
	// this command while holding it. Signal completion before reacquiring.
	err := errMissing
	if src != nil && ctx.Err() == nil {
		var header message.Header
		var name string
		header, name, err = job.header(ctx, src, raw, index)
		if err == nil {
			err = job.transfer(ctx, src, header, name, q.target)
		}
	}
	close(job.done)
	a.Lock()
	if a.reads.file != job {
		if job.spare != nil {
			job.spare.cancel()
		}
		return fail("changed"), true
	}
	a.reads.file = nil
	if s := job.spare; s != nil {
		if err == nil && a.box == m && m.selected(q) && !completed(src.c.Closed()) && ctx.Err() == nil {
			a.reads.other = s
			s.used = time.Now()
			s.idle.Reset(spareIdle)
		} else {
			s.cancel()
		}
	}
	if ctx.Err() != nil {
		return fail("cancel"), true
	}
	if code := a.recheckBox(m, c); code != "" {
		return fail(code), true
	}
	if err == nil {
		return response{}, true
	}
	if q.target.started || a.box != m || src == nil || (job.spare != nil && !m.selected(q)) {
		return fail("attachment"), true
	}
	// A server can refuse a large range. No bytes escaped, so let the
	// normal ticketed path retry with small ranges, including reconnect.
	return response{}, false
}

func (j *attachmentJob) current() (credential, bool) {
	c, err := j.vault.load()
	return c, err == nil && c.email == j.email && c.version == j.generation
}

// Both sides of the pipe are bounded. A single MIME decoder spans a broken
// IMAP connection, even in the middle of a Base64 quartet or a folded line.
// The browser only gets a successful EOF after the final tagged response.
func (j *attachmentJob) transfer(ctx context.Context, src *mailbox, header message.Header, name string, target *fileTarget) error {
	reader, writer := io.Pipe()
	entity, err := message.New(header, bufio.NewReaderSize(reader, 32<<10))
	if err != nil {
		reader.Close()
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	finished := make(chan error, 1)
	go func() {
		err := j.receive(ctx, src, writer)
		if err != nil {
			writer.CloseWithError(io.ErrUnexpectedEOF)
		} else {
			writer.Close()
		}
		finished <- err
	}()
	err = j.write(ctx, target, name, entity.Body)
	reader.Close()
	cancel()
	if upstream := <-finished; upstream != nil {
		return upstream
	}
	return err
}

// Additional readers and reconnects both require the original account
// and mailbox generation. A second login must never change message flags.
func (j *attachmentJob) openReader(ctx context.Context, original *mailbox) (*mailbox, error) {
	c, ok := j.current()
	if !ok {
		return nil, errAuth
	}
	dial, stop := context.WithTimeout(ctx, timeout)
	defer stop()
	b, err := j.connect(dial, c)
	if err != nil {
		return nil, err
	}
	other, ok := b.(*mailbox)
	if !ok || other == original {
		if b != nil && b != original {
			b.close()
		}
		return nil, errMissing
	}
	interrupt := context.AfterFunc(dial, func() { other.conn.Close() })
	selected, err := other.c.Select(j.folder, &imap.SelectOptions{ReadOnly: true}).Wait()
	if !interrupt() || err != nil || selected.UIDValidity != j.validity || !other.selectedName(j.folder) {
		other.close()
		return nil, errMissing
	}
	if _, ok := j.current(); !ok {
		other.close()
		return nil, errAuth
	}
	return other, nil
}

// Mark a connection lost before any bytes as resumable only on the IMAP
// read side. The HTTP writer may also return EOF after accepting bytes.
var errFileReaderLost = errors.New("attachment reader disconnected")

func readerError(err error) error {
	var op *net.OpError
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) ||
		errors.Is(err, io.ErrClosedPipe) || errors.As(err, &op) {
		return errFileReaderLost
	}
	return err
}

func (j *attachmentJob) fetch(ctx context.Context, m *mailbox, w io.Writer, offset, size int64) (int64, error) {
	if completed(m.c.Closed()) {
		return 0, errFileReaderLost
	}
	abort := func() { m.conn.Close() }
	stop := context.AfterFunc(ctx, abort)
	defer stop()
	stall := time.AfterFunc(timeout, abort)
	defer stall.Stop()
	want := section(j.part.path, imap.PartSpecifierNone, size)
	want.Partial.Offset = offset
	uid := imap.UID(j.uid)
	cmd := m.requestSections(uid, []*imap.FetchItemBodySection{want})
	defer cmd.Close()
	msg := cmd.Next()
	if msg == nil {
		if err := cmd.Close(); err != nil {
			return 0, readerError(err)
		}
		return 0, errMissing
	}
	var written int64
	verified := false
	for item := msg.Next(); item != nil; item = msg.Next() {
		switch d := item.(type) {
		case imapclient.FetchItemDataUID:
			if d.UID != uid || verified {
				abort()
				return 0, errMissing
			}
			verified = true
		case imapclient.FetchItemDataBodySection:
			if !verified || written != 0 || !d.MatchCommand(want) || d.Literal == nil || d.Literal.Size() != size {
				abort()
				return 0, errMissing
			}
			buf := make([]byte, 32<<10)
			for written < size {
				// A slow connection can deliver only a fraction of a
				// block at a time. Track that activity as it arrives.
				n, err := d.Literal.Read(buf[:min(size-written, int64(len(buf)))])
				broken := err != nil && !(err == io.EOF && written+int64(n) == size)
				if broken {
					// On a read error go-imap releases the response decoder.
					// Wait for it before cmd.Close drains the short literal
					// a second time from the same buffered reader.
					abort()
					<-m.c.Closed()
				}
				if n > 0 {
					stall.Reset(timeout)
					// Renew go-imap's fixed literal deadline while data flows.
					if written+int64(n) < size {
						m.conn.SetReadDeadline(time.Now().Add(timeout))
					}
					if _, e := w.Write(buf[:n]); e != nil {
						abort()
						return 0, e
					}
					written += int64(n)
				}
				if broken {
					return written, readerError(err)
				}
			}
		}
	}
	if written != size || cmd.Next() != nil {
		return 0, errMissing
	}
	return written, cmd.Close()
}

func (j *attachmentJob) write(ctx context.Context, target *fileTarget, name string, src io.Reader) error {
	w := target.w
	ctrl := http.NewResponseController(w)
	defer ctrl.SetWriteDeadline(time.Time{})
	buf := make([]byte, 16<<10)
	var copied, nextCheck int64
	for {
		// io.ReadFull obscures the difference between a short last block and
		// a broken Base64 group. Only the decoder's clean EOF is success.
		var n int
		var err error
		block := buf
		if copied == 0 {
			block = buf[:4<<10]
		}
		for n < len(block) && err == nil {
			var k int
			k, err = src.Read(block[n:])
			n += k
		}
		if err != nil && err != io.EOF {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if copied >= nextCheck || err == io.EOF {
			if _, ok := j.current(); !ok {
				return errAuth
			}
			nextCheck = copied + transferBlock
		}
		if !target.started {
			var f file
			j.part.describeSize(&f)
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("X-Mail-Name", url.PathEscape(name))
			w.Header().Set("X-Mail-Bytes", strconv.FormatInt(max(f.Size, f.Approx), 10))
			target.started = true
		}
		ctrl.SetWriteDeadline(time.Now().Add(timeout))
		if _, e := w.Write(buf[:n]); e != nil {
			return e
		}
		if copied == 0 && err == nil {
			if e := ctrl.Flush(); e != nil {
				return e
			}
		}
		copied += int64(n)
		if err == io.EOF {
			return nil
		}
	}
}

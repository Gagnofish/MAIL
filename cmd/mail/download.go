package main

import (
	"bytes"
	"crypto/rand"
	"errors"
	"io"
	"strconv"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-message/mail"
)

// A decoder lives only for this mailbox and immutable MIME part. Read
// advances it synchronously under the same lock as other IMAP operations.
// No open FETCH is held between calls, so the user can continue reading.
type downloadStream struct {
	ticket, folder, name  string
	uid, validity, offset uint32
	part                  int
	reader                *mail.Reader
	body                  io.Reader
	progress              func() int
	expires               time.Time
}

func (m *mailbox) stopDownload() {
	if m.download != nil {
		if m.download.reader != nil {
			m.download.reader.Close()
		}
		m.download = nil
	}
}

// Compatibility for 1.7 tabs during an upgrade. Only this old protocol
// puts the entire response into a single JSON envelope.
func legacyDownload(f file, r io.Reader) response {
	const maxLegacy = 3 * (requestLimit - 4096) / 4
	data, err := io.ReadAll(io.LimitReader(r, maxLegacy+1))
	if err != nil {
		return fail("decode")
	}
	if len(data) > maxLegacy {
		return fail("large")
	}
	f.Data = data
	return response{File: &f}
}

// A selective display can contain complete inline photos alongside
// deferred documents. Only the latter need another trip to iCloud.
// Never use a synthesized display as an original .eml.
func (b *cachedLetter) fileIndex(part int) (int, bool) {
	if b == nil || len(b.raw) == 0 {
		return 0, false
	}
	if len(b.parts) == 0 {
		return part, part >= 0 && part <= sectionOffset
	}
	i := part - sectionOffset
	return i, i > 0 && i <= len(b.parts) && !b.parts[i-1].deferFile && b.parts[i-1].size > 0
}

func (m *mailbox) downloadBytes(q request, data []byte, index int) (response, error) {
	raw := bytes.NewReader(data)
	return m.openDownload(q, raw, index, func() int {
		return int((raw.Size() - int64(raw.Len())) * 100 / max(1, raw.Size()))
	})
}

func (m *mailbox) openDownload(q request, src io.Reader, index int, progress func() int) (response, error) {
	// Part zero is an explicit download of the original complete RFC 822
	// message. Section-only or clipped reads are never used as originals.
	if index == 0 && q.Chunked && q.Op == "download" {
		m.download = &downloadStream{ticket: rand.Text(), folder: q.Folder, uid: q.UID, validity: q.Validity, name: "MAIL-" + strconv.FormatUint(uint64(q.UID), 10) + ".eml", body: src, progress: progress}
		return m.downloadBlock()
	}
	r, _ := mail.CreateReader(src)
	if r == nil {
		return fail("decode"), nil
	}
	keep := false
	defer func() {
		if !keep {
			r.Close()
		}
	}()
	if index < 1 || index > sectionOffset {
		return response{}, errMissing
	}
	for i := 1; i <= index; i++ {
		p, err := r.NextPart()
		if p == nil {
			return fail("missing"), nil
		}
		if i != index {
			continue
		}
		name, ok := filePart(p.Header)
		if !ok || err != nil {
			return fail("decode"), nil
		}
		if !q.Chunked {
			return legacyDownload(file{Name: name, Part: q.Part}, p.Body), nil
		}
		keep = true
		m.download = &downloadStream{ticket: rand.Text(), folder: q.Folder, uid: q.UID, validity: q.Validity, part: q.Part,
			name: name, reader: r, body: p.Body, progress: progress}
		return m.downloadBlock()
	}
	return response{}, errMissing
}

func (m *mailbox) continueDownload(q request) (response, error) {
	d := m.download
	if d == nil || !q.Chunked || q.Ticket != d.ticket || q.Offset != d.offset || q.Part != d.part ||
		q.Folder != d.folder || q.Validity != d.validity || q.UID != d.uid || time.Now().After(d.expires) {
		return fail("attachment"), nil
	}
	return m.downloadBlock()
}

func (m *mailbox) downloadBlock() (response, error) {
	d := m.download
	data, err := io.ReadAll(io.LimitReader(d.body, transferBlock))
	if err != nil {
		m.stopDownload()
		var fetch *blockFetchError
		if errors.As(err, &fetch) {
			return response{}, fetch.err
		}
		return fail("decode"), nil
	}
	result := response{File: &file{Name: d.name, Part: d.part, Data: data}, Progress: 100}
	if len(data) < transferBlock {
		m.stopDownload()
	} else {
		d.offset += uint32(len(data))
		d.expires = time.Now().Add(3 * time.Minute)
		result.Next = d.ticket
		result.Progress = min(99, d.progress())
	}
	return result, nil
}

type blockFetchError struct{ err error }

func (e *blockFetchError) Error() string { return "attachment fetch failed" }

// BODYSTRUCTURE sizes and BODY.PEEK offsets are wire bytes. Decoded
// offsets are kept separately so splits inside Base64 and quoted-printable
// units (including CRLF) are handled by a single continuous MIME decoder.
const wireBlock = 1 << 20

type sectionReader struct {
	box     *mailbox
	uid     imap.UID
	part    sectionPart
	fetched int64
	pending []byte
}

func (s *sectionReader) progress() int {
	return int((s.fetched - int64(len(s.pending))) * 100 / max(1, s.part.size))
}
func (s *sectionReader) fetch(first bool) ([]byte, error) {
	var requests []*imap.FetchItemBodySection
	if first {
		requests = append(requests, section(s.part.path, imap.PartSpecifierMIME, mimeLimit))
	}
	n := min(int64(wireBlock), s.part.size-s.fetched)
	if n > 0 {
		part := section(s.part.path, imap.PartSpecifierNone, n)
		part.Partial.Offset = s.fetched
		requests = append(requests, part)
	}
	item, err := s.box.getSections(s.uid, requests)
	if err != nil {
		return nil, err
	}
	if n > 0 {
		s.pending = item.FindBodySection(requests[len(requests)-1])
		if int64(len(s.pending)) != n {
			return nil, io.ErrUnexpectedEOF
		}
		s.fetched += n
	}
	if first {
		return item.FindBodySection(requests[0]), nil
	}
	return nil, nil
}
func (s *sectionReader) Read(dst []byte) (int, error) {
	if len(s.pending) == 0 {
		if s.fetched == s.part.size {
			return 0, io.EOF
		}
		if _, err := s.fetch(false); err != nil {
			return 0, &blockFetchError{err}
		}
	}
	n := copy(dst, s.pending)
	s.pending = s.pending[n:]
	return n, nil
}
func (m *mailbox) downloadSection(q request, b *cachedLetter) (response, error) {
	uid := imap.UID(q.UID)
	var parts []sectionPart
	if b != nil {
		parts = b.parts
	}
	if len(parts) == 0 {
		var err error
		parts, err = m.structure(uid)
		if err != nil {
			return response{}, err
		}
	}
	index := q.Part - sectionOffset - 1
	if index < 0 || index >= len(parts) {
		return response{}, errMissing
	}
	src := &sectionReader{box: m, uid: uid, part: parts[index]}
	header, err := src.fetch(true)
	if err != nil {
		return response{}, err
	}
	if parseSectionHeader(header, mimeLimit) == nil {
		return fail("decode"), nil
	}
	return m.openDownload(q, io.MultiReader(bytes.NewReader(header), src), 1, src.progress)
}

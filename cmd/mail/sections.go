package main

import (
	"bufio"
	"bytes"
	"fmt"
	"mime"
	"mime/multipart"
	"net/textproto"
	"slices"
	"strings"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

// For large messages, ask for MIME structure before transferring a file.
// Part numbers above sectionOffset identify entries in a validated server
// structure. The browser never supplies a section path or raw IMAP command.
const (
	splitThreshold = 512 << 10
	sectionOffset  = 1000
	mimeLimit      = 16 << 10
	headerLimit    = 64 << 10
)

type sectionPart struct {
	path        []int
	size        int64
	encoding    string
	deferFile   bool
	alternative int // first leaf number of an enclosing multipart/alternative
}

func (p sectionPart) describeSize(f *file) {
	if !p.deferFile || p.size <= 0 {
		return
	}
	switch p.encoding {
	case "7bit", "8bit", "binary":
		f.Size = p.size
	case "base64":
		// IMAP counts wire bytes. Line wrapping and padding vary by
		// sender, so never use this estimate to reject a message.
		f.Approx = (p.size - 2*(p.size/78)) * 3 / 4
	}
}

func hasAttachment(tree imap.BodyStructure) bool {
	if tree == nil {
		return false
	}
	found := false
	tree.Walk(func(path []int, bs imap.BodyStructure) bool {
		if found || len(path) > 32 {
			return false
		}
		part, ok := bs.(*imap.BodyStructureSinglePart)
		if !ok {
			return true
		}
		if disp := part.Disposition(); disp != nil {
			found = strings.EqualFold(disp.Value, "attachment")
			if strings.EqualFold(disp.Value, "inline") {
				linked := part.ID != "" || part.Extended.Location != ""
				found = inlineFilename(part.MediaType(), part.Filename(), linked) != ""
			}
		} else {
			// Match the MIME reader's handling of text and inline CID
			// resources, even when Content-Disposition is absent.
			linked := part.ID != "" || (part.Extended != nil && part.Extended.Location != "")
			found = !strings.HasPrefix(part.MediaType(), "text/") && !linked ||
				inlineFilename(part.MediaType(), part.Filename(), linked) != ""
		}
		return false
	})
	return found
}

// Match mail.Reader when a sender omits Content-Disposition. A named
// inline document still has to be downloadable. Keep the text and all
// possible inline images. Check the actual MIME header again on assembly.
func fileOnly(typ, name, disposition string, linked bool) bool {
	// Generic binary data without a CID or location is never used
	// for an image in parseMail, even when its name is ambiguous.
	visual := possibleArtwork(typ, name) && (typ != "application/octet-stream" || linked)
	switch disposition {
	case "attachment":
		return !visual || !linked
	case "", "inline":
		if visual || typ == "" {
			return false
		}
		return disposition == "" && !strings.HasPrefix(typ, "text/") ||
			inlineFilename(typ, name, linked) != ""
	}
	return false
}

func planSections(tree imap.BodyStructure) []sectionPart {
	if _, ok := tree.(*imap.BodyStructureMultiPart); !ok {
		return nil
	}
	var parts []sectionPart
	var inline, skipped int64
	var text, unsupported bool
	var alternative, depth int
	tree.Walk(func(path []int, bs imap.BodyStructure) bool {
		if len(path) > 12 || len(parts) >= 48 {
			unsupported = true
			return false
		}
		if len(path) <= depth {
			alternative = 0
		}
		p, ok := bs.(*imap.BodyStructureSinglePart)
		if !ok {
			switch bs.MediaType() {
			case "multipart/alternative":
				if alternative == 0 {
					alternative, depth = len(parts)+1, len(path)
				}
				return true
			case "multipart/mixed", "multipart/related":
				return true
			}
			unsupported = true
			return false
		}
		typ := p.MediaType()
		if strings.HasPrefix(typ, "message/") {
			unsupported = true
			return false
		}
		var disposition string
		if disp := p.Disposition(); disp != nil {
			disposition = strings.ToLower(disp.Value)
		}
		linked := p.ID != "" || (p.Extended != nil && p.Extended.Location != "")
		skip := fileOnly(typ, p.Filename(), disposition, linked)
		size := int64(p.Size)
		if skip {
			skipped += size
		} else {
			inline += size
			if typ == "text/html" || typ == "text/plain" {
				text = true
			}
		}
		parts = append(parts, sectionPart{path: slices.Clone(path), size: size, encoding: strings.ToLower(p.Encoding), deferFile: skip, alternative: alternative})
		return true
	})
	if unsupported || !text || skipped < 128<<10 || inline > rawLimit-1<<20 {
		return nil
	}
	return parts
}

// A nil plan means no tree was received. An empty, non-nil plan means
// the tree was inspected and this message needs a whole-body fetch.
func knownPlan(tree imap.BodyStructure, size int64) []sectionPart {
	if tree == nil {
		return nil
	}
	// Use a tree we already have for medium messages too. Unknown trees
	// still do not cost an extra round trip below splitThreshold.
	if size == 0 || size > hintLimit {
		if parts := planSections(tree); len(parts) > 0 {
			return parts
		}
	}
	return []sectionPart{}
}

func (c *readingCache) setStructure(uid uint32, tree imap.BodyStructure) []sectionPart {
	parts := knownPlan(tree, c.sizes[uid])
	c.savePlan(uid, parts, hasAttachment(tree))
	return parts
}

// The foreground reader can discover a plan before the full page is
// ready. Keep both positive and negative results for the next click.
func (c *readingCache) rememberPlan(uid uint32, parts []sectionPart) {
	c.savePlan(uid, parts, len(parts) > 0)
}

// Apply only immutable metadata. Keep locally changed flags and never
// modify a row slice already handed to the caller.
func (c *readingCache) savePlan(uid uint32, parts []sectionPart, attachment bool) {
	if _, visible := c.sizes[uid]; !visible || parts == nil {
		return
	}
	if c.plans != nil {
		c.plans[uid] = parts
	}
	if _, ok := c.page.rows[uid]; ok {
		for i := range c.page.messages {
			row := &c.page.messages[i]
			if row.UID == uid {
				row.Attachment = row.Attachment || attachment
				row.parts = parts
				c.page.rows[uid] = *row
				break
			}
		}
	}
}

func (m *mailbox) structure(uid imap.UID) ([]sectionPart, error) {
	if done := m.structureWait(uint32(uid)); done != nil {
		<-done
	}
	m.mergeStructures()
	if parts := m.cache.plans[uint32(uid)]; parts != nil {
		return parts, nil
	}
	items, err := m.c.Fetch(imap.UIDSetNum(uid), &imap.FetchOptions{UID: true, BodyStructure: &imap.FetchItemBodyStructure{Extended: true}}).Collect()
	if err != nil {
		return nil, err
	}
	for _, item := range items {
		if item.UID == uid && item.BodyStructure != nil {
			return m.cache.setStructure(uint32(uid), item.BodyStructure), nil
		}
	}
	return nil, nil
}

func section(path []int, kind imap.PartSpecifier, limit int64) *imap.FetchItemBodySection {
	return &imap.FetchItemBodySection{Part: path, Specifier: kind, Peek: true, Partial: &imap.SectionPartial{Size: limit}}
}

func (m *mailbox) getSections(uid imap.UID, requests []*imap.FetchItemBodySection) (*imapclient.FetchMessageBuffer, error) {
	return collectSections(uid, m.requestSections(uid, requests))
}

func (m *mailbox) requestSections(uid imap.UID, requests []*imap.FetchItemBodySection) *imapclient.FetchCommand {
	return m.c.Fetch(imap.UIDSetNum(uid), &imap.FetchOptions{UID: true, Flags: true, BodySection: requests})
}

func collectSections(uid imap.UID, cmd *imapclient.FetchCommand) (*imapclient.FetchMessageBuffer, error) {
	items, err := cmd.Collect()
	if err != nil {
		return nil, err
	}
	for _, item := range items {
		if item.UID == uid && len(item.BodySection) > 0 {
			return item, nil
		}
	}
	return nil, errMissing
}

func parseSectionHeader(data []byte, limit int) textproto.MIMEHeader {
	if len(data) == 0 || len(data) >= limit {
		return nil
	}
	fields, err := textproto.NewReader(bufio.NewReader(bytes.NewReader(data))).ReadMIMEHeader()
	if err != nil {
		return nil
	}
	return fields
}

// Preserve alternative groups while flattening other containers in the
// same depth-first order as mail.Reader. Deferred files retain their true
// leaf numbers and headers without fetching any additional sections.
func assembleSections(parts []sectionPart, item *imapclient.FetchMessageBuffer) []byte {
	top := parseSectionHeader(item.FindBodySection(section(nil, imap.PartSpecifierHeader, headerLimit)), headerLimit)
	if top == nil {
		return nil
	}
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for _, key := range []string{"From", "To", "Cc", "Bcc", "Reply-To", "Message-ID"} {
		for _, value := range top.Values(key) {
			if strings.ContainsAny(value, "\r\n") {
				return nil
			}
			fmt.Fprintf(&buf, "%s: %s\r\n", key, value)
		}
	}
	fmt.Fprintf(&buf, "MIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=%q\r\n\r\n", w.Boundary())
	writer := w
	for i, p := range parts {
		if p.alternative != 0 && writer == w {
			boundary := "alt-" + w.Boundary()
			container, err := w.CreatePart(textproto.MIMEHeader{
				"Content-Type": {`multipart/alternative; boundary="` + boundary + `"`},
			})
			if err != nil {
				return nil
			}
			writer = multipart.NewWriter(container)
			if writer.SetBoundary(boundary) != nil {
				return nil
			}
		}
		hdr := parseSectionHeader(item.FindBodySection(section(p.path, imap.PartSpecifierMIME, mimeLimit)), mimeLimit)
		if hdr == nil {
			return nil
		}
		typ, params, err := mime.ParseMediaType(hdr.Get("Content-Type"))
		if err != nil || strings.HasPrefix(typ, "multipart/") || strings.HasPrefix(typ, "message/") {
			return nil
		}
		if p.deferFile {
			var disp, name string
			if value := hdr.Get("Content-Disposition"); value != "" {
				var fields map[string]string
				disp, fields, err = mime.ParseMediaType(value)
				if err != nil {
					return nil
				}
				name = fields["filename"]
			}
			if name == "" {
				name = params["name"]
			}
			linked := hdr.Get("Content-ID") != "" || hdr.Get("Content-Location") != ""
			if !fileOnly(typ, name, disp, linked) {
				return nil
			}
		}
		fields := textproto.MIMEHeader{}
		for _, key := range []string{"Content-Type", "Content-Transfer-Encoding", "Content-ID", "Content-Location", "Content-Disposition"} {
			if v := hdr.Get(key); v != "" {
				fields.Set(key, v)
			}
		}
		dst, err := writer.CreatePart(fields)
		if err != nil {
			return nil
		}
		if !p.deferFile && p.size > 0 {
			data := item.FindBodySection(section(p.path, imap.PartSpecifierNone, p.size))
			if int64(len(data)) != p.size {
				return nil
			}
			if _, err := dst.Write(data); err != nil {
				return nil
			}
		}
		if writer != w && (i+1 == len(parts) || parts[i+1].alternative != p.alternative) {
			if writer.Close() != nil {
				return nil
			}
			writer = w
		}
	}
	if w.Close() != nil || buf.Len() > rawLimit {
		return nil
	}
	return buf.Bytes()
}

func (m *mailbox) readSections(uid imap.UID) *cachedLetter {
	parts, err := m.structure(uid)
	if err != nil || len(parts) == 0 {
		return nil
	}
	return m.fetchSections(uid, parts)
}

// A background read must use the known tree only. Never fall back to
// fetching an entire attachment when a server omits or rejects a section.
func (m *mailbox) fetchSections(uid imap.UID, parts []sectionPart) *cachedLetter {
	return collectDisplay(uid, parts, m.requestSections(uid, displaySections(parts)))
}

func displaySections(parts []sectionPart) []*imap.FetchItemBodySection {
	req := []*imap.FetchItemBodySection{section(nil, imap.PartSpecifierHeader, headerLimit)}
	for _, p := range parts {
		req = append(req, section(p.path, imap.PartSpecifierMIME, mimeLimit))
		if !p.deferFile && p.size > 0 {
			req = append(req, section(p.path, imap.PartSpecifierNone, p.size))
		}
	}
	return req
}

func collectDisplay(uid imap.UID, parts []sectionPart, cmd *imapclient.FetchCommand) *cachedLetter {
	item, err := collectSections(uid, cmd)
	if err != nil {
		return nil
	}
	raw := assembleSections(parts, item)
	if raw == nil {
		return nil
	}
	return &cachedLetter{uid: uint32(uid), raw: raw, parts: parts, seen: slices.Contains(item.Flags, imap.FlagSeen)}
}

// Charge the worst-case request, including all partial header ranges.
// Only plans with actual deferred files and a small display payload qualify.
func sectionCost(parts []sectionPart) int64 {
	var display, files int64
	for _, p := range parts {
		if p.deferFile {
			files += p.size
		} else {
			display += p.size
		}
	}
	cost := int64(headerLimit+len(parts)*mimeLimit) + display
	if files < 128<<10 || display == 0 || cost > hintLimit {
		return 0
	}
	return cost
}

// Called only when the prefetch lane is idle. Expose the same completion
// signal as a normal PEEK so a foreground read joins exactly this request.
func (m *mailbox) warmSections(source *mailbox, uid uint32) bool {
	c := &m.cache
	if c.sizes[uid] <= hintLimit || c.tried[uid] || c.page.partial ||
		!time.Now().Before(c.page.until) || c.find(uid) != nil || m.seenWait(uid) != nil {
		return false
	}
	parts := c.plans[uid]
	cost := sectionCost(parts)
	if cost == 0 || cost+c.aheadCount > aheadBudget {
		return false
	}
	row, ok := c.page.rows[uid]
	cur := m.c.Mailbox()
	if !ok || row.size != c.sizes[uid] || cur == nil || cur.Name != c.folder || cur.NumMessages != c.page.total {
		return false
	}
	if c.tried == nil {
		c.tried = make(map[uint32]bool)
	}
	c.tried[uid] = true
	c.aheadCount += cost
	results := make(chan cachedLetter, 1)
	m.warmSource, m.warmed = source, results
	m.warming = []imap.UID{imap.UID(uid)}
	m.pending = source.background(func() error {
		defer close(results)
		if b := source.fetchSections(imap.UID(uid), parts); b != nil && len(b.raw) <= hintLimit {
			b.ready = &preparedLetter{}
			b.until = time.Now().Add(keepFor)
			results <- *b
			prepareRecent([]cachedLetter{*b})
		}
		return nil
	})
	m.warmSignals = map[uint32]chan struct{}{uid: m.pending.done}
	return true
}

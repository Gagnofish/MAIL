package main

import (
	"crypto/rand"
	"time"
)

// iCloud documents 20 MB per ordinary *message*, including MIME framing.
// The preliminary bounds only reject bytes which cannot fit even before
// headers, line breaks, and the message text are taken into account.
const (
	messageLimit  = 20_000_000
	transferBlock = 384 << 10
)

type uploadBuffer struct {
	ticket string
	data   []byte
	timer  *time.Timer
}

// Access is serialized by app.Mutex. A canceled upload has no side effects
// on the mailbox. Never write temporary attachments to disk.
func (a *app) dropUpload() {
	if u := a.upload; u != nil {
		u.timer.Stop()
		clear(u.data)
		a.upload = nil
	}
}

func (a *app) acceptBlock(q request) response {
	if len(q.Block) == 0 || len(q.Block) > transferBlock {
		return fail("attachment")
	}
	if q.Ticket == "" {
		if q.Offset != 0 {
			return fail("attachment")
		}
		a.dropUpload()
		a.upload = &uploadBuffer{ticket: rand.Text()}
	}
	u := a.upload
	if u == nil || q.Ticket != "" && q.Ticket != u.ticket {
		return fail("attachment")
	}
	if uint32(len(u.data)) != q.Offset {
		return fail("attachment")
	}
	if (len(u.data)+len(q.Block)+2)/3*4 > messageLimit {
		a.dropUpload()
		return fail("mailSize")
	}
	u.data = append(u.data, q.Block...)
	if u.timer != nil {
		u.timer.Stop()
	}
	var expiry *time.Timer
	expiry = time.AfterFunc(3*time.Minute, func() {
		a.Lock()
		defer a.Unlock()
		if a.upload == u && u.timer == expiry {
			a.dropUpload()
		}
	})
	u.timer = expiry
	return response{Next: u.ticket}
}

// A single-use ticket and a complete length table bind the concatenated
// bytes to exactly one send or draft. Never send a partial attachment.
func (a *app) bindUpload(q request) bool {
	u := a.upload
	if u == nil || u.ticket != q.Ticket {
		return false
	}
	data := u.data
	for i := range q.Compose.Files {
		f := &q.Compose.Files[i]
		if f.Size < 0 || f.Size > int64(len(data)) || len(f.Data) != 0 {
			return false
		}
		f.Data = data[:f.Size:f.Size]
		data = data[f.Size:]
	}
	return len(data) == 0
}

// During forwarding, offset/ticket identify the incoming MIME stream,
// at/staged the combined outgoing payload, including any previous files.
func (a *app) canStage(q request) bool {
	if q.Part < 1 || q.At < q.Offset || (q.Offset == 0) != (q.Ticket == "") {
		return false
	}
	if q.Staged == "" {
		return q.At == 0
	}
	return a.upload != nil && a.upload.ticket == q.Staged && uint32(len(a.upload.data)) == q.At
}

func (a *app) stageBlock(q request, r response) response {
	if r.Error != "" {
		return fail(r.Error)
	}
	if r.File == nil || r.File.Part != q.Part || !a.canStage(q) {
		return fail("attachment")
	}
	f := r.File
	if len(f.Data) > 0 {
		ack := a.acceptBlock(request{Ticket: q.Staged, Offset: q.At, Block: f.Data})
		if ack.Error != "" {
			return ack
		}
		q.Staged = ack.Next
	}
	// Only the name, byte count and progress cross the native pipe.
	return response{File: &file{Name: f.Name, Part: f.Part, Size: int64(len(f.Data))},
		Progress: r.Progress, Next: r.Next, Staged: q.Staged}
}

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"
	"time"

	"github.com/emersion/go-imap/v2"
)

const (
	adaptiveFile   = 2 << 20
	fileProbe      = 64 << 10
	maxFileReaders = 3
)

// A transfer starts with the existing read-only reader. Each added session
// belongs to this download alone. The inbox stays free for navigation.
type fileReaders struct {
	*attachmentJob
	original *mailbox
	boxes    []*mailbox
	retried  bool
}

func (r *fileReaders) keep(n int) {
	for _, m := range r.boxes[n:] {
		if m != r.original {
			m.close()
		}
	}
	r.boxes = r.boxes[:n]
}

// Deliver the first range immediately. Only the next two ranges need
// buffering. They are joined in wire order before a single MIME decoder,
// including when a boundary falls inside a Base64 quartet or CRLF.
func (r *fileReaders) batch(ctx context.Context, w io.Writer, start, block int64) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if start > 0 {
		if _, ok := r.current(); !ok {
			return errAuth
		}
	}
	type piece struct {
		dst            io.Writer
		buf            bytes.Buffer
		start, size, n int64
		err            error
	}
	var parts [maxFileReaders]piece
	count := 0
	var wg sync.WaitGroup
	for i, m := range r.boxes {
		offset := start + int64(i)*block
		if offset >= r.part.size {
			break
		}
		p := &parts[i]
		p.start, p.size = offset, min(block, r.part.size-offset)
		p.dst = w
		if i > 0 {
			p.buf.Grow(int(p.size))
			p.dst = &p.buf
		}
		count++
		wg.Go(func() {
			p.n, p.err = r.fetch(ctx, m, p.dst, p.start, p.size)
		})
	}
	wg.Wait()
	for i := range count {
		p := &parts[i]
		if p.err != nil {
			// The initial sample already reached the browser. A clean
			// refusal before the next literal can still fall back in
			// place without re-reading the sample or resetting MIME.
			var status *imap.Error
			if start > 0 && count == 1 && p.n == 0 && p.size > wireBlock &&
				errors.As(p.err, &status) && status.Type == imap.StatusResponseTypeNo {
				for pos := start; pos < r.part.size; pos += wireBlock {
					if err := r.batch(ctx, w, pos, wireBlock); err != nil {
						return err
					}
				}
				return nil
			}
			// Only a broken literal can continue. A bad UID, offset,
			// length or final tagged status invalidates the transfer.
			if r.retried || p.n <= 0 || p.n >= p.size || ctx.Err() != nil || r.connect == nil {
				return p.err
			}
			r.retried = true
			m, err := r.openReader(ctx, r.original)
			if err != nil {
				return err
			}
			if prev := r.boxes[i]; prev != r.original {
				prev.close()
			}
			r.boxes[i] = m
			if _, err := r.fetch(ctx, m, p.dst, p.start+p.n, p.size-p.n); err != nil {
				return err
			}
		}
		if i != 0 {
			if _, err := p.buf.WriteTo(w); err != nil {
				return err
			}
		}
	}
	return ctx.Err()
}

// Overlap an optional login with useful work. Never wait out a long
// connection timeout on a route that cannot provide another reader.
func (r *fileReaders) expand(ctx context.Context, w io.Writer, start, block int64) (bool, error) {
	dial, cancel := context.WithCancel(ctx)
	next := make(chan *mailbox, 1)
	go func() {
		m, _ := r.openReader(dial, r.original)
		next <- m
	}()
	err := r.batch(ctx, w, start, block)
	cancel()
	m := <-next
	if m == nil {
		return false, err
	}
	if err != nil {
		m.close()
		return false, err
	}
	r.boxes = append(r.boxes, m)
	return true, nil
}

func (j *attachmentJob) receive(ctx context.Context, m *mailbox, w io.Writer) error {
	r := &fileReaders{attachmentJob: j, original: m, boxes: []*mailbox{m}}
	defer r.keep(0)
	// If an extra login was already refused, preserve the original
	// single-range path. Do the same for small attachments.
	if j.spare == nil || j.connect == nil || j.part.size < adaptiveFile {
		return r.batch(ctx, w, 0, j.part.size)
	}
	start := time.Now()
	if err := r.batch(ctx, w, 0, fileProbe); err != nil {
		return err
	}
	return r.remaining(ctx, w, time.Since(start))
}

func (r *fileReaders) remaining(ctx context.Context, w io.Writer, sample time.Duration) error {
	offset := int64(fileProbe)
	left := func() int64 { return r.part.size - offset }
	if sample < 700*time.Millisecond || r.retried {
		return r.batch(ctx, w, offset, left())
	}
	// Short trials get slow downloads up to speed quickly. Use even
	// smaller ranges when a single probe takes more than three seconds.
	block := min(int64(fileProbe), max(int64(16<<10), int64(fileProbe)*int64(3*time.Second)/int64(sample)))
	best := sample * time.Duration(block) / fileProbe
	for width := 1; width < maxFileReaders && left() >= int64(3*width+2)*block; width++ {
		// One round at the old width while logging in, then two at
		// the new width. Drop readers that only divide a shared link.
		start := time.Now()
		added, err := r.expand(ctx, w, offset, block)
		if err != nil {
			return err
		}
		offset += int64(width) * block
		if !added {
			break
		}
		best = min(best, time.Since(start)/time.Duration(width))
		start = time.Now()
		for range 2 {
			if err := r.batch(ctx, w, offset, block); err != nil {
				return err
			}
			offset += int64(width+1) * block
		}
		perBlock := time.Since(start) / time.Duration(2*(width+1))
		if perBlock*6 >= best*5 {
			r.keep(width)
			break
		}
		best = perBlock
	}
	// Once the width is stable, amortize round trips. Even at maximum
	// width the two out-of-order buffers hold at most 256 KiB together.
	block *= 2
	for left() > 0 {
		if len(r.boxes) == 1 {
			return r.batch(ctx, w, offset, left())
		}
		if err := r.batch(ctx, w, offset, block); err != nil {
			return err
		}
		offset += int64(len(r.boxes)) * block
	}
	return nil
}

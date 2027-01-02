package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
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
	capped   bool
	cost     [maxFileReaders]time.Duration // time per fileProbe on each connection
}

func (r *fileReaders) keep(n int) {
	for _, m := range r.boxes[n:] {
		if m != r.original {
			m.close()
		}
	}
	r.boxes = r.boxes[:n]
}

type rangeSizes [maxFileReaders]int64

func (r *fileReaders) batch(ctx context.Context, w io.Writer, start, block int64) error {
	return r.readRanges(ctx, w, start, rangeSizes{block, block, block})
}

// Deliver the first range immediately. Only the next two ranges need
// buffering. They are joined in wire order before a single MIME decoder,
// including when a boundary falls inside a Base64 quartet or CRLF.
func (r *fileReaders) readRanges(ctx context.Context, w io.Writer, start int64, sizes rangeSizes) error {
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
		elapsed        time.Duration
		err            error
	}
	var parts [maxFileReaders]piece
	count := 0
	var wg sync.WaitGroup
	offset := start
	for i, m := range r.boxes {
		if offset >= r.part.size || sizes[i] == 0 {
			break
		}
		p := &parts[i]
		p.start, p.size = offset, min(sizes[i], r.part.size-offset)
		offset += p.size
		p.dst = w
		if i > 0 {
			p.buf.Grow(int(p.size))
			p.dst = &p.buf
		}
		count++
		wg.Go(func() {
			then := time.Now()
			p.n, p.err = r.fetch(ctx, m, p.dst, p.start, p.size)
			p.elapsed = time.Since(then)
		})
	}
	wg.Wait()
	for i := range count {
		p := &parts[i]
		if p.err != nil {
			// A clean refusal before a large literal can fall back in
			// place, without re-reading a sample or resetting MIME.
			var status *imap.Error
			if (start > 0 || r.spare != nil) && count == 1 && p.n == 0 && p.size > wireBlock &&
				errors.As(p.err, &status) && status.Type == imap.StatusResponseTypeNo {
				r.capped = true
				for pos := start; pos < r.part.size; pos += wireBlock {
					if err := r.batch(ctx, w, pos, wireBlock); err != nil {
						return err
					}
				}
				return nil
			}
			// A socket may break in a literal or between ranges. Never
			// retry a bad UID, offset, length, final status or client write.
			if r.retried || (p.n == 0 && p.err != errFileReaderLost) || p.n >= p.size || ctx.Err() != nil || r.connect == nil {
				return p.err
			}
			// Keep the only resume dial sequential, even on servers that
			// close the connection on a pipelined EXAMINE.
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
		if p.err == nil && count > 1 && p.size >= 16<<10 {
			// Weight the next ranges by recent throughput. Never let a
			// reconnect count as slow delivery of the interrupted range.
			cost := p.elapsed * fileProbe / time.Duration(p.size)
			if r.cost[i] != 0 {
				cost = (r.cost[i] + cost) / 2
			}
			r.cost[i] = cost
		}
		if i != 0 {
			if _, err := p.buf.WriteTo(w); err != nil {
				return err
			}
		}
	}
	return ctx.Err()
}

// Let an optional login overlap up to three ordinary batches. A TLS
// handshake on a long route can take longer than the first small range.
// Do not hold any file bytes back while waiting for it.
func (r *fileReaders) expand(ctx context.Context, w io.Writer, offset *int64, block int64) (bool, error) {
	dial, cancel := context.WithTimeout(ctx, 7*time.Second)
	next := make(chan *mailbox, 1)
	go func() {
		m, _ := r.openReader(readerContext(dial, r.folder), r.original)
		next <- m
	}()
	width := int64(len(r.boxes))
	var err error
	var m *mailbox
	for step := 0; ; step++ {
		err = r.window(ctx, w, offset, block)
		if err != nil || step == 2 || r.part.size-*offset < (3*width+2)*block {
			cancel()
			m = <-next
			break
		}
		select {
		case m = <-next:
			cancel()
		default:
			continue
		}
		break
	}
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
	// For a recent fast transfer on this very same connection, avoid
	// another sampling round trip. No hint survives reader retirement.
	if j.spare == nil || j.connect == nil || j.part.size < adaptiveFile {
		return r.batch(ctx, w, 0, j.part.size)
	}
	start := time.Now()
	var err error
	if start.Before(j.spare.fastUntil) {
		err = r.batch(ctx, w, 0, j.part.size)
	} else {
		err = r.remaining(ctx, w)
	}
	j.spare.fastUntil = time.Time{}
	if err != nil {
		return err
	}
	if !r.retried && !r.capped && len(r.boxes) == 1 && time.Since(start) < time.Second*time.Duration(j.part.size)/(512<<10) {
		j.spare.fastUntil = time.Now().Add(30 * time.Second)
	}
	return nil
}

// Split the next window according to actual speeds. A slow reader should
// have a smaller range, so the others spend less time waiting for it.
// Keep both out-of-order buffers bounded even if speeds differ greatly.
func (r *fileReaders) balanced(block, left int64) rangeSizes {
	var sizes rangeSizes
	best := r.cost[0]
	for _, cost := range r.cost[1:len(r.boxes)] {
		if cost > 0 && (best == 0 || cost < best) {
			best = cost
		}
	}
	total := int64(0)
	for i := range r.boxes {
		n := block
		if cost := r.cost[i]; best > 0 && cost > best+best/10 {
			n = max(block/4, block*int64(best)/int64(cost))
		}
		sizes[i] = n
		total += n
	}
	// Finish together instead of handing the entire tail to one reader.
	if left < total {
		if left < 16<<10 {
			return rangeSizes{left}
		}
		for i := range r.boxes {
			n := sizes[i] * left / total
			total -= sizes[i]
			sizes[i] = n
			left -= n
		}
	}
	return sizes
}

// Advance only by the actual byte count of a successful window. Trials
// and normal delivery use the same boundaries, even on asymmetric routes.
func (r *fileReaders) window(ctx context.Context, w io.Writer, offset *int64, block int64) error {
	sizes := r.balanced(block, r.part.size-*offset)
	if err := r.readRanges(ctx, w, *offset, sizes); err != nil {
		return err
	}
	for _, n := range sizes {
		*offset += n
	}
	return nil
}

func (r *fileReaders) remaining(ctx context.Context, w io.Writer) error {
	var offset int64
	left := func() int64 { return r.part.size - offset }
	measure := func(rounds int, block int64) (time.Duration, error) {
		var elapsed time.Duration
		var bytes int64
		width := int64(len(r.boxes))
		for attempt, i := 0, 0; i < rounds; attempt++ {
			wasRetried, before := r.retried, offset
			start := time.Now()
			if err := r.window(ctx, w, &offset, block); err != nil {
				return 0, err
			}
			// Measure new bytes after a reconnect. On a very uneven
			// route the initial equal split also isn't representative.
			// Give the newly weighted ranges one chance to prove useful.
			if left() >= int64(rounds-i)*width*block {
				next := r.balanced(block, left())
				if wasRetried != r.retried || (attempt == 0 && width > 1 &&
					slices.Min(next[:width]) < 3*block/4) {
					continue
				}
			}
			elapsed += time.Since(start)
			bytes += offset - before
			i++
		}
		return elapsed * time.Duration(block) / time.Duration(bytes), nil
	}
	sample, err := measure(1, fileProbe)
	if err != nil {
		return err
	}
	if sample < 700*time.Millisecond {
		return r.batch(ctx, w, offset, left())
	}
	// Short trials get slow downloads up to speed quickly.
	block := min(int64(fileProbe), max(int64(16<<10), int64(fileProbe)*int64(3*time.Second)/int64(sample)))
	best := sample * time.Duration(block) / fileProbe
	for width := 1; width < maxFileReaders && left() >= int64(3*width+2)*block; width++ {
		start, before := time.Now(), offset
		added, err := r.expand(ctx, w, &offset, block)
		if err != nil {
			return err
		}
		if !added {
			break
		}
		best = min(best, time.Since(start)*time.Duration(block)/time.Duration(offset-before))
		perBlock, err := measure(2, block)
		if err != nil {
			return err
		}
		if perBlock*6 >= best*5 {
			r.keep(width)
			break
		}
		best = perBlock
	}
	for left() > 0 {
		if len(r.boxes) == 1 {
			return r.batch(ctx, w, offset, left())
		}
		if err := r.window(ctx, w, &offset, 2*block); err != nil {
			return err
		}
	}
	return nil
}

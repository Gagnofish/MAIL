package main

import (
	"context"
	"net"
	"time"
)

// The application lock protects the selected generation, flags and ownership
// of these jobs. Collecting a BODY.PEEK response never takes that lock.
type clickJob struct {
	started time.Time
	plan    []sectionPart
	uid     uint32
	task    *imapTask
	letter  *cachedLetter
	clipped bool
}

func completed(done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	default:
		return false
	}
}

func (m *mailbox) selected(q request) bool {
	box := m.c.Mailbox()
	return q.Validity != 0 && q.Validity == m.cache.validity && q.Folder == m.cache.folder && box != nil && box.Name == q.Folder
}

func (m *mailbox) finishClick() {
	if job := m.direct; job != nil {
		<-job.task.done
		m.direct = nil
	}
}

// A rapid switch can leave a completed PEEK just as the next click starts.
// Reuse at most one such small body on the primary connection. Callers
// bind a helper's result to its original page. Never publish a view,
// replace a more recent entry, or let old flags override the current list.
func (m *mailbox) keepPrevious(job *clickJob) {
	if job.task.err != nil || job.clipped || job.letter == nil || !m.cacheableFolder(m.cache.folder) {
		return
	}
	b := *job.letter
	row, visible := m.cache.page.rows[job.uid]
	if !visible || b.uid != job.uid || len(b.parts) != 0 || len(b.raw) == 0 || len(b.raw) > warmLimit ||
		row.size != int64(len(b.raw)) || row.Unread == b.seen || m.seenWait(b.uid) != nil || m.cache.find(b.uid) != nil {
		return
	}
	b.previous = true
	b.until = job.started.Add(keepFor)
	m.cache.remember(b)
}

// Use a private snapshot of the structure plan. Collectors cannot change
// the selected folder's metadata, cache, image grants or Seen flags.
func (m *mailbox) startClick(uid uint32, size int64, parts []sectionPart) *clickJob {
	worker := &mailbox{conn: m.conn, c: m.c}
	worker.cache.sizes = map[uint32]int64{uid: size}
	worker.cache.plans = map[uint32][]sectionPart{uid: parts}
	job := &clickJob{uid: uid, started: time.Now()}
	job.task = m.background(func() error {
		var err error
		job.letter, job.clipped, err = worker.fetchLetter(uid, size >= splitThreshold || len(parts) != 0)
		job.plan = worker.cache.plans[uid]
		if err == nil && !job.clipped && len(job.letter.raw) <= maxPrepared {
			job.letter.ready = &preparedLetter{}
			job.letter.prime()
		}
		return err
	})
	m.direct = job
	return job
}

type readerState struct {
	uid   uint32
	pick  uint64
	stop  chan struct{}
	other *readSpare
	retry time.Time
	file  *attachmentJob
}

func (r *readerState) interrupt() {
	if r.stop != nil {
		close(r.stop)
		r.stop = nil
	}
}
func (r *readerState) begin(pick uint64) bool {
	if pick != 0 && pick < r.pick {
		return false
	}
	r.interrupt()
	r.pick = pick
	r.stop = make(chan struct{})
	return true
}

func (m *mailbox) drainWarm() {
	for m.warmed != nil {
		select {
		case b, ok := <-m.warmed:
			if !ok {
				return
			}
			if m.cache.find(b.uid) == nil {
				m.cache.remember(b)
			}
		default:
			return
		}
	}
}

// A completed download is independent of the old click. A later click on
// that UID can join the job. Never queue one connection per click.
func (m *mailbox) waitBefore(uid uint32) <-chan struct{} {
	if m.direct != nil {
		return m.direct.task.done
	}
	if m.tail != nil && !completed(m.tail.task.done) {
		if _, ok := m.cache.page.rows[uid]; !ok {
			return m.tail.task.done
		}
	}
	if m.pending != nil && m.warmed == nil && !completed(m.pending.done) {
		return m.pending.done
	}
	return m.structureWait(uid)
}

// Called with a.Lock held. Never wait for a network read while owning the
// window. On every wake, validate the vault and selection before publishing.
func (a *app) readClick(ctx context.Context, m *mailbox, c credential, q request) (response, error) {
	stop := a.reads.stop
	var job *clickJob
	var source *mailbox
	for {
		if ctx.Err() != nil || stop != a.reads.stop {
			return fail("cancel"), nil
		}
		if a.box != m {
			return fail("cancel"), nil
		}
		if !m.selected(q) {
			return response{}, net.ErrClosed
		}
		if job != nil && completed(job.task.done) {
			if source.direct == job {
				source.direct = nil
			}
			if source != m && m.cache.page.helperPeek != job.task.done {
				// A refresh replaced the helper's page while we waited.
				// Re-check the new cache and any PEEK already in flight.
				job = nil
				continue
			}
			if job.task.err == nil {
				m.cache.rememberPlan(q.UID, job.plan)
				b := m.retain(job.letter, job.clipped)
				return m.present(b, q, job.clipped, m.cache.readOnly), nil
			}
			if source == m {
				return response{}, job.task.err
			}
			a.reads.backOff()
			job = nil // read-only helper failed, retry through the main connection
		}
		m.drainWarm()
		m.mergeStructures()
		if b := m.cache.find(q.UID); b != nil {
			return m.present(b, q, false, m.cache.readOnly), nil
		}

		// Joined reads wait only for their own literal, not the last UID.
		var first, second <-chan struct{}
		if receipt := m.seenWait(q.UID); receipt != nil {
			// Cache eviction must not race a fresh FETCH against this
			// message's own pending flag change.
			first = receipt
		} else if pending := m.firstStructureWait(q.UID); pending != nil {
			first = pending
		} else if signal := m.warmSignals[q.UID]; signal != nil && m.pending != nil && !completed(m.pending.done) {
			first, second = signal, m.pending.done
		} else {
			m.drainWarm()
			if m.cache.find(q.UID) != nil {
				continue
			}
			spare := a.reads.ready(m)
			for _, conn := range []*mailbox{m, spare} {
				if conn == nil || conn.direct == nil {
					continue
				}
				current := conn == m || m.cache.page.helperPeek == conn.direct.task.done
				if current && conn.direct.uid == q.UID && time.Since(conn.direct.started) < keepFor {
					source, job = conn, conn.direct
					break
				}
				if completed(conn.direct.task.done) {
					if current && conn.direct.uid != q.UID {
						m.keepPrevious(conn.direct)
					}
					conn.finishClick()
				}
			}
			if job == nil {
				source = m
				first = m.waitBefore(q.UID)
				// A disjoint FETCH can pipeline on the main session but its
				// literal may still be queued behind a slow prefetch. Prefer
				// an already idle helper without starting a new session.
				warming := m.warmSource == m && m.pending != nil && !completed(m.pending.done)
				if spare != nil && spare.direct == nil && (first != nil || warming) {
					source, first = spare, nil
				} else if first == nil && warming && spare == nil && a.reads.other != nil &&
					(m.warmDelay > slowWarm || time.Since(m.pending.queued) > slowWarm) {
					// A helper is already connecting. On slow links, let the
					// first available session take the click exactly once.
					// The first batch may be slow before we have a sample.
					first, second = m.pending.done, a.reads.other.ready
				} else if first != nil {
					if spare != nil {
						second = spare.direct.task.done
					} else if m.direct != nil || m.pending != nil || m.structuresPending() {
						second = a.startSpare(m, c)
					}
				}
				if first == nil {
					job = source.startClick(q.UID, m.cache.sizes[q.UID], m.cache.plans[q.UID])
					if source != m {
						m.cache.page.helperPeek = job.task.done
					}
				}
			}
			if job != nil {
				first, second = job.task.done, nil
			}
		}
		a.Unlock()
		select {
		case <-ctx.Done():
		case <-stop:
		case <-first:
		case <-second:
		}
		a.Lock()
		if a.reads.stop != stop || ctx.Err() != nil {
			return fail("cancel"), nil
		}
		if code := a.recheckBox(m, c); code != "" {
			return fail(code), nil
		}
	}
}

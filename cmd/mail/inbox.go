package main

import (
	"context"
	"errors"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

// Only the first bookmark dial and dedicated INBOX readers know which
// mailbox and access mode they need before authentication finishes.
// A missing key keeps setup, reconnects and all other dials sequential.
type inboxKey struct{}

func readerContext(ctx context.Context, folder string) context.Context {
	if folder == "INBOX" {
		return context.WithValue(ctx, inboxKey{}, true)
	}
	return ctx
}

type inboxSelection struct {
	cmd       *imapclient.SelectCommand
	at        time.Time
	readOnly  bool
	pipelined bool
}

func (m *mailbox) openInbox(readOnly, pipelined bool) {
	cmd := m.c.Select("INBOX", &imap.SelectOptions{ReadOnly: readOnly})
	m.opening = &inboxSelection{cmd: cmd, at: time.Now(), readOnly: readOnly, pipelined: pipelined}
}

var errOpeningLost = errors.New("disconnected during initial inbox selection")

func (m *mailbox) selectMailbox(name string, readOnly bool) (*imap.SelectData, error) {
	if early := m.opening; early != nil {
		m.opening = nil
		// Count only time spent waiting for a claimant. A slow server
		// reply after the page has arrived is still the current result.
		reuse := name == "INBOX" && readOnly == early.readOnly && time.Since(early.at) <= 3*time.Second
		data, err := early.cmd.Wait()
		if err != nil && early.pipelined {
			// LOGIN succeeded. Some servers reject the command sent
			// alongside it. Retry only that selection, once, in order.
			var status *imap.Error
			if !errors.As(err, &status) || (status.Type != imap.StatusResponseTypeNo && status.Type != imap.StatusResponseTypeBad) {
				return nil, errOpeningLost
			}
		} else if reuse {
			return data, err
		}
	}
	return m.c.Select(name, &imap.SelectOptions{ReadOnly: readOnly}).Wait()
}

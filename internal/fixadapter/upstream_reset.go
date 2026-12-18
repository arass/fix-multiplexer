package fixadapter

import (
	"time"

	"fix-multiplexer/internal/observability"
	"fix-multiplexer/internal/retention"
	"github.com/quickfixgo/quickfix"
)

// The upstream engine serializes Logon and disconnect callbacks. Only a
// validated reset response to a normal Logon can arm a single retry.
type upstreamReset struct {
	auto, retry, attempted bool
	awaiting, requested    bool
	store                  *guardedStore
	observer               *observability.Recorder
	now                    func() time.Time
}

func (p *upstreamReset) outgoing(m *quickfix.Message) {
	p.awaiting = true
	if p.retry {
		p.retry, p.attempted = false, true
		// QuickFIX/Go calls Reset before sending 141=Y. Give it a temporary
		// store for that Logon so a rejected attempt preserves durable history.
		if !p.store.startTrial() {
			return
		}
		m.Body.SetBool(141, true)
		p.observer.Operational("upstream automatic reset requested")
	}
	p.requested, _ = m.Body.GetBool(141)
}

func (p *upstreamReset) incoming(m *quickfix.Message, id quickfix.SessionID) quickfix.MessageRejectError {
	reset, _ := m.Body.GetBool(141)
	if !reset && !p.requested {
		if p.awaiting {
			seq, err := m.Header.GetInt(34)
			if expected := p.store.NextTargetMsgSeqNum(); err == nil && seq < expected {
				p.observer.SequenceMismatch(id.String(), 0, expected, seq, "Check sequence state with the counterparty before resetting")
			}
		}
		return nil
	}
	if reset && p.awaiting && validResetLogon(m, id, p.now()) {
		if p.requested {
			return nil
		}
		if p.auto && !p.attempted {
			p.retry = true
			p.observer.Operational("upstream signaled reset, retrying once on next connection")
		}
	}
	// RejectLogon consumes an inbound sequence number in this engine. A
	// rejected handshake must instead disconnect without advancing it.
	return quickfix.NewMessageRejectError("gateway: unagreed upstream reset", 5, nil)
}

func (p *upstreamReset) loggedOn() error {
	p.awaiting = false
	if p.auto && p.requested {
		// The engine accepted the reply and will advance the target counter
		// after OnLogon. Commit the sanitized Logon before routing is enabled.
		s := p.store
		p.observer.Operational("upstream automatic reset confirmed, previous replay history will be lost")
		if err := s.write(256, func() error {
			if s.trial == nil {
				return retention.ErrStorage
			}
			records, err := s.trial.GetMessages(1, 1)
			if err != nil || len(records) != 1 {
				return retention.ErrStorage
			}
			if err := s.MessageStore.Reset(); err != nil {
				return err
			}
			s.trial = nil
			return s.MessageStore.SaveMessageAndIncrNextSenderMsgSeqNum(1, records[0])
		}); err != nil {
			return err
		}
	}
	p.retry, p.attempted, p.requested = false, false, false
	return nil
}

func (p *upstreamReset) disconnected() {
	if p.auto && p.requested {
		p.store.discardTrial()
		p.observer.Operational("upstream automatic reset unconfirmed, verify peer state before relying on recovery")
	}
	p.awaiting, p.requested = false, false
}

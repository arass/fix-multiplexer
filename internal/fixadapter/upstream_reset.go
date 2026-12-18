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
		trial, err := quickfix.NewMemoryStoreFactory().Create(quickfix.SessionID{})
		if err != nil {
			p.store.manager.Fail()
			return
		}
		p.store.mu.Lock()
		p.store.trial = trial
		p.store.mu.Unlock()
		m.Body.SetBool(141, true)
		p.observer.Operational("upstream automatic reset requested")
	}
	p.requested, _ = m.Body.GetBool(141)
}

func (p *upstreamReset) incoming(m *quickfix.Message, id quickfix.SessionID) quickfix.MessageRejectError {
	reset, _ := m.Body.GetBool(141)
	if !reset && !p.requested {
		return nil
	}
	// FromAdmin runs before QuickFIX/Go checks identity, time and sequence.
	// Do not arm a retry from an in-session, stale or misaddressed Logon.
	begin, _ := m.Header.GetString(8)
	sender, _ := m.Header.GetString(49)
	target, _ := m.Header.GetString(56)
	seq, _ := m.Header.GetInt(34)
	stamp, err := m.Header.GetTime(52)
	age := p.now().Sub(stamp)
	dup, dupErr := m.Header.GetBool(43)
	if reset && p.awaiting && seq == 1 && m.IsMsgTypeOf("A") &&
		begin == id.BeginString && sender == id.TargetCompID && target == id.SenderCompID &&
		err == nil && age > -120*time.Second && age < 120*time.Second && !m.Header.Has(122) &&
		(!m.Header.Has(43) || (dupErr == nil && !dup)) {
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
	p.awaiting, p.attempted = false, false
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
	p.requested = false
	return nil
}

func (p *upstreamReset) disconnected() {
	if p.auto && p.requested {
		p.store.mu.Lock()
		p.store.trial = nil
		p.store.mu.Unlock()
		p.observer.Operational("upstream automatic reset unconfirmed, verify peer state before relying on recovery")
	}
	p.awaiting, p.requested = false, false
}

package fixadapter

import (
	"time"

	"fix-multiplexer/internal/observability"
	"fix-multiplexer/internal/retention"
	"github.com/quickfixgo/quickfix"
)

type upstreamLowLogon struct {
	expected int
	stamp    time.Time
}

// The upstream engine serializes incoming frames, Logon and disconnect callbacks.
// Only Logon decisions arm a retry. The diagnostic reason never affects policy.
type upstreamReset struct {
	auto, retry, attempted  bool
	awaiting, requested     bool
	implicit                bool
	unconfirmed             string
	previousLow, currentLow *upstreamLowLogon
	store                   *guardedStore
	observer                *observability.Recorder
	now                     func() time.Time
}

func (p *upstreamReset) outgoing(m *quickfix.Message) {
	// Count outgoing Logons, not disconnect notifications (there can be
	// more than one per attempt). A missing or rejected reply breaks the pair.
	p.previousLow, p.currentLow = p.currentLow, nil
	p.awaiting, p.implicit = true, false
	p.unconfirmed = "no_inbound_frame"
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
	hasFlag := m.Body.Has(141)
	reset, flagErr := m.Body.GetBool(141)
	if hasFlag && flagErr != nil {
		p.unconfirmed = "invalid_reset_flag"
		return flagErr
	}
	if !reset && !p.requested {
		if p.awaiting {
			seq, err := m.Header.GetInt(34)
			if expected := p.store.NextTargetMsgSeqNum(); err == nil && seq < expected {
				action := p.lowReply(m, id, expected, seq)
				p.observer.SequenceMismatch(id.String(), 0, expected, seq, action)
			}
		}
		return nil
	}
	seq, _ := m.Header.GetInt(34)
	switch issue := peerMessageIssue(m, id, p.now()); {
	case !p.awaiting:
		p.observer.Operational("upstream live reset Logon declined")
	case !hasFlag && !(p.auto && p.attempted && p.requested):
		p.unconfirmed = "missing_reset_flag"
	case hasFlag && !reset:
		p.unconfirmed = "reset_flag_no"
	case !m.IsMsgTypeOf("A"):
		p.unconfirmed = "invalid_reset_logon"
	case seq != 1:
		p.unconfirmed = "reset_sequence_not_one"
	case issue != "":
		p.unconfirmed = issue
	case p.requested:
		// Some peers honor our provisional reset without echoing 141. An
		// explicit expectation for our next message must agree with the reset.
		if !hasFlag && m.Body.Has(789) {
			if next, err := m.Body.GetInt(789); err != nil || next != 2 {
				p.unconfirmed = "reset_next_expected_mismatch"
				break
			}
		}
		p.implicit = !hasFlag
		p.unconfirmed = "engine_did_not_accept_logon"
		return nil
	default:
		if p.auto && !p.attempted {
			p.retry = true
			p.observer.Operational("upstream signaled reset, retrying once on next connection")
		}
	}
	// RejectLogon consumes an inbound sequence number in this engine. A
	// rejected handshake must instead disconnect without advancing it.
	return quickfix.NewMessageRejectError("gateway: unagreed upstream reset", 5, nil)
}

// FromAdmin runs before the engine checks identity, time and sequence.
// A low reply is evidence for a request, never confirmation of a reset.
func (p *upstreamReset) lowReply(m *quickfix.Message, id quickfix.SessionID, expected, seq int) string {
	const check = "Check sequence state with the counterparty before resetting"
	if !p.auto || p.attempted || p.currentLow != nil || seq <= 0 ||
		!m.IsMsgTypeOf("A") || !freshPeerMessage(m, id, p.now()) {
		return check
	}
	stamp, _ := m.Header.GetTime(52)
	if seq == 1 {
		p.retry = true
		p.observer.Operational("upstream Logon restarted at 1, requesting reset once on next connection")
		return "Waiting for a confirmed upstream reset on the next connection"
	}
	if prev := p.previousLow; prev != nil && prev.expected == expected {
		if !stamp.After(prev.stamp) {
			return check
		}
		p.retry = true
		p.observer.Operational("two consecutive low upstream Logons, requesting reset once on next connection")
		return "Waiting for a confirmed upstream reset on the next connection"
	}
	p.currentLow = &upstreamLowLogon{expected: expected, stamp: stamp}
	return "Another consecutive low Logon will trigger one upstream reset request"
}

func (p *upstreamReset) loggedOn() error {
	p.awaiting = false
	if p.auto && p.requested {
		// The engine accepted the reply and will advance the target counter
		// after OnLogon. Commit the sanitized Logon before routing is enabled.
		s := p.store
		if p.implicit {
			p.observer.Operational("upstream automatic reset confirmed without tag 141, previous replay history will be lost")
		} else {
			p.observer.Operational("upstream automatic reset confirmed, previous replay history will be lost")
		}
		if err := s.commitUpstreamReset(); err != nil {
			p.observer.OperationalError("upstream reset confirmed but durable commit failed, check store before restarting")
			return err
		}
	}
	p.retry, p.attempted, p.requested, p.implicit = false, false, false, false
	p.previousLow, p.currentLow = nil, nil
	return nil
}

// A live acknowledgement reaches the writer after the engine consumes the
// inbound Logon. On a reconnect the engine consumes it after OnLogon returns.
func (s *guardedStore) commitUpstreamReset() error {
	return s.write(256, func() error {
		if s.trial == nil || s.trial.NextSenderMsgSeqNum() != 2 {
			return retention.ErrStorage
		}
		_, live := s.trial.(*liveTrial)
		if live && s.trial.NextTargetMsgSeqNum() != 2 {
			return retention.ErrStorage
		}
		records, err := s.trial.GetMessages(1, 1)
		if err != nil || len(records) != 1 {
			return retention.ErrStorage
		}
		if err := s.MessageStore.Reset(); err != nil {
			return err
		}
		if err := s.MessageStore.SaveMessageAndIncrNextSenderMsgSeqNum(1, records[0]); err != nil {
			return err
		}
		if live {
			if err := s.MessageStore.IncrNextTargetMsgSeqNum(); err != nil {
				return err
			}
		}
		s.trial = nil
		return nil
	})
}

func (p *upstreamReset) disconnected() {
	if p.auto && p.requested {
		p.store.discardTrial()
		if p.awaiting {
			p.observer.ResetUnconfirmed(p.store.id, p.unconfirmed)
		}
	}
	p.awaiting, p.requested, p.implicit = false, false, false
}

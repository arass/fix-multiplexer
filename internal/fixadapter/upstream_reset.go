package fixadapter

import (
	"time"

	"fix-multiplexer/internal/observability"
	"fix-multiplexer/internal/retention"
	"fix-multiplexer/internal/transport"
	"github.com/quickfixgo/quickfix"
)

type upstreamLowLogon struct {
	expected, seq int
	stamp         time.Time
}

// The upstream engine serializes incoming frames, Logon and disconnect callbacks.
// Only Logon decisions arm a retry. The diagnostic reason never affects policy.
type upstreamReset struct {
	auto, retry, attempted  bool
	awaiting, requested     bool
	implicit                bool
	unconfirmed             string
	previousLow, currentLow *upstreamLowLogon
	trigger                 *upstreamLowLogon
	lastAttempt, progress   time.Time
	firstAttempt            time.Time
	attempts                int
	proof                   *upstreamProof
	pool                    *transport.Pool
	store                   *guardedStore
	observer                *observability.Recorder
	now                     func() time.Time
}

func (p *upstreamReset) outgoing(m *quickfix.Message) {
	if p.attempts == 0 {
		p.firstAttempt = p.now()
	}
	p.attempts++
	// Count outgoing Logons, not disconnect notifications (there can be
	// more than one per attempt). A missing or rejected reply breaks the pair.
	p.previousLow, p.currentLow = p.currentLow, nil
	p.awaiting, p.implicit = true, false
	p.unconfirmed = "no_inbound_frame"
	if p.retry {
		p.retry, p.attempted = false, true
		p.lastAttempt, p.progress = p.now(), time.Time{}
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
			expected := p.store.NextTargetMsgSeqNum()
			if err == nil && seq < expected {
				action := p.lowReply(m, id, expected, seq)
				p.observer.SequenceMismatch(id.String(), 0, expected, seq, action)
			} else if p.store.resetPending() {
				// Retrying until the peer's counter catches up must never expose
				// the previous session to a ResendRequest on the new connection.
				p.observer.OperationalError("upstream reset unresolved, old replay blocked, coordinate session reset")
				return quickfix.NewMessageRejectError("gateway: unresolved upstream reset", 5, nil)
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
	case issue != "":
		p.unconfirmed = issue
	case seq != 1 && (hasFlag || !p.canRecoverGap(m, seq)):
		p.unconfirmed = "reset_sequence_not_one"
	case p.requested:
		// Some peers honor our provisional reset without echoing 141. An
		// explicit expectation for our next message must agree with the reset.
		if m.Body.Has(789) {
			if next, err := m.Body.GetInt(789); err != nil || next != 2 {
				p.unconfirmed = "reset_next_expected_mismatch"
				break
			}
		}
		p.implicit = !hasFlag
		if seq > 1 {
			p.proof = &upstreamProof{logonSeq: seq}
		}
		p.unconfirmed = "engine_did_not_accept_logon"
		return nil
	default:
		stamp, _ := m.Header.GetTime(52)
		if p.auto && p.arm(upstreamLowLogon{p.store.NextTargetMsgSeqNum(), seq, stamp}) {
			p.observer.Operational("upstream signaled reset, retrying once on next connection")
		}
	}
	// RejectLogon consumes an inbound sequence number in this engine. A
	// rejected handshake must instead disconnect without advancing it.
	return quickfix.NewMessageRejectError("gateway: unagreed upstream reset", 5, nil)
}

// Fence the old history before asking the peer to change its counters. A
// dropped reply can leave the peer in the new session even if we roll back.
func (p *upstreamReset) arm(signal upstreamLowLogon) bool {
	if p.attempted && (signal.seq != 1 || p.progress.IsZero() ||
		!signal.stamp.After(p.progress) || p.now().Sub(p.lastAttempt) < time.Minute) {
		return false
	}
	if err := p.store.manager.SetResetPending(p.store.id, true); err != nil {
		p.observer.OperationalError("cannot protect upstream replay history, reset blocked")
		return false
	}
	p.trigger, p.retry = &signal, true
	p.observer.Operational("upstream reset pending, previous replay blocked until confirmed")
	return true
}

func (p *upstreamReset) canRecoverGap(m *quickfix.Message, seq int) bool {
	stamp, _ := m.Header.GetTime(52)
	return p.auto && p.requested && p.attempted && p.trigger != nil &&
		seq > p.trigger.seq && seq < p.trigger.expected && stamp.After(p.trigger.stamp)
}

// FromAdmin runs before the engine checks identity, time and sequence.
// A low reply is evidence for a request, never confirmation of a reset.
func (p *upstreamReset) lowReply(m *quickfix.Message, id quickfix.SessionID, expected, seq int) string {
	const check = "Check sequence state with the counterparty before resetting"
	if !p.auto || p.currentLow != nil || seq <= 0 ||
		!m.IsMsgTypeOf("A") || !freshPeerMessage(m, id, p.now()) {
		return check
	}
	stamp, _ := m.Header.GetTime(52)
	signal := upstreamLowLogon{expected, seq, stamp}
	if seq == 1 {
		if !p.arm(signal) {
			return check
		}
		p.observer.Operational("upstream Logon restarted at 1, requesting reset once on next connection")
		return "Waiting for a confirmed upstream reset on the next connection"
	}
	if p.attempted {
		// Only a later return to 1 after observed progress is new evidence.
		if p.trigger != nil && stamp.After(p.trigger.stamp) && stamp.After(p.progress) {
			p.progress = stamp
		}
		return check
	}
	if prev := p.previousLow; prev != nil && prev.expected == expected {
		if !stamp.After(prev.stamp) || !p.arm(signal) {
			return check
		}
		p.observer.Operational("two consecutive low upstream Logons, requesting reset once on next connection")
		return "Waiting for a confirmed upstream reset on the next connection"
	}
	p.currentLow = &signal
	return "Another consecutive low Logon will trigger one upstream reset request"
}

func (p *upstreamReset) loggedOn() error {
	p.awaiting = false
	if p.proof != nil {
		return retention.ErrStorage // only the verified heartbeat can commit this trial
	}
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
	p.clear()
	return nil
}

func (p *upstreamReset) clear() {
	if p.attempts > 1 {
		p.observer.UpstreamRecovered(p.store.id, p.attempts, p.now().Sub(p.firstAttempt))
	}
	p.attempts = 0
	p.retry, p.attempted, p.requested, p.implicit = false, false, false, false
	p.previousLow, p.currentLow, p.trigger, p.proof = nil, nil, nil, nil
	p.progress, p.lastAttempt = time.Time{}, time.Time{}
}

// A live acknowledgement reaches the writer after the engine consumes the
// inbound Logon. On a reconnect the engine consumes it after OnLogon returns.
func (s *guardedStore) commitUpstreamReset() error {
	reserve := int64(256)
	s.mu.Lock()
	if proof, ok := s.trial.(*proofStore); ok {
		reserve += proof.reserve
	}
	s.mu.Unlock()
	err := s.write(reserve, func() error {
		last := 1
		proof, verified := s.trial.(*proofStore)
		if verified {
			if proof.finish == nil {
				return retention.ErrStorage
			}
			last = 3 // sanitized Logon, engine ResendRequest and TestRequest
		}
		if s.trial == nil || s.trial.NextSenderMsgSeqNum() != last+1 {
			return retention.ErrStorage
		}
		_, live := s.trial.(*liveTrial)
		target := s.trial.NextTargetMsgSeqNum()
		if live && target != 2 {
			return retention.ErrStorage
		}
		records, err := s.trial.GetMessages(1, last)
		if err != nil || len(records) != last {
			return retention.ErrStorage
		}
		if err := s.MessageStore.Reset(); err != nil {
			return err
		}
		for i, record := range records {
			if err := s.MessageStore.SaveMessageAndIncrNextSenderMsgSeqNum(i+1, record); err != nil {
				return err
			}
		}
		if live || verified {
			if err := s.MessageStore.SetNextTargetMsgSeqNum(target); err != nil {
				return err
			}
		}
		s.trial = nil
		return nil
	})
	if err != nil {
		return err
	}
	return s.manager.SetResetPending(s.id, false)
}

func (p *upstreamReset) disconnected() {
	if p.proof != nil {
		if p.proof.timer != nil {
			if !p.proof.timer.Stop() && !p.proof.failed {
				p.unconfirmed = "sync_timeout"
			}
		}
		p.awaiting = true // emit the same single diagnostic as other failed trials
		p.proof = nil
	}
	if p.auto && p.requested {
		p.store.discardTrial()
		if p.awaiting {
			p.observer.ResetUnconfirmed(p.store.id, p.unconfirmed)
		}
	}
	p.awaiting, p.requested, p.implicit = false, false, false
}

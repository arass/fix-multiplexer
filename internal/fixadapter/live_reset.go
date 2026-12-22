package fixadapter

import (
	"bytes"
	"errors"
	"sync/atomic"
	"time"

	"fix-multiplexer/internal/transport"
	"github.com/quickfixgo/quickfix"
)

var errLiveReset = errors.New("gateway: live reset not complete")

// Only the upstream session callbacks change last, closing and resend. The writer
// handoff observes the exact acknowledgement independently of log verbosity.
type liveReset struct {
	pool    *transport.Pool
	last    time.Time
	resend  bool
	closing bool
	ack     atomic.Pointer[liveAck]
}

type liveAck struct {
	frame    []byte
	deadline *time.Timer
}

// Keep both counters and the sanitized acknowledgement provisional until
// QuickFIX consumes the Logon and hands its reply to the engine writer.
type liveTrial struct{ quickfix.MessageStore }

func (s *guardedStore) liveTrialActive() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.trial.(*liveTrial)
	return ok
}

func (a *Application) beginLiveReset(m *quickfix.Message) quickfix.MessageRejectError {
	id, p, live := a.Upstream, a.upstreamReset, a.live
	decline := func(reason string) quickfix.MessageRejectError {
		a.Observer.Operational("upstream live reset declined, " + reason)
		return quickfix.NewMessageRejectError("gateway: live reset declined", 5, nil)
	}
	stamp, _ := m.Header.GetTime(52)
	if !validResetLogon(m, id, p.now()) || !stamp.After(live.last) {
		return decline("invalid, stale or repeated request")
	}
	if live.closing || !a.Router.Ready() || a.Router.PauseUpstream() != nil {
		return decline("session unavailable")
	}
	// The engine does not expose its resend stash or signal completion of
	// an open-ended resend. Never let a stash cross a sequence boundary.
	if live.resend {
		return decline("resend requested on this connection")
	}
	if a.Pending.HasSession(id.String()) {
		return decline("application messages awaiting writer")
	}
	s := p.store
	if !s.startTrial() {
		return decline("cannot stage reset")
	}
	s.mu.Lock()
	s.trial = &liveTrial{s.trial}
	s.mu.Unlock()
	live.last = stamp
	a.Observer.Operational("upstream live reset staged, routing paused")
	return nil
}

// QuickFIX/Go initiators do not automatically acknowledge an in-session
// Logon. Queue through the engine, which supplies all framing and sequencing.
func (a *Application) acknowledgeLiveReset() {
	live := a.live
	id := a.Upstream
	m := quickfix.NewMessage()
	m.Header.SetString(35, "A")
	m.Body.SetInt(98, 0)
	m.Body.SetInt(108, heartbeatSeconds)
	m.Body.SetBool(141, true)
	timer := live.pool.CloseAfter(id.String(), 5*time.Second)
	if timer == nil || a.sendAdmin(m, id) != nil {
		if timer != nil {
			timer.Stop()
		}
		a.Observer.OperationalError("upstream live reset acknowledgement failed")
		// The unadvanced trial rejects IncrNextTargetMsgSeqNum, terminating
		// the handshake. Also close this socket if it is still bound.
		live.pool.CloseAfter(id.String(), 0)
		return
	}
	live.ack.Store(&liveAck{frame: m.Bytes(), deadline: timer})
}

func (a *Application) liveResetSent(frame []byte) {
	live := a.live
	ack := live.ack.Load()
	if ack == nil || !bytes.Equal(frame, ack.frame) || !live.ack.CompareAndSwap(ack, nil) {
		return
	}
	if !ack.deadline.Stop() {
		a.Observer.OperationalError("upstream live reset acknowledgement timed out, verify peer state")
		return
	}
	if err := a.upstreamReset.store.commitUpstreamReset(); err != nil {
		a.Stores.Fail()
		a.Observer.OperationalError("upstream live reset commit failed, inspect both stores")
		live.pool.CloseAfter(a.Upstream.String(), 0)
		return
	}
	a.Observer.Operational("upstream live reset acknowledged locally, previous replay history cleared")
	a.sessionReady(a.Upstream)
}

func (a *Application) cancelLiveReset() {
	a.live.resend, a.live.closing = false, false
	if ack := a.live.ack.Swap(nil); ack != nil {
		ack.deadline.Stop()
	}
	if s := a.upstreamReset.store; s.liveTrialActive() {
		s.discardTrial()
		a.Observer.OperationalError("upstream live reset interrupted, verify peer state before relying on replay")
	}
}

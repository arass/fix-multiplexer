package fixadapter

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"

	"github.com/quickfixgo/quickfix"
)

var errUnverifiedReset = errors.New("gateway: upstream synchronization incomplete")

// A high Logon without 141 is not a reset acknowledgement. QuickFIX/Go
// calls OnLogon before checking for a gap. Keep the engine on its temporary
// store until it closes the gap and consumes a fresh challenge response.
type upstreamProof struct {
	logonSeq int
	token    string
	timer    *time.Timer
	failed   bool
}

type proofStore struct {
	quickfix.MessageStore
	finish  func() error
	reserve int64
}

// The only new outbound messages in the trial are the engine's resend
// request and our challenge. Never stage an application message.
func (s *proofStore) save(n int, typ string, b []byte) error {
	if n != s.NextSenderMsgSeqNum() ||
		!(n == 2 && typ == "2" || n == 3 && typ == "1") {
		return errUnverifiedReset
	}
	s.reserve += int64(len(b) + 160)
	return s.SaveMessageAndIncrNextSenderMsgSeqNum(n, b)
}

func (a *Application) startUpstreamProof() {
	p := a.upstreamReset
	p.awaiting = false
	p.unconfirmed = "sync_interrupted"
	s := p.store
	s.mu.Lock()
	if s.trial == nil || s.trial.NextSenderMsgSeqNum() != 2 || s.trial.NextTargetMsgSeqNum() != 1 {
		s.mu.Unlock()
		p.abortProof("invalid_trial_state")
		return
	}
	s.trial = &proofStore{MessageStore: s.trial}
	s.mu.Unlock()
	p.proof.timer = p.pool.CloseAfter(s.id, 10*time.Second)
	if p.proof.timer == nil {
		p.abortProof("sync_transport_unavailable")
		return
	}
	p.observer.Operational("upstream reset reply has a gap, waiting for recovery and heartbeat before routing")
}

func (p *upstreamReset) abortProof(reason string) quickfix.MessageRejectError {
	if !p.proof.failed {
		p.proof.failed = true
		p.unconfirmed = reason
		p.pool.CloseAfter(p.store.id, 0)
	}
	return quickfix.NewMessageRejectError(errUnverifiedReset.Error(), 5, nil)
}

func (a *Application) verifyUpstreamProof(m *quickfix.Message) quickfix.MessageRejectError {
	p := a.upstreamReset
	proof, s := p.proof, p.store
	if proof.failed || proof.timer == nil {
		return p.abortProof("sync_inactive")
	}
	seq, err := m.Header.GetInt(34)
	if err != nil || seq != s.NextTargetMsgSeqNum() {
		return p.abortProof("sync_unexpected_sequence")
	}
	switch {
	case m.IsMsgTypeOf("4"):
		// Only accept actual gap fills, never an unsolicited hard reset.
		// QuickFIX validates and advances the temporary target counter.
		gap, _ := m.Body.GetBool(123)
		next, err := m.Body.GetInt(36)
		if !gap || err != nil || next <= seq || next > proof.logonSeq+1 || proof.token != "" {
			return p.abortProof("sync_invalid_gap_fill")
		}
		if next <= proof.logonSeq {
			return nil
		}
		var token [16]byte
		if _, err := rand.Read(token[:]); err != nil {
			return p.abortProof("sync_challenge_failed")
		}
		proof.token = hex.EncodeToString(token[:])
		challenge := quickfix.NewMessage()
		challenge.Header.SetString(35, "1")
		challenge.Body.SetString(112, proof.token)
		if a.sendAdmin(challenge, a.Upstream) != nil {
			return p.abortProof("sync_challenge_failed")
		}
		return nil
	case m.IsMsgTypeOf("2"):
		// The peer can request only messages in this new sequence stream.
		begin, err := m.Body.GetInt(7)
		end, endErr := m.Body.GetInt(16)
		if err != nil || endErr != nil || begin <= 0 || begin >= s.NextSenderMsgSeqNum() ||
			end != 0 && (end < begin || end >= s.NextSenderMsgSeqNum()) {
			return p.abortProof("sync_invalid_resend")
		}
		return nil
	case m.IsMsgTypeOf("0"):
		ref, _ := m.Body.GetString(112)
		if proof.token == "" || ref != proof.token || seq <= proof.logonSeq ||
			!freshPeerMessage(m, a.Upstream, p.now()) || !proof.timer.Stop() {
			return p.abortProof("sync_invalid_heartbeat")
		}
		// FromAdmin precedes the engine's final sequence increment. Do not
		// expose ready state until that increment is durable too.
		s.mu.Lock()
		s.trial.(*proofStore).finish = a.finishUpstreamProof
		s.mu.Unlock()
		return nil
	default:
		return p.abortProof("sync_unexpected_message")
	}
}

func (a *Application) finishUpstreamProof() error {
	p := a.upstreamReset
	if err := p.store.commitUpstreamReset(); err != nil {
		p.observer.OperationalError("upstream synchronization commit failed, check store before restarting")
		p.store.manager.Fail()
		p.abortProof("sync_commit_failed")
		return err
	}
	p.clear()
	p.observer.Operational("upstream gap recovered and heartbeat verified, previous replay history cleared")
	a.sessionReady(a.Upstream)
	return nil
}

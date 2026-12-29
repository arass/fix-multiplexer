package fixadapter

import (
	"bytes"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"fix-multiplexer/internal/observability"
	"fix-multiplexer/internal/retention"
	"github.com/quickfixgo/quickfix"
)

// guardedStore delegates all sequencing/persistence to the engine's file store.
// It enforces resource budgets, replay age and authorized reset boundaries.
type guardedStore struct {
	quickfix.MessageStore
	manager         *retention.Manager
	id              string
	window          time.Duration
	now             func() time.Time
	mu              sync.Mutex
	lifecycleReset  bool
	observer        *observability.Recorder
	trial           quickfix.MessageStore // provisional handshake, protected by mu
	recovery        clientRecovery
	connection      atomic.Uint64
	clientNumber    int       // one-based position in downstream.clients, zero for upstream
	lastClientReset time.Time // accessed only by this session's serialized Logon callbacks
}

func (s *guardedStore) startTrial() bool {
	trial, err := quickfix.NewMemoryStoreFactory().Create(quickfix.SessionID{})
	if err != nil {
		s.manager.Fail()
		return false
	}
	s.mu.Lock()
	s.trial = trial
	s.mu.Unlock()
	return true
}

func (s *guardedStore) discardTrial() {
	s.mu.Lock()
	s.trial = nil
	s.mu.Unlock()
}

func (s *guardedStore) resetPending() bool {
	state, _ := s.manager.State(s.id)
	return state.ResetPending
}

func (s *guardedStore) write(extra int64, f func() error) error {
	return s.manager.Write(s.id, extra, func() error { s.mu.Lock(); defer s.mu.Unlock(); return f() })
}

func (s *guardedStore) NextSenderMsgSeqNum() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.trial != nil {
		return s.trial.NextSenderMsgSeqNum()
	}
	return s.MessageStore.NextSenderMsgSeqNum()
}
func (s *guardedStore) NextTargetMsgSeqNum() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.trial != nil {
		return s.trial.NextTargetMsgSeqNum()
	}
	return s.MessageStore.NextTargetMsgSeqNum()
}
func (s *guardedStore) SaveMessage(n int, b []byte) error {
	stored, _, _, err := s.storageBytes(b)
	if err != nil {
		return err
	}
	return s.write(int64(len(stored)+128), func() error { return s.MessageStore.SaveMessage(n, stored) })
}
func (s *guardedStore) SaveMessageAndIncrNextSenderMsgSeqNum(n int, b []byte) error {
	stored, typ, resetLogon, err := s.storageBytes(b)
	if err != nil {
		return err
	}
	// A peer that ignores the challenge must not latch a gateway-wide disk
	// failure. Keep this bounded exchange entirely in the provisional store.
	s.mu.Lock()
	if proof, ok := s.trial.(*proofStore); ok {
		defer s.mu.Unlock()
		return proof.save(n, typ, stored)
	}
	if offer, ok := s.trial.(*offerStore); ok {
		defer s.mu.Unlock()
		return offer.save(n, stored, resetLogon)
	}
	if live, ok := s.trial.(*liveTrial); ok {
		defer s.mu.Unlock()
		if !resetLogon || n != 1 || live.NextSenderMsgSeqNum() != 1 {
			return errLiveReset
		}
		return live.SaveMessageAndIncrNextSenderMsgSeqNum(n, stored)
	}
	s.mu.Unlock()
	return s.write(int64(len(stored)+160), func() error {
		if s.trial != nil {
			// Only a single sanitized Logon may ever be staged.
			if n != 1 || s.trial.NextSenderMsgSeqNum() != 1 || !resetLogon {
				return retention.ErrStorage
			}
			if s.clientNumber == 0 {
				return s.trial.SaveMessageAndIncrNextSenderMsgSeqNum(n, stored)
			}
			// The acceptor has validated the request and is persisting its
			// acknowledgement. Commit once, before the reply goes on the wire.
			if err := s.MessageStore.Reset(); err != nil {
				return err
			}
			s.observer.ClientReset(s.id, s.clientNumber)
			s.trial = nil
		}
		return s.MessageStore.SaveMessageAndIncrNextSenderMsgSeqNum(n, stored)
	})
}

// QuickFIX/Go gap-fills administrative messages during resend. Retain only
// Logon framing and sequence metadata in its store; the original bytes still
// go to the counterparty unchanged. Application replay bytes are untouched.
func (s *guardedStore) storageBytes(b []byte) (stored []byte, typ string, resetLogon bool, err error) {
	m := quickfix.NewMessage()
	if err := quickfix.ParseMessage(m, bytes.NewBuffer(b)); err != nil {
		s.manager.Fail()
		return nil, "", false, retention.ErrStorage
	}
	typ, err = m.MsgType()
	if err != nil {
		s.manager.Fail()
		return nil, "", false, retention.ErrStorage
	}
	if typ != "A" {
		return b, typ, false, nil
	}
	out := quickfix.NewMessage()
	for _, tag := range []quickfix.Tag{8, 35, 34, 49, 56, 52} {
		value, err := m.Header.GetBytes(tag)
		if err != nil {
			s.manager.Fail()
			return nil, "", false, retention.ErrStorage
		}
		out.Header.SetBytes(tag, append([]byte(nil), value...))
	}
	reset, _ := m.Body.GetBool(141)
	seq, _ := m.Header.GetInt(34)
	return out.Bytes(), typ, reset && seq == 1, nil
}
func (s *guardedStore) IncrNextSenderMsgSeqNum() error {
	return s.write(32, s.MessageStore.IncrNextSenderMsgSeqNum)
}
func (s *guardedStore) IncrNextTargetMsgSeqNum() error {
	s.mu.Lock()
	if proof, ok := s.trial.(*proofStore); ok {
		err := proof.IncrNextTargetMsgSeqNum()
		finish := proof.finish
		s.mu.Unlock()
		if err == nil && finish != nil {
			return finish()
		}
		return err
	}
	if offer, ok := s.trial.(*offerStore); ok {
		defer s.mu.Unlock()
		return offer.consumeLogon()
	}
	if live, ok := s.trial.(*liveTrial); ok {
		defer s.mu.Unlock()
		if live.NextSenderMsgSeqNum() != 2 || live.NextTargetMsgSeqNum() != 1 {
			return errLiveReset
		}
		return live.IncrNextTargetMsgSeqNum()
	}
	s.mu.Unlock()
	return s.write(32, s.MessageStore.IncrNextTargetMsgSeqNum)
}
func (s *guardedStore) SetNextSenderMsgSeqNum(n int) error {
	return s.write(32, func() error { return s.MessageStore.SetNextSenderMsgSeqNum(n) })
}
func (s *guardedStore) SetNextTargetMsgSeqNum(n int) error {
	s.mu.Lock()
	if proof, ok := s.trial.(*proofStore); ok {
		defer s.mu.Unlock()
		return proof.SetNextTargetMsgSeqNum(n)
	}
	s.mu.Unlock()
	if s.liveTrialActive() {
		return errLiveReset
	}
	return s.write(32, func() error { return s.MessageStore.SetNextTargetMsgSeqNum(n) })
}

// QuickFIX/Go resets on receipt and again on acknowledgement. Only a
// provisional store or explicit upstream lifecycle policy permits this.
func (s *guardedStore) Reset() error {
	s.mu.Lock()
	if s.trial != nil {
		defer s.mu.Unlock()
		return s.trial.Reset()
	}
	s.mu.Unlock()
	if !s.lifecycleReset {
		return retention.ErrRetired
	}
	s.observer.Operational("upstream lifecycle reset requested, previous replay history will be lost")
	return s.write(256, s.MessageStore.Reset)
}
func (s *guardedStore) Refresh() error {
	if !s.manager.CanUse(s.id) {
		return retention.ErrStorage
	}
	if err := s.MessageStore.Refresh(); err != nil {
		s.manager.Fail()
		return retention.ErrStorage
	}
	return nil
}
func (s *guardedStore) IterateMessages(begin, end int, cb func([]byte) error) error {
	if s.liveTrialActive() {
		return errLiveReset
	}
	if !s.manager.CanUse(s.id) {
		return retention.ErrStorage
	}
	if s.clientNumber == 0 && s.resetPending() {
		// Never let the engine read the previous session on a provisional
		// connection, even when the peer requests everything from 1.
		s.mu.Lock()
		proof, ok := s.trial.(*proofStore)
		if !ok || begin < 1 || end >= proof.NextSenderMsgSeqNum() {
			s.mu.Unlock()
			return errUnverifiedReset
		}
		records, err := proof.GetMessages(begin, end)
		s.mu.Unlock()
		if err != nil {
			return err
		}
		for _, b := range records {
			if err := cb(b); err != nil {
				return err
			}
		}
		return nil
	}
	err := s.MessageStore.IterateMessages(begin, end, func(b []byte) error {
		if s.window > 0 {
			m := quickfix.NewMessage()
			if err := quickfix.ParseMessage(m, bytes.NewBuffer(b)); err != nil {
				s.manager.Fail()
				return retention.ErrStorage
			}
			if typ, e := m.MsgType(); e == nil && !isAdmin(typ) {
				stamp, e := m.Header.GetTime(52)
				if e != nil {
					s.manager.Fail()
					return retention.ErrStorage
				}
				if s.now().Sub(stamp) > s.window {
					return s.manager.Expire(s.id)
				}
			}
		}
		return cb(b)
	})
	if err != nil && !errors.Is(err, retention.ErrExpired) {
		s.manager.Fail()
		return retention.ErrStorage
	}
	return err
}
func (s *guardedStore) GetMessages(begin, end int) ([][]byte, error) {
	var out [][]byte
	err := s.IterateMessages(begin, end, func(b []byte) error { out = append(out, b); return nil })
	return out, err
}
func isAdmin(t string) bool {
	switch t {
	case "0", "1", "2", "3", "4", "5", "A":
		return true
	}
	return false
}

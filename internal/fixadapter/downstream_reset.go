package fixadapter

import (
	"crypto/rand"
	"encoding/hex"
	"time"

	"github.com/quickfixgo/quickfix"
)

const resetHint = "Restore client sequences to retain replay. Another low Logon may trigger a reset. To request one, use 141=Y and 34=1"

type lowLogon struct {
	stamp, received time.Time
	expected        int
	connection      uint64
}

// Only the QuickFIX session goroutine touches this state. A failed offer
// stays spent until a real Logon succeeds, even across transport failures.
type clientRecovery struct {
	pending   lowLogon
	attempted bool
	waiting   bool
	testID    string
	timer     *time.Timer
}

func (r *clientRecovery) stop() {
	if r.timer != nil {
		r.timer.Stop()
	}
	*r = clientRecovery{attempted: r.attempted}
}

// FromAdmin runs before QuickFIX/Go checks identity, time and sequence.
// Apply the same checks to both sides before staging a reset.
func validResetLogon(m *quickfix.Message, id quickfix.SessionID, now time.Time) bool {
	seq, _ := m.Header.GetInt(34)
	return seq == 1 && m.IsMsgTypeOf("A") && freshPeerMessage(m, id, now)
}

func freshPeerMessage(m *quickfix.Message, id quickfix.SessionID, now time.Time) bool {
	return peerMessageIssue(m, id, now) == ""
}

func peerMessageIssue(m *quickfix.Message, id quickfix.SessionID, now time.Time) string {
	begin, _ := m.Header.GetString(8)
	sender, _ := m.Header.GetString(49)
	target, _ := m.Header.GetString(56)
	stamp, err := m.Header.GetTime(52)
	age := now.Sub(stamp)
	dup, dupErr := m.Header.GetBool(43)
	switch {
	case begin != id.BeginString || sender != id.TargetCompID || target != id.SenderCompID:
		return "session_mismatch"
	case err != nil || age <= -120*time.Second || age >= 120*time.Second:
		return "invalid_sending_time"
	case m.Header.Has(122) || (m.Header.Has(43) && (dupErr != nil || dup)):
		return "replay_or_invalid_duplicate_flag"
	}
	return ""
}

// The client always initiates Logon. A low sequence alone must never
// authorize the gateway to discard history or reaccept old submissions.
func (a *Application) clientLogon(m *quickfix.Message, id quickfix.SessionID, store *guardedStore, active bool, previous lowLogon) string {
	reset, err := m.Body.GetBool(141)
	if m.Body.Has(141) && err != nil {
		return "gateway: invalid ResetSeqNumFlag"
	}
	if !reset {
		if a.downstreamReset == "true" {
			return "gateway: reset required on Logon with 141=Y and 34=1"
		}
		if store == nil || active {
			return ""
		}
		seq, e := m.Header.GetInt(34)
		expected := store.NextTargetMsgSeqNum()
		if e != nil || seq >= expected {
			return ""
		}
		action := "Restore client sequences or coordinate an offline reset"
		if a.downstreamReset == "auto" && !store.recovery.attempted && !m.Body.Has(141) &&
			seq > 0 && store.clientNumber > 0 && freshPeerMessage(m, id, store.now()) {
			if err := store.lowLogon(m, previous, seq, expected); err != "" {
				return err
			}
			if store.recovery.testID != "" {
				action = "Checking client sequence reset with TestRequest before enabling routing"
			} else if store.recovery.pending.expected != 0 {
				action = resetHint
			}
		}
		if a.Observer != nil {
			a.Observer.SequenceMismatch(id.String(), store.clientNumber, expected, seq, action)
		}
		return ""
	}
	if store == nil || store.clientNumber == 0 || active || (a.downstreamReset != "auto" && a.downstreamReset != "true") {
		return "gateway: reset not allowed for this session"
	}
	stamp, _ := m.Header.GetTime(52)
	if !validResetLogon(m, id, store.now()) || !stamp.After(store.lastClientReset) {
		return "gateway: reset requires a fresh Logon with 141=Y and 34=1"
	}
	if !store.startTrial() {
		return "gateway: store unavailable"
	}
	store.lastClientReset = stamp
	return ""
}

func (s *guardedStore) lowLogon(m *quickfix.Message, previous lowLogon, seq, expected int) string {
	stamp, _ := m.Header.GetTime(52)
	if !stamp.After(s.lastClientReset) || !stamp.After(previous.stamp) {
		return ""
	}
	now, connection := s.now(), s.connection.Load()
	if previous.expected != expected || connection != previous.connection+1 || now.Before(previous.received) || now.Sub(previous.received) > 5*time.Minute {
		s.recovery.pending = lowLogon{stamp: stamp, received: now, expected: expected, connection: connection}
		return ""
	}
	s.recovery.attempted = true
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil || !s.startTrial() {
		return "gateway: cannot stage sequence reset"
	}
	s.beginOffer(seq)
	s.lastClientReset = stamp
	s.recovery.testID = hex.EncodeToString(token[:])
	return ""
}

// QuickFIX/Go and QuickFIX/J both call OnLogon before we know whether the
// initiator honored our reset. Keep the registry offline until its first
// Heartbeat echoes this connection's unpredictable TestReqID at sequence 1.
func (a *Application) challenge(id quickfix.SessionID, s *guardedStore) {
	r := &s.recovery
	r.waiting = true
	r.timer = a.transport.CloseAfter(id.String(), 5*time.Second)
	m := quickfix.NewMessage()
	m.Header.SetString(35, "1")
	m.Body.SetString(112, r.testID)
	if r.timer == nil || a.sendAdmin(m, id) != nil {
		a.Observer.EngineError(id.String())
	}
}

func (a *Application) confirmClientReset(m *quickfix.Message, id quickfix.SessionID, s *guardedStore) quickfix.MessageRejectError {
	r := &s.recovery
	ref, _ := m.Body.GetString(112)
	seq, _ := m.Header.GetInt(34)
	if !m.IsMsgTypeOf("0") || seq != 1 || ref != r.testID || !freshPeerMessage(m, id, s.now()) ||
		r.timer == nil || !r.timer.Stop() {
		return quickfix.NewMessageRejectError("gateway: reset confirmation failed", 5, nil)
	}
	if err := s.commitOffer(); err != nil {
		a.Observer.EngineError(id.String())
		return quickfix.NewMessageRejectError("gateway: reset commit failed", 5, nil)
	}
	r.stop()
	a.sessionReady(id)
	return nil
}

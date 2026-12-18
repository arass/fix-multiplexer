package fixadapter

import (
	"time"

	"github.com/quickfixgo/quickfix"
)

const resetHint = "Restore client sequences or, if abandoning prior replay, reconnect with 141=Y and 34=1"

// FromAdmin runs before QuickFIX/Go checks identity, time and sequence.
// Apply the same checks to both sides before staging a reset.
func validResetLogon(m *quickfix.Message, id quickfix.SessionID, now time.Time) bool {
	begin, _ := m.Header.GetString(8)
	sender, _ := m.Header.GetString(49)
	target, _ := m.Header.GetString(56)
	seq, _ := m.Header.GetInt(34)
	stamp, err := m.Header.GetTime(52)
	age := now.Sub(stamp)
	dup, dupErr := m.Header.GetBool(43)
	return seq == 1 && m.IsMsgTypeOf("A") &&
		begin == id.BeginString && sender == id.TargetCompID && target == id.SenderCompID &&
		err == nil && age > -120*time.Second && age < 120*time.Second && !m.Header.Has(122) &&
		(!m.Header.Has(43) || (dupErr == nil && !dup))
}

// The client initiates the handshake. A low sequence alone must never
// authorize the gateway to discard history or reaccept old submissions.
func (a *Application) clientLogon(m *quickfix.Message, id quickfix.SessionID, store *guardedStore, active bool) string {
	reset, err := m.Body.GetBool(141)
	if m.Body.Has(141) && err != nil {
		return "gateway: invalid ResetSeqNumFlag"
	}
	if !reset {
		if a.downstreamReset == "true" {
			return "gateway: reset required on Logon with 141=Y and 34=1"
		}
		if store != nil && !active && a.Observer != nil {
			seq, e := m.Header.GetInt(34)
			if expected := store.NextTargetMsgSeqNum(); e == nil && seq < expected {
				action := "Restore client sequences or coordinate an offline reset"
				if a.downstreamReset == "auto" {
					action = resetHint
				}
				a.Observer.SequenceMismatch(id.String(), store.clientNumber, expected, seq, action)
			}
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

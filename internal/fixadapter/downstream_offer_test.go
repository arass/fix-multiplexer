package fixadapter

import (
	"bytes"
	"errors"
	"io"
	"testing"
	"time"

	"fix-multiplexer/internal/observability"
	"fix-multiplexer/internal/sessions"
	"fix-multiplexer/internal/transport"
	"github.com/quickfixgo/quickfix"
)

type recoveryFixture struct {
	t   *testing.T
	a   *Application
	s   *guardedStore
	id  quickfix.SessionID
	now *time.Time
}

func newRecoveryFixture(t *testing.T) recoveryFixture {
	s, now := testStore(t, 0)
	id := quickfix.SessionID{BeginString: "FIX.4.4", SenderCompID: "DEST", TargetCompID: "SOURCE"}
	s.clientNumber, s.observer = 1, observability.New(io.Discard)
	a := &Application{
		Registry: sessions.New(map[string]bool{id.String(): true}, s.now),
		Observer: s.observer, MaxMessageBytes: 4096, downstreamReset: "auto",
		clientStores:    map[quickfix.SessionID]*guardedStore{id: s},
		ClientPasswords: map[string]string{id.String(): "synthetic"},
	}
	if err := s.SetNextTargetMsgSeqNum(2818); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveMessageAndIncrNextSenderMsgSeqNum(1, framed("8").Bytes()); err != nil {
		t.Fatal(err)
	}
	return recoveryFixture{t, a, s, id, now}
}

func (f recoveryFixture) connect(n int, change func(*quickfix.Message)) quickfix.MessageRejectError {
	f.s.connection.Add(1)
	*f.now = f.now.Add(time.Second)
	m := framed("A")
	m.Header.SetInt(34, n)
	m.Header.SetString(52, f.now.Format("20060102-15:04:05.000"))
	m.Body.SetString(554, "synthetic")
	if change != nil {
		change(m)
	}
	return f.a.FromAdmin(m, f.id)
}

func (f recoveryFixture) expectOld() {
	f.t.Helper()
	history, err := f.s.GetMessages(1, 1)
	if err != nil || len(history) != 1 || !bytes.Equal(history[0], framed("8").Bytes()) ||
		f.s.NextTargetMsgSeqNum() != 2818 || f.s.NextSenderMsgSeqNum() != 2 || !f.s.manager.Healthy() {
		f.t.Fatal("previous session damaged", err)
	}
}

func TestConsecutiveLowLogonsOnly(t *testing.T) {
	for _, name := range []string{"auth", "corrected", "gap", "replayed", "stale", "same timestamp", "wrong id", "disabled", "explicit N", "explicit Y", "intervening invalid frame", "expired", "active", "too large"} {
		t.Run(name, func(t *testing.T) {
			f := newRecoveryFixture(t)
			if f.connect(71, nil) != nil || f.s.recovery.pending.expected != 2818 {
				t.Fatal("first mismatch did not arm next connection")
			}
			seq := 72
			switch name {
			case "corrected":
				seq = 2818
			case "gap":
				seq = 3000
			case "disabled":
				f.a.downstreamReset = "false"
			case "explicit Y":
				seq = 1
			case "intervening invalid frame":
				f.s.connection.Add(1)
			case "expired":
				*f.now = f.now.Add(5 * time.Minute)
			case "active":
				f.a.OnLogon(f.id)
			case "too large":
				f.a.MaxMessageBytes = 1
			}
			rej := f.connect(seq, func(m *quickfix.Message) {
				switch name {
				case "auth":
					m.Body.SetString(554, "wrong")
				case "replayed":
					m.Header.SetBool(43, true)
				case "stale":
					m.Header.SetString(52, "20260101-11:30:00.000")
				case "same timestamp":
					m.Header.SetString(52, "20260101-12:00:01.000")
				case "wrong id":
					m.Header.SetString(49, "OTHER")
				case "explicit N":
					m.Body.SetBool(141, false)
				case "explicit Y":
					m.Body.SetBool(141, true)
				}
			})
			if (rej != nil) != (name == "auth" || name == "too large") {
				t.Fatal("unexpected Logon rejection", rej)
			}
			if f.s.recovery.testID != "" || f.s.recovery.attempted {
				t.Fatal("unauthorized automatic reset")
			}
			if name == "explicit Y" {
				if f.s.trial == nil {
					t.Fatal("client request superseded by automatic retry")
				}
				return
			}
			if name == "corrected" || name == "gap" {
				f.a.OnLogon(f.id)
				f.a.OnLogout(f.id)
			}
			f.expectOld()
			if name == "auth" || name == "corrected" || name == "gap" || name == "stale" || name == "replayed" {
				if f.connect(73, nil) != nil || f.s.recovery.testID != "" {
					t.Fatal("stale retry survived")
				}
			}
		})
	}
}

func (f recoveryFixture) offer() *quickfix.Message {
	f.t.Helper()
	if f.connect(71, nil) != nil {
		f.t.Fatal("low Logon did not reach the engine")
	}
	logout := framed("5")
	logout.Body.SetString(58, "MsgSeqNum too low, expecting 2818 but received 71")
	f.a.ToAdmin(logout, f.id)
	if reason, _ := logout.Body.GetString(58); reason != "MsgSeqNum too low, expecting 2818 but received 71. "+resetHint {
		f.t.Fatal("missing reset warning")
	}
	if f.connect(72, nil) != nil || f.s.recovery.testID == "" {
		f.t.Fatal("reset offer missing")
	}
	reply := framed("A")
	f.a.ToAdmin(reply, f.id)
	if reset, _ := reply.Body.GetBool(141); !reset || f.s.Reset() != nil || f.s.NextTargetMsgSeqNum() != 72 {
		f.t.Fatal("expected old Logon in progress")
	}
	reply.Header.SetInt(34, 1)
	if err := f.s.SaveMessageAndIncrNextSenderMsgSeqNum(1, reply.Bytes()); err != nil {
		f.t.Fatal(err)
	}
	f.a.transport = transport.New(1, 4096, nil)
	if err := f.a.transport.Bind(f.id.String(), pooledSource(f.t, f.a.transport, nil)); err != nil {
		f.t.Fatal(err)
	}
	f.a.sendAdmin = func(msg quickfix.Messagable, id quickfix.SessionID) error {
		m := msg.ToMessage()
		ref, _ := m.Body.GetString(112)
		if id != f.id || !m.IsMsgTypeOf("1") || ref == "" || ref != f.s.recovery.testID {
			f.t.Fatal("incorrect TestRequest")
		}
		test := framed("1")
		test.Header.SetInt(34, 2)
		test.Body.SetString(112, ref)
		return f.s.SaveMessageAndIncrNextSenderMsgSeqNum(2, test.Bytes())
	}
	f.a.OnLogon(f.id)
	timer := f.s.recovery.timer
	if timer == nil || f.s.NextSenderMsgSeqNum() != 3 {
		f.t.Fatal("missing challenge")
	}
	f.t.Cleanup(func() { timer.Stop() })
	if f.s.IncrNextTargetMsgSeqNum() != nil || f.s.NextTargetMsgSeqNum() != 1 {
		f.t.Fatal("triggering Logon consumed new sequence")
	}
	heartbeat := framed("0")
	heartbeat.Header.SetInt(34, 1)
	heartbeat.Body.SetString(112, f.s.recovery.testID)
	return heartbeat
}

func TestOfferBlocksUnexpectedSends(t *testing.T) {
	f := newRecoveryFixture(t)
	f.offer()
	for _, tc := range []struct {
		n   int
		typ string
	}{{1, "A"}, {2, "1"}, {3, "2"}, {3, "8"}, {3, "A"}} {
		if err := f.s.SaveMessageAndIncrNextSenderMsgSeqNum(tc.n, framed(tc.typ).Bytes()); !errors.Is(err, errUnconfirmed) {
			t.Fatal("unverified send allowed", tc.typ, err)
		}
	}
	f.a.OnLogout(f.id)
	f.expectOld()
}

func TestAutomaticResetProof(t *testing.T) {
	for _, name := range []string{"success", "disconnected", "timeout", "wrong token", "wrong sequence", "replay", "resend", "order", "storage failure"} {
		t.Run(name, func(t *testing.T) {
			f := newRecoveryFixture(t)
			hb := f.offer()
			if state, _ := f.a.Registry.Get(f.id.String()); state.LoggedOn {
				t.Fatal("routing before proof")
			}
			switch name {
			case "timeout":
				f.s.recovery.timer.Stop()
			case "wrong token":
				hb.Body.SetString(112, "other")
			case "wrong sequence":
				hb.Header.SetInt(34, 2)
			case "replay":
				hb.Header.SetBool(43, true)
			case "resend":
				hb.Header.SetString(35, "2")
			case "storage failure":
				f.s.MessageStore = failedResetStore{f.s.MessageStore}
			}
			if name == "order" {
				if err := f.a.FromApp(framed("D"), f.id); err == nil || !err.IsBusinessReject() {
					t.Fatal("premature order missing reject")
				}
				if err := f.s.SaveMessageAndIncrNextSenderMsgSeqNum(3, framed("j").Bytes()); err != nil {
					t.Fatal(err)
				}
				if !errors.Is(f.s.IncrNextTargetMsgSeqNum(), errUnconfirmed) {
					t.Fatal("continued rejected session")
				}
			} else if name != "disconnected" {
				if (f.a.FromAdmin(hb, f.id) == nil) != (name == "success") {
					t.Fatal("incorrect proof result")
				}
			}
			if name == "success" {
				if state, _ := f.a.Registry.Get(f.id.String()); !state.LoggedOn || f.s.recovery != (clientRecovery{}) {
					t.Fatal("confirmation did not enable and clear")
				}
				if f.s.IncrNextTargetMsgSeqNum() != nil || f.s.NextTargetMsgSeqNum() != 2 || f.s.NextSenderMsgSeqNum() != 3 {
					t.Fatal("incorrect confirmed counters")
				}
				f.a.OnLogout(f.id)
				if f.connect(2, nil) != nil || f.s.trial != nil {
					t.Fatal("unnecessary reset after success")
				}
				return
			}
			f.a.OnLogout(f.id)
			if name == "storage failure" {
				if f.s.manager.Healthy() {
					t.Fatal("commit failure ignored")
				}
				return
			}
			f.expectOld()
			for i := 0; i < 3; i++ {
				if f.connect(73+i, nil) != nil || f.s.trial != nil {
					t.Fatal("retry loop")
				}
			}
			if f.connect(2818, nil) != nil {
				t.Fatal("corrected logon failed")
			}
			f.a.OnLogon(f.id)
			f.a.OnLogout(f.id)
			f.offer()
		})
	}
}

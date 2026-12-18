package fixadapter

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"fix-multiplexer/internal/config"
	"fix-multiplexer/internal/observability"
	"github.com/quickfixgo/quickfix"
)

type failedResetStore struct{ quickfix.MessageStore }

func (failedResetStore) Reset() error { return errors.New("synthetic store failure") }

func TestResetCommitFailureBlocksRouting(t *testing.T) {
	c := runtimeConfig(t)
	r, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Stop()
	a := r.Application
	p := a.upstreamReset
	p.retry = true
	p.store.MessageStore = failedResetStore{p.store.MessageStore}
	m := framed("A")
	m.Body.SetInt(98, 0)
	m.Body.SetInt(108, 30)
	a.ToAdmin(m, a.Upstream)
	m.Header.SetInt(34, 1)
	if err := p.store.Reset(); err != nil {
		t.Fatal(err)
	}
	if err := p.store.SaveMessageAndIncrNextSenderMsgSeqNum(1, m.Bytes()); err != nil {
		t.Fatal(err)
	}
	m.Header.SetString(49, a.Upstream.TargetCompID)
	m.Header.SetString(56, a.Upstream.SenderCompID)
	m.Header.SetString(52, time.Now().UTC().Format("20060102-15:04:05.000"))
	if err := a.FromAdmin(parseAdminFrame(t, m), a.Upstream); err != nil {
		t.Fatal(err)
	}
	a.OnLogon(a.Upstream)
	if r.Router.Ready() || r.Stores.Healthy() || r.Observer.EngineErrors.Load() == 0 {
		t.Fatal("failed reset enabled routing or hid failure")
	}
	a.OnLogout(a.Upstream)
}

func TestLifecycleResetIsScopedToUpstream(t *testing.T) {
	c := runtimeConfig(t)
	c.Upstream.ResetOnLogon = "false"
	c.Upstream.ResetOnLogout = true
	r, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Stop()
	for _, store := range r.stores {
		s := store.(*guardedStore)
		if err := s.SetNextSenderMsgSeqNum(15); err != nil {
			t.Fatal(err)
		}
		err := s.Reset()
		if s.id == r.Application.Upstream.String() {
			if err != nil || s.NextSenderMsgSeqNum() != 1 {
				t.Fatal("upstream reset failed", err)
			}
		} else if err == nil || s.NextSenderMsgSeqNum() != 15 {
			t.Fatal("downstream history changed")
		}
	}
}

func TestResetSettingsOnlyAffectUpstream(t *testing.T) {
	for _, mode := range []config.LogonReset{"false", "true", "auto"} {
		c := runtimeConfig(t)
		c.Upstream.ResetOnLogon = mode
		c.Upstream.ResetOnLogout = mode == "false"
		c.Upstream.ResetOnDisconnect = mode == "true"
		up, down, err := Settings(c)
		if err != nil {
			t.Fatal(err)
		}
		for key, want := range map[string]bool{"ResetOnLogon": mode == "true", "ResetOnLogout": c.Upstream.ResetOnLogout, "ResetOnDisconnect": c.Upstream.ResetOnDisconnect} {
			got, err := up.GlobalSettings().BoolSetting(key)
			if got != want || err != nil {
				t.Fatal(key, mode, got, err)
			}
			if got, err = down.GlobalSettings().BoolSetting(key); got || err != nil {
				t.Fatal("downstream reset", key, err)
			}
		}
	}
}

func TestAutoResetHandshake(t *testing.T) {
	id := quickfix.SessionID{BeginString: "FIX.4.4", SenderCompID: "DEST", TargetCompID: "SOURCE"}
	for _, tc := range []struct {
		name   string
		change func(*quickfix.Message)
	}{
		{"confirm", nil}, {"lost", nil}, {"declined", nil}, {"disabled", nil}, {"active", nil},
		{"wrong session", func(m *quickfix.Message) { m.Header.SetString(49, "OTHER") }},
		{"stale", func(m *quickfix.Message) { m.Header.SetString(52, "20251231-11:59:00.000") }},
		{"replayed", func(m *quickfix.Message) { m.Header.SetBool(43, true) }},
		{"wrong sequence", func(m *quickfix.Message) { m.Header.SetInt(34, 77) }},
		{"ordinary mismatch", func(m *quickfix.Message) { m.Body.Remove(141) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, now := testStore(t, 0)
			var logs bytes.Buffer
			p := &upstreamReset{auto: tc.name != "disabled", store: s, observer: observability.New(&logs), now: func() time.Time { return *now }}
			old := framed("D").Bytes()
			if err := s.SaveMessageAndIncrNextSenderMsgSeqNum(1, old); err != nil {
				t.Fatal(err)
			}
			if err := s.SetNextTargetMsgSeqNum(91); err != nil {
				t.Fatal(err)
			}
			first := framed("A")
			p.outgoing(first)
			if first.Body.Has(141) {
				t.Fatal("first attempt requested reset")
			}
			if tc.name == "active" {
				if err := p.loggedOn(); err != nil {
					t.Fatal(err)
				}
			}
			response := framed("A")
			response.Header.SetInt(34, 1)
			response.Body.SetBool(141, true)
			if tc.change != nil {
				tc.change(response)
			}
			if (p.incoming(response, id) == nil) != (tc.name == "ordinary mismatch") {
				t.Fatal("wrong initial Logon decision")
			}
			p.disconnected()
			next := framed("A")
			p.outgoing(next)
			want := tc.name == "confirm" || tc.name == "lost" || tc.name == "declined"
			if next.Body.Has(141) != want {
				t.Fatal("incorrect reset retry")
			}
			if want {
				if err := s.Reset(); err != nil {
					t.Fatal(err)
				}
				next.Header.SetInt(34, s.NextSenderMsgSeqNum())
				next.Body.SetString(554, "synthetic-secret")
				if err := s.SaveMessageAndIncrNextSenderMsgSeqNum(1, next.Bytes()); err != nil {
					t.Fatal(err)
				}
				if s.NextTargetMsgSeqNum() != 1 || s.NextSenderMsgSeqNum() != 2 {
					t.Fatal("wrong provisional counters")
				}
				if tc.name == "confirm" {
					if p.incoming(response, id) != nil || p.loggedOn() != nil {
						t.Fatal("confirmation failed")
					}
					records, err := s.GetMessages(1, 1)
					if err != nil || len(records) != 1 || bytes.Equal(records[0], old) || bytes.Contains(records[0], []byte("synthetic-secret")) || s.NextTargetMsgSeqNum() != 1 {
						t.Fatal("incorrect confirmed history")
					}
					return
				}
				if tc.name == "declined" {
					response.Body.Remove(141)
					if p.incoming(response, id) == nil {
						t.Fatal("accepted without confirmation")
					}
				}
				p.disconnected()
				p.outgoing(framed("A"))
				response.Body.SetBool(141, true)
				if p.incoming(response, id) == nil || p.retry {
					t.Fatal("repeated reset loop")
				}
			}
			records, err := s.GetMessages(1, 1)
			if err != nil || len(records) != 1 || !bytes.Equal(records[0], old) || s.NextTargetMsgSeqNum() != 91 || s.NextSenderMsgSeqNum() != 2 || bytes.Contains(logs.Bytes(), []byte("synthetic-secret")) {
				t.Fatal("previous history lost or credential logged")
			}
		})
	}
}

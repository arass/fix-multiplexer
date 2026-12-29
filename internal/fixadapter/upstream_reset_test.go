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

func TestUnexpectedOneRequiresFreshPeerLogon(t *testing.T) {
	id := quickfix.SessionID{BeginString: "FIX.4.4", SenderCompID: "DEST", TargetCompID: "SOURCE"}
	for _, name := range []string{"expected", "disabled", "stale", "replay", "wrong peer", "active", "spent", "wrong type"} {
		t.Run(name, func(t *testing.T) {
			store, now := testStore(t, 0)
			if name != "expected" {
				if err := store.SetNextTargetMsgSeqNum(9); err != nil {
					t.Fatal(err)
				}
			}
			var logs bytes.Buffer
			p := &upstreamReset{auto: name != "disabled", attempted: name == "spent", store: store, observer: observability.New(&logs), now: func() time.Time { return *now }}
			p.outgoing(framed("A"))
			reply := framed("A")
			reply.Header.SetInt(34, 1)
			switch name {
			case "stale":
				*now = now.Add(3 * time.Minute)
			case "replay":
				reply.Header.SetBool(43, true)
			case "wrong peer":
				reply.Header.SetString(49, "OTHER")
			case "active":
				if err := p.loggedOn(); err != nil {
					t.Fatal(err)
				}
			case "wrong type":
				reply.Header.SetString(35, "5")
			}
			if p.incoming(reply, id) != nil || p.retry || p.currentLow != nil {
				t.Fatal("ineligible sequence 1 armed recovery")
			}
		})
	}
}

func TestUpstreamLowLogonPair(t *testing.T) {
	id := quickfix.SessionID{BeginString: "FIX.4.4", SenderCompID: "DEST", TargetCompID: "SOURCE"}
	for _, tc := range []struct {
		name string
		want bool
	}{
		{"ordinary", true}, {"normal flag N", true}, {"second at one", true},
		{"disabled", false}, {"lost connection", false}, {"wrong session", false},
		{"replay", false}, {"original time", false}, {"stale", false},
		{"same timestamp", false}, {"zero", false}, {"target changed", false},
		{"gap", false}, {"success", false}, {"logout", false}, {"invalid flag", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, now := testStore(t, 0)
			if err := store.SetNextTargetMsgSeqNum(4176); err != nil {
				t.Fatal(err)
			}
			var logs bytes.Buffer
			p := upstreamReset{auto: tc.name != "disabled", store: store, observer: observability.New(&logs), now: func() time.Time { return *now }}
			p.outgoing(framed("A"))
			first := framed("A")
			first.Header.SetInt(34, 2)
			if tc.name == "normal flag N" {
				first.Body.SetBool(141, false)
			}
			if p.incoming(first, id) != nil || p.retry {
				t.Fatal("first low reply armed a reset")
			}
			p.disconnected()
			p.disconnected() // duplicate notification for the same failed attempt
			if tc.name == "lost connection" {
				p.outgoing(framed("A"))
				p.disconnected()
			}
			p.outgoing(framed("A"))
			second := framed("A")
			second.Header.SetInt(34, 4)
			second.Header.SetString(52, "20260101-12:00:01.000")
			switch tc.name {
			case "normal flag N":
				second.Body.SetBool(141, false)
			case "second at one":
				second.Header.SetInt(34, 1)
			case "wrong session":
				second.Header.SetString(49, "OTHER")
			case "replay":
				second.Header.SetBool(43, true)
			case "original time":
				second.Header.SetString(122, "20260101-12:00:00.000")
			case "stale":
				*now = now.Add(5 * time.Minute)
			case "same timestamp":
				second.Header.SetString(52, "20260101-12:00:00.000")
			case "zero":
				second.Header.SetInt(34, 0)
			case "target changed":
				if err := store.SetNextTargetMsgSeqNum(4177); err != nil {
					t.Fatal(err)
				}
			case "gap":
				second.Header.SetInt(34, 4177)
			case "success":
				second.Header.SetInt(34, 4176)
			case "logout":
				second.Header.SetString(35, "5")
			case "invalid flag":
				second.Body.SetString(141, "?")
			}
			if err := p.incoming(second, id); (err != nil) != (tc.name == "invalid flag") {
				t.Fatalf("unexpected Logon decision: %v", err)
			}
			if tc.name == "success" {
				if err := p.loggedOn(); err != nil {
					t.Fatal(err)
				}
			}
			p.disconnected()
			next := framed("A")
			p.outgoing(next)
			flag, _ := next.Body.GetBool(141)
			if flag != tc.want || p.retry || p.attempted != tc.want {
				t.Fatalf("reset request=%t, want %t", flag, tc.want)
			}
		})
	}
}

func TestLowLogonRetryRequiresFreshRestart(t *testing.T) {
	id := quickfix.SessionID{BeginString: "FIX.4.4", SenderCompID: "DEST", TargetCompID: "SOURCE"}
	store, now := testStore(t, 0)
	old := framed("D").Bytes()
	if err := store.SaveMessageAndIncrNextSenderMsgSeqNum(1, old); err != nil {
		t.Fatal(err)
	}
	if err := store.SetNextTargetMsgSeqNum(4176); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	p := upstreamReset{auto: true, store: store, observer: observability.New(&logs), now: func() time.Time { return *now }}
	ordinary := func(seq int, wantRetry bool) {
		t.Helper()
		*now = now.Add(time.Second)
		out := framed("A")
		p.outgoing(out)
		reply := framed("A")
		reply.Header.SetInt(34, seq)
		reply.Header.SetString(52, now.Format("20060102-15:04:05.000"))
		rejected := p.incoming(reply, id) != nil
		if out.Body.Has(141) || rejected != (seq == 4176) || p.retry != wantRetry {
			t.Fatalf("wrong retry state at %d", seq)
		}
		p.disconnected()
	}
	ordinary(2532, false)
	ordinary(2535, true)
	p.outgoing(framed("A"))
	refusal := framed("A")
	refusal.Header.SetInt(34, 1)
	refusal.Body.SetBool(141, false)
	if !p.requested || p.incoming(refusal, id) == nil {
		t.Fatal("accepted unconfirmed reset")
	}
	p.disconnected()
	if _, err := store.GetMessages(1, 1); !errors.Is(err, errUnverifiedReset) {
		t.Fatal("old history eligible for replay after refusal")
	}
	records, err := store.MessageStore.GetMessages(1, 1)
	if err != nil || len(records) != 1 || !bytes.Equal(records[0], old) || store.NextTargetMsgSeqNum() != 4176 || store.NextSenderMsgSeqNum() != 2 {
		t.Fatal("refusal lost durable history")
	}
	ordinary(1, false)
	ordinary(2541, false)
	ordinary(4176, false)
	ordinary(1, false) // still inside the cooldown
	*now = now.Add(time.Minute)
	ordinary(3, false)
	ordinary(6, false)
	ordinary(1, true)
}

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

func TestImplicitResetReplyRequiresValidAutomaticHandshake(t *testing.T) {
	id := quickfix.SessionID{BeginString: "FIX.4.4", SenderCompID: "DEST", TargetCompID: "SOURCE"}
	for _, tc := range []struct {
		name string
		want string
	}{
		{"matching next number", ""},
		{"forced", "missing_reset_flag"},
		{"wrong sequence", "reset_sequence_not_one"},
		{"wrong session", "session_mismatch"},
		{"stale", "invalid_sending_time"},
		{"replay", "replay_or_invalid_duplicate_flag"},
		{"original time", "replay_or_invalid_duplicate_flag"},
		{"wrong type", "invalid_reset_logon"},
		{"invalid next number", "reset_next_expected_mismatch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, now := testStore(t, 0)
			if err := s.SetNextTargetMsgSeqNum(91); err != nil {
				t.Fatal(err)
			}
			var logs bytes.Buffer
			auto := tc.name != "forced"
			p := upstreamReset{auto: auto, retry: auto, store: s, observer: observability.New(&logs), now: func() time.Time { return *now }}
			request := framed("A")
			if !auto {
				request.Body.SetBool(141, true)
			}
			p.outgoing(request)
			reply := framed("A")
			reply.Header.SetInt(34, 1)
			switch tc.name {
			case "matching next number":
				reply.Body.SetInt(789, 2)
			case "invalid next number":
				reply.Body.SetString(789, "?")
			case "wrong sequence":
				reply.Header.SetInt(34, 2)
			case "wrong session":
				reply.Header.SetString(49, "OTHER")
			case "stale":
				*now = now.Add(3 * time.Minute)
			case "replay":
				reply.Header.SetBool(43, true)
			case "original time":
				reply.Header.SetString(122, "20260101-12:00:00.000")
			case "wrong type":
				reply.Header.SetString(35, "5")
			}
			err := p.incoming(reply, id)
			if (err == nil) != (tc.want == "") || err != nil && p.unconfirmed != tc.want {
				t.Fatalf("reply decision %v, reason %s", err, p.unconfirmed)
			}
			// Even a valid reply must wait for the engine's OnLogon callback.
			p.disconnected()
			if s.NextTargetMsgSeqNum() != 91 || p.implicit || p.retry || p.requested || p.awaiting {
				t.Fatal("interrupted handshake changed history or leaked confirmation state")
			}
		})
	}
}

func TestAutoResetHandshake(t *testing.T) {
	id := quickfix.SessionID{BeginString: "FIX.4.4", SenderCompID: "DEST", TargetCompID: "SOURCE"}
	for _, tc := range []struct {
		name   string
		change func(*quickfix.Message)
	}{
		{"confirm", nil}, {"implicit", nil}, {"lost", nil}, {"declined", nil}, {"disabled", nil}, {"active", nil},
		{"wrong session", func(m *quickfix.Message) { m.Header.SetString(49, "OTHER") }},
		{"stale", func(m *quickfix.Message) { m.Header.SetString(52, "20251231-11:59:00.000") }},
		{"replayed", func(m *quickfix.Message) { m.Header.SetBool(43, true) }},
		{"wrong sequence", func(m *quickfix.Message) { m.Header.SetInt(34, 77) }},
		{"ordinary mismatch", func(m *quickfix.Message) { m.Body.Remove(141) }},
		{"flag N", func(m *quickfix.Message) { m.Body.SetBool(141, false) }},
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
			ordinary := tc.name == "ordinary mismatch" || tc.name == "flag N"
			if (p.incoming(response, id) == nil) != ordinary {
				t.Fatal("wrong initial Logon decision")
			}
			p.disconnected()
			next := framed("A")
			p.outgoing(next)
			want := tc.name == "confirm" || tc.name == "implicit" || tc.name == "lost" || tc.name == "declined" || ordinary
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
				if tc.name == "implicit" {
					response.Body.Remove(141)
				}
				if tc.name == "confirm" || tc.name == "implicit" {
					if p.incoming(response, id) != nil || p.loggedOn() != nil {
						t.Fatal("confirmation failed")
					}
					if p.retry || p.attempted || p.requested || p.awaiting || p.implicit {
						t.Fatal("successful reset left retry state armed")
					}
					records, err := s.GetMessages(1, 1)
					if err != nil || len(records) != 1 || bytes.Equal(records[0], old) || bytes.Contains(records[0], []byte("synthetic-secret")) || s.NextTargetMsgSeqNum() != 1 {
						t.Fatal("incorrect confirmed history")
					}
					return
				}
				if tc.name == "declined" {
					response.Body.SetBool(141, false)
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
			if want {
				if _, err := s.GetMessages(1, 1); !errors.Is(err, errUnverifiedReset) {
					t.Fatal("unverified history available to the replay engine")
				}
			}
			records, err := s.MessageStore.GetMessages(1, 1)
			if err != nil || len(records) != 1 || !bytes.Equal(records[0], old) || s.NextTargetMsgSeqNum() != 91 || s.NextSenderMsgSeqNum() != 2 || bytes.Contains(logs.Bytes(), []byte("synthetic-secret")) {
				t.Fatal("previous history lost or credential logged")
			}
		})
	}
}

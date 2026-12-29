package fixadapter

import (
	"bytes"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"fix-multiplexer/internal/config"
	"fix-multiplexer/internal/observability"
	"fix-multiplexer/internal/sessions"
	"fix-multiplexer/internal/transport"
	"github.com/quickfixgo/quickfix"
)

func TestProvisionalUpstreamRecovery(t *testing.T) {
	for _, name := range []string{
		"verified", "commit failure", "refusal", "conflicting 789", "old target", "replayed Logon",
		"invalid gap", "hard reset", "wrong sequence", "application", "Logout", "send failed",
		"stale heartbeat", "replayed heartbeat", "wrong heartbeat", "invalid resend", "timeout", "disconnect",
	} {
		t.Run(name, func(t *testing.T) {
			s, now := testStore(t, 0)
			if err := s.SaveMessage(2, framed("D").Bytes()); err != nil {
				t.Fatal(err)
			}
			if s.SetNextSenderMsgSeqNum(55) != nil || s.SetNextTargetMsgSeqNum(91) != nil {
				t.Fatal("seed store")
			}
			id := quickfix.SessionID{BeginString: "FIX.4.4", SenderCompID: "DEST", TargetCompID: "SOURCE"}
			var logs bytes.Buffer
			p := &upstreamReset{auto: true, store: s, observer: observability.New(&logs), now: s.now, pool: transport.New(1, 4096, nil)}
			local, peer := net.Pipe()
			defer peer.Close()
			defer p.pool.CloseAll()
			conn, err := p.pool.Add(local)
			if err != nil || p.pool.Bind(s.id, conn) != nil {
				t.Fatal("bind trial connection")
			}
			a := Application{Upstream: id, upstreamReset: p, MaxMessageBytes: 4096, Observer: p.observer,
				Registry: sessions.New(map[string]bool{id.String(): true}, s.now)}
			var token string
			a.sendAdmin = func(msg quickfix.Messagable, _ quickfix.SessionID) error {
				if name == "send failed" {
					return errors.New("test failure")
				}
				token, _ = msg.ToMessage().Body.GetString(112)
				test := framed("1")
				test.Header.SetInt(34, 3)
				test.Body.SetString(112, token)
				return s.SaveMessageAndIncrNextSenderMsgSeqNum(3, test.Bytes())
			}
			defer func() {
				p.disconnected()
				state, _ := a.Registry.Get(id.String())
				if name == "verified" {
					if !state.LoggedOn || s.resetPending() || p.attempted || s.NextSenderMsgSeqNum() != 4 || s.NextTargetMsgSeqNum() != 6 {
						t.Fatal("verified counters or readiness lost")
					}
					return
				}
				if state.LoggedOn || !s.resetPending() || s.NextSenderMsgSeqNum() != 55 || s.NextTargetMsgSeqNum() != 91 {
					t.Fatal("failed proof advanced old session or enabled routing")
				}
				if _, err := s.GetMessages(1, 55); err == nil || a.ToApp(framed("D"), id) == nil {
					t.Fatal("old application history available after failure")
				}
				if name == "commit failure" {
					if s.manager.Healthy() {
						t.Fatal("store failure not latched")
					}
				} else if !s.manager.Healthy() {
					t.Fatal("bad peer caused storage failure")
				}
			}()
			frame := func(typ string, seq int) *quickfix.Message {
				m := framed(typ)
				m.Header.SetInt(34, seq)
				m.Header.SetString(52, now.Format("20060102-15:04:05.000"))
				return m
			}
			p.outgoing(framed("A"))
			if p.incoming(frame("A", 1), id) != nil || !p.retry {
				t.Fatal("missed restart")
			}
			p.disconnected()
			*now = now.Add(time.Second)
			request := frame("A", 1)
			p.outgoing(request)
			if s.Reset() != nil || s.SaveMessageAndIncrNextSenderMsgSeqNum(1, request.Bytes()) != nil {
				t.Fatal("trial Logon")
			}
			reply := frame("A", 4)
			switch name {
			case "refusal":
				reply.Body.SetBool(141, false)
			case "conflicting 789":
				reply.Body.SetInt(789, 55)
			case "old target":
				reply.Header.SetInt(34, 91)
			case "replayed Logon":
				reply.Header.SetBool(43, true)
			default:
				reply.Body.SetInt(789, 2)
			}
			rejected := p.incoming(reply, id) != nil
			if name == "refusal" || name == "conflicting 789" || name == "old target" || name == "replayed Logon" {
				if !rejected || p.proof != nil {
					t.Fatal("ineligible recovery")
				}
				return
			}
			if rejected {
				t.Fatal("declined provisional recovery")
			}
			a.OnLogon(id)
			if s.SaveMessageAndIncrNextSenderMsgSeqNum(2, framed("D").Bytes()) == nil {
				t.Fatal("staged a business message")
			}
			if err := s.SaveMessageAndIncrNextSenderMsgSeqNum(2, frame("2", 2).Bytes()); err != nil {
				t.Fatal(err)
			}
			if name == "disconnect" {
				return
			}
			if name == "timeout" {
				p.proof.timer.Stop()
				p.disconnected()
				if !strings.Contains(logs.String(), "sync_timeout") {
					t.Fatal("missing timeout reason")
				}
				return
			}
			if name == "application" {
				if a.FromApp(frame("8", 1), id) == nil {
					t.Fatal("unverified application routed")
				}
				return
			}
			gap := frame("4", 1)
			gap.Body.SetBool(123, true)
			gap.Body.SetInt(36, 5)
			switch name {
			case "invalid gap":
				gap.Body.SetInt(36, 92)
			case "hard reset":
				gap.Body.SetBool(123, false)
			case "wrong sequence":
				gap.Header.SetInt(34, 2)
			case "Logout":
				gap = frame("5", 1)
			case "invalid resend":
				gap = frame("2", 1)
			}
			rejected = a.FromAdmin(gap, id) != nil
			switch name {
			case "invalid gap", "hard reset", "wrong sequence", "Logout", "invalid resend", "send failed":
				if !rejected {
					t.Fatal("unsafe recovery continued")
				}
				return
			}
			if rejected || token == "" || s.SetNextTargetMsgSeqNum(5) != nil {
				t.Fatal("gap recovery")
			}
			req := frame("2", 5)
			req.Body.SetInt(7, 2)
			req.Body.SetInt(16, 0)
			if a.FromAdmin(req, id) != nil {
				t.Fatal("valid resend denied")
			}
			records, err := s.GetMessages(2, 3)
			if err != nil || len(records) != 2 || !diagnosticMessage(records[0]).IsMsgTypeOf("2") || !diagnosticMessage(records[1]).IsMsgTypeOf("1") {
				t.Fatal("replay not isolated")
			}
			hb := frame("0", 5)
			hb.Body.SetString(112, token)
			switch name {
			case "wrong heartbeat":
				hb.Body.SetString(112, "different")
			case "stale heartbeat":
				*now = now.Add(time.Hour)
			case "replayed heartbeat":
				hb.Header.SetBool(43, true)
			case "commit failure":
				s.MessageStore = failedResetStore{s.MessageStore}
			}
			rejected = a.FromAdmin(hb, id) != nil
			if name != "verified" && name != "commit failure" {
				if !rejected {
					t.Fatal("accepted invalid heartbeat")
				}
				return
			}
			state, _ := a.Registry.Get(id.String())
			if rejected || state.LoggedOn || !s.resetPending() {
				t.Fatal("premature commit")
			}
			if err := s.IncrNextTargetMsgSeqNum(); (err != nil) != (name == "commit failure") {
				t.Fatal("wrong commit result")
			}
		})
	}
}

func TestUpstreamHoldAcrossRestart(t *testing.T) {
	c := runtimeConfig(t)
	r, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Stop()
	id := r.Application.Upstream
	p := r.Application.upstreamReset
	s := p.store
	if s.SaveMessageAndIncrNextSenderMsgSeqNum(1, framed("D").Bytes()) != nil || s.SetNextTargetMsgSeqNum(91) != nil {
		t.Fatal("cannot seed prior session")
	}
	reply := framed("A")
	reply.Header.SetString(49, id.TargetCompID)
	reply.Header.SetString(56, id.SenderCompID)
	reply.Header.SetString(52, time.Now().UTC().Format("20060102-15:04:05.000"))
	reply.Header.SetInt(34, 1)
	p.outgoing(framed("A"))
	if p.incoming(reply, id) != nil || !p.retry {
		t.Fatal("missing restart signal")
	}
	p.disconnected()
	p.outgoing(framed("A"))
	p.disconnected() // response lost after the peer may have reset
	if err := r.Stop(); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []config.LogonReset{"true", "false"} {
		changed := c
		changed.Upstream.ResetOnLogon = mode
		if other, err := New(changed); err == nil {
			other.Stop()
			t.Fatal("policy change bypassed unresolved recovery")
		} else if !strings.Contains(err.Error(), "unresolved upstream reset") {
			t.Fatal(err)
		}
	}
	var logs bytes.Buffer
	restarted, err := New(c, observability.New(&logs))
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Stop()
	p = restarted.Application.upstreamReset
	s = p.store
	if !strings.Contains(logs.String(), "unresolved upstream reset restored") || !s.resetPending() {
		t.Fatal("lost pending marker")
	}
	p.outgoing(framed("A"))
	reply.Header.SetInt(34, 91)
	if p.incoming(reply, id) == nil {
		t.Fatal("a matching counter cannot identify the session")
	}
	if _, err := s.GetMessages(1, 1); !errors.Is(err, errUnverifiedReset) {
		t.Fatal("old order available for unsolicited replay")
	}
	if old, err := s.MessageStore.GetMessages(1, 1); err != nil || len(old) != 1 {
		t.Fatal("old order unavailable for reconciliation")
	}
}

func TestReplayMetadataRespectsRedaction(t *testing.T) {
	for _, tc := range []struct {
		tag        quickfix.Tag
		dup, stamp bool
	}{{0, true, true}, {43, false, false}, {122, true, false}} {
		var logs bytes.Buffer
		a := Application{Observer: observability.New(&logs), redact: map[quickfix.Tag]bool{tc.tag: true}}
		m := framed("D")
		m.Header.SetBool(43, true)
		m.Header.SetString(122, "20260101-11:00:00.000")
		m.Body.SetString(11, "hidden-order")
		a.record(m, quickfix.SessionID{}, "outbound", "prepared")
		if strings.Contains(logs.String(), "possible_duplicate") != tc.dup || strings.Contains(logs.String(), "original_sending_time") != tc.stamp || strings.Contains(logs.String(), "hidden-order") {
			t.Fatalf("replay log ignored redaction for tag %d", tc.tag)
		}
	}
}

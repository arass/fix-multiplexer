package fixadapter

import (
	"bytes"
	"errors"
	"net"
	"testing"
	"time"

	"fix-multiplexer/internal/observability"
	"github.com/quickfixgo/quickfix"
)

func TestLiveResetSafeguards(t *testing.T) {
	for _, name := range []string{"success", "interrupted", "send failure", "commit failure", "timeout", "pending", "resend", "closing", "offline", "stale", "duplicate", "wrong peer", "wrong sequence", "replayed", "no flag"} {
		t.Run(name, func(t *testing.T) {
			c := runtimeConfig(t)
			c.Upstream.AllowLiveReset = true
			var logs bytes.Buffer
			r, err := New(c, observability.New(&logs))
			if err != nil {
				t.Fatal(err)
			}
			defer r.Stop()
			a := r.Application
			id, s := a.Upstream, a.upstreamReset.store
			a.Username, a.Password = "synthetic-user", "synthetic-password"
			clock := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
			a.upstreamReset.now = func() time.Time { return clock }
			if name != "offline" {
				a.OnLogon(id)
			}
			var downstream quickfix.SessionID
			for client := range a.clientStores {
				downstream = client
			}
			a.OnLogon(downstream)
			before, _ := r.Registry.Get(downstream.String())
			defer func() {
				after, _ := r.Registry.Get(downstream.String())
				if before != after || !after.LoggedOn {
					t.Error("downstream state changed")
				}
				if bytes.Contains(logs.Bytes(), []byte("synthetic-")) {
					t.Error("credential leaked")
				}
			}()
			old := framed("D").Bytes()
			if err := s.SaveMessageAndIncrNextSenderMsgSeqNum(1, old); err != nil {
				t.Fatal(err)
			}
			if err := s.SetNextTargetMsgSeqNum(37); err != nil {
				t.Fatal(err)
			}
			checkOriginal := func() {
				t.Helper()
				records, err := s.MessageStore.GetMessages(1, 1)
				if err != nil || len(records) != 1 || !bytes.Equal(records[0], old) || s.MessageStore.NextTargetMsgSeqNum() != 37 || s.MessageStore.NextSenderMsgSeqNum() != 2 {
					t.Fatal("reset changed original history before handoff")
				}
			}
			in := framed("A")
			in.Header.SetString(49, id.TargetCompID)
			in.Header.SetString(56, id.SenderCompID)
			in.Header.SetInt(34, 1)
			in.Body.SetInt(98, 0)
			in.Body.SetInt(108, 30)
			in.Body.SetBool(141, true)
			switch name {
			case "pending":
				if err := r.Pending.Reserve(id.String(), old); err != nil {
					t.Fatal(err)
				}
			case "resend":
				a.ToAdmin(framed("2"), id)
			case "closing":
				a.ToAdmin(framed("5"), id)
			case "stale":
				clock = clock.Add(3 * time.Minute)
			case "duplicate":
				a.live.last = clock
			case "wrong peer":
				in.Header.SetString(49, "OTHER")
			case "wrong sequence":
				in.Header.SetInt(34, 4)
			case "replayed":
				in.Header.SetBool(43, true)
			case "no flag":
				in.Body.Remove(141)
			}
			request := parseAdminFrame(t, in)
			reject := a.FromAdmin(request, id)
			checkOriginal()
			switch name {
			case "success", "send failure", "commit failure", "interrupted", "timeout":
				if reject != nil || r.Router.Ready() || !s.liveTrialActive() {
					t.Fatal("live reset not staged", reject)
				}
			default:
				if (reject == nil && name != "no flag") || s.liveTrialActive() || a.upstreamReset.retry {
					t.Fatal("bad request changed reset state")
				}
				a.OnLogout(id)
				checkOriginal()
				return
			}
			order := framed("D")
			order.Body.SetString(11, "local-test")
			if err := a.FromApp(parseAdminFrame(t, order), downstream); err == nil || err.Error() != "gateway: upstream unavailable" {
				t.Fatalf("expected visible outage reject while paused, got %v", err)
			}
			if a.FromAdmin(request, id) == nil || a.FromApp(framed("8"), id) == nil {
				t.Fatal("accepted premature message")
			}
			if _, err := s.GetMessages(1, 1); !errors.Is(err, errLiveReset) {
				t.Fatal("replayed old history during handshake")
			}
			if s.SetNextTargetMsgSeqNum(5) == nil {
				t.Fatal("accepted premature sequence reset")
			}
			if err := s.Reset(); err != nil {
				t.Fatal(err)
			}
			local, peer := net.Pipe()
			defer peer.Close()
			conn, err := r.UpstreamTransport.Add(local)
			if err != nil {
				t.Fatal(err)
			}
			if err := r.UpstreamTransport.Bind(id.String(), conn); err != nil {
				t.Fatal(err)
			}
			var ack []byte
			a.sendAdmin = func(msg quickfix.Messagable, to quickfix.SessionID) error {
				if name == "send failure" {
					return errors.New("test send failure")
				}
				m := msg.ToMessage()
				a.ToAdmin(m, to)
				if to != id || m.Body.Has(553) || m.Body.Has(554) || a.upstreamReset.awaiting {
					t.Fatal("live acknowledgement started another login")
				}
				for _, tag := range []quickfix.Tag{8, 49, 56, 52, 34} {
					v, _ := in.Header.GetString(tag)
					m.Header.SetString(tag, v)
				}
				m.Header.SetString(49, id.SenderCompID)
				m.Header.SetString(56, id.TargetCompID)
				if err := s.Reset(); err != nil {
					return err
				}
				ack = m.Bytes()
				return s.SaveMessageAndIncrNextSenderMsgSeqNum(1, ack)
			}
			a.OnLogon(id)
			checkOriginal()
			if name == "send failure" {
				if s.IncrNextTargetMsgSeqNum() == nil {
					t.Fatal("advanced after send failure")
				}
				a.OnLogout(id)
				checkOriginal()
				return
			}
			if err := s.IncrNextTargetMsgSeqNum(); err != nil {
				t.Fatal(err)
			}
			a.liveResetSent(old)
			if a.live.ack.Load() == nil || r.Router.Ready() {
				t.Fatal("unrelated handoff confirmed reset")
			}
			checkOriginal()
			switch name {
			case "interrupted":
				a.OnLogout(id)
				a.liveResetSent(ack)
				checkOriginal()
				if r.Router.Ready() || s.liveTrialActive() {
					t.Fatal("late acknowledgement survived disconnect")
				}
				return
			case "timeout":
				a.live.ack.Load().deadline.Stop()
			case "commit failure":
				s.MessageStore = failedResetStore{s.MessageStore}
			}
			a.liveResetSent(ack)
			if name != "success" {
				if r.Router.Ready() || name == "commit failure" && r.Stores.Healthy() {
					t.Fatal("failed reset did not block routing")
				}
				a.OnLogout(id)
				checkOriginal()
				return
			}
			a.liveResetSent(ack)
			if !r.Router.Ready() || s.liveTrialActive() || s.NextTargetMsgSeqNum() != 2 || s.NextSenderMsgSeqNum() != 2 {
				t.Fatal("incorrect live reset counters")
			}
			if a.FromAdmin(request, id) == nil {
				t.Fatal("same request accepted twice")
			}
		})
	}
}

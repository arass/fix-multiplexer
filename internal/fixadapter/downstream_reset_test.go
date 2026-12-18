package fixadapter

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"fix-multiplexer/internal/config"
	"fix-multiplexer/internal/observability"
	"fix-multiplexer/internal/sessions"
	"github.com/quickfixgo/quickfix"
)

func TestDownstreamLogonPolicy(t *testing.T) {
	id := quickfix.SessionID{BeginString: "FIX.4.4", SenderCompID: "DEST", TargetCompID: "SOURCE"}
	for _, tc := range []struct {
		name   string
		mode   config.LogonReset
		change func(*quickfix.Message)
	}{
		{"confirmed", "auto", nil}, {"required", "true", nil}, {"disabled", "false", nil},
		{"missing request", "true", func(m *quickfix.Message) { m.Body.Remove(141) }},
		{"ordinary", "auto", func(m *quickfix.Message) { m.Body.SetBool(141, false) }},
		{"bad flag", "auto", func(m *quickfix.Message) { m.Body.SetString(141, "1") }},
		{"wrong password", "auto", func(m *quickfix.Message) { m.Body.SetString(554, "invalid-secret") }},
		{"wrong identity", "auto", func(m *quickfix.Message) { m.Header.SetString(49, "OTHER") }},
		{"wrong sequence", "auto", func(m *quickfix.Message) { m.Header.SetInt(34, 71) }},
		{"stale", "auto", func(m *quickfix.Message) { m.Header.SetString(52, "20260101-11:58:00.000") }},
		{"duplicate", "auto", func(m *quickfix.Message) { m.Header.SetBool(43, true) }},
		{"original time", "auto", func(m *quickfix.Message) { m.Header.SetString(122, "20260101-11:59:59.000") }},
		{"active", "auto", nil}, {"aborted", "auto", nil}, {"write failure", "auto", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, now := testStore(t, 0)
			var logs bytes.Buffer
			s.clientNumber, s.observer = 2, observability.New(&logs)
			a := Application{Registry: sessions.New(map[string]bool{id.String(): true}, func() time.Time { return *now }),
				MaxMessageBytes: 4096, Observer: s.observer, downstreamReset: tc.mode,
				clientStores:    map[quickfix.SessionID]*guardedStore{id: s},
				ClientPasswords: map[string]string{id.String(): "synthetic-secret"}}
			if tc.name == "active" {
				a.OnLogon(id)
			}
			old := framed("8").Bytes()
			if err := s.SaveMessageAndIncrNextSenderMsgSeqNum(1, old); err != nil {
				t.Fatal(err)
			}
			if err := s.SetNextTargetMsgSeqNum(2818); err != nil {
				t.Fatal(err)
			}
			request := framed("A")
			request.Header.SetInt(34, 1)
			request.Body.SetBool(141, true)
			request.Body.SetString(554, "synthetic-secret")
			if tc.change != nil {
				tc.change(request)
			}
			rej := a.FromAdmin(request, id)
			reset := tc.name == "confirmed" || tc.name == "required" || tc.name == "aborted" || tc.name == "write failure"
			if (rej == nil) != (reset || tc.name == "ordinary") {
				t.Fatal("incorrect Logon decision", rej)
			}
			if reset {
				if err := s.Reset(); err != nil {
					t.Fatal(err)
				}
				if s.MessageStore.NextTargetMsgSeqNum() != 2818 || s.NextTargetMsgSeqNum() != 1 {
					t.Fatal("durable reset before confirmation")
				}
				if tc.name == "aborted" {
					request.Body.Remove(141)
					if a.FromAdmin(request, id) != nil {
						t.Fatal("ordinary reconnect failed")
					}
				} else {
					if tc.name == "write failure" {
						s.MessageStore = failedResetStore{s.MessageStore}
					}
					if err := s.Reset(); err != nil {
						t.Fatal(err)
					}
					err := s.SaveMessageAndIncrNextSenderMsgSeqNum(1, request.Bytes())
					if tc.name == "write failure" {
						if err == nil || s.manager.Healthy() {
							t.Fatal("failed reset did not fail closed")
						}
						return
					}
					if err != nil || s.NextTargetMsgSeqNum() != 1 || s.NextSenderMsgSeqNum() != 2 {
						t.Fatal("reset failed", err)
					}
					if a.FromAdmin(request, id) == nil {
						t.Fatal("accepted same reset twice")
					}
				}
			}
			records, err := s.GetMessages(1, 1)
			committed := tc.name == "confirmed" || tc.name == "required"
			if err != nil || len(records) != 1 || bytes.Equal(records[0], old) == committed || bytes.Contains(records[0], []byte("secret")) {
				t.Fatal("incorrect replay history", err)
			}
			if !committed && (s.NextTargetMsgSeqNum() != 2818 || s.NextSenderMsgSeqNum() != 2) {
				t.Fatal("sequence state lost")
			}
			if s.Reset() == nil || strings.Contains(logs.String(), "secret") || strings.Contains(logs.String(), "SOURCE") {
				t.Fatal("reset remained armed or metadata leak")
			}
			if tc.name == "wrong password" && (!strings.Contains(logs.String(), "authentication_failed") || !strings.Contains(logs.String(), `"client_number":2`)) {
				t.Fatal("missing authentication diagnostic")
			}
		})
	}
}

func TestLogonDiagnostics(t *testing.T) {
	var logs bytes.Buffer
	c := runtimeConfig(t)
	c.Downstream.Clients = append(c.Downstream.Clients, config.Client{Sender: "SECOND"})
	r, err := New(c, observability.New(&logs))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Stop()
	a := r.Application
	id := quickfix.SessionID{BeginString: "FIX.4.4", SenderCompID: c.Downstream.Target, TargetCompID: "SECOND"}
	if err := a.clientStores[id].SetNextTargetMsgSeqNum(2818); err != nil {
		t.Fatal(err)
	}
	m := framed("A")
	m.Header.SetString(49, id.TargetCompID)
	m.Header.SetString(56, id.SenderCompID)
	m.Header.SetString(52, time.Now().UTC().Format("20060102-15:04:05.000"))
	m.Header.SetInt(34, 71)
	m.Body.SetString(554, "hidden-secret")
	m.Body.SetInt(98, 0)
	m.Body.SetInt(108, 30)
	m = parseAdminFrame(t, m)
	if a.FromAdmin(m, id) != nil {
		t.Fatal("ordinary sequence validation should stay with engine")
	}
	if err := a.upstreamReset.store.SetNextTargetMsgSeqNum(120); err != nil {
		t.Fatal(err)
	}
	a.ToAdmin(framed("A"), a.Upstream)
	if a.FromAdmin(m, a.Upstream) != nil {
		t.Fatal("unexpected rejection")
	}
	a.OnLogout(a.Upstream)
	for _, value := range []string{`"side":"downstream"`, `"side":"upstream"`, `"client_number":2`, `"expected":2818`, `"received":71`, resetHint, `"expected":120`, `"stage":"logon"`} {
		if !strings.Contains(logs.String(), value) {
			t.Fatal("missing diagnostic", value)
		}
	}
	if strings.Contains(logs.String(), "hidden-secret") || strings.Contains(logs.String(), "SECOND") {
		t.Fatal("logged FIX data")
	}
}

func parseAdminFrame(t *testing.T, m *quickfix.Message) *quickfix.Message {
	t.Helper()
	parsed := quickfix.NewMessage()
	if err := quickfix.ParseMessage(parsed, bytes.NewBuffer(m.Bytes())); err != nil {
		t.Fatal(err)
	}
	return parsed
}

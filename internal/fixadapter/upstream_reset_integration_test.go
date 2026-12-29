//go:build integration

package fixadapter

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"net"
	"testing"
	"time"

	"fix-multiplexer/internal/config"
	"fix-multiplexer/internal/observability"
	"fix-multiplexer/internal/testfix"
	"github.com/quickfixgo/quickfix"
)

// A scripted loopback venue can decline a reset or close the socket before
// confirmation. Use the engine to encode and parse the synthetic FIX messages.
func TestUpstreamResetOnWire(t *testing.T) {
	for _, tc := range []struct {
		name               string
		mode               config.LogonReset
		logout, disconnect bool
	}{
		{"confirmed", "", false, false},
		{"live", "false", false, false},
		{"live send failure", "auto", false, false},
		{"live disabled", "auto", false, false},
		{"restart at one", "auto", false, false},
		{"restart with gap", "auto", false, false},
		{"wrong proof", "auto", false, false},
		{"low replies", "", false, false},
		{"low then declined", "auto", false, false},
		{"low then disconnected", "auto", false, false},
		{"declined", "auto", false, false},
		{"network", "", false, false},
		{"forced", "true", false, false},
		{"logout", "false", true, false},
		{"disconnect", "false", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			venue, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if err != nil {
				t.Fatal(err)
			}
			defer venue.Close()
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			c := runtimeConfig(t)
			c.Upstream.Port = venue.Addr().(*net.TCPAddr).Port
			c.Downstream.Listen = listener.Addr().String()
			if tc.mode != "" {
				c.Upstream.ResetOnLogon = tc.mode
			}
			c.Upstream.ResetOnLogout = tc.logout
			c.Upstream.ResetOnDisconnect = tc.disconnect
			c.Upstream.AllowLiveReset = tc.name == "live" || tc.name == "live send failure"
			if tc.name == "restart at one" {
				c.Upstream.ReconnectInterval = time.Minute
			}
			c.Logging.Level = "debug"
			var logs bytes.Buffer
			r, err := New(c, observability.New(&logs))
			if err != nil {
				t.Fatal(err)
			}
			store := r.Application.upstreamReset.store
			withGap := tc.name == "restart with gap" || tc.name == "wrong proof"
			if withGap {
				old := framed("D")
				old.Header.SetInt(34, 2)
				old.Body.SetString(11, "prior-session-order")
				if err := store.SaveMessage(2, old.Bytes()); err != nil {
					t.Fatal(err)
				}
			}
			if tc.name == "live send failure" {
				r.Application.sendAdmin = func(quickfix.Messagable, quickfix.SessionID) error {
					return errors.New("synthetic queue failure")
				}
			}
			if err := store.SetNextSenderMsgSeqNum(42); err != nil {
				t.Fatal(err)
			}
			const expected = 4176
			if err := store.SetNextTargetMsgSeqNum(expected); err != nil {
				t.Fatal(err)
			}
			r.SetListenerFactory(func(string, *tls.Config) (net.Listener, error) { return listener, nil })
			if err := r.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				r.Stop()
				check := func(want string) {
					t.Helper()
					if !bytes.Contains(logs.Bytes(), []byte(want)) {
						t.Errorf("missing diagnostic %s", want)
					}
				}
				switch tc.name {
				case "restart with gap":
					check("upstream gap recovered and heartbeat verified")
					check(`"msg":"upstream_recovered"`)
					check(`"possible_duplicate":true`)
					check(`"original_sending_time":`)
				case "wrong proof":
					check(`"reason":"sync_invalid_heartbeat"`)
				case "restart at one", "confirmed":
					check(`"direction":"outbound","msg_type":"A","sequence":1,"reset_flag":"Y"`)
					check(`"phase":"reset","sequence":1,"reset_flag":"Y"`)
				case "low replies":
					check(`"phase":"reset","sequence":1,"reset_flag":"absent"`)
					check("upstream automatic reset confirmed without tag 141")
				case "low then declined":
					check(`"reason":"reset_flag_no"`)
				case "low then disconnected":
					check(`"reason":"no_inbound_frame"`)
				case "declined":
					check(`"msg_type":"5","phase":"reset"`)
					check(`"reason":"peer_logout"`)
				}
			}()
			deadline, _ := ctx.Deadline()
			accept := func(seq int, reset bool) net.Conn {
				t.Helper()
				if err := venue.SetDeadline(deadline); err != nil {
					t.Fatal(err)
				}
				conn, err := venue.Accept()
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { conn.Close() })
				if err := conn.SetDeadline(deadline); err != nil {
					t.Fatal(err)
				}
				m := readAdmin(t, bufio.NewReader(conn))
				if !m.IsMsgTypeOf("A") {
					t.Fatal("missing Logon")
				}
				got, _ := m.Header.GetInt(34)
				flag, _ := m.Body.GetBool(141)
				if got != seq || flag != reset {
					t.Fatalf("Logon seq=%d reset=%t, want %d %t", got, flag, seq, reset)
				}
				return conn
			}
			reply := func(conn net.Conn, typ string, seq int, reset bool) {
				t.Helper()
				m := framed(typ)
				m.Header.SetString(49, c.Upstream.Target)
				m.Header.SetString(56, c.Upstream.Sender)
				m.Header.SetInt(34, seq)
				stamp := time.Now().UTC()
				if seq == expected {
					stamp = stamp.Add(-time.Second)
				}
				m.Header.SetString(52, stamp.Format("20060102-15:04:05.000"))
				if typ == "A" {
					m.Body.SetInt(98, 0)
					m.Body.SetInt(108, 30)
				}
				if typ == "1" {
					m.Body.SetString(112, "reset-check")
				}
				if reset {
					m.Body.SetBool(141, true)
				} else if tc.name == "low then declined" && typ == "A" && seq == 1 {
					m.Body.SetBool(141, false)
				}
				if _, err := conn.Write(m.Bytes()); err != nil {
					t.Fatal(err)
				}
			}
			if tc.name != "forced" {
				first := accept(42, false)
				switch tc.name {
				case "live", "live disabled", "live send failure":
					reply(first, "A", expected, false)
					waitLogged(t, ctx, r, 1)
					reader := bufio.NewReader(first)
					reply(first, "A", 1, true)
					if tc.name == "live send failure" {
						resumed := accept(43, false)
						if !r.Stores.Healthy() || store.NextTargetMsgSeqNum() != expected+1 {
							t.Fatal("failed live reply lost durable state")
						}
						reply(resumed, "A", expected+1, false)
						waitLogged(t, ctx, r, 1)
						return
					}
					ack := readAdmin(t, reader)
					if tc.name == "live disabled" {
						if !ack.IsMsgTypeOf("5") || store.NextTargetMsgSeqNum() != expected+1 {
							t.Fatal("unsolicited live request reset a disabled session")
						}
						return
					}
					seq, _ := ack.Header.GetInt(34)
					flag, _ := ack.Body.GetBool(141)
					if !ack.IsMsgTypeOf("A") || !flag || seq != 1 || ack.Body.Has(553) || ack.Body.Has(554) {
						t.Fatal("missing live reset acknowledgement on original socket")
					}
					reply(first, "1", 2, false)
					heartbeat := readAdmin(t, reader)
					n, _ := heartbeat.Header.GetInt(34)
					if !heartbeat.IsMsgTypeOf("0") || n != 2 || !r.Router.Ready() {
						t.Fatal("live session did not resume at 2")
					}
					first.Close()
					// The next normal connection must use the new durable counters.
					resumed := accept(3, false)
					reply(resumed, "A", 3, false)
					waitLogged(t, ctx, r, 1)
					return
				case "network":
					first.Close()
					accept(43, false).Close()
					return
				case "logout", "disconnect":
					reply(first, "A", expected, false)
					waitLogged(t, ctx, r, 1)
					if tc.logout {
						reply(first, "5", expected+1, false)
					} else {
						first.Close()
					}
				case "restart at one", "restart with gap", "wrong proof":
					reply(first, "A", 1, false)
				case "low replies", "low then declined", "low then disconnected":
					// Each failed ordinary Logon consumes a sender number for
					// the Logon and one for the engine's low-sequence Logout.
					reply(first, "A", 17, false)
					reply(accept(44, false), "A", 20, false)
				default:
					reply(first, "A", 1, true)
				}
			}
			second := accept(1, true)
			if withGap {
				reader := bufio.NewReader(second)
				reply(second, "A", 4, false)
				request := readAdmin(t, reader)
				begin, _ := request.Body.GetInt(7)
				end, endErr := request.Body.GetInt(16)
				if !request.IsMsgTypeOf("2") || begin != 1 || endErr != nil || end != 0 || r.Router.Ready() {
					t.Fatal("expected engine recovery from 1 before routing")
				}
				send := func(typ string, seq int, set func(*quickfix.Message)) {
					t.Helper()
					m := framed(typ)
					m.Header.SetString(49, c.Upstream.Target)
					m.Header.SetString(56, c.Upstream.Sender)
					m.Header.SetInt(34, seq)
					m.Header.SetString(52, time.Now().UTC().Format("20060102-15:04:05.000"))
					set(m)
					if _, err := second.Write(m.Bytes()); err != nil {
						t.Fatal(err)
					}
				}
				send("4", 1, func(m *quickfix.Message) {
					m.Header.SetBool(43, true)
					m.Body.SetBool(123, true)
					m.Body.SetInt(36, 5)
				})
				probe := readAdmin(t, reader)
				token, _ := probe.Body.GetString(112)
				if !probe.IsMsgTypeOf("1") || token == "" || r.Router.Ready() {
					t.Fatal("expected TestRequest while still offline")
				}
				send("2", 5, func(m *quickfix.Message) {
					m.Body.SetInt(7, 2)
					m.Body.SetInt(16, 0)
				})
				fill := readAdmin(t, reader)
				gap, _ := fill.Body.GetBool(123)
				next, _ := fill.Body.GetInt(36)
				if !fill.IsMsgTypeOf("4") || !gap || next != 4 || r.Router.Ready() {
					t.Fatal("provisional replay exposed old messages or enabled routing")
				}
				if tc.name == "wrong proof" {
					token += "-wrong"
				}
				send("0", 6, func(m *quickfix.Message) { m.Body.SetString(112, token) })
				if tc.name == "wrong proof" {
					resume := accept(44, false)
					defer resume.Close()
					if r.Router.Ready() || store.NextTargetMsgSeqNum() != expected || !r.Stores.Healthy() {
						t.Fatal("invalid proof changed durable target or enabled routing")
					}
					return
				}
				waitLogged(t, ctx, r, 1)
				if !r.Router.Ready() || store.NextSenderMsgSeqNum() != 4 {
					t.Fatal("missing verified recovery")
				}
				client := testfix.NewPeer()
				cs, clientID, err := testfix.Settings("CLIENT", c.Downstream.Target, c.Downstream.Listen, c.Downstream.Dictionary, true)
				if err != nil {
					t.Fatal(err)
				}
				ci, err := testfix.Connect(client, cs)
				if err != nil {
					t.Fatal(err)
				}
				defer ci.Stop()
				wait(t, ctx, client.Logons)
				waitLogged(t, ctx, r, 2)
				const orderID = "after-recovery"
				if err := quickfix.SendToTarget(testfix.Order(orderID), clientID); err != nil {
					t.Fatal(err)
				}
				order := readAdmin(t, reader)
				if id, _ := order.Body.GetString(11); !order.IsMsgTypeOf("D") || id != orderID {
					t.Fatal("fresh order not forwarded")
				}
				send("2", 7, func(m *quickfix.Message) {
					m.Body.SetInt(7, 1)
					m.Body.SetInt(16, 0)
				})
				fill = readAdmin(t, reader)
				if n, _ := fill.Body.GetInt(36); !fill.IsMsgTypeOf("4") || n != 4 {
					t.Fatal("unexpected replay of prior session history")
				}
				replay := readAdmin(t, reader)
				id, _ := replay.Body.GetString(11)
				dup, _ := replay.Header.GetBool(43)
				orig, _ := replay.Header.GetString(122)
				stamp, _ := order.Header.GetString(52)
				if id != orderID || !dup || orig == "" || orig != stamp {
					t.Fatal("new session replay failed")
				}
				send("8", 8, func(m *quickfix.Message) {
					report := testfix.Report(orderID)
					for _, tag := range report.Body.Tags() {
						value, _ := report.Body.GetString(tag)
						m.Body.SetString(tag, value)
					}
				})
				report := wait(t, ctx, client.Messages)
				if id, _ := report.Body.GetString(11); !report.IsMsgTypeOf("8") || id != orderID {
					t.Fatal("report did not reach the downstream client")
				}
				second.Close()
				resume := accept(5, false)
				reply(resume, "A", 9, false)
				waitLogged(t, ctx, r, 2)
				return
			}
			if tc.name == "low then declined" || tc.name == "low then disconnected" {
				if tc.name == "low then declined" {
					reply(second, "A", 1, false)
				} else {
					second.Close()
				}
				// A further pair of low replies cannot trigger another reset.
				reply(accept(46, false), "A", 7, false)
				reply(accept(48, false), "A", 10, false)
				resume := accept(50, false)
				if store.NextTargetMsgSeqNum() != expected {
					t.Fatal("unconfirmed reset changed the durable target")
				}
				reply(resume, "A", expected, false)
				// A peer can catch up by sending thousands of unsuccessful
				// Logons. Matching the old number cannot prove continuity.
				accept(51, false).Close()
				if r.Router.Ready() || !store.resetPending() {
					t.Fatal("catch-up after failed reset exposed the old session")
				}
				return
			}
			if tc.name == "declined" {
				reply(second, "5", 1, false)
				accept(43, false).Close()
				if store.NextTargetMsgSeqNum() != expected {
					t.Fatal("declined reset changed target")
				}
				return
			}
			defer second.Close()
			// Some peers restart at 1 without echoing the requested flag.
			reply(second, "A", 1, tc.name != "low replies")
			waitLogged(t, ctx, r, 1)
			reply(second, "1", 2, false)
			heartbeat := readAdmin(t, bufio.NewReader(second))
			seq, _ := heartbeat.Header.GetInt(34)
			ref, _ := heartbeat.Body.GetString(112)
			if !heartbeat.IsMsgTypeOf("0") || seq != 2 || ref != "reset-check" {
				t.Fatal("reset session did not resume at sequence 2")
			}
			if tc.name == "low replies" {
				second.Close()
				resumed := accept(3, false)
				if store.NextTargetMsgSeqNum() != 3 {
					t.Fatal("implicit confirmation did not persist the new counters")
				}
				reply(resumed, "A", 3, false)
				waitLogged(t, ctx, r, 1)
			}
		})
	}
}

func readAdmin(t *testing.T, reader *bufio.Reader) *quickfix.Message {
	t.Helper()
	var wire bytes.Buffer
	for wire.Len() < 4096 {
		field, err := reader.ReadBytes(1)
		if err != nil {
			t.Fatal(err)
		}
		wire.Write(field)
		if bytes.HasPrefix(field, []byte("10=")) {
			break
		}
	}
	m := quickfix.NewMessage()
	if quickfix.ParseMessage(m, &wire) != nil {
		t.Fatal("invalid FIX response")
	}
	return m
}

//go:build integration

package fixadapter

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"fix-multiplexer/internal/config"
	"github.com/quickfixgo/quickfix"
)

func TestDownstreamResetOnWire(t *testing.T) {
	listen := func() net.Listener {
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		return l
	}
	listener, venue := listen(), listen()
	c := runtimeConfig(t)
	c.Upstream.Port = venue.Addr().(*net.TCPAddr).Port
	c.Downstream.Listen = listener.Addr().String()
	t.Setenv("FIX_RESET_PASS", "synthetic-password")
	c.Downstream.Clients[0].Password = config.Secret{Env: "FIX_RESET_PASS"}
	c.Downstream.Clients = append(c.Downstream.Clients, config.Client{Sender: "OTHER"})
	r, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Stop()
	id := quickfix.SessionID{BeginString: "FIX.4.4", SenderCompID: c.Downstream.Target, TargetCompID: "CLIENT"}
	s := r.Application.clientStores[id]
	id.TargetCompID = "OTHER"
	other := r.Application.clientStores[id]
	report := framed("8")
	report.Header.SetInt(34, 1)
	report.Header.SetString(52, time.Now().UTC().Format("20060102-15:04:05.000"))
	old := report.Bytes()
	for _, store := range []*guardedStore{s, other, r.Application.upstreamReset.store} {
		if err := store.SaveMessageAndIncrNextSenderMsgSeqNum(1, old); err != nil {
			t.Fatal(err)
		}
		if err := store.SetNextTargetMsgSeqNum(2818); err != nil {
			t.Fatal(err)
		}
	}
	r.SetListenerFactory(func(string, *tls.Config) (net.Listener, error) { return listener, nil })
	if err := r.Start(); err != nil {
		t.Fatal(err)
	}
	dial := func() net.Conn {
		t.Helper()
		conn, err := net.DialTimeout("tcp", c.Downstream.Listen, 3*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
		return conn
	}
	send := func(conn net.Conn, typ string, seq int, reset bool, password string) {
		t.Helper()
		m := framed(typ)
		m.Header.SetString(49, "CLIENT")
		m.Header.SetString(56, c.Downstream.Target)
		m.Header.SetInt(34, seq)
		m.Header.SetString(52, time.Now().UTC().Format("20060102-15:04:05.000"))
		if typ == "A" {
			m.Body.SetInt(98, 0)
			m.Body.SetInt(108, 30)
			m.Body.SetString(554, password)
			if reset {
				m.Body.SetBool(141, true)
			}
		} else {
			m.Body.SetString(112, "after-reset")
		}
		if _, err := conn.Write(m.Bytes()); err != nil {
			t.Fatal(err)
		}
	}
	checkOld := func(store *guardedStore) {
		t.Helper()
		records, err := store.GetMessages(1, 1)
		if err != nil || len(records) != 1 || !bytes.Equal(records[0], old) {
			t.Fatal("lost previous report", err)
		}
	}
	reject := func(seq int, reset bool, password, want string) {
		t.Helper()
		conn := dial()
		defer conn.Close()
		send(conn, "A", seq, reset, password)
		reader := bufio.NewReader(conn)
		m := readAdmin(t, reader)
		reason, _ := m.Body.GetString(58)
		if !m.IsMsgTypeOf("5") || !strings.Contains(reason, want) {
			t.Fatal("expected explanatory Logout")
		}
		if _, err := reader.ReadByte(); err != io.EOF {
			t.Fatal("expected disconnection", err)
		}
		checkOld(s)
	}
	reject(71, false, "synthetic-password", "expecting 2818 but received 71. "+resetHint)
	if s.NextTargetMsgSeqNum() != 2818 {
		t.Fatal("low sequence changed target")
	}
	reject(1, true, "wrong-password", "authentication failed")
	conn := dial()
	defer conn.Close()
	reader := bufio.NewReader(conn)
	send(conn, "A", 1, true, "synthetic-password")
	reply := readAdmin(t, reader)
	seq, _ := reply.Header.GetInt(34)
	reset, _ := reply.Body.GetBool(141)
	if !reply.IsMsgTypeOf("A") || seq != 1 || !reset {
		t.Fatal("missing reset acknowledgement")
	}
	send(conn, "1", 2, false, "")
	heartbeat := readAdmin(t, reader)
	seq, _ = heartbeat.Header.GetInt(34)
	ref, _ := heartbeat.Body.GetString(112)
	if !heartbeat.IsMsgTypeOf("0") || seq != 2 || ref != "after-reset" {
		t.Fatal("client did not resume at sequence 2")
	}
	checkOld(other)
	checkOld(r.Application.upstreamReset.store)
	if other.NextTargetMsgSeqNum() != 2818 || r.Application.upstreamReset.store.NextTargetMsgSeqNum() != 2818 {
		t.Fatal("reset crossed sessions")
	}
}

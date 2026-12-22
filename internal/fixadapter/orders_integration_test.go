//go:build integration

package fixadapter

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"net"
	"strings"
	"testing"
	"time"

	"fix-multiplexer/internal/observability"
	"fix-multiplexer/internal/testfix"
	"github.com/quickfixgo/quickfix"
)

func TestExtendedOrderSessions(t *testing.T) {
	for _, mode := range []string{"proxy", "strict", "strict-extended"} {
		t.Run(mode, func(t *testing.T) { runOrderSessions(t, mode) })
	}
}

func runOrderSessions(t *testing.T, mode string) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	listen := func() net.Listener {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		return l
	}
	up, down := listen(), listen()
	c := runtimeConfig(t)
	c.Upstream.Port = up.Addr().(*net.TCPAddr).Port
	c.Downstream.Listen = down.Addr().String()
	// Mock peers understand the extended dialect. Only strict-extended
	// installs that dictionary on the gateway.
	if mode != "proxy" {
		c.Service.ApplicationValidation = "strict"
	}
	if mode == "strict-extended" {
		c.Upstream.Dictionary, c.Downstream.Dictionary = orderDictionary, orderDictionary
	}
	venue, client := testfix.NewPeer(), testfix.NewPeer()
	vs, venueID, err := testfix.Settings(c.Upstream.Target, c.Upstream.Sender, up.Addr().String(), orderDictionary, false)
	if err != nil {
		t.Fatal(err)
	}
	acceptor, err := testfix.Listen(venue, up, vs)
	if err != nil {
		t.Fatal(err)
	}
	defer acceptor.Stop()
	var logs bytes.Buffer
	if mode == "proxy" {
		c.Logging.Level, c.Logging.Mode = "debug", "messages"
		c.Logging.RedactTags = []string{"65"}
		// Read after the runtime and both peers have stopped.
		defer func() { checkDeliveryTrace(t, logs.String()) }()
	}
	r, err := New(c, observability.New(&logs))
	if err != nil {
		t.Fatal(err)
	}
	r.SetListenerFactory(func(string, *tls.Config) (net.Listener, error) { return down, nil })
	if err = r.Start(); err != nil {
		t.Fatal(err)
	}
	defer r.Stop()
	wait(t, ctx, venue.Logons)
	cs, clientID, err := testfix.Settings(c.Downstream.Clients[0].Sender, c.Downstream.Target, c.Downstream.Listen, orderDictionary, true)
	if err != nil {
		t.Fatal(err)
	}
	initiator, err := testfix.Connect(client, cs)
	if err != nil {
		t.Fatal(err)
	}
	defer initiator.Stop()
	wait(t, ctx, client.Logons)
	waitLogged(t, ctx, r, 2)

	stock := testfix.Order("stock")
	stock.Body.SetString(47, "A")
	if mode == "strict" {
		if err := quickfix.SendToTarget(stock, clientID); err != nil {
			t.Fatal(err)
		}
		for {
			rej := wait(t, ctx, client.Admin)
			if rej.IsMsgTypeOf("3") {
				if tag, _ := rej.Body.GetInt(371); tag != 47 {
					t.Fatalf("expected strict rejection of tag 47, got %d", tag)
				}
				return
			}
		}
	}
	stock.Body.SetString(336, "3")
	stock.Body.SetString(65, "Z")
	if mode == "proxy" {
		// Larger than one private TLS record.
		stock.Body.SetString(58, strings.Repeat("private-text", 3200))
	}
	replace := testfix.Order("replace")
	replace.Header.SetString(35, "G")
	replace.Body.SetString(41, "stock")
	replace.Body.SetString(47, "A")
	replace.Body.SetString(336, "3")
	option := testfix.Order("option")
	request := quickfix.NewMessage()
	request.Header.SetString(35, "F")
	request.Body.SetString(11, "cancel")
	request.Body.SetString(41, "option")
	request.Body.SetString(21, "1")
	request.Body.SetString(54, "1")
	request.Body.SetString(55, "TEST")
	request.Body.SetString(60, "20260101-12:00:00.000")
	report := testfix.Report("order-AB")
	report.Body.SetString(442, "2")
	report.Body.SetString(654, "1")
	report.Body.SetString(47, "A")
	for _, m := range []*quickfix.Message{option, request, report} {
		for tag, value := range map[quickfix.Tag]string{167: "OPT", 200: "202709", 201: "1", 202: "10", 205: "17", 231: "100"} {
			m.Body.SetString(tag, value)
		}
	}

	for _, m := range []*quickfix.Message{stock, replace, option, request, multilegOrder("AB", orderLegs(608, 609)), multilegOrder("AC", orderLegs(608, 609)), report} {
		typ, _ := m.MsgType()
		from, to := clientID, venue
		if typ == "8" {
			from, to = venueID, client
		}
		if err := quickfix.SendToTarget(m, from); err != nil {
			t.Fatal(err)
		}
		got := wait(t, ctx, to.Messages)
		checkOrderBody(t, typ, m, got)
		if typ == "AB" && mode == "proxy" {
			// The session store must replay the original group, even though
			// proxy validation selects the dictionary in the callback.
			seq, err := got.Header.GetInt(34)
			if err != nil {
				t.Fatal(err)
			}
			if err := testfix.WaitTarget(ctx, venueID, seq+1); err != nil {
				t.Fatal(err)
			}
			if err := quickfix.SetNextTargetMsgSeqNum(venueID, seq); err != nil {
				t.Fatal(err)
			}
			req := quickfix.NewMessage()
			req.Header.SetString(35, "2")
			req.Body.SetInt(7, seq)
			req.Body.SetInt(16, seq)
			if err := quickfix.SendToTarget(req, venueID); err != nil {
				t.Fatal(err)
			}
			replayed := wait(t, ctx, venue.Messages)
			if dup, _ := replayed.Header.GetBool(43); !dup {
				t.Fatal("expected multileg replay")
			}
			checkOrderBody(t, typ, m, replayed)
		}
	}
}

func checkDeliveryTrace(t *testing.T, logs string) {
	t.Helper()
	for _, bad := range []string{"private-text", "65=Z|", "socket_trace_incomplete", "socket_write_failed", "|35=A|"} {
		if strings.Contains(logs, bad) {
			t.Errorf("unexpected trace content %q", bad)
		}
	}
	seen := map[string]int{}
	for _, line := range strings.Split(strings.TrimSpace(logs), "\n") {
		var e struct {
			Msg, Side, Stage, Fix, Direction string
			Type                             string `json:"msg_type"`
			Sequence                         int
		}
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatal(err)
		}
		if e.Msg != "fix_frame" {
			continue
		}
		if e.Stage != "socket_written" {
			if !strings.Contains(e.Fix, "|35="+e.Type+"|") || e.Type == "D" && !strings.Contains(e.Fix, "|11=") {
				t.Error("missing application message or order identifier")
			}
		} else if e.Fix != "" || e.Direction != "outbound" {
			t.Error("unexpected socket event")
		}
		key := e.Side + " " + e.Stage + " " + e.Type
		seen[key]++
		if e.Stage == "writer_handoff" || e.Stage == "socket_written" {
			if e.Sequence < 1 {
				t.Error("missing outbound sequence")
			}
		}
	}
	for k, n := range map[string]int{
		"downstream engine_received D": 2, "upstream writer_handoff D": 2, "upstream socket_written D": 2,
		"upstream engine_received 8": 1, "downstream writer_handoff 8": 1, "downstream socket_written 8": 1,
		"upstream writer_handoff AB": 2, "upstream socket_written AB": 2,
	} {
		if seen[k] != n {
			t.Errorf("%s: got %d events, want %d", k, seen[k], n)
		}
	}
}

func checkOrderBody(t *testing.T, typ string, m, got *quickfix.Message) {
	t.Helper()
	if !got.IsMsgTypeOf(typ) {
		t.Fatalf("expected forwarded %s", typ)
	}
	for _, tag := range m.Body.Tags() {
		want, err := m.Body.GetString(tag)
		value, gotErr := got.Body.GetString(tag)
		if err != nil || gotErr != nil || value != want {
			t.Fatalf("%s: changed body tag %d", typ, tag)
		}
	}
	if typ == "AB" || typ == "AC" {
		legs := orderLegs(608, 609)
		if err := got.Body.GetGroup(legs); err != nil || legs.Len() != 2 {
			t.Fatalf("%s: invalid legs: %v", typ, err)
		}
		want := orderLegs(608, 609)
		if err := m.Body.GetGroup(want); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 2; i++ {
			for _, tag := range want.Get(i).Tags() {
				a, err := want.Get(i).GetString(tag)
				b, gotErr := legs.Get(i).GetString(tag)
				if err != nil || gotErr != nil || a != b {
					t.Fatalf("%s: changed leg %d tag %d", typ, i, tag)
				}
			}
		}
	}
}

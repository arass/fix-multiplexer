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

	"fix-multiplexer/internal/config"
	"fix-multiplexer/internal/observability"
	"fix-multiplexer/internal/testfix"
	"github.com/quickfixgo/quickfix"
)

func TestExtendedOrderSessions(t *testing.T) {
	for _, mode := range []string{"proxy", "strict", "strict-extended"} {
		t.Run(mode, func(t *testing.T) { runOrderSessions(t, mode) })
	}
}

type orderPeer struct {
	*testfix.Peer
	id quickfix.SessionID
}

func startOrderSessions(t *testing.T, ctx context.Context, mode string, logging config.Logging, logs *bytes.Buffer) (clientPeer, venuePeer orderPeer) {
	t.Helper()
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
	t.Cleanup(func() { acceptor.Stop() })
	c.Logging = logging
	r, err := New(c, observability.New(logs))
	if err != nil {
		t.Fatal(err)
	}
	r.SetListenerFactory(func(string, *tls.Config) (net.Listener, error) { return down, nil })
	if err = r.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Stop() })
	wait(t, ctx, venue.Logons)
	cs, clientID, err := testfix.Settings(c.Downstream.Clients[0].Sender, c.Downstream.Target, c.Downstream.Listen, orderDictionary, true)
	if err != nil {
		t.Fatal(err)
	}
	initiator, err := testfix.Connect(client, cs)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(initiator.Stop)
	wait(t, ctx, client.Logons)
	waitLogged(t, ctx, r, 2)
	return orderPeer{client, clientID}, orderPeer{venue, venueID}
}

func runOrderSessions(t *testing.T, mode string) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var logs bytes.Buffer
	logging := config.Defaults().Logging
	if mode == "proxy" {
		logging = config.Logging{Level: "debug", Mode: "messages", RedactTags: []string{"58", "65"}}
		// Register first so the runtime and peers stop before we read the log.
		t.Cleanup(func() { checkDeliveryTrace(t, logs.String()) })
	}
	down, up := startOrderSessions(t, ctx, mode, logging, &logs)
	client, clientID := down.Peer, down.id
	venue, venueID := up.Peer, up.id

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

// TestOrderExecutionRoundTrip checks what both external FIX peers actually
// receive. The venue can only produce reports from orders delivered over TCP.
func TestOrderExecutionRoundTrip(t *testing.T) {
	for _, mode := range []string{"metadata", "messages"} {
		for _, level := range []string{"info", "debug"} {
			t.Run(mode+"/"+level, func(t *testing.T) {
				runOrderRoundTrip(t, config.Logging{Mode: mode, Level: level, RedactTags: []string{"44"}})
			})
		}
	}
}

func runOrderRoundTrip(t *testing.T, logging config.Logging) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var logs bytes.Buffer
	t.Cleanup(func() { checkRoundTripLogging(t, logging, logs.String()) })
	client, venue := startOrderSessions(t, ctx, "proxy", logging, &logs)

	// Keep both orders in flight so matching by arrival order won't work.
	orders := []*quickfix.Message{testfix.Order("limit-A"), testfix.Order("limit-B")}
	for i, price := range []string{"12.3400", "12.3500"} {
		order := orders[i]
		order.Body.SetString(1, "SYNTHETIC")
		order.Body.SetString(18, "6")
		order.Body.SetInt(38, 10+i)
		order.Body.SetString(44, price)
		order.Body.SetString(47, "A")
		order.Body.SetString(336, "3")
		if err := quickfix.SendToTarget(order, client.id); err != nil {
			t.Fatal(err)
		}
	}

	received := make([]*quickfix.Message, len(orders))
	for i, order := range orders {
		received[i] = receiveOrderMessage(t, ctx, venue, "D", order)
	}

	// Reject the second order first, then acknowledge the first. Build the
	// reply from the venue's copy, including the account and client order ID.
	for i := len(received) - 1; i >= 0; i-- {
		body := &received[i].Body
		id, err := body.GetString(11)
		if err != nil {
			t.Fatal(err)
		}
		report := testfix.Report(id)
		report.Body.SetString(37, "order-"+id)
		report.Body.SetString(17, "execution-"+id)
		for _, tag := range []quickfix.Tag{1, 38, 40, 44, 54, 55, 59} {
			value, err := body.GetString(tag)
			if err != nil {
				t.Fatalf("venue missing order tag %d", tag)
			}
			report.Body.SetString(tag, value)
			if tag == 38 {
				report.Body.SetString(151, value)
			}
		}
		if i == 1 {
			report.Body.SetString(150, "8")
			report.Body.SetString(39, "8")
			report.Body.SetString(151, "0")
			report.Body.SetString(58, "synthetic venue rejection")
		}
		if err := quickfix.SendToTarget(report, venue.id); err != nil {
			t.Fatal(err)
		}
		receiveOrderMessage(t, ctx, client, "8", report)
	}
}

func checkRoundTripLogging(t *testing.T, logging config.Logging, logs string) {
	t.Helper()
	for _, bad := range []string{"SYNTHETIC", "12.3400", "12.3500", "socket_trace_incomplete", "socket_write_failed"} {
		if strings.Contains(logs, bad) {
			t.Error("sensitive field exposed or socket tracing failed")
		}
	}
	// Two orders and two reports, each logged at reception and handoff.
	wantBodies, wantWrites, wantReasons := 0, 0, 0
	if logging.Mode == "messages" {
		wantBodies = 8
		wantReasons = 2 // The rejected report at upstream receipt and downstream handoff.
	}
	if logging.Level == "debug" {
		wantWrites = 4
	}
	for _, marker := range []string{`"fix":`, "|1=[redacted]|", "|44=[redacted]|"} {
		if count := strings.Count(logs, marker); count != wantBodies {
			t.Errorf("logged %s %d times, want %d", marker, count, wantBodies)
		}
	}
	if count := strings.Count(logs, "socket_written"); count != wantWrites {
		t.Errorf("logged %d socket writes, want %d", count, wantWrites)
	}
	if count := strings.Count(logs, "synthetic venue rejection"); count != wantReasons {
		t.Errorf("logged %d rejection reasons, want %d", count, wantReasons)
	}
}

func receiveOrderMessage(t *testing.T, ctx context.Context, peer orderPeer, typ string, sent *quickfix.Message) *quickfix.Message {
	t.Helper()
	got, err := testfix.Receive(ctx, peer.Messages)
	if err != nil {
		t.Fatalf("%s waiting for %s: %v", peer.id.SenderCompID, typ, err)
	}
	for tag, want := range map[quickfix.Tag]string{8: peer.id.BeginString, 49: peer.id.TargetCompID, 56: peer.id.SenderCompID} {
		if value, err := got.Header.GetString(tag); err != nil || value != want {
			t.Fatalf("%s: wrong session header tag %d", typ, tag)
		}
	}
	if len(got.Body.Tags()) != len(sent.Body.Tags()) {
		t.Fatalf("%s: body field count changed", typ)
	}
	checkOrderBody(t, typ, sent, got)
	return got
}

func checkDeliveryTrace(t *testing.T, logs string) {
	t.Helper()
	if strings.Count(logs, "|58=[redacted]|") != 2 {
		t.Error("expected the configured mask on both copies of the stock order")
	}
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

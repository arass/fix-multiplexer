//go:build integration

package fixadapter

import (
	"context"
	"crypto/tls"
	"net"
	"testing"
	"time"

	"fix-multiplexer/internal/testfix"
	"github.com/quickfixgo/quickfix"
)

func TestExtendedOrderSessions(t *testing.T) {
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
	c.Upstream.Dictionary, c.Downstream.Dictionary = orderDictionary, orderDictionary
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
	r, err := New(c)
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
	stock.Body.SetString(336, "3")
	stock.Body.SetString(65, "Z")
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
}

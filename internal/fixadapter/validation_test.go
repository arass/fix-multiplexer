package fixadapter

import (
	"bytes"
	"testing"

	"github.com/quickfixgo/quickfix"
)

func TestProxyScalarFields(t *testing.T) {
	d := dictionary(t)
	proxy := proxyValidator{d}
	strict := quickfix.NewValidator(validationSettings(), d, nil)
	for _, tc := range []struct {
		name   string
		typ    string
		fields map[quickfix.Tag]string
	}{
		{"missing business fields", "D", map[quickfix.Tag]string{11: "client-order"}},
		{"new tags and values", "D", map[quickfix.Tag]string{11: "stock", 38: "venue-qty", 47: "A", 54: "?", 65: "Z", 336: "3", 4001: "extension", 5001: "custom"}},
		{"option cancel", "F", map[quickfix.Tag]string{11: "cancel", 41: "original", 21: "1", 201: "1", 205: "17"}},
		{"report", "8", map[quickfix.Tag]string{17: "execution", 654: "leg", 150: "Z"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := framed(tc.typ)
			for tag, value := range tc.fields {
				m.Body.SetString(tag, value)
			}
			p := quickfix.NewMessage()
			if err := quickfix.ParseMessage(p, bytes.NewBuffer(m.Bytes())); err != nil {
				t.Fatal(err)
			}
			if strict.Validate(p) == nil {
				t.Fatal("expected strict rejection")
			}
			if err := proxy.Validate(p); err != nil {
				t.Fatal(err)
			}
			s, err := Snapshot(p, d)
			if err != nil {
				t.Fatal(err)
			}
			out, err := s.Clone()
			if err != nil {
				t.Fatal(err)
			}
			for tag, value := range tc.fields {
				if got, err := out.(*Message).out.Body.GetString(tag); err != nil || got != value {
					t.Fatalf("changed field %d", tag)
				}
			}
		})
	}
}

func TestProxyStructure(t *testing.T) {
	d := dictionary(t)
	v := proxyValidator{d}
	for _, tc := range []struct {
		name, typ string
		tag       quickfix.Tag
		value     string
		valid     bool
	}{
		{"duplicate", "D", 11, "first\x0111=second", false},
		{"duplicate extension", "D", 5010, "first\x015010=second", false},
		{"empty", "D", 11, "", false},
		{"invalid tag", "D", 0, "value", false},
		{"unsupported message", "ZZ", 11, "id", false},
		{"unknown group layout", "D", 555, "1\x01600=leg", false},
		{"missing legs", "AB", 11, "id", false},
		{"wrong count", "AB", 555, "2\x01600=one", false},
		{"duplicate within leg", "AB", 555, "1\x01600=one\x01608=A\x01608=B", false},
		{"wrong leg order", "AB", 555, "1\x01600=one\x01609=OPT\x01608=A", false},
		{"split leg", "AB", 555, "1\x01600=one\x019999=unknown\x01608=A", false},
		{"repeated across legs", "AB", 555, "2\x01600=one\x01608=A\x01600=two\x01608=B", true},
		{"nested", "D", 453, "1\x01448=party\x01447=D\x01452=1\x01802=1\x01523=sub\x01803=1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := framed(tc.typ)
			// Use the engine to frame synthetic duplicate and group fields.
			m.Body.SetString(tc.tag, tc.value)
			if err := v.Validate(m); (err == nil) != tc.valid {
				t.Fatalf("want valid=%v, got %v", tc.valid, err)
			}
		})
	}
	badHeader := framed("D")
	badHeader.Header.SetString(43, "invalid")
	if err := v.Validate(badHeader); err == nil || err.RefTagID() == nil || *err.RefTagID() != 43 {
		t.Fatalf("invalid session field escaped: %v", err)
	}
	if v.Validate(quickfix.NewMessage()) == nil {
		t.Fatal("accepted missing message type")
	}
}

func TestProxyLogonUsesFullDictionary(t *testing.T) {
	r, err := New(runtimeConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Stop()
	m := framed("A")
	m.Body.SetInt(98, 0)
	rej := r.Application.FromAdmin(parseAdminFrame(t, m), r.Application.Upstream)
	if rej == nil || rej.RefTagID() == nil || *rej.RefTagID() != 108 {
		t.Fatalf("missing HeartBtInt not rejected: %v", rej)
	}
	if err := r.Application.FromApp(framed("AB"), r.Application.Upstream); err == nil || err.RefTagID() == nil || *err.RefTagID() != 555 {
		t.Fatalf("missing legs not rejected: %v", err)
	}
}

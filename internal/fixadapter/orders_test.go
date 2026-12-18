package fixadapter

import (
	"bytes"
	"testing"

	"fix-multiplexer/internal/testfix"
	"github.com/quickfixgo/quickfix"
	"github.com/quickfixgo/quickfix/datadictionary"
)

const orderDictionary = "../../spec/FIX44-orders.xml"

// Keep the peer template independent of the dictionary under test.
func orderLegs(cfi, securityType quickfix.Tag) *quickfix.RepeatingGroup {
	var template quickfix.GroupTemplate
	for _, tag := range []quickfix.Tag{600, cfi, securityType, 610, 611, 612, 614, 623, 624, 687, 564, 654} {
		template = append(template, quickfix.GroupElement(tag))
	}
	return quickfix.NewRepeatingGroup(555, template)
}

func multilegOrder(typ string, legs *quickfix.RepeatingGroup) *quickfix.Message {
	m := testfix.Order("order-" + typ)
	m.Header.SetString(35, typ)
	m.Body.SetString(167, "MLEG")
	if typ == "AC" {
		m.Body.SetString(41, "order-AB")
	}
	if legs != nil {
		for i := 1; i <= 2; i++ {
			leg := legs.Add()
			for k, v := range map[quickfix.Tag]string{
				600: "TEST", 608: "OCXXXX", 609: "OPT", 610: "202709", 611: "20270917",
				614: "100", 623: "1", 687: "1", 564: "O",
			} {
				leg.SetString(k, v)
			}
			leg.SetInt(612, i*10)
			leg.SetInt(624, i)
			leg.SetInt(654, i)
		}
		m.Body.SetGroup(legs)
	}
	return m
}

func TestOrderDictionaryValidation(t *testing.T) {
	extended, err := datadictionary.Parse(orderDictionary)
	if err != nil {
		t.Fatal(err)
	}
	for name, d := range map[string]*datadictionary.DataDictionary{"standard": dictionary(t), "extended": extended} {
		v := quickfix.NewValidator(quickfix.ValidatorSettings{
			CheckFieldsOutOfOrder: true, CheckFieldsHaveValues: true, RejectInvalidMessage: true,
		}, d, nil)
		check := func(t *testing.T, m *quickfix.Message, want quickfix.Tag) {
			t.Helper()
			m.Header.SetString(8, "FIX.4.4")
			m.Header.SetString(49, "SOURCE")
			m.Header.SetString(56, "DEST")
			m.Header.SetInt(34, 1)
			m.Header.SetString(52, "20260101-12:00:00.000")
			parsed := quickfix.NewMessage()
			if err := quickfix.ParseMessageWithDataDictionary(parsed, bytes.NewBuffer(m.Bytes()), d, d); err != nil {
				t.Fatal(err)
			}
			rej := v.Validate(parsed)
			if want == 0 {
				if rej != nil {
					t.Fatal(rej)
				}
			} else if rej == nil || rej.RefTagID() == nil || *rej.RefTagID() != want {
				t.Fatalf("expected rejection for tag %d, got %v", want, rej)
			}
		}
		t.Run(name, func(t *testing.T) {
			for _, typ := range []string{"AB", "AC"} {
				check(t, multilegOrder(typ, orderLegs(608, 609)), 0)
				check(t, multilegOrder(typ, nil), 555)
				// Two legs in the wrong field order must still fail group validation.
				check(t, multilegOrder(typ, orderLegs(609, 608)), 555)
			}
			for _, tc := range []struct {
				tag   quickfix.Tag
				value string
			}{{47, "A"}, {336, "3"}, {201, "1"}, {205, "17"}, {65, "Z"}} {
				m := testfix.Order("stock")
				m.Body.SetString(tc.tag, tc.value)
				want := tc.tag
				if d == extended {
					want = 0
				}
				check(t, m, want)
			}
			bad := testfix.Order("invalid-side")
			bad.Body.SetString(54, "?")
			check(t, bad, 54)
		})
	}
}

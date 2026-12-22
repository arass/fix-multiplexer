package fixadapter

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"fix-multiplexer/internal/observability"
	"github.com/quickfixgo/quickfix"
)

func TestUpstreamAdminDiagnostics(t *testing.T) {
	id := quickfix.SessionID{BeginString: "FIX.4.4", SenderCompID: "DEST", TargetCompID: "SOURCE"}
	s, now := testStore(t, 0)
	for _, tc := range []struct {
		name, typ, reason string
		tag               quickfix.Tag
		value             string
		want              string
	}{
		{"conflicting next number", "A", "reset_next_expected_mismatch", 789, "12", `"reset_flag":"absent","next_expected":12`},
		{"no", "A", "reset_flag_no", 141, "N", `"reset_flag":"N"`},
		{"bad flag", "A", "invalid_reset_flag", 141, "private", `"reset_flag":"invalid"`},
		{"wrong number", "A", "reset_sequence_not_one", 141, "Y", `"sequence":77`},
		{"wrong session", "A", "session_mismatch", 141, "Y", `"reset_flag":"Y"`},
		{"logout", "5", "peer_logout", 58, "bad password private", `"text_category":"authentication"`},
		{"reject", "3", "peer_reject", 371, "141", `"ref_tag":141`},
		{"unexpected", "private", "unexpected_message", 58, "private", `"msg_type":"unexpected"`},
		{"invalid", "A", "unparseable_frame", 141, "Y", `"msg_type":"unparsed"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, level := range []string{"info", "debug"} {
				var buf bytes.Buffer
				r := observability.New(&buf)
				r.SetLevel(level)
				p := &upstreamReset{auto: true, retry: true, observer: r, store: s, now: func() time.Time { return *now }}
				log, err := (logFactory{recorder: r, upstream: p}).CreateSessionLog(id)
				if err != nil {
					t.Fatal(err)
				}
				out := framed("A")
				p.outgoing(out)
				out.Header.SetInt(34, 1)
				out.Body.SetString(553, "private")
				out.Body.SetString(554, "private")
				log.OnOutgoing(out.Bytes())
				m := framed(tc.typ)
				if tc.name != "wrong number" {
					m.Header.SetInt(34, 1)
				}
				if tc.name == "wrong session" {
					m.Header.SetString(49, "private")
				}
				m.Body.SetString(tc.tag, tc.value)
				if tc.name == "invalid" {
					log.OnIncoming([]byte("private"))
				} else {
					log.OnIncoming(m.Bytes())
					if tc.typ == "A" && p.incoming(m, id) == nil {
						t.Fatal("unexpected confirmation")
					}
				}
				p.disconnected()
				p.disconnected()
				got := buf.String()
				if strings.Contains(got, "private") || strings.Contains(got, "SOURCE") || strings.Contains(got, "DEST") || strings.Count(got, "automatic reset unconfirmed") != 1 || !strings.Contains(got, tc.reason) {
					t.Fatalf("unsafe or incorrect %s reset diagnostic", level)
				}
				if strings.Contains(got, "upstream_admin") != (level == "debug") || (level == "debug" && !strings.Contains(got, tc.want)) {
					t.Fatalf("incorrect %s detail, expected debug field %s", level, tc.want)
				}
			}
		})
	}
}

func TestLiveAdminDebugMetadata(t *testing.T) {
	if diagnosticMessage([]byte("8=FIX.4.4\x019=5\x0135=A\x01")) != nil {
		t.Fatal("truncated input parsed as a complete frame")
	}
	var buf bytes.Buffer
	r := observability.New(&buf)
	r.SetLevel("debug")
	s, now := testStore(t, 0)
	p := &upstreamReset{auto: true, store: s, observer: r, now: func() time.Time { return *now }}
	l := engineLog{recorder: r, upstream: p, id: "synthetic"}
	for _, typ := range []string{"D", "0", "1", "8"} {
		l.OnIncoming(framed(typ).Bytes())
		l.OnOutgoing(framed(typ).Bytes())
	}
	if buf.Len() != 0 {
		t.Fatal("unexpected payload, heartbeat or test logging")
	}
	m := framed("4")
	m.Body.SetInt(36, 87)
	m.Body.SetBool(123, true)
	l.OnIncoming(m.Bytes())
	if !strings.Contains(buf.String(), `"gap_fill":"Y","new_seq":87`) {
		t.Fatal("missing gap fill")
	}
	req := framed("2")
	req.Body.SetInt(7, 12)
	req.Body.SetInt(16, 0)
	l.OnOutgoing(req.Bytes())
	if !strings.Contains(buf.String(), `"begin_seq":12,"end_seq":0`) {
		t.Fatal("missing resend range")
	}
	buf.Reset()
	l.redact = map[quickfix.Tag]bool{34: true, 123: true, 36: true, 58: true}
	l.OnIncoming(m.Bytes())
	l.OnIncoming(framed("5").Bytes())
	for _, name := range []string{"gap_fill", "new_seq", "sequence", "text_category"} {
		if strings.Contains(buf.String(), name) {
			t.Fatal("configured tag visible", name)
		}
	}
	m = framed("A")
	m.Header.SetInt(34, 1)
	m.Body.SetBool(141, true)
	l.OnIncoming(m.Bytes())
	if p.incoming(m, quickfix.SessionID{}) == nil || p.retry || !strings.Contains(buf.String(), `"phase":"session","reset_flag":"Y"`) {
		t.Fatal("missed unsolicited live request")
	}
	for input, want := range map[string]string{"": "absent", "incorrect MsgSeqNum": "sequence", "Reset not supported": "reset", "Invalid CompID": "session_id", "already logged on": "duplicate_session", "sensitive": "other"} {
		if textCategory(input) != want {
			t.Fatal("incorrect classification")
		}
	}
}

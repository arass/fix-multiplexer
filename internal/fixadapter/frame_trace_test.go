package fixadapter

import (
	"bytes"
	"errors"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"fix-multiplexer/internal/observability"
	"fix-multiplexer/internal/sessions"
	"github.com/quickfixgo/quickfix"
)

func traceTest(t *testing.T, side string) (*frameTrace, *bytes.Buffer) {
	t.Helper()
	out := &bytes.Buffer{}
	rec := observability.New(out)
	rec.SetLevel("debug")
	tr := &frameTrace{side: side, rec: rec, dict: dictionary(t),
		registry: sessions.New(map[string]bool{"test": true}, time.Now)}
	if side == "upstream" {
		tr.stream = &writeStream{trace: tr}
	}
	return tr, out
}

func TestTraceModesAndMasking(t *testing.T) {
	tr, logs := traceTest(t, "downstream")
	tr.redact = map[quickfix.Tag]bool{5001: true}
	l := engineLog{id: "test", recorder: tr.rec, trace: tr}
	m := framed("D")
	m.Body.SetString(11, "stock")
	for _, tag := range []quickfix.Tag{1, 58, 553, 554, 925, 1402, 1404, 5001} {
		m.Body.SetString(tag, "sensitive")
	}
	b := m.Bytes()
	original := bytes.Clone(b)
	l.OnIncoming(b)
	l.OnOutgoing(b)
	tr.write("test", b, len(b), nil)
	if strings.Count(logs.String(), "fix_frame") != 3 || strings.Contains(logs.String(), "stock") || strings.Contains(logs.String(), "sensitive") {
		t.Fatal("debug metadata must exclude payloads")
	}
	logs.Reset()
	tr.messages = true
	tr.rec.SetLevel("info")
	l.OnIncoming(b)
	if logs.Len() != 0 {
		t.Fatal("payload before session logon")
	}
	if err := tr.registry.SetLoggedOn("test", true); err != nil {
		t.Fatal(err)
	}
	for _, typ := range []string{"A", "0", "1", "2", "3", "4", "5", "unknown"} {
		msg := framed(typ)
		msg.Body.SetString(11, "sensitive")
		msg.Body.SetString(58, "private admin text")
		l.OnIncoming(msg.Bytes())
		l.OnOutgoing(msg.Bytes())
	}
	l.OnIncoming([]byte("malformed-sensitive"))
	if logs.Len() != 0 {
		t.Fatal("admin, unknown or malformed input logged")
	}
	tr.redact[58] = true
	l.OnIncoming(b)
	l.OnOutgoing(b)
	tr.write("test", b, len(b), nil)
	if !bytes.Equal(original, b) || strings.Contains(logs.String(), "sensitive") || strings.Contains(logs.String(), "SOURCE") || strings.Contains(logs.String(), "DEST") {
		t.Fatal("changed wire bytes or exposed protected fields")
	}
	for _, field := range []string{"|11=stock|", "|58=[redacted]|", "|5001=[redacted]|", "|554=[redacted]|"} {
		if strings.Count(logs.String(), field) != 2 {
			t.Fatalf("incorrect display for %s", field)
		}
	}
	logs.Reset()
	tr.redact[35], tr.redact[34] = true, true
	l.OnIncoming(b)
	a := Application{Observer: tr.rec, redact: tr.redact}
	a.record(m, quickfix.SessionID{}, "downstream", "queued_upstream")
	if strings.Contains(logs.String(), "|35=D") || strings.Contains(logs.String(), "|34=77") ||
		strings.Count(logs.String(), "\"msg_type\":\"redacted\",\"sequence\":0") != 2 {
		t.Fatal("metadata redaction inconsistent")
	}
}

func TestApplicationTextFollowsRedactTags(t *testing.T) {
	tr, _ := traceTest(t, "upstream")
	for _, typ := range []string{"D", "8", "9", "j"} {
		t.Run(typ, func(t *testing.T) {
			m := framed(typ)
			m.Body.SetString(58, "invalid limit|check price\n")
			m.Body.SetString(554, "private")
			b := m.Bytes()
			original := bytes.Clone(b)
			tr.redact = nil
			visible := tr.render(b)
			if !strings.Contains(visible, `|58=invalid limit\x7ccheck price\x0a|`) || strings.Contains(visible, "private") {
				t.Fatal("expected escaped application text and masked credentials")
			}
			tr.redact = map[quickfix.Tag]bool{58: true}
			masked := tr.render(b)
			if !strings.Contains(masked, "|58=[redacted]|") || strings.Contains(masked, "invalid limit") {
				t.Fatal("explicit tag 58 mask ignored")
			}
			if !bytes.Equal(b, original) {
				t.Fatal("logging changed the original frame")
			}
		})
	}
}

func TestTraceRepeatedFieldsAndAmbiguousContent(t *testing.T) {
	tr, _ := traceTest(t, "upstream")
	tr.redact = map[quickfix.Tag]bool{600: true}
	m := framed("AB")
	group := quickfix.NewRepeatingGroup(555, quickfix.GroupTemplate{quickfix.GroupElement(600), quickfix.GroupElement(609)})
	for _, value := range []string{"OPT", "FUT"} {
		leg := group.Add()
		leg.SetString(600, "sensitive")
		leg.SetString(609, value)
	}
	m.Body.SetGroup(group)
	m.Body.SetString(11, "a|b\n\\")
	display := tr.render(m.Bytes())
	if !strings.Contains(display, "555=2|600=[redacted]|609=OPT|600=[redacted]|609=FUT|") ||
		!strings.Contains(display, "11=a\\x7cb\\x0a\\x5c|") || strings.Contains(display, "sensitive") {
		t.Fatal("lost group structure or displayed unsafe fields")
	}
	for _, bad := range []string{"35=A\x01", "35=D\x0135=D\x01", "10=000\x0111=sensitive\x01", "11=sensitive", "96=sensitive\x0111=sensitive\x01", "bad\x01"} {
		if tr.render([]byte(bad)) != "[omitted]" {
			t.Fatal("ambiguous display must fail closed")
		}
	}
}

func TestTraceSplitAndCombinedWrites(t *testing.T) {
	tr, out := traceTest(t, "upstream")
	l := engineLog{id: "test", trace: tr, recorder: tr.rec}
	logon := framed("A").Bytes()
	a := framed("D").Bytes()
	b := framed("AB").Bytes()
	l.OnOutgoing(logon)
	l.OnOutgoing(a)
	first := append(bytes.Clone(logon), a[:10]...)
	tr.write("test", first, len(first), nil)
	if strings.Contains(out.String(), "socket_written") {
		t.Fatal("confirmed admin or partial write")
	}
	last := append(bytes.Clone(a[10:]), b...)
	tr.write("test", last, len(last), nil)
	if strings.Count(out.String(), "socket_written") != 1 {
		t.Fatal("missing first match")
	}
	l.OnOutgoing(b)
	if strings.Count(out.String(), "socket_written") != 2 || strings.Contains(out.String(), "socket_trace_incomplete") {
		t.Fatal("write before handoff callback not matched")
	}
}

func TestTraceFailuresAndReconnect(t *testing.T) {
	tr, out := traceTest(t, "upstream")
	stream := tr.stream
	b := framed("D").Bytes()
	info := frameInfo{"D", 77}
	for reason, err := range map[string]error{"closed": net.ErrClosed, "short_write": nil, "timeout": os.ErrDeadlineExceeded, "write_error": errors.New("private")} {
		stream.begin()
		stream.handoff("test", b, info)
		tr.write("test", b, 1, err)
		tr.write("test", b, len(b), nil)
		if !strings.Contains(out.String(), reason) || !strings.Contains(out.String(), "socket_write_failed") || strings.Contains(out.String(), "private") ||
			strings.Contains(out.String(), "socket_written") {
			t.Fatal("incorrect write failure", reason)
		}
		out.Reset()
	}
	stream.begin()
	stream.handoff("test", b, info)
	stream.written("test", bytes.Repeat([]byte{'x'}, len(b)))
	stream.begin()
	stream.written("test", make([]byte, 2<<20+1))
	stream.begin()
	for i := 0; i < 4097; i++ {
		stream.handoff("test", b, info)
	}
	for _, reason := range []string{"frame_mismatch", "byte_limit", "frame_limit"} {
		if !strings.Contains(out.String(), reason) {
			t.Fatal("missing diagnostic", reason)
		}
	}
	stream.begin()
	stream.written("test", b)
	stream.begin()
	stream.handoff("test", b, info)
	if strings.Contains(out.String(), "socket_written") {
		t.Fatal("reused bytes from earlier connection")
	}
	stream.written("test", b)
	if strings.Count(out.String(), "socket_written") != 1 {
		t.Fatal("trace did not resume")
	}
}

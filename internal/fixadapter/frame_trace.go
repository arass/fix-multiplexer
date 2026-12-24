package fixadapter

import (
	"bytes"
	"errors"
	"net"
	"strconv"
	"strings"

	"fix-multiplexer/internal/config"
	"fix-multiplexer/internal/observability"
	"fix-multiplexer/internal/sessions"
	"github.com/quickfixgo/quickfix"
	"github.com/quickfixgo/quickfix/datadictionary"
)

// One per side. The engine provides complete frames. Only the upstream
// connection crosses a byte-stream bridge between the writer and the peer.
type frameTrace struct {
	side     string
	rec      *observability.Recorder
	registry *sessions.Registry
	dict     *datadictionary.DataDictionary
	redact   map[quickfix.Tag]bool
	messages bool
	stream   *writeStream
}

type frameInfo struct {
	typ string
	seq int
}

func (t *frameTrace) application(m *quickfix.Message) frameInfo {
	if m == nil {
		return frameInfo{}
	}
	typ, err := m.MsgType()
	if err != nil || config.IsAdmin(typ) || t.dict.Messages[typ] == nil {
		return frameInfo{}
	}
	seq, err := m.Header.GetInt(34)
	if err != nil || seq <= 0 {
		return frameInfo{}
	}
	if t.redact[35] {
		typ = "redacted"
	}
	if t.redact[34] {
		seq = 0
	}
	return frameInfo{typ, seq}
}

func (t *frameTrace) engine(id string, b []byte, m *quickfix.Message, inbound bool) {
	f := t.application(m)
	if f.typ != "" {
		dir, stage := "outbound", "writer_handoff"
		if inbound {
			dir, stage = "inbound", "engine_received"
		}
		display := ""
		if t.messages {
			// OnIncoming precedes session validation. Never display content
			// from a connection that has not completed Logon.
			if state, ok := t.registry.Get(id); !inbound || ok && state.LoggedOn {
				display = t.render(b)
			}
		}
		t.rec.Frame(t.side, id, dir, stage, f.typ, f.seq, len(b), display)
	}
	if !inbound && t.stream != nil {
		// Include administrative lengths to keep the two streams aligned.
		t.stream.handoff(id, b, f)
	}
}

func (t *frameTrace) write(id string, b []byte, n int, err error) {
	if err != nil || n != len(b) {
		reason := "write_error"
		var ne net.Error
		switch {
		case err == nil:
			reason = "short_write"
		case errors.Is(err, net.ErrClosed):
			reason = "closed"
		case errors.As(err, &ne) && ne.Timeout():
			reason = "timeout"
		}
		t.rec.WriteFailure(t.side, id, reason, len(b), n)
		if t.stream != nil {
			t.stream.stop()
		}
		return
	}
	if !t.rec.DebugEnabled() {
		return
	}
	if t.stream != nil {
		t.stream.written(id, b)
		return
	}
	// QuickFIX/Go's acceptor writer calls Write once per frame.
	t.confirm(id, t.application(diagnosticMessage(b)), n)
}

func (t *frameTrace) confirm(id string, f frameInfo, n int) {
	if f.typ != "" {
		t.rec.Frame(t.side, id, "outbound", "socket_written", f.typ, f.seq, n, "")
	}
}

// Render the original field order after QuickFIX parsing. FieldMap iteration
// would lose repeated occurrences inside groups. This is display-only masking,
// never used to frame, validate, modify or route a message.
func (t *frameTrace) render(b []byte) string {
	const omitted = "[omitted]"
	var out strings.Builder
	seenType := false
	for len(b) != 0 {
		field, rest, ok := bytes.Cut(b, []byte{1})
		key, value, sep := bytes.Cut(field, []byte{'='})
		tag, err := strconv.Atoi(string(key))
		if !ok || !sep || err != nil || tag <= 0 || tag == 10 && len(rest) != 0 {
			return omitted
		}
		if tag == 35 {
			if seenType || config.IsAdmin(string(value)) {
				return omitted
			}
			seenType = true
		}
		out.Write(key)
		out.WriteByte('=')
		ft := t.dict.FieldTypeByTag[tag]
		switch {
		case ft != nil && (ft.Type == "DATA" || ft.Type == "XMLDATA"):
			// Binary values may contain delimiters and apparent tag numbers.
			return omitted
		case t.redact[quickfix.Tag(tag)] || protectedTag(tag):
			out.WriteString("[redacted]")
		default:
			for _, ch := range value {
				if ch == '|' || ch == '\\' || ch < 32 || ch >= 127 {
					const hex = "0123456789abcdef"
					out.WriteString("\\x")
					out.WriteByte(hex[ch>>4])
					out.WriteByte(hex[ch&15])
				} else {
					out.WriteByte(ch)
				}
			}
		}
		out.WriteByte('|')
		b = rest
	}
	return out.String()
}

func protectedTag(tag int) bool {
	switch tag {
	case 89, 91, 96, 213, 553, 554, 925, 1400, 1402, 1404: // signatures, raw data, credentials
		return true
	case 1, 79, 440, 671, 49, 56: // accounts and session identities
		return true
	case 161, 355, 444, 496, 868, 927, 929: // Application Text (58) follows logging.redact_tags.
		return true
	}
	return false
}

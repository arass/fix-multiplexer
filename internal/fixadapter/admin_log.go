package fixadapter

import (
	"bytes"
	"strings"

	"github.com/quickfixgo/quickfix"
)

// During Logon, QuickFIX can disconnect on Logout or Reject before FromAdmin.
// Observe the engine's complete frames, including final outbound sequence numbers.
// Only inbound processing shares the serialized session callback state. Outbound
// logging can run concurrently and must never inspect the handshake state.
func (l *engineLog) adminFrame(m *quickfix.Message, inbound bool) {
	p := l.upstream
	phase := "session"
	direction := "outbound"
	if inbound {
		direction = "inbound"
		if p.proof != nil {
			phase = "sync"
		} else if p.awaiting {
			phase = "logon"
			if p.requested {
				phase = "reset"
			}
		}
	}
	if m == nil {
		if phase == "reset" {
			p.unconfirmed = "unparseable_frame"
		}
		if inbound && phase != "session" {
			l.recorder.UpstreamAdmin(l.id, direction, "unparsed", "phase", phase)
		}
		return
	}
	typ, _ := m.MsgType()
	if phase == "reset" {
		// The validated callback can give a more specific reason later.
		switch typ {
		case "5":
			p.unconfirmed = "peer_logout"
		case "3":
			p.unconfirmed = "peer_reject"
		case "A":
			p.unconfirmed = "logon_failed_validation"
		default:
			p.unconfirmed = "unexpected_message"
		}
	}
	if !l.recorder.DebugEnabled() {
		return
	}
	switch typ {
	case "A", "2", "3", "4", "5":
	default:
		if phase == "session" || phase == "sync" {
			return
		}
		typ = "unexpected"
	}
	var fields []any
	if inbound {
		fields = append(fields, "phase", phase)
	}
	if seq, err := m.Header.GetInt(34); err == nil && !l.redact[34] {
		fields = append(fields, "sequence", seq)
	}
	number := func(tag quickfix.Tag, key string) {
		if n, err := m.Body.GetInt(tag); err == nil && !l.redact[tag] {
			fields = append(fields, key, n)
		}
	}
	flag := func(tag quickfix.Tag, key string) {
		if l.redact[tag] {
			return
		}
		value := "absent"
		if m.Body.Has(tag) {
			switch v, err := m.Body.GetBool(tag); {
			case err != nil:
				value = "invalid"
			case v:
				value = "Y"
			default:
				value = "N"
			}
		}
		fields = append(fields, key, value)
	}
	switch typ {
	case "A":
		flag(141, "reset_flag")
		number(789, "next_expected")
		if inbound {
			fields = append(fields, "expected", p.store.NextTargetMsgSeqNum())
		}
	case "2":
		number(7, "begin_seq")
		number(16, "end_seq")
	case "4":
		flag(123, "gap_fill")
		number(36, "new_seq")
	case "3", "5":
		if typ == "3" {
			number(45, "ref_seq")
			number(371, "ref_tag")
			number(373, "reject_code")
		} else {
			number(1409, "session_status")
		}
		if !l.redact[58] {
			text, _ := m.Body.GetString(58)
			fields = append(fields, "text_category", textCategory(text))
		}
	}
	if l.redact[35] {
		typ = "redacted"
	}
	l.recorder.UpstreamAdmin(l.id, direction, typ, fields...)
}

// The QuickFIX parser expects a complete frame. A truncated diagnostic
// input must never interrupt the engine or expose a parser error with data.
func diagnosticMessage(b []byte) (m *quickfix.Message) {
	defer func() {
		if recover() != nil {
			m = nil
		}
	}()
	m = quickfix.NewMessage()
	if quickfix.ParseMessage(m, bytes.NewBuffer(b)) != nil {
		return nil
	}
	return m
}

// Tag 58 can echo credentials or an entire rejected message. Emit only a
// coarse hint. Neither the text nor its classification affects recovery.
func textCategory(text string) string {
	s := strings.ToLower(text)
	switch {
	case s == "":
		return "absent"
	case strings.Contains(s, "password"), strings.Contains(s, "credential"), strings.Contains(s, "authentication"):
		return "authentication"
	case strings.Contains(s, "reset"), strings.Contains(s, "141="):
		return "reset"
	case strings.Contains(s, "seqnum"), strings.Contains(s, "sequence"), strings.Contains(s, "seqno"):
		if strings.Contains(s, "too low") {
			return "sequence_too_low"
		}
		if strings.Contains(s, "too high") {
			return "sequence_too_high"
		}
		return "sequence"
	case strings.Contains(s, "compid"):
		return "session_id"
	case strings.Contains(s, "already logged"), strings.Contains(s, "duplicate session"):
		return "duplicate_session"
	default:
		return "other"
	}
}

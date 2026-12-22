package fixadapter

import (
	"strings"

	"fix-multiplexer/internal/observability"
	"fix-multiplexer/internal/transport"
	"github.com/quickfixgo/quickfix"
)

// Engine event formats sometimes interpolate raw frames or credentials. Never
// format them or emit their arguments; report a generic operational error only.
type logFactory struct {
	trace    *frameTrace
	onSent   func([]byte)
	recorder *observability.Recorder
	pool     *transport.Pool
	pending  *transport.Pending
	upstream *upstreamReset
	redact   map[quickfix.Tag]bool
}

func (f logFactory) Create() (quickfix.Log, error) {
	return &engineLog{recorder: f.recorder, pool: f.pool, pending: f.pending}, nil
}
func (f logFactory) CreateSessionLog(id quickfix.SessionID) (quickfix.Log, error) {
	return &engineLog{recorder: f.recorder, id: id.String(), pool: f.pool, pending: f.pending, upstream: f.upstream, redact: f.redact, onSent: f.onSent, trace: f.trace}, nil
}

type engineLog struct {
	trace    *frameTrace
	onSent   func([]byte)
	recorder *observability.Recorder
	id       string
	pool     *transport.Pool
	pending  *transport.Pending
	upstream *upstreamReset
	redact   map[quickfix.Tag]bool
}

func (l *engineLog) OnIncoming(b []byte) {
	if l.pool != nil {
		l.pool.Consume(l.id, len(b))
	}
	l.frame(b, true)
}
func (l *engineLog) OnOutgoing(b []byte) {
	if l.onSent != nil {
		l.onSent(b)
	}
	if l.pending != nil {
		l.pending.Sent(b)
	}
	l.frame(b, false)
}

func (l *engineLog) frame(b []byte, inbound bool) {
	admin := l.upstream != nil && (l.recorder.DebugEnabled() || inbound && l.upstream.requested)
	if !admin && l.trace == nil {
		return
	}
	m := diagnosticMessage(b)
	if admin {
		l.adminFrame(m, inbound)
	}
	if l.trace != nil {
		l.trace.engine(l.id, b, m, inbound)
	}
}
func (l *engineLog) OnEvent(format string)                    { l.event(format) }
func (l *engineLog) OnEventf(format string, _ ...interface{}) { l.event(format) }
func (l *engineLog) event(format string) {
	for _, prefix := range []string{"Invalid", "Msg Parse Error", "Resend Msg Parse Error", "error", "Error", "Failed", "Connection Terminated", "Message Rejected"} {
		if strings.HasPrefix(format, prefix) {
			l.recorder.EngineError(l.id)
			return
		}
	}
}

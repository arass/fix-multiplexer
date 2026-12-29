// Package observability defaults to metadata. Only explicitly enabled,
// already redacted application renderings may enter the structured log.
package observability

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"fix-multiplexer/internal/fileoutput"
)

type Recorder struct {
	log                                *slog.Logger
	level                              slog.LevelVar
	Replay, EngineErrors, AuthFailures atomic.Uint64
	IPDenials                          atomic.Uint64
	Errors                             chan struct{}
	errorMu                            sync.Mutex
	lastErrorLog                       time.Time
	suppressedErrors                   uint64
	now                                func() time.Time
	ipMu                               sync.Mutex
	lastIPLog                          time.Time
	suppressedIPDenials                uint64
}

func New(w io.Writer) *Recorder {
	r := &Recorder{Errors: make(chan struct{}, 1), now: time.Now}
	r.log = slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: &r.level}))
	return r
}

// SetLevel receives the validated logging.level at startup.
func (r *Recorder) SetLevel(name string) {
	var level slog.Level
	if level.UnmarshalText([]byte(name)) == nil {
		r.level.Set(level)
	}
}

func (r *Recorder) DebugEnabled() bool { return r.level.Level() <= slog.LevelDebug }

func (r *Recorder) UpstreamAdmin(id, direction, typ string, fields ...any) {
	r.log.Debug("upstream_admin", append([]any{"side", "upstream", "session", Label(id), "direction", direction, "msg_type", typ}, fields...)...)
}

func (r *Recorder) ResetUnconfirmed(id, reason string) {
	r.log.Warn("gateway", "side", "upstream", "session", Label(id), "reason", reason,
		"outcome", "upstream automatic reset unconfirmed, verify peer state before relying on recovery")
}

func (r *Recorder) OperationalError(outcome string) { r.log.Error("gateway", "outcome", outcome) }
func Label(id string) string {
	sum := sha256.Sum256([]byte(id))
	return "s_" + hex.EncodeToString(sum[:8])
}
func (r *Recorder) Application(direction, id, typ string, sequence int, outcome string, possibleDuplicate bool, original time.Time) {
	fields := []any{"direction", direction, "session", Label(id), "msg_type", typ, "sequence", sequence, "outcome", outcome}
	if possibleDuplicate {
		fields = append(fields, "possible_duplicate", true)
		if !original.IsZero() {
			fields = append(fields, "original_sending_time", original.UTC())
		}
	}
	r.log.Info("application", fields...)
}

func (r *Recorder) UpstreamRecovered(id string, attempts int, elapsed time.Duration) {
	r.log.Info("upstream_recovered", "side", "upstream", "session", Label(id),
		"logon_attempts", attempts, "elapsed_ms", elapsed.Milliseconds())
}

// Frame records an engine or socket observation. The adapter supplies only
// sanitized application fields. Never pass raw FIX or transport error text.
func (r *Recorder) Frame(side, id, direction, stage, typ string, sequence, size int, display string) {
	fields := []any{"side", side, "session", Label(id), "direction", direction, "stage", stage,
		"msg_type", typ, "sequence", sequence, "bytes", size}
	if display != "" {
		r.log.Info("fix_frame", append(fields, "fix", display)...)
		return
	}
	r.log.Debug("fix_frame", fields...)
}

func (r *Recorder) WriteFailure(side, id, reason string, requested, written int) {
	r.log.Error("socket_write_failed", "side", side, "session", Label(id), "direction", "outbound",
		"reason", reason, "requested_bytes", requested, "written_bytes", written)
}

func (r *Recorder) TraceLost(id, reason string) {
	r.log.Warn("socket_trace_incomplete", "side", "upstream", "session", Label(id), "reason", reason)
}
func (r *Recorder) Session(id string, upstream, loggedOn bool) {
	side := "downstream"
	if upstream {
		side = "upstream"
	}
	r.log.Info("session", "side", side, "session", Label(id), "logged_on", loggedOn)
}

func (r *Recorder) SequenceMismatch(id string, clientNumber, expected, received int, action string) {
	if clientNumber > 0 {
		r.log.Warn("logon_sequence_too_low", "side", "downstream", "client_number", clientNumber,
			"session", Label(id), "expected", expected, "received", received, "action", action)
		return
	}
	r.log.Warn("logon_sequence_too_low", "side", "upstream", "session", Label(id),
		"expected", expected, "received", received, "action", action)
}

func (r *Recorder) UpstreamFailure(id, stage, action string) {
	r.log.Warn("upstream_connection_failed", "side", "upstream", "session", Label(id), "stage", stage, "action", action)
}

func (r *Recorder) ClientReset(id string, clientNumber int) {
	r.log.Warn("downstream_reset", "side", "downstream", "session", Label(id), "client_number", clientNumber,
		"detail", "Previous replay history cleared for this session")
}

func (r *Recorder) ClientResetRejected(id string, clientNumber int, reason string) {
	r.errorEvent("downstream_reset_rejected", id, reason, "side", "downstream", "client_number", clientNumber)
}
func (r *Recorder) EngineError(id string) {
	r.EngineErrors.Add(1)
	select {
	case r.Errors <- struct{}{}:
	default:
	}
	r.errorEvent("engine_error", id, "suppressed to protect FIX content")
}
func (r *Recorder) AuthenticationFailure(id string, clientNumber int) {
	r.AuthFailures.Add(1)
	r.errorEvent("authentication_failed", id, "invalid credentials", "side", "downstream", "client_number", clientNumber,
		"action", "Check this client's configured password against Logon tag 554")
}

// IPDenied logs only an OS-observed IP and hashed session identity. Its separate
// global limit keeps engine errors from hiding the first IP-policy diagnostic.
func (r *Recorder) IPDenied(id string, source netip.Addr) {
	r.IPDenials.Add(1)
	r.ipMu.Lock()
	defer r.ipMu.Unlock()
	now := r.now()
	if !r.lastIPLog.IsZero() && !now.Before(r.lastIPLog) && now.Sub(r.lastIPLog) < time.Second {
		r.suppressedIPDenials++
		return
	}
	ip := "unknown"
	if source.IsValid() {
		ip = source.Unmap().WithZone("").String()
	}
	r.log.Warn("connection_ip_denied", "session", Label(id), "source_ip", ip,
		"reason", "source IP not in client allowed_ips", "suppressed_denials", r.suppressedIPDenials)
	r.suppressedIPDenials = 0
	r.lastIPLog = now
}
func (r *Recorder) errorEvent(event, id, detail string, fields ...any) {
	// Bound unauthenticated error-log floods while keeping every event in its
	// metric. Summarize suppressed events on the next emitted error.
	r.errorMu.Lock()
	defer r.errorMu.Unlock()
	now := r.now()
	if !r.lastErrorLog.IsZero() && !now.Before(r.lastErrorLog) && now.Sub(r.lastErrorLog) < time.Second {
		r.suppressedErrors++
		return
	}
	suppressed := r.suppressedErrors
	r.suppressedErrors = 0
	r.lastErrorLog = now
	r.log.Error(event, append([]any{"session", Label(id), "detail", detail, "suppressed_errors", suppressed}, fields...)...)
}
func (r *Recorder) Operational(outcome string) { r.log.Info("gateway", "outcome", outcome) }

func (r *Recorder) OutputFailure(name, reason string) {
	r.log.Error("file_output_failed", "output", Label(name), "reason", reason)
}

type Session struct {
	ID                string
	LoggedOn, Enabled bool
}
type Snapshot struct {
	Blocked                                                                               uint64
	Ready                                                                                 bool
	Forwarded, Failed, Dropped, Recipients, Replays, EngineErrors, AuthFailures, Cleanups uint64
	IPDenials                                                                             uint64
	QueueBytes, QueueDepth, StoreBytes                                                    int64
	EngineQueueBytes                                                                      int64
	StoreWarning                                                                          bool
	Sessions                                                                              []Session
	FileOutputs                                                                           []fileoutput.Snapshot
}
type Provider interface{ Snapshot() Snapshot }
type ProviderFunc func() Snapshot

func (f ProviderFunc) Snapshot() Snapshot { return f() }

func Handler(p Provider) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/live", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		fmt.Fprintln(w, "live")
	})
	mux.HandleFunc("/ready", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if !p.Snapshot().Ready {
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprintln(w, "not ready")
			return
		}
		fmt.Fprintln(w, "ready")
	})
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		s := p.Snapshot()
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		w.Header().Set("Cache-Control", "no-store")
		for _, v := range []struct {
			name  string
			value uint64
		}{{"forwarded_total", s.Forwarded}, {"failed_total", s.Failed}, {"blocked_total", s.Blocked}, {"dropped_total", s.Dropped}, {"fanout_recipients_total", s.Recipients}, {"replays_total", s.Replays}, {"engine_errors_total", s.EngineErrors}, {"auth_failures_total", s.AuthFailures}, {"ip_denials_total", s.IPDenials}, {"cleanup_total", s.Cleanups}} {
			fmt.Fprintf(w, "fix_mux_%s %d\n", v.name, v.value)
		}
		fmt.Fprintf(w, "fix_mux_queue_bytes %d\nfix_mux_queue_depth %d\nfix_mux_store_bytes %d\nfix_mux_ready %d\nfix_mux_store_warning %d\n", s.QueueBytes, s.QueueDepth, s.StoreBytes, boolean(s.Ready), boolean(s.StoreWarning))
		fmt.Fprintf(w, "fix_mux_engine_queue_bytes %d\n", s.EngineQueueBytes)
		for _, session := range s.Sessions {
			fmt.Fprintf(w, "fix_mux_session_logged_on{session=%q} %d\nfix_mux_session_enabled{session=%q} %d\n", Label(session.ID), boolean(session.LoggedOn), Label(session.ID), boolean(session.Enabled))
		}
		for _, output := range s.FileOutputs {
			label := Label(output.Name)
			fmt.Fprintf(w, "fix_mux_file_output_healthy{output=%q} %d\nfix_mux_file_output_written_total{output=%q} %d\nfix_mux_file_output_dropped_total{output=%q} %d\nfix_mux_file_output_queue_bytes{output=%q} %d\nfix_mux_file_output_queue_depth{output=%q} %d\n", label, boolean(output.Healthy), label, output.Written, label, output.Dropped, label, output.QueueBytes, label, output.QueueDepth)
		}
	})
	return mux
}
func boolean(v bool) int {
	if v {
		return 1
	}
	return 0
}

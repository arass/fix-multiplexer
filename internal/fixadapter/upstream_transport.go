package fixadapter

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"os"
	"strconv"
	"sync/atomic"
	"time"

	"fix-multiplexer/internal/config"
	"fix-multiplexer/internal/transport"
	"github.com/quickfixgo/quickfix"
)

// QuickFIX/Go has one fixed reconnect interval. Let it wait one second,
// then hold ordinary reconnects at the private listener until their normal
// deadline. Waiting BEFORE the TLS handshake prevents the engine starting a
// Logon timer or consuming a sender number while the gateway is backing off.
type reconnectListener struct {
	net.Listener
	interval time.Duration
	next     atomic.Pointer[time.Time]
	stop     chan struct{}
}

func (l *reconnectListener) schedule(reset bool) {
	if reset {
		l.next.Store(nil)
		return
	}
	deadline := time.Now().Add(l.interval)
	l.next.Store(&deadline)
}

func (l *reconnectListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	if deadline := l.next.Load(); deadline != nil {
		select {
		case <-time.After(time.Until(*deadline)):
		case <-l.stop:
			c.Close()
			return nil, net.ErrClosed
		}
	}
	return c, nil
}

func (r *Runtime) prepareUpstreamTransport(c config.Config, settings *quickfix.Settings) error {
	var secure *tls.Config
	if c.Upstream.TLSEnabled {
		secure = &tls.Config{MinVersion: tls.VersionTLS12, ServerName: c.Upstream.TLS.ServerName}
		if secure.ServerName == "" {
			secure.ServerName = c.Upstream.Host
		}
		if path := c.Upstream.TLS.CAFile; path != "" {
			data, err := os.ReadFile(path)
			if err != nil {
				return errors.New("cannot read upstream TLS CA")
			}
			secure.RootCAs = x509.NewCertPool()
			if !secure.RootCAs.AppendCertsFromPEM(data) {
				return errors.New("invalid upstream TLS CA")
			}
		}
		if c.Upstream.TLS.CertFile != "" {
			cert, err := tls.LoadX509KeyPair(c.Upstream.TLS.CertFile, c.Upstream.TLS.KeyFile)
			if err != nil {
				return errors.New("cannot load upstream TLS client identity")
			}
			secure.Certificates = []tls.Certificate{cert}
		}
	}
	privateTLS, err := privateBridgeTLS(settings)
	if err != nil {
		return err
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return errors.New("cannot bind private upstream transport")
	}
	if c.Upstream.ResetOnLogon == "auto" && c.Upstream.ReconnectInterval > time.Second {
		settings.GlobalSettings().Set("ReconnectInterval", "1s")
		r.Application.reconnect = &reconnectListener{Listener: l, interval: c.Upstream.ReconnectInterval, stop: make(chan struct{})}
		l = r.Application.reconnect
	}
	r.UpstreamTransport = transport.New(1, c.Service.MaxMessageBytes, func() { r.Observer.EngineError("upstream_transport") })
	dial := func(ctx context.Context) (net.Conn, error) {
		d := &net.Dialer{Timeout: 5 * time.Second}
		address := net.JoinHostPort(c.Upstream.Host, strconv.Itoa(c.Upstream.Port))
		var conn net.Conn
		var err error
		if secure != nil {
			conn, err = (&tls.Dialer{NetDialer: d, Config: secure}).DialContext(ctx, "tcp", address)
		} else {
			conn, err = d.DialContext(ctx, "tcp", address)
		}
		r.Application.upstreamDialFailed.Store(err != nil)
		if err != nil && ctx.Err() == nil {
			r.Observer.UpstreamFailure(r.Application.Upstream.String(), "transport", "Check host, port, network access, source IP allowlist and TLS settings")
		}
		return conn, err
	}
	r.bridge = transport.NewBridge(tls.NewListener(l, privateTLS), r.UpstreamTransport, r.Application.Upstream.String(), dial)
	host, port, _ := net.SplitHostPort(l.Addr().String())
	// The engine authenticates the private loopback bridge separately from the
	// bridge's independently verified TLS connection to the counterparty.
	settings.GlobalSettings().Set("SocketConnectHost", host)
	settings.GlobalSettings().Set("SocketConnectPort", port)
	return nil
}

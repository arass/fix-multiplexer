package observability

import (
	"log/slog"
	"net"
	"net/netip"
	"path"
	"regexp"
	"strconv"
	"strings"

	"fix-multiplexer/internal/buildinfo"
	"fix-multiplexer/internal/config"
	"github.com/quickfixgo/quickfix"
)

// Startup accepts a validated, defaulted configuration. Select fields explicitly.
// Never serialize a configuration section, secret reference or filesystem path.
func (r *Recorder) Startup(b buildinfo.Info, c config.Config) {
	r.log.Info("build_info", "version", b.Version, "commit", b.Commit, "dirty", b.Dirty,
		"built_at", b.BuiltAt, "go_version", b.GoVersion, "platform", b.Platform)

	u, d := c.Upstream, c.Downstream
	// Use the same validated listener as QuickFIX, independent of any Docker port mapping.
	listenHost, port, _ := net.SplitHostPort(d.Listen)
	listenPort, _ := strconv.Atoi(port)
	enabled := 0
	for _, client := range d.Clients {
		if !client.Disabled {
			enabled++
		}
	}
	r.log.Info("startup_config",
		"fix_version", u.Version, "dictionary", dictionaryName(u.Dictionary),
		"application_validation", c.Service.ApplicationValidation,
		"logging_level", c.Logging.Level, "logging_mode", c.Logging.Mode,
		slog.Group("upstream",
			"session", sessionLabel(u.Version, u.Sender, u.Target),
			"host", hostLabel(u.Host, c.Logging.ShowUpstreamHost), "port", u.Port,
			"tls_enabled", u.TLSEnabled, "reconnect_interval", u.ReconnectInterval.String(),
			"reset_on_logon", u.ResetOnLogon, "reset_on_logout", u.ResetOnLogout,
			"reset_on_disconnect", u.ResetOnDisconnect, "allow_live_reset", u.AllowLiveReset,
			"app_message_types", u.AppTypes),
		slog.Group("downstream",
			"listen_host", hostLabel(listenHost, c.Logging.ShowDownstreamHost), "listen_port", listenPort,
			"clients", len(d.Clients), "enabled_clients", enabled,
			"tls_enabled", d.TLSEnabled, "require_client_cert", d.TLSEnabled && d.TLS.RequireClientCert,
			"reset_on_logon", d.ResetOnLogon),
		slog.Group("fanout", "mode", c.Fanout.Mode, "app_message_types", c.Fanout.AppTypes,
			"deny_message_types", c.Fanout.DenyTypes),
		"file_outputs", len(c.Outputs))

	if !r.DebugEnabled() {
		return
	}
	r.log.Debug("startup_limits", "max_message_bytes", c.Service.MaxMessageBytes,
		"upstream_queue_messages", c.Service.UpstreamQueue,
		"downstream_queue_messages_per_client", c.Service.DownstreamQueue)
	for i, client := range d.Clients {
		r.log.Debug("client_policy", "client_number", i+1,
			"session", sessionLabel(d.Version, d.Target, client.Sender),
			"enabled", !client.Disabled, "read_only", client.ReadOnly,
			"ip_restricted", client.AllowedIPs != nil, "allowed_ip_count", len(client.AllowedIPs),
			"receive_message_types", client.ReceiveMessageTypes)
	}
}

func sessionLabel(version, sender, target string) string {
	return Label(quickfix.SessionID{BeginString: version, SenderCompID: sender, TargetCompID: target}.String())
}

// Only show bare hostnames or literal IP addresses when explicitly enabled.
// Keep malformed endpoints (for example URLs with userinfo) masked.
var bareHost = regexp.MustCompile("^[A-Za-z0-9._-]{1,253}$")
var bareDictionary = regexp.MustCompile("^[A-Za-z0-9._-]{1,128}$")

func hostLabel(host string, show bool) string {
	if show {
		ip, err := netip.ParseAddr(host)
		if bareHost.MatchString(host) || err == nil && ip.Zone() == "" {
			return host
		}
	}
	return "masked-" + Label(host)
}

func dictionaryName(file string) string {
	if file == "" {
		return "FIX44.xml"
	}
	name := path.Base(strings.ReplaceAll(file, "\\", "/"))
	if !bareDictionary.MatchString(name) {
		return "custom"
	}
	return name
}

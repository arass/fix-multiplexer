package observability

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"fix-multiplexer/internal/buildinfo"
	"fix-multiplexer/internal/config"
)

func TestStartupDiagnostics(t *testing.T) {
	const private = "SENSITIVE"
	c := config.Defaults()
	c.Upstream.Host = "private.example.test"
	c.Upstream.Port = 9876
	c.Upstream.Dictionary = "C:\\SENSITIVE\\FIX44-orders.xml"
	c.Upstream.Sender = "SENSITIVE-MUX"
	c.Upstream.Target = "SENSITIVE-PEER"
	c.Upstream.Username.Env = private
	c.Upstream.Password.File = private
	c.Upstream.TLS.KeyFile = private
	c.Downstream.Target = "SENSITIVE-ACCEPTOR"
	c.Downstream.Listen = "192.0.2.7:9879"
	c.Downstream.Clients = []config.Client{
		{Sender: "SENSITIVE-ONE", AllowedIPs: []string{"192.0.2.5"}, Password: config.Secret{Env: private}},
		{Sender: "SENSITIVE-TWO", Disabled: true, ReadOnly: true, ReceiveMessageTypes: []string{}},
	}
	c.Upstream.AppTypes = []string{"AB"}
	c.Fanout.DenyTypes = []string{"9"}
	dirty := true
	build := buildinfo.Info{Version: "v1.2.3", Commit: "abcdef0", Dirty: &dirty}
	for _, level := range []string{"info", "debug", "warn", "error"} {
		t.Run(level, func(t *testing.T) {
			var out bytes.Buffer
			rec := New(&out)
			c.Logging.Level = level
			rec.SetLevel(level)
			rec.Startup(build, c)
			if level == "warn" || level == "error" {
				if out.Len() != 0 {
					t.Fatal("ignored threshold")
				}
				return
			}
			logs := out.String()
			for _, hidden := range []string{private, c.Upstream.Host, "192.0.2.5", "192.0.2.7", "password", "key_file"} {
				if strings.Contains(logs, hidden) {
					t.Fatalf("exposed %q", hidden)
				}
			}
			for _, want := range []string{`"msg":"build_info"`, `"version":"v1.2.3"`, `"dirty":true`, `"msg":"startup_config"`, `"dictionary":"FIX44-orders.xml"`, `"port":9876`, `"reset_on_logon":"auto"`, `"enabled_clients":1`, `"app_message_types":["AB"]`, `"deny_message_types":["9"]`} {
				if !strings.Contains(logs, want) {
					t.Fatalf("missing %s", want)
				}
			}
			lines := strings.Split(strings.TrimSpace(logs), "\n")
			for _, line := range lines {
				if !json.Valid([]byte(line)) {
					t.Fatal("invalid JSON")
				}
			}
			if len(lines) != 2 && level == "info" {
				t.Fatal("verbose policy at info")
			}
			if !strings.Contains(logs, `"listen_port":9879`) {
				t.Error("missing downstream FIX listener port")
			}
			if level == "debug" {
				if len(lines) != 5 || !strings.Contains(lines[2], "startup_limits") ||
					!strings.Contains(lines[3], Label("FIX.4.4:SENSITIVE-ACCEPTOR->SENSITIVE-ONE")) ||
					!strings.Contains(lines[3], `"receive_message_types":null`) ||
					!strings.Contains(lines[4], `"receive_message_types":[]`) {
					t.Fatal("wrong detail or lost policy distinctions")
				}
			}
		})
	}
}

func TestStartupListener(t *testing.T) {
	for _, tc := range []struct {
		listen, host     string
		port             int
		showDown, showUp bool
	}{
		{"0.0.0.0:9879", "0.0.0.0", 9879, false, false},
		{"192.0.2.7:15555", "192.0.2.7", 15555, false, true},
		{"[2001:db8::7]:24001", "2001:db8::7", 24001, true, false},
	} {
		t.Run(tc.listen, func(t *testing.T) {
			c := config.Defaults()
			c.Upstream.Host, c.Upstream.Port = "upstream.example.test", 4567
			c.Downstream.Listen = tc.listen
			c.Logging.ShowDownstreamHost, c.Logging.ShowUpstreamHost = tc.showDown, tc.showUp
			var out bytes.Buffer
			New(&out).Startup(buildinfo.Info{}, c)
			var event struct {
				Upstream struct {
					Host string
					Port int
				}
				Downstream struct {
					Host string `json:"listen_host"`
					Port int    `json:"listen_port"`
				}
			}
			decoder := json.NewDecoder(&out)
			if err := decoder.Decode(new(json.RawMessage)); err != nil {
				t.Fatal(err)
			}
			if err := decoder.Decode(&event); err != nil {
				t.Fatal(err)
			}
			if event.Downstream.Host != hostLabel(tc.host, tc.showDown) || event.Downstream.Port != tc.port {
				t.Error("wrong downstream address visibility or listener port")
			}
			if event.Upstream.Host != hostLabel(c.Upstream.Host, tc.showUp) || event.Upstream.Port != c.Upstream.Port {
				t.Error("wrong upstream address visibility or destination port")
			}
		})
	}
}

func TestStartupEndpointPrivacy(t *testing.T) {
	for _, host := range []string{"localhost", "192.0.2.1", "2001:db8::1"} {
		if hostLabel(host, true) != host || hostLabel(host, false) == host {
			t.Error("incorrect host visibility", host)
		}
	}
	if !strings.HasPrefix(hostLabel("user:secret@example.test", true), "masked-") {
		t.Fatal("exposed user info")
	}
	if dictionaryName("") != "FIX44.xml" || dictionaryName("some/path/unsafe\nname") != "custom" {
		t.Fatal("unsafe dictionary name")
	}
}

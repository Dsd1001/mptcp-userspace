package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"testing"
	"time"

	"mptcp-desktop/engine/multipath"
	"mptcp-desktop/engine/provision/provisiontest"
)

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func validTunnel(t *testing.T) TunnelConfig {
	t.Helper()
	key, err := multipath.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	return TunnelConfig{SchemaVersion: tunnelSchema, Kind: tunnelKind,
		Tunnel:   Tunnel{TransportKey: key, SchedulerMode: "auto", Relays: []Relay{{Host: "192.0.2.1", Port: 8849}, {Host: "192.0.2.2", Port: 8849}}},
		Landings: Landings{Entries: []Entry{{Route: "hkbn", ListenPort: 11001}, {Route: "hkt", ListenPort: 11002}}}}
}

func TestTunnelConfigValidation(t *testing.T) {
	c := validTunnel(t)
	b, _ := json.Marshal(c)
	if _, err := readTunnel(b); err != nil {
		t.Fatal(err)
	}
	if got, err := c.selectEntries([]string{"hkt"}); err != nil || len(got.Landings.Entries) != 1 || got.Landings.Entries[0].Route != "hkt" {
		t.Fatalf("select: %+v %v", got.Landings.Entries, err)
	}
	if _, err := c.selectEntries([]string{"none"}); err == nil {
		t.Fatal("unknown entry selected")
	}
	for name, mutate := range map[string]func(*TunnelConfig){
		"old schema":        func(c *TunnelConfig) { c.SchemaVersion = 3 },
		"kind":              func(c *TunnelConfig) { c.Kind = "bundle" },
		"key":               func(c *TunnelConfig) { c.Tunnel.TransportKey = "x" },
		"no relays":         func(c *TunnelConfig) { c.Tunnel.Relays = nil },
		"duplicate relay":   func(c *TunnelConfig) { c.Tunnel.Relays = append(c.Tunnel.Relays, c.Tunnel.Relays[0]) },
		"duplicate port":    func(c *TunnelConfig) { c.Landings.Entries[1].ListenPort = 11001 },
		"duplicate route":   func(c *TunnelConfig) { c.Landings.Entries[1].Route = "hkbn" },
		"weighted capacity": func(c *TunnelConfig) { c.Tunnel.SchedulerMode = "weighted" },
		"loop":              func(c *TunnelConfig) { c.Tunnel.Relays[0] = Relay{Host: "127.0.0.1", Port: 11001} },
	} {
		b := c
		b.Tunnel.Relays = append([]Relay(nil), c.Tunnel.Relays...)
		b.Landings.Entries = append([]Entry(nil), c.Landings.Entries...)
		mutate(&b)
		raw, _ := json.Marshal(b)
		if _, err := readTunnel(raw); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestLocalLandings(t *testing.T) {
	c := validTunnel(t)
	c.Local = []Entry{{Route: "local-1", Name: "NAS", ListenPort: 11003, Address: "nas.example.com:8443"}, {Route: "local-2", ListenPort: 11001, Address: "192.0.2.9:22"}}
	raw, _ := json.Marshal(c)
	c, err := readTunnel(raw)
	if err != nil {
		t.Fatal(err)
	}
	open, blocked := c.entries()
	if len(open) != 3 || open[2].target() != "nas.example.com:8443" || open[0].target() != "hkbn" || len(blocked) != 1 || blocked[0].Route != "local-2" {
		t.Fatalf("open %+v blocked %+v", open, blocked)
	}
	if got, err := c.selectEntries([]string{"hkt", "local-1"}); err != nil || len(got.Landings.Entries) != 1 || len(got.Local) != 1 {
		t.Fatalf("select: %+v %v", got, err)
	}
	for name, mutate := range map[string]func(*TunnelConfig){
		"no address":     func(c *TunnelConfig) { c.Local[0].Address = "" },
		"bad address":    func(c *TunnelConfig) { c.Local[0].Address = "nas:80" },
		"bad port":       func(c *TunnelConfig) { c.Local[0].Address = "192.0.2.9:0" },
		"route repeated": func(c *TunnelConfig) { c.Local[0].Route = "hkbn" },
		"port repeated":  func(c *TunnelConfig) { c.Local[1].ListenPort = 11003 },
		"remote address": func(c *TunnelConfig) { c.Landings.Entries[0].Address = "192.0.2.9:22" },
	} {
		b := c
		b.Landings.Entries, b.Local = append([]Entry(nil), c.Landings.Entries...), append([]Entry(nil), c.Local...)
		mutate(&b)
		if b.validate() == nil {
			t.Errorf("%s accepted", name)
		}
	}
	in, err := readManagedInput([]byte(`{"tunnel_url":"https://a.example.com/v1/tunnel/x","landing_url":"https://a.example.com/v1/landing/x","local":[{"listen_port":1090,"address":"192.0.2.9:22"}]}`))
	if err != nil || in.Local[0].Route != "local-1090" {
		t.Fatalf("%+v %v", in, err)
	}
}

// Choosing some synced landings must not drop the ones of this device.
func TestManagedLocalLandings(t *testing.T) {
	c := validTunnel(t)
	tunnel, landings := provisiontest.New(t), provisiontest.New(t)
	tunnel.Set(map[string]any{"schema_version": 4, "kind": "tunnel", "id": "x", "name": "n", "tunnel": c.Tunnel})
	landings.Set(map[string]any{"schema_version": 4, "kind": "landings", "id": "x", "name": "n", "landings": map[string]any{
		"entries": []Entry{{Route: "a", ListenPort: 1081}, {Route: "b", ListenPort: 1082}}}})
	in, err := readManagedInput([]byte(fmt.Sprintf(`{"tunnel_url":%q,"landing_url":%q,"entries":["b"],"local":[{"listen_port":1090,"address":"example.com:80"}]}`, tunnel.URL, landings.URL)))
	if err != nil {
		t.Fatal(err)
	}
	got, err := fetchManaged(context.Background(), in)
	if err != nil || len(got.Landings.Entries) != 1 || got.Landings.Entries[0].Route != "b" || len(got.Local) != 1 || got.Local[0].Route != "local-1090" {
		t.Fatalf("%+v %+v %v", got.Landings.Entries, got.Local, err)
	}
}

func tunnelRequest(port int) (string, error) {
	c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
	if err != nil {
		return "", err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(12 * time.Second))
	io.WriteString(c, "hi")
	c.(*net.TCPConn).CloseWrite()
	b, err := io.ReadAll(c)
	return string(b), err
}

// The local ports stay open while the Landing restarts, and connections made
// in the meantime wait for the new Session instead of failing.
func TestTunnelSurvivesLandingRestart(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	routes := []multipath.Route{}
	for _, name := range []string{"hkbn", "hkt"} {
		l, err := multipath.PlainListen(ctx, "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				go func() { io.WriteString(c, name+":"); io.Copy(c, c); c.Close() }()
			}
		}()
		routes = append(routes, multipath.Route{Name: name, TCP: l.Addr().String()})
	}
	c := validTunnel(t)
	c.Landings.Entries[0].ListenPort, c.Landings.Entries[1].ListenPort = freePort(t), freePort(t)
	landing := freePort(t)
	c.Tunnel.Relays = []Relay{{Host: "127.0.0.1", Port: landing}}
	start := func() func() {
		srv, err := multipath.NewTunnelServer(ctx, c.Tunnel.TransportKey, routes, 4, multipath.SchedulerAuto)
		if err != nil {
			t.Fatal(err)
		}
		l, err := multipath.PlainListen(ctx, fmt.Sprintf("127.0.0.1:%d", landing))
		if err != nil {
			t.Fatal(err)
		}
		go srv.Serve(l)
		return func() { l.Close(); srv.Close() }
	}
	stop := start()
	done, updates := make(chan error, 1), make(chan TunnelConfig)
	go func() { done <- runTunnel(ctx, c, updates) }()
	check := func() {
		t.Helper()
		for i, name := range []string{"hkbn", "hkt"} {
			var got string
			var err error
			for range 50 { // a change takes a moment, and cuts what is open
				if got, err = tunnelRequest(c.Landings.Entries[i].ListenPort); err == nil && got == name+":hi" {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			if err != nil || got != name+":hi" {
				t.Fatalf("entry %s: %q %v", name, got, err)
			}
		}
	}
	check()
	stop()
	time.Sleep(300 * time.Millisecond)
	restarted := time.AfterFunc(700*time.Millisecond, func() { stop = start() })
	defer restarted.Stop()
	began := time.Now()
	if got, err := tunnelRequest(c.Landings.Entries[1].ListenPort); err != nil || got != "hkt:hi" {
		t.Fatalf("request during restart: %q %v after %v", got, err, time.Since(began))
	}
	t.Logf("recovered in %v", time.Since(began))
	check()

	// A landing change must not disturb the tunnel or another entry.
	kept, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", c.Landings.Entries[0].ListenPort))
	if err != nil {
		t.Fatal(err)
	}
	defer kept.Close()
	kept.SetDeadline(time.Now().Add(10 * time.Second))
	echo := func(want string) {
		t.Helper()
		io.WriteString(kept, "ping")
		b := make([]byte, len(want))
		if _, err := io.ReadFull(kept, b); err != nil || string(b) != want {
			t.Fatalf("kept connection: %q %v", b, err)
		}
	}
	echo("hkbn:ping")
	oldPort := c.Landings.Entries[1].ListenPort
	c.Landings.Entries = []Entry{c.Landings.Entries[0], {Route: "hkt", ListenPort: freePort(t)}}
	c.Landings.Entries[0].Name = "renamed"
	updates <- c
	check()
	echo("ping")
	if _, err := tunnelRequest(oldPort); err == nil {
		t.Fatal("the old port is still open")
	}
	// A local landing reaches its own address through the same exit, until a
	// remote landing takes the port.
	c.Local = []Entry{{Route: "local-1", ListenPort: freePort(t), Address: routes[1].TCP}}
	updates <- c
	check()
	var got string
	for range 50 {
		if got, err = tunnelRequest(c.Local[0].ListenPort); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil || got != "hkt:hi" {
		t.Fatalf("local landing: %q %v", got, err)
	}
	c.Landings.Entries = []Entry{{Route: "hkbn", ListenPort: c.Local[0].ListenPort}, c.Landings.Entries[1]}
	updates <- c
	check()
	echoClosed := make([]byte, 1)
	if _, err := kept.Read(echoClosed); err == nil {
		t.Fatal("the entry kept its connection after its port changed")
	}
	// A new tunnel part redials and keeps serving.
	c.Tunnel.SchedulerMode = "aggregate"
	updates <- c
	check()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("tunnel did not stop")
	}
	stop()
}

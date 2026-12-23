package main

import (
	"context"
	"io"
	"net"
	"testing"
	"time"

	"mptcp-desktop/engine/multipath"
	"mptcp-desktop/engine/provision/provisiontest"
)

func namedBackend(t *testing.T, name string) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			io.WriteString(c, name)
			c.Close()
		}
	}()
	return l.Addr().String()
}

func ask(address, key, route string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	s, err := multipath.DialTunnel(ctx, []string{address}, key, multipath.SchedulerAuto, nil)
	if err != nil {
		return "no tunnel"
	}
	defer s.Close()
	st, err := s.OpenRoute(ctx, route)
	if err != nil {
		return err.Error()
	}
	st.SetDeadline(time.Now().Add(2 * time.Second))
	b, _ := io.ReadAll(st)
	return string(b)
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(8 * time.Second); time.Now().Before(end); time.Sleep(30 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal(what)
}

// Provisioning supplies the key and the routes, changes apply while running,
// and the saved copy is enough to start without Provisioning.
func TestProvisionedLanding(t *testing.T) {
	old := provisionEvery
	provisionEvery = 50 * time.Millisecond
	defer func() { provisionEvery = old }()
	t.Setenv("STATE_DIRECTORY", t.TempDir())
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := l.Addr().String()
	l.Close()
	server := provisiontest.New(t)
	key, _ := multipath.NewKey()
	doc := func(revision, key string, routes ...Route) exitConfig {
		return exitConfig{SchemaVersion: 1, Kind: "tunnel_exit", Revision: revision, TransportKey: key, Routes: routes}
	}
	a, b := Route{Name: "a", TCP: namedBackend(t, "A")}, Route{Name: "b", TCP: namedBackend(t, "B")}
	c := Config{SchemaVersion: configSchema, Listen: address, ProvisionURL: server.URL, MaxSessions: 64}
	run := func() func() {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- runServer(ctx, c, "", io.Discard) }()
		return func() {
			cancel()
			if err := <-done; err != nil {
				t.Errorf("landing: %v", err)
			}
		}
	}
	stop := run()
	server.Set(doc("1", key, a))
	eventually(t, "first configuration", func() bool { return ask(address, key, "a") == "A" })
	if got := ask(address, key, "b"); got != "" {
		t.Fatalf("unlisted route answered %q", got)
	}
	server.Set(doc("2", key, a, b))
	eventually(t, "added route", func() bool { return ask(address, key, "b") == "B" })
	server.Set(doc("3", key, Route{Name: "a", TCP: "http://bad"}))
	time.Sleep(200 * time.Millisecond)
	if got := ask(address, key, "a"); got != "A" {
		t.Fatalf("an invalid configuration replaced the running one: %q", got)
	}
	next, _ := multipath.NewKey()
	server.Set(doc("4", next, a, b))
	eventually(t, "new key", func() bool { return ask(address, next, "a") == "A" })
	if ask(address, key, "a") != "no tunnel" {
		t.Fatal("the old key still works")
	}
	stop()
	server.Set(nil)
	stop = run()
	eventually(t, "start from the saved copy", func() bool { return ask(address, next, "b") == "B" })
	stop()
}

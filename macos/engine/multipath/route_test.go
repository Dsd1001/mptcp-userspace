package multipath

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"testing"
	"time"
)

func echoTCP(t *testing.T, prefix string) string {
	t.Helper()
	l, err := PlainListen(context.Background(), "127.0.0.1:0")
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
			go func() {
				defer c.Close()
				io.WriteString(c, prefix)
				io.Copy(c, c)
			}()
		}
	}()
	return l.Addr().String()
}

func tunnelPair(t *testing.T, routes ...Route) (*Server, *Session, string) {
	t.Helper()
	srv, err := NewTunnelServer(context.Background(), testToken, routes, 4, SchedulerAuto)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close() })
	l, err := PlainListen(context.Background(), "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go srv.Serve(l)
	a := l.Addr().String()
	s, err := DialTunnel(context.Background(), []string{a, a}, testToken, SchedulerAuto, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return srv, s, a
}

func TestTunnelRoutesShareOneSession(t *testing.T) {
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dead := closed.Addr().String()
	closed.Close()
	srv, s, _ := tunnelPair(t, Route{Name: "a", TCP: echoTCP(t, "A:"), UDP: udpEchoBackend(t)}, Route{Name: "b", TCP: echoTCP(t, "B:")}, Route{Name: "dead", TCP: dead})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, name := range []string{"a", "b"} {
		st, err := s.OpenRoute(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		st.SetDeadline(time.Now().Add(3 * time.Second))
		st.Write([]byte("hello"))
		st.CloseWrite()
		got, err := io.ReadAll(st)
		if err != nil || string(got) != map[string]string{"a": "A:hello", "b": "B:hello"}[name] {
			t.Fatalf("route %s: %q %v", name, got, err)
		}
		st.Close()
	}
	for name, want := range map[string]error{"missing": ErrRouteUnknown, "dead": ErrRouteUnreachable, "": ErrRouteUnknown} {
		st, err := s.OpenRoute(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		st.SetDeadline(time.Now().Add(3 * time.Second))
		if n, err := st.Read(make([]byte, 1)); n != 0 || err == nil || !errors.Is(st.RouteError(), want) {
			t.Fatalf("route %q: n=%d err=%v route error=%v", name, n, err, st.RouteError())
		}
		st.Close()
	}
	if len(srv.Snapshots()) != 1 {
		t.Fatalf("sessions=%d, want one for every route", len(srv.Snapshots()))
	}
	stats := map[string]RouteStats{}
	for _, r := range srv.RouteSnapshots() {
		stats[r.Name] = r
	}
	if a := stats["a"]; a.Opened != 1 || a.Uploaded != 5 || a.Downloaded != 7 {
		t.Fatalf("route a stats %+v", a)
	}
	if stats["dead"].Failed != 1 {
		t.Fatalf("route dead stats %+v", stats["dead"])
	}
}

func TestTunnelUDPRoutes(t *testing.T) {
	_, s, _ := tunnelPair(t, Route{Name: "a", TCP: echoTCP(t, ""), UDP: udpEchoBackend(t)}, Route{Name: "b", TCP: echoTCP(t, ""), UDP: udpEchoBackend(t)}, Route{Name: "tcp", TCP: echoTCP(t, "")})
	for _, name := range []string{"a", "b"} {
		u, err := StartClientUOTRoute(s, "127.0.0.1:0", name)
		if err != nil {
			t.Fatal(err)
		}
		defer u.Close()
		c, err := net.Dial("udp", u.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(3 * time.Second))
		c.Write([]byte("ping " + name))
		b := make([]byte, 64)
		n, err := c.Read(b)
		if err != nil || !bytes.Equal(b[:n], []byte("ping "+name)) {
			t.Fatalf("UDP %s: %q %v", name, b[:n], err)
		}
	}
	if _, err := StartClientUOTRoute(s, "127.0.0.1:0", "tcp"); err == nil {
		t.Fatal("route without UDP accepted a UDP client")
	}
}

func TestTunnelServerRejectsOtherClientsAndRoutes(t *testing.T) {
	_, _, address := tunnelPair(t, Route{Name: "a", TCP: echoTCP(t, "")})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if s, err := DialClient(ctx, []string{address}, testToken); err == nil {
		s.Close()
		t.Fatal("a client without named routes was accepted")
	}
	for _, r := range [][]Route{{{Name: "A", TCP: "127.0.0.1:1"}}, {{Name: "a"}}, {{Name: "a", TCP: "x"}}, {{Name: "a", TCP: "127.0.0.1:1"}, {Name: "a", TCP: "127.0.0.1:2"}}} {
		if srv, err := NewTunnelServer(context.Background(), testToken, r, 1, SchedulerAuto); err == nil {
			srv.Close()
			t.Fatalf("invalid routes accepted: %+v", r)
		}
	}
}

// A domain is resolved by the Landing, follows an address change for new
// connections, and survives a resolver that stops answering.
func TestTunnelDomainRoute(t *testing.T) {
	_, port, _ := net.SplitHostPort(echoTCP(t, "A:"))
	second, err := net.Listen("tcp", "127.0.0.2:"+port)
	if err != nil {
		t.Skip("needs a second loopback address")
	}
	defer second.Close()
	go func() {
		for {
			c, err := second.Accept()
			if err != nil {
				return
			}
			go func() { io.WriteString(c, "B:"); io.Copy(c, c); c.Close() }()
		}
	}()
	answer := make(chan []netip.Addr, 8)
	old := lookupTarget
	defer func() { lookupTarget = old }()
	lookupTarget = func(context.Context, string) ([]netip.Addr, error) {
		select {
		case a := <-answer:
			return a, nil
		default:
			return nil, errors.New("resolver down")
		}
	}
	answer <- []netip.Addr{netip.MustParseAddr("127.0.0.1")}
	srv, s, _ := tunnelPair(t, Route{Name: "d", TCP: "echo.example.com:" + port})
	get := func() string {
		st, err := s.OpenRoute(context.Background(), "d")
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		st.SetDeadline(time.Now().Add(3 * time.Second))
		st.Write([]byte("x"))
		st.CloseWrite()
		b, _ := io.ReadAll(st)
		return string(b)
	}
	if got := get(); got != "A:x" {
		t.Fatalf("first address: %q", got)
	}
	r := srv.route("d")
	r.refresh(context.Background(), 0) // fails, keeps the answer
	if got := get(); got != "A:x" {
		t.Fatalf("after a failed lookup: %q", got)
	}
	answer <- []netip.Addr{netip.MustParseAddr("127.0.0.2")}
	r.refresh(context.Background(), 0)
	if got := get(); got != "B:x" {
		t.Fatalf("after the address changed: %q", got)
	}
	// Same table entry survives an unrelated update; a removed one is refused.
	if err := srv.SetRoutes([]Route{r.config, {Name: "other", TCP: "127.0.0.1:1"}}); err != nil || srv.route("d") != r {
		t.Fatalf("unchanged route was replaced: %v", err)
	}
	if err := srv.SetRoutes([]Route{{Name: "d", TCP: "bad"}}); err == nil || srv.route("d") != r {
		t.Fatal("an invalid table was applied")
	}
	if err := srv.SetRoutes(nil); err != nil {
		t.Fatal(err)
	}
	if got := get(); got != "" {
		t.Fatalf("removed route still answers: %q", got)
	}
}

func TestValidDestination(t *testing.T) {
	for _, a := range []string{"1.2.3.4:80", "[2001:db8::1]:80", "hkt.example.com:8443", "a_b.example.co:1", "localhost:80"} {
		if err := ValidDestination(a); err != nil {
			t.Errorf("%s: %v", a, err)
		}
	}
	for _, a := range []string{"", "1.2.3.4", "0.0.0.0:80", "224.0.0.1:80", "1.2.3:80", "example.com:0", "example.com:99999", "http://example.com:80", "exa mple.com:80", "-a.com:80"} {
		if ValidDestination(a) == nil {
			t.Errorf("%q accepted", a)
		}
	}
}

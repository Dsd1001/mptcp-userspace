package multipath

import (
	"context"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"
	"unsafe"
)

func congestionOf(t *testing.T, c net.Conn) string {
	raw, err := c.(*net.TCPConn).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var b [16]byte
	n := uint32(len(b))
	if err := raw.Control(func(fd uintptr) {
		_, _, e := syscall.Syscall6(syscall.SYS_GETSOCKOPT, fd, syscall.IPPROTO_TCP, tcpCongestion, uintptr(unsafe.Pointer(&b)), uintptr(unsafe.Pointer(&n)), 0)
		if e != 0 {
			t.Error(e)
		}
	}); err != nil {
		t.Fatal(err)
	}
	return strings.TrimRight(string(b[:n]), "\x00")
}

func TestTargetDialUsesBBR(t *testing.T) {
	system, err := os.ReadFile("/proc/sys/net/ipv4/tcp_congestion_control")
	if err != nil {
		t.Skip(err)
	}
	allowed, _ := os.ReadFile("/proc/sys/net/ipv4/tcp_allowed_congestion_control")
	var local net.IP
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLoopback() {
			local = n.IP
		}
	}
	for ip, want := range map[string]string{"127.0.0.1": strings.TrimSpace(string(system)), local.String(): "bbr"} {
		if local == nil && want == "bbr" || want == "bbr" && !strings.Contains(string(allowed), "bbr") {
			continue
		}
		l, err := net.Listen("tcp", net.JoinHostPort(ip, "0"))
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		target, err := newTarget(l.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		c, err := target.dial(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if got := congestionOf(t, c); got != want {
			t.Errorf("%s uses %q, want %q", ip, got, want)
		}
	}
}

func TestTunnelListenerUsesCubic(t *testing.T) {
	if allowed, _ := os.ReadFile("/proc/sys/net/ipv4/tcp_available_congestion_control"); !strings.Contains(string(allowed), "cubic") {
		t.Skip("no cubic")
	}
	l, err := PlainListen(context.Background(), "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	UseCubic(l)
	c, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	a, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if got := congestionOf(t, a); got != "cubic" {
		t.Errorf("accepted connection uses %q", got)
	}
}

package multipath

import (
	"net"
	"syscall"
)

const tcpCongestion = 0xd // TCP_CONGESTION

// useBBR selects BBR for a connection to a destination behind the tunnel. That
// leg carries a whole download or upload in one TCP connection, so a single
// lost packet makes CUBIC give up speed the Carriers still have. Where the
// kernel does not offer BBR the system default stays in use.
func useBBR(c net.Conn) {
	t, ok := c.(*net.TCPConn)
	if !ok {
		return
	}
	if a, ok := t.RemoteAddr().(*net.TCPAddr); !ok || a.IP.IsLoopback() {
		return
	}
	setCongestion(t, "bbr")
}

// UseCubic keeps the Carriers accepted by a tunnel Landing on CUBIC whatever
// the system default is. Accepted connections inherit it from the listener.
func UseCubic(l net.Listener) {
	if t, ok := l.(*net.TCPListener); ok {
		setCongestion(t, "cubic")
	}
}

func setCongestion(c syscall.Conn, name string) {
	if raw, err := c.SyscallConn(); err == nil {
		_ = raw.Control(func(fd uintptr) {
			_ = syscall.SetsockoptString(int(fd), syscall.IPPROTO_TCP, tcpCongestion, name)
		})
	}
}

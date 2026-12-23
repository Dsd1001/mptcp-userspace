//go:build !linux

package multipath

import "net"

func useBBR(net.Conn) {}

// UseCubic has an effect only on Linux.
func UseCubic(net.Listener) {}

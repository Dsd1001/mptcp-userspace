package multipath

import (
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// A tunnel Landing reads from a destination over a second network leg. Left
// alone, the kernel grows every receive buffer to many megabytes, so a group
// of downloads keeps that leg saturated for as long as it takes to fill them,
// and small answers queue or are lost behind data nobody can use yet. Bulk
// connections therefore share a bounded total; others are never touched.
const (
	backendBufferTotal = 4 << 20
	backendBufferMin   = 32 << 10
	backendCrowd       = 4
	backendBufferMax   = 2 << 20
	backendBulkBytes   = 32 << 10 // per check interval
	backendCheckEvery  = 100 * time.Millisecond
)

// Below this kernel limit an explicit size would be cut short and slow a
// single download down, so autotuning is left in charge.
var backendBufferAllowed = sync.OnceValue(func() bool {
	raw, err := os.ReadFile("/proc/sys/net/core/rmem_max")
	if err != nil {
		return false
	}
	limit, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	return err == nil && limit >= backendBufferMax
})

// backendConn counts payload and sizes the receive buffer of one connection
// to a route's destination. Only its single reader touches the plain fields.
type backendConn struct {
	HalfConn
	written, read *atomic.Uint64
	bulk          *atomic.Int64 // bulk connections of the whole Landing
	isBulk        bool
	size          int
	since         time.Time
	bytes         int
	mu            sync.Mutex
	closed        bool
}

func (c *backendConn) Write(p []byte) (int, error) {
	n, err := c.HalfConn.Write(p)
	c.written.Add(uint64(n))
	return n, err
}

func (c *backendConn) Read(p []byte) (int, error) {
	n, err := c.HalfConn.Read(p)
	c.read.Add(uint64(n))
	c.bytes += n
	if now := time.Now(); now.Sub(c.since) >= backendCheckEvery {
		c.adjust(now)
	}
	return n, err
}

func (c *backendConn) adjust(now time.Time) {
	busy := c.bytes >= backendBulkBytes && now.Sub(c.since) < 10*backendCheckEvery
	c.since, c.bytes = now, 0
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || !backendBufferAllowed() {
		return
	}
	if busy != c.isBulk {
		c.isBulk = busy
		if busy {
			c.bulk.Add(1)
		} else {
			c.bulk.Add(-1)
		}
	}
	// A few connections cannot fill the second leg with queued data, and
	// shrinking the window of one that is still ramping up makes it stall.
	if c.size == 0 && (!busy || c.bulk.Load() < backendCrowd) {
		return
	}
	want := backendBufferMax
	if busy {
		want = min(backendBufferMax, max(backendBufferMin, backendBufferTotal/int(max(1, c.bulk.Load()))))
	}
	if diff := want - c.size; diff > c.size/4 || -diff > c.size/4 {
		if t, ok := c.HalfConn.(*net.TCPConn); ok && t.SetReadBuffer(want) == nil {
			c.size = want
		}
	}
}

func (c *backendConn) Close() error {
	c.mu.Lock()
	if !c.closed {
		c.closed = true
		if c.isBulk {
			c.bulk.Add(-1)
		}
	}
	c.mu.Unlock()
	return c.HalfConn.Close()
}

package multipath

import (
	"context"
	"io"
	"net"
	"testing"
	"time"
)

func stallFixture() (*Session, *Stream, *carrier, func(age, sent time.Duration, now time.Time) *outbound) {
	s := schedulerFixture()
	c := schedulerPath(1)
	c.budget = maxPathBudget
	s.paths[1] = c
	st := &Stream{s: s, id: 1, open: true}
	s.streams[1] = st
	offset := uint64(0)
	return s, st, c, func(age, sent time.Duration, now time.Time) *outbound {
		p := s.queueLocked(frame{kind: kindData, stream: 1, offset: offset, data: []byte("x")})
		offset++
		st.txNext = offset
		s.unreadyLocked(p)
		p.path, p.attempts = c, 1
		p.created, p.sentAt = now.Add(-age), now.Add(-sent)
		c.outstanding += p.cost
		return p
	}
}

func TestSlowStreamWithProgressSurvivesThirtySeconds(t *testing.T) {
	s, st, c, send := stallFixture()
	now := time.Now()
	first := send(40*time.Second, 100*time.Millisecond, now)
	old := send(40*time.Second, 100*time.Millisecond, now)
	if err := s.ackLocked(c, frame{kind: kindACK, stream: 1, id: first.f.id}); err != nil {
		t.Fatal(err)
	}
	s.sweepLocked(now)
	if st.closed || s.streams[1] != st || s.pending[old.f.id] != old {
		t.Fatal("a slow but progressing Stream was reset because of queue age")
	}
}

func TestStalledStreamResetKeepsLateACKValid(t *testing.T) {
	s, st, c, send := stallFixture()
	now := time.Now()
	old := send(40*time.Second, 100*time.Millisecond, now)
	st.txProgressAt = now.Add(-31 * time.Second)
	s.sweepLocked(now)
	if !st.closed {
		t.Fatal("a Stream without any confirmation for 30s was not reset")
	}
	// The next sweeps see a pending frame whose Stream is no longer active.
	s.sweepLocked(now.Add(100 * time.Millisecond))
	s.sweepLocked(now.Add(200 * time.Millisecond))
	if s.pending[old.f.id] != old {
		t.Fatal("allocated reliable Transmission was abandoned")
	}
	if err := s.ackLocked(c, frame{kind: kindACK, stream: 1, id: old.f.id}); err != nil {
		t.Fatalf("late ACK after a Stream reset became a Session error: %v", err)
	}
}

func TestRetransmitTimeoutBacksOffAndIsBounded(t *testing.T) {
	want := []time.Duration{500, 500, 500, 1000, 2000, 4000, 8000, 16000, 16000}
	for attempts, ms := range want {
		if got := retransmitTimeout(20*time.Millisecond, attempts); got != ms*time.Millisecond {
			t.Fatalf("attempts=%d timeout=%v want=%v", attempts, got, ms*time.Millisecond)
		}
	}
	if got := retransmitTimeout(2*time.Second, 1000); got != maxRetransmitTimeout {
		t.Fatalf("unbounded timeout %v", got)
	}
	if got := retransmitTimeout(time.Minute, 1); got != maxRetransmitTimeout {
		t.Fatalf("unbounded first timeout %v", got)
	}
}

type deadlineConn struct {
	net.Conn
	deadline time.Time
	atClose  chan time.Time
}

func (c *deadlineConn) Read([]byte) (int, error)           { return 0, io.EOF }
func (c *deadlineConn) Write(p []byte) (int, error)        { return len(p), nil }
func (c *deadlineConn) Close() error                       { return nil }
func (c *deadlineConn) SetWriteDeadline(t time.Time) error { c.deadline = t; return nil }
func (c *deadlineConn) CloseWrite() error                  { c.atClose <- c.deadline; return nil }

func TestBridgeDrainIsNotCutByLastWriteDeadline(t *testing.T) {
	a := &deadlineConn{atClose: make(chan time.Time, 1), deadline: time.Now().Add(time.Second)}
	b := &deadlineConn{atClose: make(chan time.Time, 1), deadline: time.Now().Add(time.Second)}
	Bridge(context.Background(), a, b, 0)
	for _, c := range []*deadlineConn{a, b} {
		if at := <-c.atClose; !at.IsZero() {
			t.Fatalf("CloseWrite inherited a write deadline: %v", at)
		}
	}
}

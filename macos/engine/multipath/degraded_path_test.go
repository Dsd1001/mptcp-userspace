package multipath

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"sync"
	"testing"
	"time"
)

// A compliant peer may use every byte this receiver advertised while each
// Stream still waits for its first page. None of that may hit the page budget.
func TestAdvertisedSessionWindowAlwaysFitsPageBudget(t *testing.T) {
	for _, n := range []int{8, 32, 100, 350} {
		s, _ := rev2Fixture()
		var all []*Stream
		for i := 0; i < n; i++ {
			all = append(all, rev2Stream(s, uint64(2*i+1)))
		}
		window := uint64(pageSafeWindow(n))
		share := min(window/uint64(n), MaxStreamWindow)
		payload := make([]byte, MaxPayload)
		for _, st := range all {
			// Leave the head missing and misalign, so both end pages are partial.
			for off := uint64(100); off < share; off += MaxPayload {
				if err := st.receiveLocked(off, payload[:min(MaxPayload, share-off)]); err != nil {
					t.Fatalf("streams=%d offset=%d: %v", n, off, err)
				}
			}
		}
		for _, st := range all {
			s.resetLocked(st, 1, true)
		}
	}
}

func TestSenderKeepsOlderReceiverWithinPageBudget(t *testing.T) {
	s, _ := rev2Fixture()
	st := rev2Stream(s, 1)
	_ = st
	s.credit.peerLimit = 0
	if err := s.receiveSessionCreditLocked(frame{kind: kindSessionWindow, id: SessionCreditLimit}); err != nil {
		t.Fatal(err)
	}
	if got := s.credit.sendRoom(); got != uint64(pageSafeWindow(1)) || got >= SessionCreditLimit {
		t.Fatalf("send room=%d", got)
	}
	s.credit.txCommitted = s.credit.sendLimit
	if err := s.receiveSessionCreditLocked(frame{kind: kindSessionWindow, offset: 1 << 20, id: SessionCreditLimit + 1<<20}); err != nil {
		t.Fatal(err)
	}
	if got := s.credit.sendRoom(); got != 1<<20 {
		t.Fatalf("consumption reopened %d bytes", got)
	}
}

func TestRetransmissionLeavesTimedOutCarrier(t *testing.T) {
	s, _, bad, send := stallFixture()
	s.initScheduler(SchedulerWeighted)
	good := schedulerPath(2)
	good.budget = maxPathBudget
	good.minRTT, good.rtt = 200*time.Millisecond, 200*time.Millisecond // looks worse than bad
	s.paths[2] = good
	now := time.Now()
	p := send(time.Second, time.Second, now)
	s.sweepLocked(now)
	if p.path != nil || p.timedOut != bad {
		t.Fatal("receipt timeout not recorded")
	}
	s.dispatchLocked(now)
	if p.path != good {
		t.Fatal("retransmission returned to the Carrier that just timed out")
	}
	if s.avoidPath != nil {
		t.Fatal("exclusion leaked to unrelated DATA")
	}
}

func TestRetransmissionUsesOnlyCarrier(t *testing.T) {
	s, _, bad, send := stallFixture()
	s.initScheduler(SchedulerWeighted)
	now := time.Now()
	p := send(time.Second, time.Second, now)
	s.sweepLocked(now)
	s.dispatchLocked(now)
	if p.path != bad {
		t.Fatal("the only Carrier must stay usable")
	}
}

// Eight bulk Streams and one Carrier that delivers 1 of its configured 94 Mbps.
func TestDegradedCarrierDoesNotResetBulkStreams(t *testing.T) {
	if testing.Short() {
		t.Skip("bulk transfer")
	}
	const streams, size, paths = 8, 32 << 20, 8
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	backend, err := PlainListen(ctx, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	block := bytes.Repeat([]byte{0x5a}, MaxPayload)
	go func() {
		for {
			c, err := backend.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				if _, err := io.ReadFull(c, make([]byte, 1)); err != nil {
					return
				}
				for sent := 0; sent < size; sent += len(block) {
					if _, err := c.Write(block); err != nil {
						return
					}
				}
				c.(HalfConn).CloseWrite()
				io.Copy(io.Discard, c)
			}(c)
		}
	}()
	server, err := NewServer(ctx, testToken, backend.Addr().String(), 2)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	landing, err := PlainListen(ctx, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer landing.Close()
	go server.Serve(landing)
	addr, capacity := make([]string, paths), make([]PathCapacity, paths)
	for i := range addr {
		rate := int64(94)
		if i == 3 {
			rate = 1
		}
		addr[i] = highBDPRelay(t, landing.Addr().String(), rate*1000000/8, time.Duration(10+i)*time.Millisecond)
		capacity[i] = PathCapacity{DownloadMbps: 94, UploadMbps: 94}
	}
	client, err := DialClientWithPolicy(ctx, addr, testToken, SchedulerWeighted, capacity)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err = client.WaitPaths(ctx, paths); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	failed := make(chan error, streams)
	open := make([]*Stream, streams) // open first, so all transfers start together
	for i := range open {
		if open[i], err = client.Open(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for i, st := range open {
		wg.Add(1)
		go func(i int, st *Stream) {
			defer wg.Done()
			defer st.Close()
			st.SetDeadline(time.Now().Add(45 * time.Second))
			if _, err := st.Write([]byte{1}); err != nil {
				failed <- err
				return
			}
			if n, err := io.CopyN(io.Discard, st, size); err != nil {
				failed <- fmt.Errorf("stream %d: %d/%d: %w", i, n, size, err)
			}
		}(i, st)
	}
	wg.Wait()
	close(failed)
	for err := range failed {
		t.Error(err)
	}
}

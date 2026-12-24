package multipath

import (
	"bytes"
	"context"
	"io"
	"testing"
	"time"
)

func mergeFixture(t *testing.T) (*Session, *Stream, func([]byte)) {
	s := newSession(context.Background(), sessionID{1}, true, nil, SchedulerWeighted)
	t.Cleanup(func() { s.Close() })
	s.mu.Lock()
	t.Cleanup(s.mu.Unlock)
	st := &Stream{s: s, id: 1, open: true}
	s.streams[1] = st
	return s, st, func(data []byte) {
		if !s.mergeLocked(st, data) {
			if s.queueLocked(frame{kind: kindData, stream: 1, offset: st.txNext, data: bytes.Clone(data)}) == nil {
				t.Fatal("frame refused")
			}
		}
		st.txNext += uint64(len(data))
	}
}

func TestSmallWritesShareWaitingFrames(t *testing.T) {
	s, st, write := mergeFixture(t)
	var want []byte
	for i := 0; i < 400; i++ {
		chunk := bytes.Repeat([]byte{byte(i)}, 1448)
		want = append(want, chunk...)
		write(chunk)
	}
	frames := s.ready[1].frames
	if most := len(want)/(MaxPayload-1448) + 3; frames.Len() > most {
		t.Fatalf("%d small writes became %d frames, want at most %d", 400, frames.Len(), most)
	}
	var got []byte
	bytesQueued, light := 0, 0
	for e := frames.Front(); e != nil; e = e.Next() {
		p := e.Value.(*outbound)
		if p.f.offset != uint64(len(got)) || len(p.f.data) > MaxPayload || p.cost != len(p.f.data)+64 {
			t.Fatalf("bad frame: offset=%d after %d bytes, size=%d cost=%d", p.f.offset, len(got), len(p.f.data), p.cost)
		}
		got = append(got, p.f.data...)
		bytesQueued += p.cost
		if p.fast() {
			light += len(p.f.data)
		}
	}
	if !bytes.Equal(got, want) {
		t.Fatal("merged frames changed the data")
	}
	if light > lightStreamBytes {
		t.Fatalf("%d bytes of a bulk Stream entered the fast lane", light)
	}
	if s.readyDataBytes != bytesQueued || s.dataPendingBytes != bytesQueued || s.pendingBytes != bytesQueued || st.pendingData != frames.Len() {
		t.Fatalf("accounting: ready=%d pending=%d all=%d want=%d frames=%d/%d", s.readyDataBytes, s.dataPendingBytes, s.pendingBytes, bytesQueued, st.pendingData, frames.Len())
	}
	for _, p := range s.pending {
		s.removePendingLocked(p)
	}
	if s.readyDataBytes != 0 || s.dataPendingBytes != 0 || s.pendingBytes != 0 || st.pendingData != 0 {
		t.Fatalf("accounting did not return to zero: %d %d %d %d", s.readyDataBytes, s.dataPendingBytes, s.pendingBytes, st.pendingData)
	}
}

func TestAssignedFrameNeverGrows(t *testing.T) {
	s, _, write := mergeFixture(t)
	write([]byte("first"))
	p := s.ready[1].frames.Back().Value.(*outbound)
	s.unreadyLocked(p) // given to a Carrier
	p.generation++
	write([]byte("second"))
	if string(p.f.data) != "first" {
		t.Fatalf("a frame in flight changed to %q", p.f.data)
	}
	s.readyLocked(p, true) // timed out and queued for another Carrier
	s.removePendingLocked(s.ready[1].frames.Back().Value.(*outbound))
	write([]byte("third"))
	if string(p.f.data) != "first" {
		t.Fatalf("a frame waiting for retransmission changed to %q", p.f.data)
	}
}

func TestFrameWithinPeerLimitWhenMerged(t *testing.T) {
	s, _, write := mergeFixture(t)
	s.peerMaxFrame = 4096
	for i := 0; i < 20; i++ {
		write(make([]byte, 1000))
	}
	for e := s.ready[1].frames.Front(); e != nil; e = e.Next() {
		if n := len(e.Value.(*outbound).f.data); n > 4096 {
			t.Fatalf("merged frame of %d bytes exceeds the peer's limit", n)
		}
	}
}

// The whole path: packet-sized writes over busy lines arrive unchanged, in
// frames much larger than the writes.
func TestSmallWritesArriveIntact(t *testing.T) {
	s, _, _, _ := testTCP(t, 2, 8<<20, 2*time.Millisecond)
	st, err := s.Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	st.SetDeadline(time.Now().Add(20 * time.Second))
	want := make([]byte, 6<<20)
	for i := range want {
		want[i] = byte(i ^ i>>8 ^ i>>16)
	}
	go func() {
		for p := want; len(p) > 0; {
			n := min(len(p), 1+len(p)%2900)
			if _, err := st.Write(p[:n]); err != nil {
				return
			}
			p = p[n:]
		}
		st.CloseWrite()
	}()
	got, err := io.ReadAll(st)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("received %d of %d bytes, err=%v", len(got), len(want), err)
	}
	s.mu.Lock()
	frames := s.dispatchFrames
	s.mu.Unlock()
	if size := len(want) / int(frames); size < 12<<10 {
		t.Fatalf("lines were busy, yet frames carried only %d bytes on average", size)
	}
}

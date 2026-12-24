package multipath

import (
	"bytes"
	"context"
	"io"
	"testing"
	"time"
)

func TestUploadLimitRate(t *testing.T) {
	now := time.Now()
	u := uploadLimit{rate: configuredRateBPS(50), at: now}
	sent := 0
	for end := now.Add(10 * time.Second); now.Before(end); now = now.Add(10 * time.Millisecond) {
		for u.open(now) {
			u.charge(MaxPayload + 64)
			sent += MaxPayload + 64
		}
	}
	if mbps := float64(sent) * 8 / 10 / 1e6; mbps < 49 || mbps > 51 {
		t.Fatalf("sent %.1f Mbps", mbps)
	}
	now = now.Add(time.Minute) // idle time does not allow a long burst
	burst := 0
	for u.open(now) {
		u.charge(MaxPayload)
		burst += MaxPayload
	}
	if burst > uploadBurst+MaxPayload {
		t.Fatalf("burst of %d", burst)
	}
	u = uploadLimit{}
	u.charge(1 << 30)
	if !u.open(now) {
		t.Fatal("no limit was asked for")
	}
}

func TestUploadLimitQueueLetsNewStreamsIn(t *testing.T) {
	s, _, _, _ := suspectFixture()
	s.queueAdmissionLimit = 32 << 20
	bulk, fresh := &Stream{s: s, txNext: 1 << 20}, &Stream{s: s}
	s.readyDataBytes = 4 << 20
	if s.queueAdmissionRoomLocked(bulk) < MaxPayload {
		t.Fatal("the queue shrank without a limit")
	}
	s.upload.rate = configuredRateBPS(50)
	if s.queueAdmissionRoomLocked(bulk) != 0 {
		t.Fatal("a limited upload keeps a long queue")
	}
	if s.queueAdmissionRoomLocked(fresh) < MaxPayload {
		t.Fatal("a new Stream waits behind a large upload")
	}
}

func TestUploadLimitEndToEnd(t *testing.T) {
	_, s, _ := tunnelPair(t, Route{Name: "a", TCP: echoTCP(t, "")})
	s.LimitUpload(20)
	st, err := s.OpenRoute(context.Background(), "a")
	if err != nil {
		t.Fatal(err)
	}
	st.SetDeadline(time.Now().Add(20 * time.Second))
	data := bytes.Repeat([]byte("0123456789abcdef"), 3<<20/16)
	started := time.Now()
	go func() {
		st.Write(data)
		st.CloseWrite()
	}()
	got, err := io.ReadAll(st)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("%d of %d bytes returned: %v", len(got), len(data), err)
	}
	if d := time.Since(started); d < time.Second {
		t.Fatalf("3 MiB at 20 Mbps took only %v", d)
	}
}

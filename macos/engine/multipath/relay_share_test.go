package multipath

import (
	"net"
	"testing"
	"time"
)

func TestRelayShareCountsOnlyRecentBusySessions(t *testing.T) {
	r := newRelayShare()
	a, b, idle := &Session{}, &Session{}, &Session{}
	now := time.Now()
	if got := r.observe("relay", a, true, now); got != 1 {
		t.Fatalf("a lone Session counted as %d", got)
	}
	if got := r.observe("relay", b, true, now); got != 2 {
		t.Fatalf("two busy Sessions counted as %d", got)
	}
	r.observe("relay", idle, false, now)
	if got := r.observe("relay", a, true, now); got != 2 {
		t.Fatalf("an idle Session took a share: %d", got)
	}
	if got := r.observe("other", a, true, now); got != 1 {
		t.Fatalf("Relays are not counted separately: %d", got)
	}
	if got := r.observe("relay", a, true, now.Add(2*relayBusyWindow)); got != 1 {
		t.Fatalf("a finished Session kept its share: %d", got)
	}
	r.forget("relay", a)
	r.forget("other", a)
	if len(r.busy) != 0 {
		t.Fatalf("registry kept %d empty Relays", len(r.busy))
	}
}

func TestSharedRelaySplitsFlightButFollowsDelivery(t *testing.T) {
	now := time.Now()
	rate := configuredRateBPS(94)
	c := &carrier{minRTT: 25 * time.Millisecond, rtt: 40 * time.Millisecond, deliverySamples: 8, goodput: rate / 10}
	solo := weightedAdaptiveTargetBudget(c, rate, now)
	c.relaySessions = 1
	if got := weightedAdaptiveTargetBudget(c, rate, now); got != solo {
		t.Fatalf("one client changed its flight: %d != %d", got, solo)
	}
	c.relaySessions = 4
	shared := weightedAdaptiveTargetBudget(c, rate, now)
	if shared >= solo/2 {
		t.Fatalf("four clients still fill the Relay: solo=%d shared=%d", solo, shared)
	}
	c.goodput = rate
	if got := weightedAdaptiveTargetBudget(c, rate, now); got <= solo {
		t.Fatalf("a client that delivers the full rate was held back: %d", got)
	}
}

func TestDetachedCarrierReleasesRelayShare(t *testing.T) {
	s, c, _, _ := suspectFixture()
	s.relays = newRelayShare()
	c.address = "192.0.2.10:4000"
	c.outstanding = 1 << 20
	near, far := net.Pipe()
	defer far.Close()
	c.conn, c.done = &secureConn{Conn: near}, make(chan struct{})
	s.countRelaySessionsLocked(c, time.Now())
	if len(s.relays.busy) != 1 {
		t.Fatal("fixture: busy Carrier was not counted")
	}
	s.detachLocked(c, net.ErrClosed)
	if len(s.relays.busy) != 0 {
		t.Fatal("Relay share outlived the Carrier")
	}
}

func TestCarrierPenaltyGrowsWhileItKeepsFailing(t *testing.T) {
	s, c, other, _ := suspectFixture()
	now := time.Now()
	for _, want := range []time.Duration{2, 4, 8, 16, 16} {
		s.penalizeLocked(c, now)
		if got := c.penaltyUntil.Sub(now); got != want*time.Second {
			t.Fatalf("penalty = %v, want %v", got, want*time.Second)
		}
		now = c.penaltyUntil.Add(time.Second)
	}
	other.penaltyUntil = now
	s.penalizeLocked(c, now)
	if got := c.penaltyUntil.Sub(now); got != minCarrierPenalty {
		t.Fatalf("a generally slow route idles its Carriers for %v", got)
	}
	other.penaltyUntil = time.Time{}
	s.penalizeLocked(c, c.penaltyUntil)
	if c.penaltySpan != 2*minCarrierPenalty {
		t.Fatalf("penalty did not grow again: %v", c.penaltySpan)
	}
	now = c.penaltyUntil.Add(time.Minute)
	s.penalizeLocked(c, now)
	if got := c.penaltyUntil.Sub(now); got != minCarrierPenalty {
		t.Fatalf("a recovered Carrier inherited an old penalty: %v", got)
	}
}

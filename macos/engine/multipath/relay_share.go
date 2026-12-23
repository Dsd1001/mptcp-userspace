package multipath

import (
	"net"
	"sync"
	"time"
)

// Several clients usually share the same Relays. Each Session used to keep at
// least 70% of the line rate in flight, so the queue at a Relay, and with it
// the delay of every request, grew with the number of busy clients. The
// Landing sends all downloads and can count them, so it splits that floor.
// A Session that delivers more than its share still gets a flight to match.
const (
	soloRateFloor   = .70
	relayBusyWindow = time.Second
)

// relayShare counts the Sessions recently sending bulk DATA through each
// Relay. Its lock is a leaf: it is taken while holding Session.mu.
type relayShare struct {
	mu   sync.Mutex
	busy map[string]map[*Session]time.Time
}

func newRelayShare() *relayShare {
	return &relayShare{busy: make(map[string]map[*Session]time.Time)}
}

func relayHost(address string) string {
	if host, _, err := net.SplitHostPort(address); err == nil {
		return host
	}
	return address
}

// observe records s as busy when asked and returns the busy Sessions,
// counting s itself.
func (r *relayShare) observe(host string, s *Session, busy bool, now time.Time) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	peers := r.busy[host]
	if busy {
		if peers == nil {
			peers = make(map[*Session]time.Time)
			r.busy[host] = peers
		}
		peers[s] = now
	}
	others := 0
	for peer, at := range peers {
		if now.Sub(at) > relayBusyWindow {
			delete(peers, peer)
		} else if peer != s {
			others++
		}
	}
	if peers != nil && len(peers) == 0 {
		delete(r.busy, host)
	}
	return others + 1
}

func (r *relayShare) forget(host string, s *Session) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.busy[host], s)
	if len(r.busy[host]) == 0 {
		delete(r.busy, host)
	}
}

func (c *carrier) rateFloor() float64 {
	return soloRateFloor / float64(max(1, c.relaySessions))
}

func (s *Session) countRelaySessionsLocked(c *carrier, now time.Time) {
	if s.relays == nil || now.Sub(c.relayCheckedAt) < 100*time.Millisecond {
		return
	}
	c.relayCheckedAt = now
	// Small requests do not build a queue; only a well-filled flight counts.
	busy := c.outstanding >= max(4*MaxPayload, c.weightedAdaptiveBudget/2)
	c.relaySessions = s.relays.observe(relayHost(c.address), s, busy, now)
}

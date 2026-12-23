package multipath

import (
	"sort"
	"time"
)

// A Relay can stop forwarding without closing its connections. The Socket
// deadlines need 5-10 seconds to notice. Until then the Carrier is only
// suspected: new work prefers other Carriers and work already placed on it
// moves away, but the connection stays up and any received Frame clears it.
const minCarrierSilence = 300 * time.Millisecond

func (c *carrier) silenceLimit() time.Duration {
	return min(max(minCarrierSilence, 3*c.rtt), max(time.Second, 3*c.minRTT))
}

// expectReplyLocked notes a Frame that the peer answers immediately (DATA or
// PING). OPEN is excluded: its reply waits for the backend connection.
func (c *carrier) expectReplyLocked(now time.Time) {
	if c.silentSince.IsZero() {
		c.silentSince = now
	}
}

func (c *carrier) heardLocked() {
	c.silentSince = time.Time{}
	c.evacuated = false
}

func (c *carrier) suspectLocked(now time.Time) bool {
	return c != nil && !c.silentSince.IsZero() && now.Sub(c.silentSince) > c.silenceLimit()
}

func (s *Session) pingLocked(c *carrier, now time.Time) {
	c.pingAt = now
	c.pingID = uint64(now.UnixNano())
	if s.controlLocked(c, frame{kind: kindPing, offset: c.pingID}) {
		c.expectReplyLocked(now)
	}
}

// responsiveAlternativeLocked reports whether another Carrier can take over.
// When every Carrier is slow or silent, moving work only adds duplicates.
func (s *Session) responsiveAlternativeLocked(avoid *carrier, now time.Time) bool {
	for _, c := range s.paths {
		if c != avoid && c.active && !now.Before(c.penaltyUntil) && !c.suspectLocked(now) && !s.controlWriterStalled(c, now) {
			return true
		}
	}
	return false
}

func (s *Session) evacuateCarriersLocked(now time.Time) {
	for _, c := range s.paths {
		if !c.active {
			continue
		}
		suspect := c.suspectLocked(now) && !c.evacuated
		started := c.writeStartedNS.Load()
		blocked := started != 0 && started != c.evacuatedWrite && now.Sub(time.Unix(0, started)) >= max(minCarrierSilence, 2*c.minRTT)
		if (!suspect && !blocked) || !s.responsiveAlternativeLocked(c, now) {
			continue
		}
		if suspect {
			c.evacuated = true
		}
		if blocked {
			c.evacuatedWrite = started
		}
		s.evacuateLocked(c, suspect)
	}
}

// evacuateLocked moves work that has not reached the Socket yet and, when the
// Carrier is silent, everything still unconfirmed. Stale queue entries are
// rejected later by their generation; the receiver ignores duplicates.
func (s *Session) evacuateLocked(c *carrier, sent bool) {
	var moved []*outbound
	for _, p := range s.pending {
		if p.path == c && (sent || p.sentAt.IsZero()) {
			moved = append(moved, p)
		}
	}
	// Each one is pushed to the front, so the oldest must come last.
	sort.Slice(moved, func(i, j int) bool { return moved[i].f.id > moved[j].f.id })
	for _, p := range moved {
		c.releaseFlight(p)
		if p.sentAt.IsZero() {
			c.releaseQueued(p)
		} else {
			s.retransmits++
		}
		p.timedOut = c
		p.path = nil
		p.generation++
		p.sentAt = time.Time{}
		s.readyLocked(p, true)
	}
	for n := len(c.control); n > 0; n-- {
		select {
		case f := <-c.control:
			if f.kind != kindPing && f.kind != kindPong {
				s.controlLocked(nil, f)
			}
		default:
			return
		}
	}
}

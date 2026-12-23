package multipath

import "time"

// Weighted-only, DATA-only fast lane. It never redirects or reprioritizes
// reliable controls, ACK, OPEN, WINDOW, FIN or RESET. Session.mu protects all
// state: no timers, goroutines, configuration UI or MPX/4 wire changes.
const (
	firstDataTokenCapNormal = 256 << 10
	firstDataTokenCapBusy   = 64 << 10
	firstDataTokenRefillDiv = 8 // gated on real DATA delivery confirmation
)

// A Stream is light while it sends little: the start of every response, and
// connections that never send much, such as web requests, voice or games. One
// backend answer usually arrives as several reads, so prioritizing only the
// first frame would leave the rest of a small answer behind bulk DATA.
const (
	lightStreamBytes = 64 << 10
	lightStreamRate  = 512 << 10 // bytes per second regained while not in bulk
	lightStreamDebt  = 2 * lightStreamBytes
)

// lightLocked charges one new DATA frame. Bulk Streams always have DATA
// waiting for confirmation and therefore regain nothing.
func (st *Stream) lightLocked(cost int, now time.Time) bool {
	if st.pendingData <= 2 && !st.lightAt.IsZero() {
		st.lightUsed = max(0, st.lightUsed-int(min(1, now.Sub(st.lightAt).Seconds())*lightStreamRate))
	}
	st.lightAt = now
	st.lightUsed = min(lightStreamDebt, st.lightUsed+cost)
	return st.lightUsed <= lightStreamBytes
}

func (p *outbound) fast() bool {
	return p.generation == 0 && (p.f.offset == 0 || p.light)
}

// updateFastReadyLocked keeps a Stream in the fast lane exactly while its
// oldest waiting frame qualifies.
func (s *Session) updateFastReadyLocked(rq *dataReadyQueue) {
	want := false
	if top := rq.frames.Front(); top != nil && s.scheduler.configured == SchedulerWeighted {
		want = top.Value.(*outbound).fast()
	}
	if want && rq.fastEntry == nil {
		rq.fastEntry = s.fastReady.PushBack(rq)
	} else if !want && rq.fastEntry != nil {
		s.fastReady.Remove(rq.fastEntry)
		rq.fastEntry = nil
	}
}

func (s *Session) firstDataTokenCapLocked() int {
	if len(s.streams) >= 64 || s.readyDataBytes >= 8<<20 {
		return firstDataTokenCapBusy
	}
	return firstDataTokenCapNormal
}

func (s *Session) initFirstDataTokensLocked() {
	if !s.firstDataTokensInitialized {
		s.firstDataTokens = firstDataTokenCapNormal
		s.firstDataTokensInitialized = true
	}
	if cap := s.firstDataTokenCapLocked(); s.firstDataTokens > cap {
		s.firstDataTokens = cap
	}
}

func (s *Session) firstDataCandidateLocked() (*dataReadyQueue, int) {
	if s.scheduler.configured != SchedulerWeighted || s.fastReady.Len() == 0 {
		return nil, 0
	}
	s.initFirstDataTokensLocked()
	rq, _ := s.fastReady.Front().Value.(*dataReadyQueue)
	if rq == nil || rq.frames.Len() == 0 {
		return nil, 0
	}
	p, _ := rq.frames.Front().Value.(*outbound)
	if p == nil || !p.fast() {
		return nil, 0
	}
	if p.cost > s.firstDataTokens {
		s.firstDataFairFallbacks++
		return nil, 0
	}
	return rq, p.cost
}

// Replenish from reliable progress, never a periodic synchronized wakeup.
func (s *Session) firstDataOnReceiptLocked(p *outbound) {
	if s.scheduler.configured != SchedulerWeighted || p == nil || p.f.kind != kindData {
		return
	}
	s.initFirstDataTokensLocked()
	refill := max(1, p.cost/firstDataTokenRefillDiv)
	s.firstDataTokens = min(s.firstDataTokenCapLocked(), s.firstDataTokens+refill)
}

// A first Stream DATA (client request or server response) must be able to
// bypass already queued Bulk DATA, not
// merely move ahead in the Session's Ready ring. Choose a low-baseRTT
// Carrier with two reserved DATA slots, allowing at most 64KiB extra
// flight. Unlike legacy score selection this explicitly prefers low latency.
// Uses the existing per-Session Token and 4:1 fairness gate. Never bypasses
// control, penalized Carrier, stalled writer or 48MiB total flight ceiling.
// The fallback is ordinary fair DATA and does not spend a Token.
// The Socket writer (not the Session dispatch modulo) enforces the 4:1
// DATA-class fairness rule. A saturated normal flight must not stop an
// eligible short request or response from claiming its bounded bypass slot.
func (s *Session) firstDataCarrierLocked(p *outbound, now time.Time) *carrier {
	if s.scheduler.configured != SchedulerWeighted || p == nil || p.f.kind != kindData || !p.fast() {
		return nil
	}
	flight := 0
	for _, c := range s.paths {
		if c.active {
			flight += c.outstanding
		}
	}
	if flight+p.cost >= 48<<20 {
		return nil
	}
	var best *carrier
	bestScore := 1e30
	for _, c := range s.paths {
		if !c.active || c.configuredRateBPS <= 0 || now.Before(c.penaltyUntil) ||
			s.controlWriterStalled(c, now) || c.suspectLocked(now) || c.priorityDATA == nil ||
			len(c.priorityDATA) >= cap(c.priorityDATA) {
			continue
		}
		budget := c.weightedAdaptiveBudget
		if budget <= 0 {
			budget = weightedAdaptiveTargetBudget(c, c.configuredRateBPS, now)
		}
		if c.outstanding+p.cost > min(maxPathBudget, budget+2*MaxPayload) {
			continue
		}
		rtt := c.minRTT
		if rtt <= 0 {
			rtt = c.rtt
		}
		rtt = max(time.Millisecond, rtt)
		rate := max(c.configuredRateBPS, float64(65536))
		score := rtt.Seconds() + .20*float64(c.outstanding+p.cost)/rate +
			.008*float64(len(c.priorityDATA))
		if best == nil || score < bestScore || (score == bestScore && c.id < best.id) {
			best, bestScore = c, score
		}
	}
	return best
}

package multipath

import "time"

const (
	controlCarrierQueue = 64
	controlPathBudget   = 16 << 10
	controlBurstLimit   = 16
)

// A Carrier with a Socket write stalled past the round-trip response horizon
// cannot promptly carry additional WINDOW/OPEN/FIN controls. Only Weighted
// uses this backpressure hint; other modes keep their established routing.
// Directed DATA ACK/PING/PONG never go through this generic helper.
func (s *Session) controlWriterStalled(c *carrier, now time.Time) bool {
	if c == nil || s.scheduler.configured != SchedulerWeighted {
		return false
	}
	started := c.writeStartedNS.Load()
	if started == 0 {
		return false
	}
	return now.Sub(time.Unix(0, started)) >= max(100*time.Millisecond, 2*c.minRTT)
}

// controlAvoidLocked marks a last-resort Carrier for one reliable control.
func (s *Session) controlAvoidLocked(c *carrier, p *outbound, now time.Time) bool {
	return s.controlWriterStalled(c, now) || c.suspectLocked(now) || c == p.timedOut
}

// Control packets do not borrow DATA's pending or carrier-flight budget.
func (s *Session) dispatchControlsLocked() {
	now := time.Now()
	for count := 0; count < 128 && s.controlReady.Len() > 0; count++ {
		p := s.controlReady.Front().Value.(*outbound)
		var best *carrier
		for _, c := range s.paths {
			if !c.active || len(c.reliableControl) >= controlCarrierQueue || c.controlOutstanding+p.cost > controlPathBudget {
				continue
			}
			candidateStalled := s.controlAvoidLocked(c, p, now)
			bestStalled := best != nil && s.controlAvoidLocked(best, p, now)
			if best == nil || (bestStalled && !candidateStalled) ||
				(bestStalled == candidateStalled && (c.controlOutstanding < best.controlOutstanding ||
					(c.controlOutstanding == best.controlOutstanding && c.id < best.id))) {
				best = c
			}
		}
		if best == nil {
			return
		}
		s.unreadyLocked(p)
		p.path = best
		p.generation++
		p.sentAt = time.Time{}
		best.controlOutstanding += p.cost
		best.controlQueued += p.cost
		select {
		case best.reliableControl <- sendTask{p: p, generation: p.generation}:
		default:
			best.controlOutstanding -= p.cost
			best.controlQueued -= p.cost
			p.path = nil
			s.readyLocked(p, true)
			return
		}
	}
}

func (c *carrier) releaseFlight(p *outbound) {
	if p.f.kind == kindData {
		c.outstanding = max(0, c.outstanding-p.cost)
	} else {
		c.controlOutstanding = max(0, c.controlOutstanding-p.cost)
	}
}
func (c *carrier) releaseQueued(p *outbound) {
	if p.f.kind == kindData {
		c.queued = max(0, c.queued-p.cost)
	} else {
		c.controlQueued = max(0, c.controlQueued-p.cost)
	}
}

// One writer owns GCM counters. Alternate the two control sources, and offer
// ready DATA a turn after at most 16 controls. This bounds mutual starvation
// without creating another payload copy or waiting to assemble a batch.
func (s *Session) writeCarrier(c *carrier) {
	streak, turn, firstDataBurst := 0, 0, 0
	// Reuse the batch backing array across writes. writeFrames consumes the
	// slice synchronously while holding the connection's transmit lock, so the
	// carrier writer can safely retain this capacity without another allocation
	// per batch.
	frames := make([]frame, 0, carrierBatchFrames)
	next := func(block bool) (frame, sendTask, bool, bool) {
		if streak >= controlBurstLimit {
			select {
			case task := <-c.queue:
				streak = 0
				return frame{}, task, true, true
			default:
			}
		}
		turn++
		if turn%2 == 0 {
			select {
			case task := <-c.reliableControl:
				streak++
				return frame{}, task, true, true
			default:
			}
		}
		select {
		case f := <-c.control:
			streak++
			return f, sendTask{}, false, true
		default:
		}
		select {
		case task := <-c.reliableControl:
			streak++
			return frame{}, task, true, true
		default:
		}
		// A burst of first-DATA frames may never starve regular Bulk.
		// Reliable controls are always checked before either DATA class.
		if firstDataBurst >= 4 {
			select {
			case task := <-c.queue:
				streak = 0
				firstDataBurst = 0
				return frame{}, task, true, true
			default:
			}
		}
		select {
		case task := <-c.priorityDATA:
			streak = 0
			firstDataBurst++
			return frame{}, task, true, true
		default:
		}
		select {
		case task := <-c.queue:
			streak = 0
			firstDataBurst = 0
			return frame{}, task, true, true
		default:
		}
		if !block {
			return frame{}, sendTask{}, false, false
		}
		select {
		case <-s.ctx.Done():
			return frame{}, sendTask{}, false, false
		case <-c.done:
			return frame{}, sendTask{}, false, false
		case f := <-c.control:
			streak++
			return f, sendTask{}, false, true
		case task := <-c.reliableControl:
			streak++
			return frame{}, task, true, true
		case task := <-c.priorityDATA:
			streak = 0
			firstDataBurst++
			return frame{}, task, true, true
		case task := <-c.queue:
			streak = 0
			firstDataBurst = 0
			return frame{}, task, true, true
		}
	}
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-c.done:
			return
		default:
		}
		f, task, reliable, ok := next(true)
		if !ok {
			return
		}
		frames = frames[:0]
		wire, payload := 0, 0
		for {
			valid := true
			extra := frame{}
			hasExtra := false
			if reliable {
				s.mu.Lock()
				p := task.p
				valid = c.active && s.pending[p.f.id] == p && p.path == c && p.generation == task.generation
				if valid {
					p.sentAt = time.Now()
					// Before releasing the queue reservation, equality means
					// there is no previously sent DATA awaiting an MPX ACK.
					// Do not carry the preceding idle interval into stale tests.
					if p.f.kind == kindData && c.outstanding == c.queued {
						c.scheduler.flightStartedAt = p.sentAt
					}
					c.releaseQueued(p)
					p.attempts++
					if p.f.kind == kindData {
						c.expectReplyLocked(p.sentAt)
					}
					f = p.f
					// A distinct, authenticated WINDOW follows OPEN on this
					// carrier, so it cannot be lost merely by overtaking the
					// receiver's identity creation. No grant is implicit in
					// OPEN and no credit availability check can block it.
					if f.kind == kindOpen && !s.server {
						if st := s.streams[f.stream]; st != nil && !st.closed {
							st.grantCreditLocked(st.rxRead + OpenBootstrapWindow)
							extra = frame{kind: kindWindow, stream: st.id, offset: st.rxRead, id: st.rxLimit}
							hasExtra = true
						}
						// OPEN_OK may legitimately take long. A PING behind it tells
						// a slow backend apart from a silent Carrier.
						if p.sentAt.Sub(c.pingAt) >= 100*time.Millisecond {
							s.pingLocked(c, p.sentAt)
						}
					}
				}
				select {
				case s.kick <- struct{}{}:
				default:
				}
				s.mu.Unlock()
			}
			if valid {
				frames = append(frames, f)
				wire += frameHeader + 16 + len(f.data)
				if f.kind == kindData {
					payload += len(f.data)
				}
				if hasExtra {
					frames = append(frames, extra)
					wire += frameHeader + 16
				}
			}
			if len(frames) >= carrierBatchFrames-1 || wire+MaxPayload+frameHeader+16 > carrierBatchBytes {
				break
			}
			f, task, reliable, ok = next(false)
			if !ok {
				break
			}
		}
		if len(frames) == 0 {
			continue
		}
		if err := c.conn.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
			s.carrierFailure(c, err)
			return
		}
		c.writeStartedNS.Store(time.Now().UnixNano())
		writeErr := c.conn.writeFrames(frames)
		c.writeStartedNS.Store(0)
		if writeErr != nil {
			s.carrierFailure(c, writeErr)
			return
		}
		// Pending DATA owns retransmission payloads. The reusable batch should
		// not keep acknowledged payloads alive while the carrier is idle.
		clear(frames)
		s.mu.Lock()
		c.sent += uint64(payload)
		s.mu.Unlock()
	}
}

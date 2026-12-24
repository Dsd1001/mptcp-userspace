package multipath

import "time"

// mergeLocked adds data to the last frame of the Stream if that frame has not
// been given to a Carrier yet. A Carrier queue holds a few frames, not bytes,
// so a source that arrives one network packet at a time would otherwise leave
// every line mostly empty. Nothing waits for more data: a frame only grows
// while the lines are busy with earlier ones.
func (s *Session) mergeLocked(st *Stream, data []byte) bool {
	rq := s.ready[st.id]
	if rq == nil || rq.frames.Len() == 0 {
		return false
	}
	p := rq.frames.Back().Value.(*outbound)
	n := len(data)
	// A frame that was sent before must keep its content.
	if p.generation != 0 || p.attempts != 0 || p.f.offset+uint64(len(p.f.data)) != st.txNext || len(p.f.data)+n > s.maxDataPayloadLocked() {
		return false
	}
	// Only a small answer may use the fast lane; bulk DATA must not join it.
	if p.fast() && st.lightUsed+n > lightStreamBytes {
		return false
	}
	st.lightLocked(n, time.Now())
	p.f.data = append(p.f.data, data...)
	p.cost += n
	s.readyDataBytes += n
	s.pendingBytes += n
	s.dataPendingBytes += n
	return true
}

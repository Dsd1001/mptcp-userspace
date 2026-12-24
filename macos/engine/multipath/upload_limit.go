package multipath

import "time"

const (
	uploadBurst = 128 << 10 // more than one 10 ms tick needs
	uploadQueue = 2 << 20   // DATA of large uploads waiting to be sent
	uploadFree  = 256 << 10 // a Stream with less underway does not wait
)

// uploadLimit is a fixed limit for the DATA of a whole Session, over all lines
// together. The zero value does not limit.
type uploadLimit struct {
	rate   float64 // bytes/s
	tokens float64
	at     time.Time
}

// LimitUpload keeps what this side sends below the uplink that all lines
// share. Otherwise the lines together overfill it and all of them stall.
func (s *Session) LimitUpload(mbps float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.upload = uploadLimit{rate: configuredRateBPS(mbps), tokens: uploadBurst, at: time.Now()}
	s.kickLocked()
}

// open reports whether DATA may be sent now. The last Frame may overdraw.
func (u *uploadLimit) open(now time.Time) bool {
	if u.rate <= 0 {
		return true
	}
	if d := now.Sub(u.at); d > 0 {
		u.tokens = min(uploadBurst, u.tokens+u.rate*d.Seconds())
		u.at = now
	}
	return u.tokens > 0
}

func (u *uploadLimit) charge(n int) {
	if u.rate > 0 {
		u.tokens -= float64(n)
	}
}

package multipath

import (
	"testing"
	"time"
)

// overtakenFixture has a Carrier that last confirmed anything `quiet` ago and
// another one that keeps confirming DATA sent later.
func overtakenFixture(quiet time.Duration) (*Session, *carrier, *carrier, *outbound, time.Time) {
	s, stuck, other, send := suspectFixture()
	s.resendCredit = resendBurst
	now := time.Now()
	stuck.rtt = 25 * time.Millisecond
	p := send(quiet+25*time.Millisecond, quiet+25*time.Millisecond, now)
	stuck.confirmedAt = now.Add(-quiet)
	other.outstanding = 1 << 20
	other.confirmedAt = now.Add(-3 * time.Millisecond)
	other.confirmedSent = now.Add(-28 * time.Millisecond)
	return s, stuck, other, p, now
}

func TestStuckCarrierIsOvertakenEarly(t *testing.T) {
	s, stuck, other, p, now := overtakenFixture(50 * time.Millisecond)
	s.evacuateOvertakenLocked(now)
	if p.path != nil || stuck.outstanding != 0 || !stuck.overtaken {
		t.Fatal("DATA kept waiting on a stuck Carrier")
	}
	if got := s.pathLocked(now); got != other {
		t.Fatal("new DATA was placed on the stuck Carrier")
	}
	stuck.heardLocked() // a WINDOW proves only the other direction
	if !stuck.suspectLocked(now) {
		t.Fatal("a Frame that is no confirmation cleared the state")
	}
	stuck.confirmedLocked(now)
	if stuck.suspectLocked(now) {
		t.Fatal("a confirmation did not bring the Carrier back")
	}
}

// Load can raise the round trip time six times. Confirmations then come late,
// but they keep coming.
func TestLoadedCarrierIsNotOvertaken(t *testing.T) {
	s, stuck, _, p, now := overtakenFixture(150 * time.Millisecond)
	stuck.confirmedAt = now.Add(-10 * time.Millisecond)
	s.evacuateOvertakenLocked(now)
	if p.path != stuck || s.retransmits != 0 {
		t.Fatal("a slow Carrier that keeps confirming was treated as stuck")
	}
	// Nor is DATA overdue that is younger than this Carrier's round trip.
	stuck.confirmedAt = now.Add(-time.Second)
	p.sentAt = now.Add(-40 * time.Millisecond)
	s.evacuateOvertakenLocked(now)
	if p.path != stuck {
		t.Fatal("DATA that is not overdue was sent again")
	}
}

func TestOvertakingNeedsProgressElsewhere(t *testing.T) {
	s, stuck, other, p, now := overtakenFixture(100 * time.Millisecond)
	other.confirmedAt = now.Add(-100 * time.Millisecond) // the whole route pauses
	s.evacuateOvertakenLocked(now)
	if p.path != stuck {
		t.Fatal("a pause of every Carrier caused second copies")
	}
}

func TestOvertakingIsLimitedByDeliveredData(t *testing.T) {
	s, stuck, _, p, now := overtakenFixture(100 * time.Millisecond)
	s.resendCredit = 0
	s.evacuateOvertakenLocked(now)
	if p.path != stuck {
		t.Fatal("second copies exceeded their share")
	}
	s.resendCredit = 1
	s.evacuateOvertakenLocked(now)
	if p.path != nil || s.resendCredit > 0 {
		t.Fatalf("copies were not charged: credit=%d", s.resendCredit)
	}
}

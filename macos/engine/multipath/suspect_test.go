package multipath

import (
	"testing"
	"time"
)

func suspectFixture() (*Session, *carrier, *carrier, func(age, sent time.Duration, now time.Time) *outbound) {
	s, _, silent, send := stallFixture()
	s.initScheduler(SchedulerWeighted)
	silent.minRTT, silent.rtt = 5*time.Millisecond, 5*time.Millisecond
	other := schedulerPath(2)
	other.budget = maxPathBudget
	other.minRTT, other.rtt = 80*time.Millisecond, 80*time.Millisecond
	s.paths[2] = other
	return s, silent, other, send
}

func TestSilentCarrierIsAvoidedAndRecovers(t *testing.T) {
	s, silent, other, _ := suspectFixture()
	now := time.Now()
	if got := s.pathLocked(now); got != silent {
		t.Fatal("fixture: the nearer Carrier must win while it answers")
	}
	silent.expectReplyLocked(now.Add(-silent.silenceLimit() - time.Millisecond))
	if got := s.pathLocked(now); got != other {
		t.Fatal("new DATA was placed on a silent Carrier")
	}
	silent.heardLocked()
	if got := s.pathLocked(now); got != silent {
		t.Fatal("a received Frame did not clear the suspicion")
	}
}

func TestIdleCarrierIsNotSuspected(t *testing.T) {
	_, silent, _, _ := suspectFixture()
	if silent.suspectLocked(time.Now().Add(time.Hour)) {
		t.Fatal("a Carrier that owes no reply was suspected")
	}
}

func TestSilentCarrierEvacuatesSentAndQueuedWorkOnce(t *testing.T) {
	s, silent, other, send := suspectFixture()
	now := time.Now()
	sent := send(200*time.Millisecond, 200*time.Millisecond, now)
	queued := send(200*time.Millisecond, 0, now)
	queued.sentAt = time.Time{}
	silent.queued += queued.cost
	silent.expectReplyLocked(now.Add(-time.Second))
	s.evacuateCarriersLocked(now)
	if sent.path != nil || queued.path != nil || silent.outstanding != 0 || silent.queued != 0 {
		t.Fatalf("work left behind: outstanding=%d queued=%d", silent.outstanding, silent.queued)
	}
	if s.retransmits != 1 {
		t.Fatalf("unsent work counted as retransmission: %d", s.retransmits)
	}
	s.dispatchLocked(now)
	if sent.path != other || queued.path != other {
		t.Fatal("evacuated work was not moved to the responsive Carrier")
	}
	first := (<-other.queue).p
	if first != sent {
		t.Fatal("evacuation reversed Stream order")
	}
	s.evacuateCarriersLocked(now)
	if s.retransmits != 1 {
		t.Fatal("the same silence evacuated twice")
	}
}

func TestBlockedWriterReleasesOnlyUnsentWork(t *testing.T) {
	s, slow, _, send := suspectFixture()
	now := time.Now()
	sent := send(100*time.Millisecond, 100*time.Millisecond, now)
	queued := send(100*time.Millisecond, 0, now)
	queued.sentAt = time.Time{}
	slow.queued += queued.cost
	slow.writeStartedNS.Store(now.Add(-400 * time.Millisecond).UnixNano())
	s.evacuateCarriersLocked(now)
	if queued.path != nil {
		t.Fatal("work queued behind a blocked Socket write was not released")
	}
	if sent.path != slow || s.retransmits != 0 {
		t.Fatal("a slow Carrier that still answers lost DATA already in flight")
	}
}

func TestEvacuationNeedsResponsiveAlternative(t *testing.T) {
	s, silent, other, send := suspectFixture()
	now := time.Now()
	p := send(time.Second, 100*time.Millisecond, now)
	silent.expectReplyLocked(now.Add(-2 * time.Second))
	other.expectReplyLocked(now.Add(-2 * time.Second))
	s.evacuateCarriersLocked(now)
	if p.path != silent || s.retransmits != 0 {
		t.Fatal("work moved although every Carrier is silent")
	}
	if s.pathLocked(now) == nil {
		t.Fatal("all Carriers silent must not stop dispatch")
	}
}

func TestReliableControlLeavesFailedCarrier(t *testing.T) {
	s, silent, other, _ := suspectFixture()
	now := time.Now()
	other.controlOutstanding = 64 // would lose the ordinary tie-break
	silent.expectReplyLocked(now.Add(-2 * time.Second))
	p := s.queueLocked(frame{kind: kindOpen, stream: 3})
	s.dispatchControlsLocked()
	if p.path != other {
		t.Fatal("OPEN was sent into a silent Carrier")
	}
}

func TestQueuedWindowLeavesSilentCarrier(t *testing.T) {
	s, silent, other, _ := suspectFixture()
	now := time.Now()
	silent.control <- frame{kind: kindPing, offset: 1}
	silent.control <- frame{kind: kindWindow, stream: 1, id: 10}
	silent.expectReplyLocked(now.Add(-2 * time.Second))
	s.evacuateCarriersLocked(now)
	if len(silent.control) != 0 || len(other.control) != 1 || (<-other.control).kind != kindWindow {
		t.Fatal("generic control stayed behind a silent Carrier")
	}
}

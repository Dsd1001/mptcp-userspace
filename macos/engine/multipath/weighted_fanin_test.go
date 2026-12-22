package multipath

import (
	"testing"
	"time"
)

// v1.1.6 switched to a larger flight budget and to cost deferral at 64
// concurrent Streams, which left the farther path idle under fan-in.
func TestWeightedPolicyDoesNotDependOnStreamCount(t *testing.T) {
	budgets := map[int]int{}
	for _, streams := range []int{8, 150, 350} {
		s := schedulerFixture()
		s.initScheduler(SchedulerWeighted)
		near, far := schedulerPath(1), schedulerPath(2)
		near.minRTT, near.rtt = 5*time.Millisecond, 80*time.Millisecond
		far.minRTT, far.rtt = 500*time.Millisecond, 500*time.Millisecond
		near.configuredRateBPS = configuredRateBPS(94)
		far.configuredRateBPS = configuredRateBPS(94)
		now := time.Now()
		near.outstanding = weightedAdaptiveFlightBudget(near, near.configuredRateBPS, now)
		s.paths = map[uint64]*carrier{1: near, 2: far}
		for i := 0; i < streams; i++ {
			id := uint64(1 + 2*i)
			s.streams[id] = &Stream{s: s, id: id}
		}
		if got := s.pathLocked(now); got != far {
			t.Fatalf("%d Streams: idle far path not used: got=%v deferral=%d", streams, got, s.pathSelection.CostDeferral)
		}
		budgets[streams] = near.outstanding
	}
	if budgets[8] != budgets[150] || budgets[8] != budgets[350] {
		t.Fatalf("flight budget depends on Stream count: %v", budgets)
	}
}

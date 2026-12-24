package multipath

import (
	"testing"
	"time"
)

func TestProtectKeepsSendingWhenEveryPathIsDemoted(t *testing.T) {
	s, now := schedulerFixture(), time.Now()
	s.initScheduler(SchedulerProtect)
	a, b := schedulerPath(1), schedulerPath(2)
	s.paths = map[uint64]*carrier{1: a, 2: b}
	for _, c := range s.paths {
		c.minRTT = 10 * time.Millisecond
		c.scheduler.role, c.scheduler.lastProbe = RoleBackup, now
	}
	if s.pathLocked(now) == nil {
		t.Fatal("DATA waits for the next probe although both paths work")
	}
	b.scheduler.role = RoleActive // now there is a path to protect
	for i := 0; i < 3; i++ {
		if got := s.pathLocked(now); got != b {
			t.Fatalf("a demoted path was used before its probe was due: %v", got)
		}
	}
}

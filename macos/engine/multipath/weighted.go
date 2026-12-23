package multipath

import (
	"errors"
	"math"
	"time"
)

const (
	weightedCapacityUnitsPerMbps = 10.0 // authenticated hello uses 0.1 Mbps units
	MaxConfiguredMbps            = 6553.5
	leanFlightFactor             = 1.05
	leanRateShare                = .90
	maxFlightStretch             = 250 * time.Millisecond
)

type PathCapacity struct {
	DownloadMbps float64
	UploadMbps   float64 // zero means automatic estimation for the client upload direction
}

func capacityUnits(mbps float64, required bool) (uint16, error) {
	if mbps == 0 && !required {
		return 0, nil
	}
	if !math.IsNaN(mbps) && !math.IsInf(mbps, 0) && mbps >= 0.1 && mbps <= MaxConfiguredMbps {
		units := math.Round(mbps * weightedCapacityUnitsPerMbps)
		if math.Abs(units-mbps*weightedCapacityUnitsPerMbps) <= 1e-6 && units >= 1 && units <= math.MaxUint16 {
			return uint16(units), nil
		}
	}
	return 0, errors.New("weighted capacity must be 0.1-6553.5 Mbps with 0.1 Mbps precision")
}

func ValidatePathCapacity(p PathCapacity) error { return p.validateWeighted() }

func (p PathCapacity) validateWeighted() error {
	if _, err := capacityUnits(p.DownloadMbps, true); err != nil {
		return err
	}
	if _, err := capacityUnits(p.UploadMbps, false); err != nil {
		return err
	}
	return nil
}

func capacityFromUnits(units uint16) float64 {
	return float64(units) / weightedCapacityUnitsPerMbps
}

func configuredRateBPS(mbps float64) float64 {
	if mbps <= 0 {
		return 0
	}
	return mbps * 1_000_000 / 8
}

func (p PathCapacity) txRateBPS(server bool) float64 {
	if server {
		return configuredRateBPS(p.DownloadMbps)
	}
	return configuredRateBPS(p.UploadMbps)
}

// weightedAdaptiveTargetBudget uses the unloaded propagation RTT rather than
// loaded ACK RTT. Configured Mbps is an upper prior, never guaranteed capacity.
// Three actual delivered-rate epochs are required before applying a measured
// adjustment. Application-limited sparse samples cannot collapse the window.
func weightedAdaptiveTargetBudget(c *carrier, configuredRate float64, now time.Time) int {
	if configuredRate <= 0 {
		return c.flightBudget()
	}
	base := c.minRTT
	if base <= 0 {
		base = c.rtt
	}
	base = min(time.Second, max(time.Millisecond, base))
	rate := configuredRate
	if c.deliverySamples >= 3 && c.goodput >= 65536 {
		rate = min(rate, max(c.rateFloor()*configuredRate, c.goodput))
	}
	factor := 1.65 // startup: enough propagation flight before valid feedback
	if c.deliverySamples >= 2 {
		factor = 1.50
		if c.rtt > 2*base {
			factor = 1.25 // queuing evidence lowers, never enlarges, flight
		}
	}
	if c.timeoutStreak > 0 || now.Before(c.penaltyUntil) {
		factor = min(factor, 1.0)
	}
	if stamp := c.writeStartedNS.Load(); stamp != 0 &&
		now.Sub(time.Unix(0, stamp)) > max(100*time.Millisecond, 2*base) {
		factor = min(factor, .85)
	}
	// If ACK progress truly stops under load, back off rather than enlarge an
	// already overfull queue. Do not punish an idle (app-limited) Carrier.
	if c.outstanding > 0 && !c.lastACK.IsZero() &&
		now.Sub(c.lastACK) > max(750*time.Millisecond, 4*base) {
		factor = min(factor, 1.0)
	}
	// A line that already delivers its rate gains nothing from a longer queue.
	factor -= c.lean * max(0, factor-leanFlightFactor)
	desired := int(rate*(factor*base.Seconds()+.015-.010*c.lean)) + 2*MaxPayload
	desired += int(configuredRate * c.stretch.Seconds())
	return min(maxPathBudget, max(initialPathBudget, desired))
}

// updateStretchLocked finds out why a full flight does not reach the line's
// share. If the path became longer, more flight brings more rate and is kept.
// If the line is simply slower, it only brings delay and is taken back.
func (c *carrier) updateStretchLocked(share float64, now time.Time) {
	switch {
	case c.goodput >= share:
		c.stretchTrial = time.Time{}
		if c.goodput >= 1.05*share {
			c.stretch = c.stretch * 99 / 100 // let a path that recovered shrink again
		}
	case c.timeoutStreak > 0 || now.Before(c.penaltyUntil):
		c.stretch, c.stretchTrial = 0, time.Time{}
	case c.deliverySamples < 3 || c.lean > 0 || c.outstanding < c.weightedAdaptiveBudget*9/10:
		c.stretchTrial = time.Time{} // the application, not the flight, is the limit
	case !c.stretchTrial.IsZero():
		if now.Sub(c.stretchTrial) < max(400*time.Millisecond, 4*c.rtt) {
			return
		}
		c.stretchTrial = time.Time{}
		if c.goodput >= 1.05*c.stretchFrom {
			c.stretchWait = 0
			return
		}
		c.stretch = max(0, c.stretch-c.stretchStep)
		c.stretchWait = min(30*time.Second, max(2*time.Second, 2*c.stretchWait))
		c.stretchNext = now.Add(c.stretchWait)
	case !now.Before(c.stretchNext) && c.stretch < maxFlightStretch:
		c.stretchStep = max(10*time.Millisecond, c.minRTT/2)
		c.stretch += c.stretchStep
		c.stretchFrom, c.stretchTrial = c.goodput, now
	}
}

// updateLeanLocked moves between the full and the lean flight. The lean one
// keeps the Relay queue, and so every small request, short. It is used only
// while the line still delivers its share: when the path itself gets longer
// the rate drops first, and the full flight returns within half a second.
func (c *carrier) updateLeanLocked(rate float64, now time.Time) {
	share := leanRateShare * rate / float64(max(1, c.relaySessions))
	if c.deliverySamples >= 3 && c.goodput >= share {
		c.lean = min(1, c.lean+.1)
	} else {
		c.lean = max(0, c.lean-.25)
	}
	c.updateStretchLocked(share, now)
}

// Only the Weighted choice path calls this while holding Session.mu. The
// bounded per-update ramp and 100ms cooldown prevent ACK-driven oscillation.
// No timers/sleeps, unbounded growth, or global shared-state goroutine.
func weightedAdaptiveFlightBudget(c *carrier, rate float64, now time.Time) int {
	if rate <= 0 {
		return c.flightBudget()
	}
	if now.Sub(c.weightedAdaptiveAt) >= 100*time.Millisecond {
		c.updateLeanLocked(rate, now)
	}
	target := weightedAdaptiveTargetBudget(c, rate, now)
	if c.weightedAdaptiveBudget <= 0 {
		c.weightedAdaptiveBudget = target
		c.weightedAdaptiveAt = now
		return target
	}
	if now.Sub(c.weightedAdaptiveAt) < 100*time.Millisecond {
		return c.weightedAdaptiveBudget
	}
	old := c.weightedAdaptiveBudget
	if target > old {
		c.weightedAdaptiveBudget = min(target, old+max(MaxPayload, old/4))
	} else if target < old {
		c.weightedAdaptiveBudget = max(target, old-max(MaxPayload, old/4))
	}
	c.weightedAdaptiveBudget = min(maxPathBudget, max(initialPathBudget, c.weightedAdaptiveBudget))
	c.weightedAdaptiveAt = now
	return c.weightedAdaptiveBudget
}

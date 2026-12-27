package pluto

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"time"
)

type plan struct{ hour, minute int }

func parsePlan(s string) (plan, error) {
	part := func(v string, limit int) (int, bool) {
		v = strings.TrimSpace(v)
		if v == "*" {
			return -1, true
		}
		n, err := strconv.ParseUint(v, 10, 8)
		return int(n), err == nil && len(v) <= 2 && int(n) < limit
	}
	h, m, _ := strings.Cut(s, ":")
	hour, okH := part(h, 24)
	minute, okM := part(m, 60)
	if !okH || !okM {
		return plan{}, fmt.Errorf("invalid plan %q (expected HH:MM, * allowed in either field)", s)
	}
	return plan{hour, minute}, nil
}

func matches(plans []plan, t time.Time) bool {
	for _, p := range plans {
		if (p.hour == -1 || t.Hour() == p.hour) && (p.minute == -1 || t.Minute() == p.minute) {
			return true
		}
	}
	return false
}

// due treats overlapping plans as one trigger. Keep the most recent fired
// minute even across clock corrections. Repeated local times at the end of
// daylight saving time still have different Unix minutes.
func due(plans []plan, now, last time.Time) bool {
	return now.Second() <= 3 && (last.IsZero() || now.Unix()/60 > last.Unix()/60) && matches(plans, now)
}

func wait(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return ctx.Err() == nil
	}
}

func (j Job) restart(err error) bool {
	return j.RestartMode == "always" ||
		(j.RestartMode == "on-success" && err == nil) ||
		(j.RestartMode == "on-failure" && err != nil)
}

// Each loop calls run synchronously. Missed ticks are skipped, never queued.
func (j Job) loop(ctx context.Context, run func() error) {
	switch j.Type {
	case "startup":
		delay := time.Duration(j.RestartIntervalSec) * time.Second
		if delay == 0 {
			delay = 30 * time.Second
		}
		for ctx.Err() == nil {
			if !j.restart(run()) || !wait(ctx, delay) {
				return
			}
		}
	case "cron":
		interval := time.Duration(j.Intervals[0]) * time.Second
		anchor := time.Now()
		for wait(ctx, interval-time.Since(anchor)%interval) {
			run()
		}
	case "random":
		low, high := j.Intervals[0], j.Intervals[1]
		for wait(ctx, time.Duration(low+rand.IntN(high-low+1))*time.Second) {
			run()
		}
	case "schedule":
		plans := make([]plan, 0, len(j.Plans))
		for _, s := range j.Plans {
			p, _ := parsePlan(s) // Validated before the manager was constructed.
			plans = append(plans, p)
		}
		// Re-evaluate local wall time at each minute boundary, including
		// time-zone transitions. Allow a short start-up window.
		var last time.Time
		for ctx.Err() == nil {
			if now := time.Now(); due(plans, now, last) {
				last = now
				run()
			}
			now := time.Now()
			next := now.Truncate(time.Minute).Add(time.Minute)
			if !wait(ctx, next.Sub(now)) {
				return
			}
		}
	}
}

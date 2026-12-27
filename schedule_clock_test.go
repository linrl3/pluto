//go:build go1.25

package pluto

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

// Use the standard library's virtual clock when available. These tests do
// not fork processes, so they can advance time without real timers.
func TestClock(t *testing.T) {
	for _, tc := range []struct {
		name string
		job  Job
		cost time.Duration
		want []int
	}{
		{"fixed grid", Job{Type: "cron", Intervals: []int{5}}, 11 * time.Second, []int{5, 20, 35}},
		{"after completion", Job{Type: "random", Intervals: []int{5, 5}}, 11 * time.Second, []int{5, 21, 37}},
		{"skip missed minutes", Job{Type: "schedule", Plans: []string{"*:*", "*:*"}}, 70 * time.Second, []int{0, 120, 240}},
		{"restart default", Job{Type: "startup", RestartMode: "always"}, 0, []int{0, 30, 60}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
				defer cancel()
				start := time.Now()
				var got []int
				tc.job.loop(ctx, func() error {
					got = append(got, int(time.Since(start)/time.Second))
					if len(got) == len(tc.want) {
						cancel()
					} else {
						time.Sleep(tc.cost)
					}
					return nil
				})
				if !slices.Equal(got, tc.want) {
					t.Fatalf("start offsets %v, want %v", got, tc.want)
				}
			})
		})
	}
}

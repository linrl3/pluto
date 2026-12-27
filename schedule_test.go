package pluto

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestSchedule(t *testing.T) {
	for _, s := range []string{"", "00", "::", "*:60", "-1:00", "24:*", "1:2:3", "12:5x", "1:", "+1:*"} {
		if _, err := parsePlan(s); err == nil {
			t.Errorf("accepted plan %q", s)
		}
	}
	plans := []plan{}
	for _, s := range []string{" 09 : 05 ", "*:05", "9:*"} {
		p, err := parsePlan(s)
		if err != nil {
			t.Fatal(err)
		}
		plans = append(plans, p)
	}
	at := func(h, m, s int) time.Time { return time.Date(2025, 1, 1, h, m, s, 0, time.UTC) }
	last := at(9, 5, 1)
	for _, tc := range []struct {
		now, last time.Time
		want      bool
	}{
		{at(9, 5, 3), time.Time{}, true},
		{at(9, 5, 2), last, false},  // overlapping plans
		{at(9, 4, 0), last, false},  // clock moved back
		{at(9, 6, 0), last, true},   // wildcard minute
		{at(10, 5, 1), last, true},  // wildcard hour
		{at(10, 6, 0), last, false}, // no match
		{at(10, 5, 4), last, false}, // late wakeup
	} {
		if got := due(plans, tc.now, tc.last); got != tc.want {
			t.Errorf("due(%s, %s) = %t", tc.now, tc.last, got)
		}
	}
}

func TestRestartDecisions(t *testing.T) {
	for mode, want := range map[string][2]bool{
		"": {false, false}, "always": {true, true}, "on-success": {true, false}, "on-failure": {false, true},
	} {
		job := Job{Type: "startup", RestartMode: mode}
		if err := job.validate(); err != nil {
			t.Fatal(err)
		}
		for i, err := range []error{nil, errors.New("could not start"), nil, context.DeadlineExceeded} {
			if got := job.restart(err); got != want[i%2] {
				t.Errorf("mode %q, err %v: restart = %t", mode, err, got)
			}
		}
	}
}

func TestCanceledLoops(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, job := range []Job{
		{Type: "startup", RestartMode: "always"}, {Type: "random", Intervals: []int{1, 1}},
		{Type: "cron", Intervals: []int{1}}, {Type: "schedule", Plans: []string{"*:*"}},
	} {
		job.loop(ctx, func() error {
			t.Fatalf("started canceled %s job", job.Type)
			return nil
		})
	}
}

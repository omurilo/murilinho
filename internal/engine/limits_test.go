package engine

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestTimeLimits(t *testing.T) {
	hour := time.Hour
	for name, c := range map[string]struct {
		running, quiet, held, heldBefore time.Duration
		investigation, stops             bool
	}{
		"long but active":           {running: 2 * hour, quiet: time.Minute},
		"waiting for a check":       {running: hour, quiet: 20 * time.Minute},
		"quiet":                     {running: hour, quiet: 31 * time.Minute, stops: true},
		"over the total":            {running: 3*hour + time.Minute, stops: true},
		"owner took long":           {running: 4 * hour, quiet: 80 * time.Minute, held: 80 * time.Minute},
		"earlier wait is not quiet": {running: 2 * hour, quiet: 31 * time.Minute, held: hour, heldBefore: hour, stops: true},
	} {
		now := time.Now()
		s := &stream{ctx: context.Background(), beat: now, active: now.Add(-c.quiet), activeHeld: c.heldBefore, deadline: now.Add(runLimit - c.running)}
		s.request.Held = func() time.Duration { return c.held }
		var pe *Error
		err := s.check()
		if (err != nil) != c.stops || c.stops && (!errors.As(err, &pe) || pe.Reason != ReasonTime) {
			t.Error(name, err)
		}
	}
	// Any event of the engine counts as activity.
	events := make(chan Event, 1)
	events <- Event{"type": "x"}
	s := &stream{ctx: context.Background(), events: events, beat: time.Now(), active: time.Now().Add(-29 * time.Minute), deadline: time.Now().Add(time.Hour)}
	if _, err := s.read(); err != nil || time.Since(s.active) > time.Minute {
		t.Fatal(err)
	}
}

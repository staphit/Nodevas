package runs

import (
	"context"
	"fmt"
	"testing"
	"time"

	"nodevas/internal/runners"
	"nodevas/internal/runnerwire"
)

// Each events message used to tell every browser in the run's project that
// the run has new events, even when it stored none: a runner resending
// events the hub already has (or any past the cap) could keep the project's
// sockets busy with news of nothing. Only a batch that adds events is news.
func TestSecfixRunnerSocketEventsAnnouncedOnlyWhenStored(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	r := startRun(t, s)
	announced := 0
	d := NewDispatcher(s, runners.NewRegistry(s.db, func() {}), nil,
		func(project, runID string) { announced++ })

	batch := []runnerwire.RunEvent{
		{Seq: 1, Type: runnerwire.EventText, Text: "one"},
		{Seq: 2, Type: runnerwire.EventText, Text: "two"},
	}
	if err := d.Events(ctx, "r1", r.ID, batch); err != nil {
		t.Fatal(err)
	}
	if announced != 1 {
		t.Fatalf("a new batch announced %d times, want 1", announced)
	}
	for range 20 {
		if err := d.Events(ctx, "r1", r.ID, batch); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.Events(ctx, "r1", r.ID, nil); err != nil {
		t.Fatal(err)
	}
	if announced != 1 {
		t.Fatalf("resent and empty batches announced %d more times, want none", announced-1)
	}
	if err := d.Events(ctx, "r1", r.ID, []runnerwire.RunEvent{{Seq: 3, Type: runnerwire.EventText, Text: "three"}}); err != nil {
		t.Fatal(err)
	}
	if announced != 2 {
		t.Fatalf("a batch with one new event: announced %d, want 2", announced)
	}
}

// A runner reports its runs' PRs, CI included, as it likes. Every time a
// run's CI turned red, every browser in the project was told (run-notify)
// and fetched the run and the day's budget, so a runner flipping one of its
// runs' CI between red and pending, with a new head each time or not, could
// keep every member's reads busy. A red CI is still told, at a pace per run
// that no runner can speed up.
func TestSecfixRunnerSocketCIFlipsNotifyAtPace(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	d, rec := newTestDispatcher(s)
	now := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	d.now = func() time.Time { return now }
	head := 0
	report := func(r Record, ci string) {
		t.Helper()
		if ci == runnerwire.CIFailure {
			head++
		}
		pr := runnerwire.PRInfo{URL: "https://github.com/o/r/pull/1", Number: 1, State: runnerwire.PROpen,
			CI: ci, HeadSHA: fmt.Sprintf("%040x", head)}
		if err := d.PR(ctx, "r1", r.ID, pr); err != nil {
			t.Fatal(err)
		}
	}
	flips := func(r Record, n int) {
		t.Helper()
		for range n {
			report(r, runnerwire.CIFailure)
			report(r, runnerwire.CIPending)
		}
	}

	r := startRun(t, s)
	flips(r, 64)
	if got := len(rec.notified); got > CIRedNotifyBurst {
		t.Fatalf("64 CI flips to red were told %d times, want at most %d", got, CIRedNotifyBurst)
	}
	told := len(rec.notified)
	// The pace refills: a run whose CI turns red again a while later is told.
	now = now.Add(CIRedNotifyInterval)
	flips(r, 1)
	if got := len(rec.notified); got != told+1 {
		t.Fatalf("a red CI an interval later: told %d more times, want 1", got-told)
	}
	// Only the notification waits: what the runner reported is stored.
	flips(r, 16)
	told = len(rec.notified)
	report(r, runnerwire.CIFailure)
	if got, err := s.Get(ctx, r.ID); err != nil || got.CIStatus != runnerwire.CIFailure || len(rec.notified) != told {
		t.Fatalf("a red CI past the pace: stored %q (%v), told %d more; want it stored and not told",
			got.CIStatus, err, len(rec.notified)-told)
	}
	// Another run has a pace of its own: a flood on one run does not
	// silence the others.
	other := startRun(t, s)
	before := len(rec.notified)
	flips(other, 1)
	if got := len(rec.notified); got != before+1 || rec.notified[got-1] != other.ID {
		t.Fatalf("another run's red CI: notified %v, want it told once", rec.notified[before:])
	}
}

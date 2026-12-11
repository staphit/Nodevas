package engine

import (
	"strings"
	"testing"
)

// A lifecycle-state definition can only describe a custom state. One named
// after a built-in status must not change what that status means: with
// {id: ready, settled: true} every untouched node would count as finished and
// every prerequisite and people-only gate behind it would open.
func TestSecfixStatusDefsBuiltinStatusCannotBeRedefinedAsSettled(t *testing.T) {
	for _, status := range []Status{
		StatusReady, StatusStarted, StatusInProgress, StatusFailed, Status("locked"),
	} {
		definitions := []StatusDefinition{{
			ID: string(status), Label: "Queued", Shape: "circle", Settled: true,
		}}
		if Settled(status, definitions) {
			t.Errorf("Settled(%q) = true with a definition named after the built-in status", status)
		}
	}
	// A real custom state still settles when it says so.
	custom := []StatusDefinition{{ID: "custom-status-review", Label: "Reviewed", Shape: "circle", Settled: true}}
	if !Settled("custom-status-review", custom) {
		t.Error("a settled custom state no longer counts as finished")
	}

	g := parseReady(t)
	g.UI = &UIState{CustomStatuses: []StatusDefinition{
		{ID: "ready", Label: "Queued", Shape: "circle", Settled: true},
	}}
	readiness := ComputeReadiness(g, stateWith(nil))
	if got := strings.Join(ids(readiness.Blocked), ","); !strings.Contains(got, "build") {
		t.Fatalf("a definition named \"ready\" released build before design was done: blocked = %q", got)
	}
}

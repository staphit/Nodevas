package server

import (
	"context"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"nodevas/internal/identity"
	"nodevas/internal/realtime"
	"nodevas/internal/runnerwire"
)

// runners-changed goes to every browser on the hub, and each one showing the
// runner list refetches it. One runner changing many times in a moment (a
// flood of hellos, a reconnect loop) must not become as many broadcasts:
// they fold into one at once and one at the end, so every browser still ends
// up with the latest list.
func TestSecfixRunnerSocketRunnersChangedIsCoalesced(t *testing.T) {
	pm := projectManagerForTest(t)
	database := dbtestOpenForServer(t, pm.Workspace())
	server := serverForTest(t, pm, realtime.NewHub(), nil)
	server.UseRunnersDB(database)
	httpServer := httptest.NewServer(server.Handler())
	t.Cleanup(httpServer.Close)
	peer := dialHub(t, httpServer)
	peer.await("hello", nil)

	ctx := context.Background()
	runner, _, err := server.runners.Create(ctx, identity.Local, "pc")
	if err != nil {
		t.Fatal(err)
	}
	const changes = 100
	start := time.Now()
	for i := range changes {
		info := runnerwire.Info{Version: "test", Hostname: fmt.Sprintf("desk-%d", i), OS: "linux", Arch: "amd64"}
		if err := server.runners.SetHello(ctx, runner.ID, info); err != nil {
			t.Fatal(err)
		}
	}
	// One at once and one at the end of each interval the changes spanned.
	most := 2 + int(time.Since(start)/runnersChangedEvery)

	received := 0
	window := time.After(2500 * time.Millisecond)
	for done := false; !done; {
		select {
		case event, ok := <-peer.events:
			if !ok {
				t.Fatalf("the hub dropped the browser after %d runners-changed", received)
			}
			if event.Type == runnerwire.ChangedEvent {
				received++
			}
		case <-window:
			done = true
		}
	}
	if received < 2 || received > most {
		t.Fatalf("%d runner changes reached the browser as %d runners-changed; want one at once and a trailing one (at most %d)",
			changes+1, received, most)
	}
}

package runners

import (
	"context"
	"errors"
	"testing"

	"nodevas/internal/runnerwire"
)

// A runner may say hello as often as it likes, and each one used to rewrite
// its row and send every browser on the hub to refetch the runner list. A
// hello that says nothing new is only a sign of life: it must not tell
// anyone. One that does say something new still does.
func TestSecfixRunnerSocketUnchangedHelloIsNotNews(t *testing.T) {
	reg, changes := newRegistry(t)
	ctx := context.Background()
	runner, _, err := reg.Create(ctx, ann, "pc")
	if err != nil {
		t.Fatal(err)
	}
	info := runnerwire.Info{Version: "1.0", Hostname: "desk", OS: "linux", Arch: "amd64"}
	if err := reg.SetHello(ctx, runner.ID, info); err != nil {
		t.Fatal(err)
	}
	before := *changes
	for range 50 {
		if err := reg.SetHello(ctx, runner.ID, info); err != nil {
			t.Fatal(err)
		}
	}
	if got := *changes - before; got != 0 {
		t.Fatalf("50 unchanged hellos announced %d changes, want 0", got)
	}
	got, err := reg.Get(ctx, runner.ID)
	if err != nil || got.LastSeenAt == "" || got.Info == nil || got.Info.Hostname != "desk" {
		t.Fatalf("after unchanged hellos: %+v, %v", got, err)
	}

	info.Hostname = "laptop"
	if err := reg.SetHello(ctx, runner.ID, info); err != nil {
		t.Fatal(err)
	}
	if got := *changes - before; got != 1 {
		t.Fatalf("a changed hello announced %d changes, want 1", got)
	}
	if got, _ := reg.Get(ctx, runner.ID); got.Info == nil || got.Info.Hostname != "laptop" {
		t.Fatalf("a changed hello was not stored: %+v", got.Info)
	}

	// Saying the same as before is still refused for a runner that is gone.
	if err := reg.Revoke(ctx, ann, runner.ID); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetHello(ctx, runner.ID, info); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unchanged hello from a revoked runner: err = %v, want ErrNotFound", err)
	}
}

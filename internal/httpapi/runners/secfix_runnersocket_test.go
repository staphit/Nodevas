package runners_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"

	runnersapi "nodevas/internal/httpapi/runners"
	"nodevas/internal/runners"
	"nodevas/internal/runnerwire"
	"nodevas/internal/runs"
	"nodevas/internal/testpg"
)

// The runner socket is charged to the abuse limiter once, at the upgrade.
// What a runner sends over it afterwards used to cost the hub a database
// round trip (and for a hello a broadcast to every browser) per message, as
// fast as the runner could send them. These tests flood one socket the way
// anyone holding a runner token could.

// secfixFixture is a hub serving the runner socket as the server does, with a
// runs dispatcher, and one runner's token.
type secfixFixture struct {
	srv      *httptest.Server
	token    string
	notified *atomic.Int64
}

func secfixRunnerSocketHub(t *testing.T) secfixFixture {
	t.Helper()
	database := testpg.New(t)
	notified := &atomic.Int64{}
	reg := runners.NewRegistry(database, func() { notified.Add(1) })
	dispatcher := runs.NewDispatcher(runs.NewStore(database), reg, nil, nil)
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	api := engine.Group("/api", func(c *gin.Context) {
		r, err := reg.Authenticate(c.Request.Context(), runners.BearerToken(c.Request))
		if err != nil {
			c.AbortWithStatus(http.StatusUnauthorized)
			return
		}
		c.Request = c.Request.WithContext(runners.WithRunner(c.Request.Context(), r))
	})
	runnersapi.New(reg, dispatcher).Register(api)
	srv := httptest.NewServer(engine)
	t.Cleanup(srv.Close)
	_, token, err := reg.Create(t.Context(), ann, "ann's PC")
	if err != nil {
		t.Fatal(err)
	}
	return secfixFixture{srv: srv, token: token, notified: notified}
}

// secfixConnect dials the socket, says hello and reads the welcome.
func secfixConnect(t *testing.T, f secfixFixture) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	url := "ws" + strings.TrimPrefix(f.srv.URL, "http") + runnerwire.ConnectPath
	conn, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + f.token}},
	})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	if err := secfixSend(conn, secfixHello()); err != nil {
		t.Fatalf("hello: %v", err)
	}
	if env, err := secfixRead(conn, 5*time.Second); err != nil || env.Type != runnerwire.TypeWelcome {
		t.Fatalf("welcome = %+v, %v", env, err)
	}
	return conn
}

func secfixHello() runnerwire.Envelope {
	return runnerwire.Envelope{Type: runnerwire.TypeHello, Hello: &runnerwire.Info{
		Version: "test", Hostname: "desk", OS: "linux", Arch: "amd64",
	}}
}

func secfixSend(conn *websocket.Conn, env runnerwire.Envelope) error {
	raw, err := json.Marshal(env)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return conn.Write(ctx, websocket.MessageText, raw)
}

func secfixRead(conn *websocket.Conn, timeout time.Duration) (runnerwire.Envelope, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	_, data, err := conn.Read(ctx)
	if err != nil {
		return runnerwire.Envelope{}, err
	}
	var env runnerwire.Envelope
	err = json.Unmarshal(data, &env)
	return env, err
}

// secfixFlood sends n copies of env, then a ping, stopping early once the hub
// has stopped reading, and reports how many pongs came back before the socket
// closed and how it closed. A socket still open after the flood fails the
// test.
func secfixFlood(t *testing.T, conn *websocket.Conn, env runnerwire.Envelope, n int) (pongs int) {
	t.Helper()
	sent := 0
	for ; sent < n; sent++ {
		if err := secfixSend(conn, env); err != nil {
			break
		}
	}
	_ = secfixSend(conn, runnerwire.Envelope{Type: runnerwire.TypePing})
	for {
		got, err := secfixRead(conn, 5*time.Second)
		if err != nil {
			if status := websocket.CloseStatus(err); status != websocket.StatusPolicyViolation {
				t.Fatalf("after %d %s messages and %d pongs the socket is still open or closed otherwise (%v); want it closed for policy violation",
					sent, env.Type, pongs, err)
			}
			return pongs
		}
		if got.Type == runnerwire.TypePong {
			pongs++
		}
	}
}

func TestSecfixRunnerSocketClosesOnHelloFlood(t *testing.T) {
	f := secfixRunnerSocketHub(t)
	conn := secfixConnect(t, f)
	before := f.notified.Load()
	if pongs := secfixFlood(t, conn, secfixHello(), 300); pongs != 0 {
		t.Fatalf("the hub answered a ping after the flood (%d pongs)", pongs)
	}
	// The same hello again and again is no news for the runner list.
	if got := f.notified.Load() - before; got > 1 {
		t.Fatalf("unchanged hellos announced %d runner changes", got)
	}
}

func TestSecfixRunnerSocketClosesOnPingFlood(t *testing.T) {
	f := secfixRunnerSocketHub(t)
	conn := secfixConnect(t, f)
	if pongs := secfixFlood(t, conn, runnerwire.Envelope{Type: runnerwire.TypePing}, 300); pongs >= 300 {
		t.Fatalf("the hub answered all %d pings", pongs)
	}
}

func TestSecfixRunnerSocketClosesOnOfferAskFlood(t *testing.T) {
	f := secfixRunnerSocketHub(t)
	conn := secfixConnect(t, f)
	ask := runnerwire.Envelope{Type: runnerwire.TypeOfferAsk, OfferAsk: &runnerwire.OfferAsk{
		RunID: "no-such-run", Where: runnerwire.AskOnRunner,
	}}
	if pongs := secfixFlood(t, conn, ask, 300); pongs != 0 {
		t.Fatalf("the hub answered a ping after the flood (%d pongs)", pongs)
	}
}

// What an honest runner sends right after it reconnects (a hello, an ask per
// waiting offer at its largest capacity, a ping) is well inside the budget.
func TestSecfixRunnerSocketServesAReconnectBurst(t *testing.T) {
	f := secfixRunnerSocketHub(t)
	conn := secfixConnect(t, f)
	burst := []runnerwire.Envelope{secfixHello()}
	for range runnerwire.MaxConcurrentLimit {
		burst = append(burst, runnerwire.Envelope{Type: runnerwire.TypeOfferAsk, OfferAsk: &runnerwire.OfferAsk{
			RunID: "no-such-run", Where: runnerwire.AskOnRunner,
		}})
	}
	burst = append(burst, secfixHello(), runnerwire.Envelope{Type: runnerwire.TypePing})
	for _, env := range burst {
		if err := secfixSend(conn, env); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := secfixRead(conn, 5*time.Second); err != nil || got.Type != runnerwire.TypePong {
		t.Fatalf("after a reconnect's burst: %+v, %v; want a pong", got, err)
	}
}

// Run traffic is the work itself, so it is not refused: an honest runner
// catching up after a reconnect may send a lot at once. Past its budget the
// hub reads the socket more slowly instead, so a flood costs it no more than
// the budget, and nothing an honest runner sent is lost.
func TestSecfixRunnerSocketPacesRunTraffic(t *testing.T) {
	f := secfixRunnerSocketHub(t)
	conn := secfixConnect(t, f)
	events := runnerwire.Envelope{Type: runnerwire.TypeEvents, RunID: "no-such-run",
		Events: []runnerwire.RunEvent{{Seq: 1, Type: runnerwire.EventText, Text: "hi"}}}
	const n = 704
	start := time.Now()
	for i := range n {
		if err := secfixSend(conn, events); err != nil {
			t.Fatalf("events message %d: %v", i, err)
		}
	}
	if err := secfixSend(conn, runnerwire.Envelope{Type: runnerwire.TypePing}); err != nil {
		t.Fatal(err)
	}
	got, err := secfixRead(conn, 30*time.Second)
	if err != nil || got.Type != runnerwire.TypePong {
		t.Fatalf("after %d events messages: %+v, %v; want a pong (paced, not closed)", n, got, err)
	}
	if elapsed := time.Since(start); elapsed < time.Second {
		t.Fatalf("%d events messages were all handled in %v; want them paced", n, elapsed)
	}
}

// A run's state reports (its PR and CI, its changes, its accept and finish,
// a merge's or workspace action's answer) are few: a handful per run, and
// one per open PR after a reconnect. Each one that changes something tells
// every browser in the project, so a runner flipping a run's PR back and
// forth at run traffic's pace could keep a whole project busy. Past their
// own, smaller budget they are paced too (never refused: a report the runner
// wrote is one it will not send again).
func TestSecfixRunnerSocketPacesStateReports(t *testing.T) {
	f := secfixRunnerSocketHub(t)
	conn := secfixConnect(t, f)
	pr := runnerwire.Envelope{Type: runnerwire.TypePR, RunID: "no-such-run", PR: &runnerwire.PRInfo{
		URL: "https://github.com/o/r/pull/1", Number: 1, State: runnerwire.PROpen, CI: runnerwire.CIFailure,
	}}
	const n = 280
	start := time.Now()
	for i := range n {
		if err := secfixSend(conn, pr); err != nil {
			t.Fatalf("pr message %d: %v", i, err)
		}
	}
	if err := secfixSend(conn, runnerwire.Envelope{Type: runnerwire.TypePing}); err != nil {
		t.Fatal(err)
	}
	got, err := secfixRead(conn, 30*time.Second)
	if err != nil || got.Type != runnerwire.TypePong {
		t.Fatalf("after %d pr messages: %+v, %v; want a pong (paced, not closed)", n, got, err)
	}
	if elapsed := time.Since(start); elapsed < 2*time.Second {
		t.Fatalf("%d pr messages were all handled in %v; want them paced", n, elapsed)
	}
}

// An honest runner's catch-up after a reconnect (an accept, changes, PR and
// finish for each run it can hold at once, and one PR report per open PR it
// watches) is served at once, so its pings are answered in time.
func TestSecfixRunnerSocketServesAStateCatchUp(t *testing.T) {
	f := secfixRunnerSocketHub(t)
	conn := secfixConnect(t, f)
	pr := runnerwire.Envelope{Type: runnerwire.TypePR, RunID: "no-such-run", PR: &runnerwire.PRInfo{
		URL: "https://github.com/o/r/pull/1", Number: 1, State: runnerwire.PROpen, CI: runnerwire.CISuccess,
	}}
	n := 4*runnerwire.MaxConcurrentLimit + 128
	for i := range n {
		if err := secfixSend(conn, pr); err != nil {
			t.Fatalf("pr message %d: %v", i, err)
		}
	}
	if err := secfixSend(conn, runnerwire.Envelope{Type: runnerwire.TypePing}); err != nil {
		t.Fatal(err)
	}
	if got, err := secfixRead(conn, 5*time.Second); err != nil || got.Type != runnerwire.TypePong {
		t.Fatalf("after a catch-up of %d state reports: %+v, %v; want a pong at once", n, got, err)
	}
}

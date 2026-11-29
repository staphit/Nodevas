package runner

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"nodevas/internal/runner/adapter"
	"nodevas/internal/runnerwire"
)

// typingSession is a terminal session reading a fake terminal, as an
// interactive run's is, for typePrompt to type into.
func typingSession(t *testing.T) (*termSession, *fakeTerm) {
	t.Helper()
	var relay termRelay
	term := newFakeTerm()
	s := relay.open("run-type", term)
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		s.readLoop(term, func(string) {}, func() {})
	}()
	go s.writeLoop(term, s.stop)
	t.Cleanup(func() { s.finish(readerDone) })
	return s, term
}

func typeAsync(s *termSession, prompt string, timing promptTimings, stop <-chan struct{}) <-chan bool {
	done := make(chan bool, 1)
	go func() { done <- s.typePrompt(prompt, timing, stop) }()
	return done
}

// A resumed OpenCode TUI drops --prompt (live check, 2026-11-25), so the
// runner types the prompt once the TUI is ready: after its first output, once
// the output has been quiet for a spell. Bracketed paste when the TUI turned
// mode 2004 on, Enter as a write of its own after, and none of it counts as
// the person typing.
func TestTypedPromptWaitsForTheTUIThenPastes(t *testing.T) {
	s, term := typingSession(t)
	timing := promptTimings{quiet: 150 * time.Millisecond, wait: 10 * time.Second, enter: 20 * time.Millisecond}
	done := typeAsync(s, "line one\nline two", timing, s.stop)

	// Nothing before the first output, however long that takes.
	time.Sleep(2 * timing.quiet)
	if got := term.typed(); got != "" {
		t.Fatalf("typed %q before the TUI drew anything", got)
	}
	// The TUI turns bracketed paste on (the sequence split across reads) and
	// keeps drawing: still nothing while the output is not quiet.
	term.emit("\x1b[?20")
	term.emit("04h\x1b[2J")
	for i := 0; i < 6; i++ {
		term.emit("\x1b[Hloading session " + strings.Repeat(".", i))
		time.Sleep(timing.quiet / 3)
		if got := term.typed(); got != "" {
			t.Fatalf("typed %q while the TUI was still drawing", got)
		}
	}
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("typePrompt gave up")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("prompt never typed")
	}
	eventually(t, "the prompt and Enter", func() bool { return len(term.written()) == 2 })
	want := []string{"\x1b[200~line one\nline two\x1b[201~", "\r"}
	if got := term.written(); !slices.Equal(got, want) {
		t.Fatalf("writes = %q, want %q", got, want)
	}
	if s.typed.Load() {
		t.Fatal("the runner's typing counted as the person typing")
	}
}

// Without bracketed paste a newline would be Enter, sending half the prompt:
// it goes as one line. A TUI that never draws gets the prompt after the cap.
func TestTypedPromptWithoutBracketedPaste(t *testing.T) {
	s, term := typingSession(t)
	timing := promptTimings{quiet: 30 * time.Millisecond, wait: 10 * time.Second, enter: 10 * time.Millisecond}
	// Turned on, then off again.
	term.emit("\x1b[?1000;2004h\x1b[?2004l> ")
	if ok := <-typeAsync(s, "line one\r\nline two\nend", timing, s.stop); !ok {
		t.Fatal("typePrompt gave up")
	}
	eventually(t, "Enter", func() bool { return len(term.written()) == 2 })
	if got, want := term.written(), []string{"line one line two end", "\r"}; !slices.Equal(got, want) {
		t.Fatalf("writes = %q, want %q", got, want)
	}

	silent, quietTerm := typingSession(t)
	start := time.Now()
	capped := promptTimings{quiet: 30 * time.Millisecond, wait: 200 * time.Millisecond, enter: 10 * time.Millisecond}
	if ok := <-typeAsync(silent, "hello", capped, silent.stop); !ok {
		t.Fatal("typePrompt gave up on a silent TUI")
	}
	if waited := time.Since(start); waited < capped.wait {
		t.Fatalf("typed after %s, before the %s cap", waited, capped.wait)
	}
	eventually(t, "Enter", func() bool { return len(quietTerm.written()) == 2 })
	if got := quietTerm.written(); got[0] != "hello" {
		t.Fatalf("writes = %q", got)
	}
}

// A session that ends before the TUI is ready gets nothing typed; nor does a
// paste end early on a prompt that holds the paste-end sequence.
func TestTypedPromptStopsWithTheSession(t *testing.T) {
	s, term := typingSession(t)
	stop := make(chan struct{})
	done := typeAsync(s, "hello", promptTimings{quiet: time.Hour, wait: time.Hour, enter: time.Millisecond}, stop)
	term.emit("drawing")
	close(stop)
	if ok := <-done; ok {
		t.Fatal("typed into a session that ended")
	}
	time.Sleep(20 * time.Millisecond)
	if got := term.typed(); got != "" {
		t.Fatalf("typed %q", got)
	}

	s2, term2 := typingSession(t)
	term2.emit("\x1b[?2004h")
	if ok := <-typeAsync(s2, "a\x1b[201~b", promptTimings{quiet: 10 * time.Millisecond, wait: time.Second, enter: time.Millisecond}, s2.stop); !ok {
		t.Fatal("typePrompt gave up")
	}
	eventually(t, "Enter", func() bool { return len(term2.written()) == 2 })
	if got := term2.written()[0]; got != "\x1b[200~ab\x1b[201~" {
		t.Fatalf("paste = %q", got)
	}
}

// openCodeTestAgent is interactiveAgent for OpenCode, with the real adapter's
// typed prompt and session lookup.
type openCodeTestAgent struct {
	interactiveAgent
	onEnv func(adapter.RunEnv)
}

func (a openCodeTestAgent) InteractiveCommand(job runnerwire.Job, env adapter.RunEnv) (*exec.Cmd, error) {
	if a.onEnv != nil {
		a.onEnv(env)
	}
	return a.interactiveAgent.InteractiveCommand(job, env)
}

func (openCodeTestAgent) TypedPrompt(job runnerwire.Job, env adapter.RunEnv) (string, error) {
	return adapter.OpenCode{}.TypedPrompt(job, env)
}

func (openCodeTestAgent) SessionListCommand(job runnerwire.Job, env adapter.RunEnv) (*exec.Cmd, error) {
	return adapter.OpenCode{}.SessionListCommand(job, env)
}

func (openCodeTestAgent) FindSession(out []byte, workdir string, start time.Time) string {
	return adapter.OpenCode{}.FindSession(out, workdir, start)
}

// sessionLister fakes `opencode session list --format json`: one session in
// the directory it is run in, made now, unless err is set.
type sessionLister struct {
	mu    sync.Mutex
	id    string
	err   error
	calls []*exec.Cmd
}

func (l *sessionLister) list(_ context.Context, cmd *exec.Cmd) ([]byte, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, cmd)
	if l.err != nil {
		return nil, l.err
	}
	now := time.Now().UnixMilli()
	return json.Marshal([]map[string]any{
		{"id": "ses_elsewhere", "directory": "/somewhere/else", "created": now, "updated": now},
		{"id": l.id, "title": "t", "directory": cmd.Dir, "created": now, "updated": now, "projectId": "global"},
	})
}

func (l *sessionLister) called() []*exec.Cmd {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.calls)
}

func startOpenCodeRunner(t *testing.T, lister *sessionLister) (*jobEnv, chan startedTerm, chan adapter.RunEnv) {
	t.Helper()
	envs := make(chan adapter.RunEnv, 4)
	env, started := startInteractiveRunner(t, func(c *Client) {
		fc := c.Commands.(*fakeCommands)
		fc.paths["opencode"] = "/bin/opencode"
		fc.outputs["/bin/opencode --version"] = "1.18.20\n"
		prev := c.Adapter
		c.Adapter = func(kind string) adapter.Adapter {
			ad := prev(kind)
			if ia, ok := ad.(interactiveAgent); ok && kind == "opencode" {
				return openCodeTestAgent{interactiveAgent: ia, onEnv: func(e adapter.RunEnv) { envs <- e }}
			}
			return ad
		}
		c.sessionList = lister.list
		c.promptQuiet = 50 * time.Millisecond
		c.promptEnter = 10 * time.Millisecond
	})
	env.hub.hello()
	return env, started, envs
}

func openCodeTurn(runID, prompt string) runnerwire.Job {
	job := globalTestJob(runID, prompt)
	job.Agent, job.Model = "opencode", "default"
	job.Mode = runnerwire.ModeInteractive
	return job
}

// OpenCode's TUI picks its own session id and prints none, so after an
// interactive turn the runner asks `opencode session list` for it, and the
// follow-up resumes it: --session, no --prompt, the prompt typed once the
// TUI is ready, and the resumed id kept for the turn after.
func TestInteractiveOpenCodeFollowUpResumesItsSession(t *testing.T) {
	lister := &sessionLister{id: "ses_e13c08caaffeYxlkzwRKoxGAne"}
	env, started, envs := startOpenCodeRunner(t, lister)

	env.hub.offer(openCodeTurn("run-oc1", "ok: look around"))
	st := waitStarted(t, started)
	if env1 := <-envs; env1.Resume != "" {
		t.Fatalf("turn 1 Resume = %q", env1.Resume)
	}
	if !slices.Contains(st.cmd.Args, "--prompt") {
		t.Fatalf("turn 1 argv = %q, want --prompt", st.cmd.Args)
	}
	st.term.emit("\x1b[?2004hAsk anything...")
	time.Sleep(150 * time.Millisecond)
	if got := st.term.typed(); got != "" {
		t.Fatalf("turn 1: the runner typed %q; the prompt was on the command line", got)
	}
	st.term.exit <- 0
	if res := env.hub.wait("run-oc1", runnerwire.TypeFinish).Result; res.Status != runnerwire.RunSucceeded {
		t.Fatalf("turn 1 = %+v", res)
	}
	calls := lister.called()
	if len(calls) != 1 || !slices.Equal(calls[0].Args[1:], []string{"session", "list", "--format", "json", "-n", "10"}) ||
		calls[0].Dir != st.cmd.Dir {
		t.Fatalf("session list calls = %v", calls)
	}
	if v, _ := envOf(calls[0].Env, "OPENCODE_CONFIG_CONTENT"); v == "" {
		t.Fatal("session list ran without the run's OpenCode environment")
	}
	entry, ok, err := lookupWork(env.client.Config.DataDir, "run-oc1")
	if err != nil || !ok || entry.Session != lister.id {
		t.Fatalf("work entry after turn 1 = %+v, %v, %v; want session %s", entry, ok, err, lister.id)
	}

	second := followUpTestJob("run-oc2", "run-oc1", "run-oc1", "ok: and more")
	second.Agent, second.Model = "opencode", "default"
	second.Mode = runnerwire.ModeInteractive
	env.hub.offer(second)
	st2 := waitStarted(t, started)
	if env2 := <-envs; env2.Resume != lister.id {
		t.Fatalf("turn 2 Resume = %q, want %q", env2.Resume, lister.id)
	}
	if i := slices.Index(st2.cmd.Args, "--session"); i < 0 || st2.cmd.Args[i+1] != lister.id || slices.Contains(st2.cmd.Args, "--prompt") {
		t.Fatalf("turn 2 argv = %q, want --session %s and no --prompt", st2.cmd.Args, lister.id)
	}
	st2.term.emit("\x1b[?2004h")
	st2.term.emit("earlier history\r\nAsk anything...")
	eventually(t, "the resume prompt typed", func() bool { return len(st2.term.written()) == 2 })
	writes := st2.term.written()
	if !strings.HasPrefix(writes[0], "\x1b[200~") || !strings.HasSuffix(writes[0], "\x1b[201~") ||
		!strings.Contains(writes[0], "and more") || writes[1] != "\r" {
		t.Fatalf("turn 2 writes = %q", writes)
	}
	if s := env.client.jobs.terms.get("run-oc2"); s == nil || s.typed.Load() {
		t.Fatal("the runner's typing counted as the person typing")
	}
	st2.term.exit <- 0
	if res := env.hub.wait("run-oc2", runnerwire.TypeFinish).Result; res.Status != runnerwire.RunSucceeded {
		t.Fatalf("turn 2 = %+v", res)
	}
	// Resumed: the resumed id stays, without asking OpenCode again.
	if n := len(lister.called()); n != 1 {
		t.Fatalf("session list ran %d times, want once (turn 1 only)", n)
	}
	entry, ok, err = lookupWork(env.client.Config.DataDir, "run-oc1")
	if err != nil || !ok || entry.Session != lister.id || entry.LastRunID != "run-oc2" {
		t.Fatalf("work entry after turn 2 = %+v, %v, %v", entry, ok, err)
	}
}

// When the session cannot be found the turn still succeeds; it just records
// no session, and the follow-up starts fresh with the carry-over prompt.
func TestInteractiveOpenCodeSessionNotFound(t *testing.T) {
	lister := &sessionLister{err: errors.New("exit status 1")}
	env, started, _ := startOpenCodeRunner(t, lister)
	env.hub.offer(openCodeTurn("run-ocx", "ok: look around"))
	st := waitStarted(t, started)
	st.term.exit <- 0
	if res := env.hub.wait("run-ocx", runnerwire.TypeFinish).Result; res.Status != runnerwire.RunSucceeded {
		t.Fatalf("turn = %+v", res)
	}
	if len(lister.called()) != 1 {
		t.Fatalf("session list calls = %d", len(lister.called()))
	}
	entry, ok, err := lookupWork(env.client.Config.DataDir, "run-ocx")
	if err != nil || !ok || entry.Session != "" {
		t.Fatalf("work entry = %+v, %v, %v; want no session", entry, ok, err)
	}
}

func envOf(env []string, name string) (string, bool) {
	value, found := "", false
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && k == name {
			value, found = v, true
		}
	}
	return value, found
}

package runner

import (
	"bytes"
	"context"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"nodevas/internal/runner/adapter"
)

// A prompt the runner types into a TUI (adapter.TypedPrompter), and the
// session a TUI picked for itself (adapter.SessionFinder). Both come from the
// live check of OpenCode 1.18.20 on 2026-11-25 (docs/terminal-dialog-plan.md
// §16.2): a resumed TUI often dropped its --prompt, and an interactive turn
// left no session for the follow-up to resume.

const (
	// promptQuiet: the TUI is ready once it has drawn something and then
	// been quiet this long (a resumed OpenCode draws the session's history
	// first; 1.5 s worked 3 of 3 times live).
	promptQuiet = 1500 * time.Millisecond
	// promptWait caps the wait for that; the prompt is typed anyway then.
	promptWait = 30 * time.Second
	// promptEnter is the gap between the prompt and the Enter that sends it,
	// as the composer's submit leaves one: a TUI that gets both in one read
	// may take the Enter as part of the paste.
	promptEnter = 150 * time.Millisecond
	// sessionListTimeout bounds asking the CLI for its session.
	sessionListTimeout = 15 * time.Second
	// pasteModeCarry is how much of a read is kept to find a mode sequence
	// split across reads.
	pasteModeCarry = 64
)

// promptTimings are typePrompt's waits (promptQuiet, promptWait, promptEnter).
type promptTimings struct{ quiet, wait, enter time.Duration }

func (c *Client) promptTimings() promptTimings {
	t := promptTimings{quiet: promptQuiet, wait: promptWait, enter: promptEnter}
	if c != nil {
		if c.promptQuiet > 0 {
			t.quiet = c.promptQuiet
		}
		if c.promptWait > 0 {
			t.wait = c.promptWait
		}
		if c.promptEnter > 0 {
			t.enter = c.promptEnter
		}
	}
	return t
}

// typePrompt types prompt into s's program once its TUI is ready (it has
// drawn something, then been quiet for timing.quiet; at most timing.wait
// after the call), then Enter timing.enter later. When the TUI turned on
// bracketed paste (mode 2004) the prompt goes as one paste; otherwise its
// line breaks become spaces, since each would be an Enter. It is not the
// person typing: s.typed and the quiet-timeout activity are left alone, so
// the rules that read them (a resume that failed fast before anyone typed)
// still hold. false: stop closed (the session ended) before it was typed.
func (s *termSession) typePrompt(prompt string, timing promptTimings, stop <-chan struct{}) bool {
	deadline := time.Now().Add(timing.wait)
	tick := min(max(timing.quiet/10, 5*time.Millisecond), 100*time.Millisecond)
	for {
		if s.sawOutput.Load() && time.Since(time.Unix(0, s.lastOutput.Load())) >= timing.quiet {
			break
		}
		if !time.Now().Before(deadline) {
			break
		}
		select {
		case <-stop:
			return false
		case <-time.After(tick):
		}
	}
	text := strings.ReplaceAll(prompt, bracketedPasteEnd, "")
	if s.pasteMode.Load() {
		text = bracketedPasteStart + text + bracketedPasteEnd
	} else {
		text = strings.Join(strings.FieldsFunc(text, func(r rune) bool { return r == '\r' || r == '\n' }), " ")
	}
	select {
	case <-stop:
		return false
	default:
	}
	s.input([]byte(text))
	select {
	case <-stop:
		return false
	case <-time.After(timing.enter):
	}
	s.input([]byte("\r"))
	return true
}

const (
	bracketedPasteStart = "\x1b[200~"
	bracketedPasteEnd   = "\x1b[201~"
)

// decPrivateModeRe is a DEC private mode set (h) or reset (l): CSI ? Pm h|l.
var decPrivateModeRe = regexp.MustCompile(`\x1b\[\?([0-9;]*)([hl])`)

// pasteModeScanner follows a TUI's output for bracketed paste (mode 2004)
// being turned on or off, a sequence that may be split across reads.
type pasteModeScanner struct{ carry []byte }

// feed reads a chunk of output; found reports whether it set or reset mode
// 2004, on the last such sequence.
func (p *pasteModeScanner) feed(chunk []byte) (on, found bool) {
	buf := append(p.carry, chunk...)
	for _, m := range decPrivateModeRe.FindAllSubmatch(buf, -1) {
		for _, param := range bytes.Split(m[1], []byte{';'}) {
			if string(param) == "2004" {
				on, found = m[2][0] == 'h', true
			}
		}
	}
	// A sequence wholly in the carry is read again with the next chunk; the
	// last one still decides, so that is harmless.
	keep := min(len(buf), pasteModeCarry)
	p.carry = append(p.carry[:0:0], buf[len(buf)-keep:]...)
	return on, found
}

// findSession asks finder's CLI for the session the TUI that started at
// start in workdir used, and records it as the run's session for the next
// turn to resume. A failure only means no session is recorded.
func (j *jobs) findSession(ctx context.Context, r *run, finder adapter.SessionFinder, env adapter.RunEnv, start time.Time) {
	job := r.job
	cmd, err := finder.SessionListCommand(job, env)
	if err != nil {
		j.c.logf("run %s: cannot ask %s for its session: %v", job.RunID, job.Agent, err)
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sessionListTimeout)
	defer cancel()
	list := j.c.sessionList
	if list == nil {
		list = commandOutput
	}
	out, err := list(ctx, cmd)
	if err != nil {
		j.c.logf("run %s: cannot list %s's sessions; a follow-up will start a new one: %v", job.RunID, job.Agent, err)
		return
	}
	id := finder.FindSession(out, env.Workdir, start)
	if id == "" {
		j.c.logf("run %s: found no %s session in the worktree; a follow-up will start a new one", job.RunID, job.Agent)
		return
	}
	j.mu.Lock()
	r.session = id
	j.mu.Unlock()
	j.c.logf("run %s: %s session %s", job.RunID, job.Agent, id)
}

// commandOutput runs cmd and returns its standard output, killing it if ctx
// ends first.
func commandOutput(ctx context.Context, cmd *exec.Cmd) ([]byte, error) {
	var out bytes.Buffer
	cmd.Stdout = &out
	// A grandchild holding the output open must not hold up Wait.
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return out.Bytes(), err
	case <-ctx.Done():
		_ = cmd.Process.Kill()
		<-done
		return nil, ctx.Err()
	}
}

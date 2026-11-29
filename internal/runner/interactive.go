package runner

import (
	"cmp"
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"nodevas/internal/runner/adapter"
	"nodevas/internal/runnerwire"
)

// Interactive runs (W2.5; see runnerwire/terminal.go): the agent's own TUI in
// a pseudo-terminal, its screen relayed to the hub as term_out, keystrokes and
// resizes from the hub written back. Everything else (offer, acceptance,
// worktree, commit, PR, finish) is the headless run's.

const (
	// initialCols and initialRows size the terminal until the hub sends a
	// resize from a browser.
	initialCols = 120
	initialRows = 40
	// termCoalesce gathers output for this long before sending it, so a TUI's
	// redraw is one message rather than dozens.
	termCoalesce = 16 * time.Millisecond
	// maxPendingTerm bounds a run's unsent output while the hub is
	// unreachable; past it the oldest output is dropped.
	maxPendingTerm = 1 << 20
	// termInputQueue is how many keystroke chunks may wait for the program.
	termInputQueue = 256
	// termTail is how much recent raw output the end-of-session summary is
	// made from.
	termTail = 32 << 10
	// summaryLines is how many lines of the final screen the summary keeps.
	summaryLines = 20
	// waitingCheckLines is how many non-empty tail lines screenWaiting checks
	// for a question, permission or trust menu (§3.1, §7.2).
	waitingCheckLines = 15
	// termDrainQuiet / termDrainMax: after the program exits, its last output
	// is read until the terminal has been quiet this long, at most that long.
	termDrainQuiet = 150 * time.Millisecond
	termDrainMax   = 2 * time.Second
	// termCloseWait bounds waiting for the reader after the terminal closes.
	termCloseWait = 5 * time.Second
	// interactiveQuiet ends an idle interactive session after 20 minutes with
	// no visible output and no user input (§7.2).
	interactiveQuiet = 20 * time.Minute
	// endQuitGap spaces the Ctrl+C presses sent by End / quiet timeout. It
	// is meant to fall inside the window in which a CLI such as Claude Code
	// takes a second Ctrl+C as "exit". Measured for OpenCode only so far
	// (quitSequence; §16.2 item 3).
	endQuitGap = 300 * time.Millisecond
	// endGrace is how long End waits for the CLI to exit on its own (one that
	// shuts down MCP servers first, as Codex does, takes a few seconds)
	// before killing the process tree.
	endGrace = 10 * time.Second
)

// capabilities is the hello's Capabilities: headless always, interactive when
// this machine has a pseudo-terminal and the owner has not turned it off.
func capabilities(cfg *Config) []string {
	// Roles, verify and judge (agent roles): the runner understands role
	// jobs and their toolsets, runs a repo's test command for verify jobs
	// (only where the owner configured one; Repo.Verify says where), and
	// runs judge jobs.
	caps := []string{runnerwire.CapHeadless, runnerwire.CapPlan, runnerwire.CapRoles, runnerwire.CapVerify, runnerwire.CapJudge}
	// Every runner says why an offer waits for a person (offer_ask); the
	// built-in runner's own capabilities come with builtInCaps (localsettings.go).
	caps = append(caps, runnerwire.CapOfferAsk)
	if (cfg == nil || cfg.InteractiveOn()) && ptySupported() {
		caps = append(caps, runnerwire.CapInteractive)
	}
	if cfg.RepoBrowseOn() {
		caps = append(caps, runnerwire.CapRepoBrowse)
	}
	// The agent workspace (workspace.go): run-scoped browse and workspace
	// actions are understood always; the actions are offered only while the
	// owner has not turned them off.
	caps = append(caps, runnerwire.CapRunWorkspace)
	if cfg.WorkspaceActionsOn() {
		caps = append(caps, runnerwire.CapWorkspaceActions)
	}
	// Global agents (global.go) are understood always and taken while the
	// owner has not turned them off; maxConcurrent changes from the hub
	// (settings.go) while the owner allows them.
	caps = append(caps, runnerwire.CapGlobalRuns)
	if cfg.GlobalRunsOn() {
		caps = append(caps, runnerwire.CapGlobalRunsOn)
	}
	caps = append(caps, runnerwire.CapContinue, runnerwire.CapTouched, runnerwire.CapCoord)
	if cfg.RemoteSettingsOn() {
		caps = append(caps, runnerwire.CapRemoteSettings)
	}
	if _, _, reason := cfg.CopilotLLM(); reason == "" {
		caps = append(caps, runnerwire.CapLLM)
	}
	if info, _, reason := cfg.AdvisorLLM(); reason == "" {
		if info.Provider == runnerwire.ProviderSystemOne {
			caps = append(caps, runnerwire.CapDecide)
		} else {
			caps = append(caps, runnerwire.CapLLMAdvisor)
		}
	}
	return caps
}

// checkMode vets an offer's run mode against cfg, this runner's settings
// for the run. "" means fine.
func (j *jobs) checkMode(job *runnerwire.Job, cfg *Config) string {
	switch job.Mode {
	case runnerwire.ModeHeadless:
		return ""
	case runnerwire.ModeInteractive:
		if !cfg.InteractiveOn() {
			return "this runner does not take interactive runs (nodevas runner set interactive true)"
		}
		if !j.c.terminalSupported() {
			return "this runner cannot run agents in a terminal on this OS"
		}
		if _, ok := j.c.adapterUnder(cfg, job.Agent).(adapter.Interactive); !ok {
			return fmt.Sprintf("agent %q cannot run interactively on this runner", job.Agent)
		}
		return ""
	}
	return fmt.Sprintf("run mode %q is not supported by this runner", job.Mode)
}

// runInteractive is runAgent for an interactive run: it starts the agent's TUI
// in a terminal in the worktree and waits for it to exit (someone quit it), a
// cancel or the timeout. A resumed session that fails fast is started once
// more without it, as a headless run's is (interactiveAttempt).
func (j *jobs) runInteractive(ctx context.Context, r *run, wt Worktree) runnerwire.RunResult {
	var ir interactiveRun
	defer ir.close()
	result, retry := j.interactiveAttempt(ctx, r, wt, &ir)
	if retry {
		result, _ = j.interactiveAttempt(ctx, r, wt, &ir)
	}
	return result
}

// interactiveRun is what an interactive run's attempts share: the terminal
// the hub sees, its output numbered on from one attempt to the next, and
// the touched-files watcher.
type interactiveRun struct {
	s       *termSession
	watcher *touchedWatcher
}

func (ir *interactiveRun) close() {
	if ir.watcher != nil {
		ir.watcher.close()
	}
}

// interactiveAttempt runs the agent's TUI once. retry is true when it
// resumed a session and exited within resumeFastFailDuration having done
// nothing: no input typed, no transcript lines, a failing exit, no End,
// cancel or timeout. The session is then forgotten (work.json must not
// carry a dead id forward) and the caller starts the agent again without
// it, with the carry-over prompt.
func (j *jobs) interactiveAttempt(ctx context.Context, r *run, wt Worktree, ir *interactiveRun) (_ runnerwire.RunResult, retry bool) {
	job := r.job
	fail := func(format string, args ...any) (runnerwire.RunResult, bool) {
		return runnerwire.RunResult{Status: runnerwire.RunFailed, ExitCode: -1,
			Error: adapter.Truncate(fmt.Sprintf(format, args...), runnerwire.MaxSummaryBytes)}, false
	}
	ia, ok := j.c.adapterUnder(j.runCfg(r), job.Agent).(adapter.Interactive)
	if !ok {
		return fail("agent %q cannot run interactively on this runner", job.Agent)
	}
	bin, err := agentBinary(j.c.Commands, j.runCfg(r), job.Agent)
	if err == errAgentPathGone {
		return fail("%s", agentPathGoneError(job.Agent))
	}
	if err != nil {
		return fail("%s is no longer on PATH", adapter.Binary(job.Agent))
	}
	// A global agent has no board (global.go): no door, no MCP server.
	var proxy *Proxy
	var secret string
	if !job.Global {
		if proxy, err = j.proxyFor(); err != nil {
			return fail("could not start the MCP proxy: %v", err)
		}
		secret = proxy.Register(job.RunID)
		defer proxy.Revoke(secret)
	}
	tmp, err := j.runTempDir()
	if err != nil {
		return fail("could not make a temporary directory: %v", err)
	}
	defer os.RemoveAll(tmp)
	exe, err := os.Executable()
	if err != nil {
		return fail("cannot find the nodevas executable for the MCP server: %v", err)
	}

	mcp := adapter.MCPServer{Command: exe}
	if !job.Global {
		serverFile, err := writeMCPServerFile(tmp, proxy.URL(secret))
		if err != nil {
			return fail("could not write the MCP server's address: %v", err)
		}
		mcp.Args = mcpArgs(serverFile, job, r.repo)
	}

	cfg := j.runCfg(r)
	// A follow-up of the same agent resumes the earlier turn's session
	// (prepareContinue checked the adapter can, in a terminal). A new Claude
	// session gets an id the runner picks; a resumed one keeps its own, since
	// `claude --resume <id>` goes on writing that session's transcript (it
	// forks a new id only with --fork-session). Either way the transcript
	// tail follows the session the CLI really writes.
	j.mu.Lock()
	resume := r.resumeSession
	j.mu.Unlock()
	var sessionID, tailSession string
	if job.Agent == "claude" {
		if resume == "" {
			sessionID = newUUIDv4()
		}
		tailSession = cmp.Or(resume, sessionID)
		j.mu.Lock()
		r.session = tailSession
		j.mu.Unlock()
	}
	// A new id the CLI never ran with is not a session to resume.
	notRun := func() {
		if sessionID == "" {
			return
		}
		j.mu.Lock()
		if r.session == sessionID {
			r.session = ""
		}
		j.mu.Unlock()
	}
	runEnv := adapter.RunEnv{
		Binary:         bin,
		Workdir:        wt.Path,
		Branch:         wt.Branch,
		TempDir:        tmp,
		MCP:            mcp,
		NoBoard:        job.Global,
		PermissionMode: cfg.PermissionModeFor(job.Agent),
		AllowedTools:   cfg.AllowedTools,
		DisableMCP:     j.disabledMCP(ctx, r, bin, wt.Path),
		Version:        j.agentVersion(job.Agent),
		SessionID:      sessionID,
		Resume:         resume,
	}
	cmd, err := ia.InteractiveCommand(job, runEnv)
	if err != nil {
		notRun()
		return fail("%v", err)
	}
	// A prompt the command line does not carry is typed in once the TUI is
	// ready (OpenCode resuming a session).
	var typedPrompt string
	if tp, ok := ia.(adapter.TypedPrompter); ok {
		if typedPrompt, err = tp.TypedPrompt(job, runEnv); err != nil {
			notRun()
			return fail("%v", err)
		}
	}
	if resume != "" {
		j.mu.Lock()
		r.resumeUsed = true
		j.mu.Unlock()
	}
	// Made before the CLI starts: a resumed session's transcript is followed
	// from where it ends now.
	tail := j.prepareTranscriptTail(r, tailSession, wt.Path, resume != "")
	defer tail.stop()
	launched := time.Now()
	term, err := j.c.startTerminal(cmd, initialCols, initialRows)
	if err != nil {
		notRun()
		return fail("could not start %s in a terminal: %v", job.Agent, err)
	}
	attemptStart := time.Now()
	first := ir.s == nil
	var s *termSession
	if first {
		s = j.terms.open(job.RunID, term)
		ir.s = s
	} else {
		s = ir.s
		j.terms.reopen(s, term, "\r\n\x1b[0m[nodevas: "+resumeFailedText+"]\r\n")
	}
	j.mu.Lock()
	typing := r.remoteTyping
	pendingEnd := r.pendingEnd
	j.mu.Unlock()
	s.typing.Store(typing)
	if pendingEnd {
		s.requestEnd()
	}
	if !typing && first {
		j.emit(r, runnerwire.RunEvent{Type: runnerwire.EventLog,
			Text: "view only: the runner's owner did not allow typing into this terminal from the hub"})
	}
	// modeText, not permissionText: the person at the terminal answers the
	// CLI's permission prompts, which are never relayed here.
	text := fmt.Sprintf("started %s interactively in a %dx%d terminal (model %s, %s)",
		job.Agent, initialCols, initialRows, orDash(job.Model), modeText(cfg, job.Agent))
	if job.Agent == "codex" && cfg.CodexIgnoreUserConfig {
		text += "; codexIgnoreUserConfig does not apply to the interactive CLI"
	}
	if job.Global {
		text += "; no board (a global agent)"
	}
	j.emit(r, runnerwire.RunEvent{Type: runnerwire.EventLog, Text: text})
	j.c.logf("run %s: %s", job.RunID, text)

	// Interactive runs emit no tool events, so touched files rely on polling
	// (§C.3.1); one watcher for every attempt, or a second would report the
	// same files again.
	if ir.watcher == nil {
		watcher := newTouchedWatcher(wt.Path, func(t runnerwire.Touched) {
			j.queueTouched(r, t)
		}, j.c.touchedOptions(true))
		r.watcher = watcher
		watcher.start(ctx)
		ir.watcher = watcher
	}

	tail.start(ctx)

	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		s.readLoop(term, func(state string) {
			j.emit(r, runnerwire.RunEvent{Type: runnerwire.EventLog, Text: "agent state: " + state})
		}, j.terms.wake)
	}()
	go s.writeLoop(term, s.stop)
	if typedPrompt != "" {
		stop := s.stop
		go func() {
			if s.typePrompt(typedPrompt, j.c.promptTimings(), stop) {
				j.c.logf("run %s: typed the prompt into the resumed session", job.RunID)
			}
		}()
	}

	done := make(chan error, 1)
	exitCode := -1
	go func() {
		code, err := term.Wait()
		exitCode = code
		done <- err
		if j.c.interactiveExited != nil {
			j.c.interactiveExited(job.RunID)
		}
	}()
	timeout := j.c.runTimeout(j.runCfg(r), job.Kind)

	expired, stopTimer := j.c.startRunTimer(timeout)
	defer stopTimer()

	quiet := j.c.quietTimeout()
	quietTimer := time.NewTimer(quiet)
	defer quietTimer.Stop()

	if j.c.interactiveWaiting != nil {
		j.c.interactiveWaiting(job.RunID)
	}

	var waitErr error
	stopped := ""
	endReason := ""
waitLoop:
	for {
		// The CLI's own exit comes first: one that exited (perhaps failing)
		// just as an End or the quiet timeout came due ended by itself, and
		// a select with both ready would pick either.
		select {
		case waitErr = <-done:
			break waitLoop
		default:
		}
		rem := quiet - time.Since(s.lastActivity())
		if rem <= 0 {
			stopped = "ended"
			if s.waiting(job.Agent) {
				endReason = runnerwire.EndReasonQuietWaiting
			} else {
				endReason = runnerwire.EndReasonQuiet
			}
			j.emit(r, runnerwire.RunEvent{
				Type: runnerwire.EventLog,
				Text: fmt.Sprintf("ending interactive session after %s of inactivity", minutesText(quiet)),
			})
			var override string
			waitErr, override = j.quitInteractive(ctx, job.Agent, s, term, done, expired)
			if override != "" {
				stopped = override
				endReason = ""
			}
			break
		}
		quietTimer.Reset(rem)
		select {
		case waitErr = <-done:
			break waitLoop
		case <-ctx.Done():
			stopped = "cancel"
			term.Kill()
			waitErr = <-done
			break waitLoop
		case <-expired:
			stopped = "timeout"
			term.Kill()
			waitErr = <-done
			break waitLoop
		case <-s.endCh:
			if j.c.interactiveEnd != nil {
				j.c.interactiveEnd(job.RunID)
			}
			select {
			case waitErr = <-done:
				// It had already exited when the End came: its own exit.
				break waitLoop
			default:
			}
			stopped = "ended"
			endReason = runnerwire.EndReasonEnded
			var override string
			waitErr, override = j.quitInteractive(ctx, job.Agent, s, term, done, expired)
			if override != "" {
				stopped = override
				endReason = ""
			}
			break waitLoop
		case <-quietTimer.C:
		}
	}
	s.finish(readerDone)
	tail.stop()

	j.mu.Lock()
	endAsked := r.pendingEnd
	j.mu.Unlock()
	if resume != "" && stopped == "" && ctx.Err() == nil && exitCode != 0 && !endAsked &&
		time.Since(attemptStart) < resumeFastFailDuration && !s.typed.Load() && !tail.sawLines() {
		j.mu.Lock()
		r.resumeSession = ""
		r.resumeUsed = false
		r.session = ""
		j.mu.Unlock()
		j.emit(r, runnerwire.RunEvent{Type: runnerwire.EventLog, Text: resumeFailedText})
		j.c.logf("run %s: %s", job.RunID, resumeFailedText)
		return runnerwire.RunResult{}, true
	}

	// A CLI that picks its own session id (OpenCode) is asked for it, so the
	// next turn can resume it; a resumed turn keeps the id it resumed
	// (recordGlobalWork).
	if finder, ok := ia.(adapter.SessionFinder); ok && resume == "" {
		j.findSession(ctx, r, finder, runEnv, launched)
	}

	if stopped != "ended" || exitCode >= 0 {
		j.emit(r, runnerwire.RunEvent{Type: runnerwire.EventLog, Text: fmt.Sprintf("%s exited with code %d", job.Agent, exitCode)})
	}
	result := runnerwire.RunResult{ExitCode: exitCode, Summary: tail.summary(s.summary())}
	switch {
	case stopped == "cancel":
		cancelledResult := cancelled(ctx)
		result.Status, result.Error = cancelledResult.Status, cancelledResult.Error
	case stopped == "timeout":
		result.Status = runnerwire.RunFailed
		result.Error = "timed out after " + minutesText(timeout)
	case stopped == "ended":
		result.Status = runnerwire.RunSucceeded
		result.EndReason = endReason
	case exitCode == 0:
		result.Status = runnerwire.RunSucceeded
	default:
		result.Status = runnerwire.RunFailed
		result.Error = fmt.Sprintf("%s exited with code %d", job.Agent, exitCode)
		if waitErr != nil && exitCode < 0 {
			result.Error = waitErr.Error()
		}
		result.Error = adapter.Truncate(result.Error, runnerwire.MaxSummaryBytes)
	}
	return result, false
}

// endRun handles a TypeEnd: asks an interactive run's CLI to quit cleanly,
// waits a grace period, then kills it if needed, keeping and publishing its
// work as a succeeded run (§7.1). When noPR is true (node take-over, §C.0.8),
// its changes are committed and kept on its branch without opening a pull
// request. If the terminal has not opened yet, pendingEnd remembers the
// request until it does.
func (j *jobs) endRun(runID string, noPR ...bool) {
	if runID == "" {
		return
	}
	keepNoPR := len(noPR) > 0 && noPR[0]
	j.mu.Lock()
	r := j.runs[runID]
	if r == nil || r.finish != nil || r.publishing || r.job.Mode != runnerwire.ModeInteractive {
		j.mu.Unlock()
		j.c.logf("run %s: end for a run that is not running interactively here; ignored", runID)
		return
	}
	r.pendingEnd = true
	if keepNoPR {
		r.endNoPR = true
	}
	j.mu.Unlock()
	if s := j.terms.get(runID); s != nil {
		j.c.logf("run %s: ending interactive session on request from the hub", runID)
		s.requestEnd()
	} else {
		j.c.logf("run %s: end requested before terminal opened; recorded pending end", runID)
	}
}

// quitSequence returns the key sequence used to ask agent's TUI to quit
// gracefully: three Ctrl+C presses (endQuitGap apart), the first to interrupt
// a turn in progress and the next two for the double Ctrl+C these TUIs take
// as "exit". The kill after endGrace covers a CLI it does not stop.
//
// Measured live (§16.2 item 3, 2026-11-25) for OpenCode 1.18.20 only: one
// Ctrl+C quits it at once, idle or mid-turn; with a permission menu showing,
// the first closes the menu and the second quits. Three presses cover both.
// Claude Code, Codex, Antigravity and Gemini are not measured yet, so every
// agent gets the same sequence until they are.
func quitSequence(agent string) []string {
	switch agent {
	default:
		return []string{"\x03", "\x03", "\x03"}
	}
}

// quitInteractive sends agent's quit sequence spaced by quitGap, stopping as
// soon as the process exits, then waits up to quitGrace before hard-killing the
// process tree. If ctx is cancelled or the run timeout expires meanwhile, it
// kills immediately and returns that override reason ("cancel" or "timeout").
func (j *jobs) quitInteractive(ctx context.Context, agent string, s *termSession, term Terminal, done <-chan error, expired <-chan time.Time) (error, string) {
	keys := quitSequence(agent)
	gap := j.c.quitGap()
	grace := j.c.quitGrace()
	for i, key := range keys {
		if i > 0 {
			timer := time.NewTimer(gap)
			select {
			case err := <-done:
				timer.Stop()
				return err, ""
			case <-ctx.Done():
				timer.Stop()
				term.Kill()
				return <-done, "cancel"
			case <-expired:
				timer.Stop()
				term.Kill()
				return <-done, "timeout"
			case <-timer.C:
			}
		}
		s.input([]byte(key))
	}
	timer := time.NewTimer(grace)
	defer timer.Stop()
	select {
	case err := <-done:
		return err, ""
	case <-ctx.Done():
		term.Kill()
		return <-done, "cancel"
	case <-expired:
		term.Kill()
		return <-done, "timeout"
	case <-timer.C:
		term.Kill()
		return <-done, ""
	}
}

// newUUIDv4 generates a random RFC 4122 UUID v4 string.
func newUUIDv4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

var (
	claudeMenuOptionRe = regexp.MustCompile(`(?i)❯\s*(?:1\.|yes\b|no\b)`)
	codexMenuOptionRe  = regexp.MustCompile(`(?i)›\s*1\.`)
)

// screenWaiting reports whether the last visible lines of raw PTY output match
// a known question, permission or folder-trust prompt for agent (the menu
// markers of §3.1 and §7.2, to be confirmed per CLI by the live smoke test).
// plainText expands Ink's CSI cursor-forward (\x1b[NC) into spaces before
// matching.
func screenWaiting(agent string, raw []byte) bool {
	tail := lastLines(plainText(raw), waitingCheckLines)
	if tail == "" {
		return false
	}
	lower := strings.ToLower(tail)
	switch agent {
	case "claude":
		for _, marker := range []string{
			"enter to confirm",
			"esc to cancel",
			"quick safety check",
			"yes, i trust this folder",
			"do you want to proceed",
			"allow once",
			"allow always",
		} {
			if strings.Contains(lower, marker) {
				return true
			}
		}
		return claudeMenuOptionRe.MatchString(tail)
	case "codex":
		for _, marker := range []string{
			"press enter to continue",
			"do you trust the contents",
			"yes, continue",
			"would you like to run",
		} {
			if strings.Contains(lower, marker) {
				return true
			}
		}
		if strings.Contains(lower, "approve") && strings.Contains(lower, "deny") {
			return true
		}
		return codexMenuOptionRe.MatchString(tail)
	case "opencode":
		for _, marker := range []string{
			"permission required",
			"allow once",
			"allow always",
		} {
			if strings.Contains(lower, marker) {
				return true
			}
		}
		return strings.Contains(lower, "update available") &&
			strings.Contains(lower, "skip") &&
			strings.Contains(lower, "confirm")
	case "antigravity":
		for _, marker := range []string{
			"enter confirm",
			"do you trust the contents",
			"> yes, i trust this folder",
			"allow once",
			"allow always",
		} {
			if strings.Contains(lower, marker) {
				return true
			}
		}
		return false
	default:
		for _, marker := range []string{
			"enter to confirm",
			"press enter to continue",
			"yes, i trust this folder",
			"do you want to proceed",
			"permission required",
			"allow once",
		} {
			if strings.Contains(lower, marker) {
				return true
			}
		}
		return false
	}
}

// termInput handles a TypeTermIn: keystrokes for an interactive run that is
// running and whose owner allowed remote typing. Anything else (a headless
// run, one that ended, a view-only one, an oversized chunk) is dropped.
func (j *jobs) termInput(runID string, chunk *runnerwire.TermChunk) {
	if chunk == nil || len(chunk.Data) == 0 {
		return
	}
	s := j.terms.get(runID)
	if s == nil {
		return
	}
	if len(chunk.Data) > runnerwire.MaxTermChunk {
		j.c.logf("run %s: dropped %d bytes of terminal input (over %d)", runID, len(chunk.Data), runnerwire.MaxTermChunk)
		return
	}
	if !s.typing.Load() {
		j.c.logf("run %s: refused %d bytes of terminal input: view only", runID, len(chunk.Data))
		return
	}
	// Size and time only, never what was typed: it may be a password.
	j.c.logf("run %s: terminal input from the hub: %d bytes", runID, len(chunk.Data))
	if !s.input(chunk.Data) {
		j.c.logf("run %s: terminal input dropped: the agent is not reading it", runID)
		return
	}
	s.recordInput()
}

// termResize handles a TypeTermResize, clamped to the contract's bounds.
func (j *jobs) termResize(runID string, chunk *runnerwire.TermChunk) {
	if chunk == nil || chunk.Cols <= 0 || chunk.Rows <= 0 {
		return
	}
	s := j.terms.get(runID)
	if s == nil {
		return
	}
	cols, rows := min(chunk.Cols, runnerwire.MaxTermCols), min(chunk.Rows, runnerwire.MaxTermRows)
	if err := s.resize(cols, rows); err != nil {
		j.c.logf("run %s: resizing the terminal to %dx%d: %v", runID, cols, rows, err)
	}
}

// termRelay holds the terminals of interactive runs and their unsent output.
// Its zero value is ready to use.
type termRelay struct {
	mu       sync.Mutex
	sessions map[string]*termSession
	order    []string
	notify   chan struct{}
	once     sync.Once
}

// notifyCh signals output worth sending now.
func (t *termRelay) notifyCh() chan struct{} {
	t.once.Do(func() { t.notify = make(chan struct{}, 1) })
	return t.notify
}

func (t *termRelay) wake() {
	select {
	case t.notifyCh() <- struct{}{}:
	default:
	}
}

func (t *termRelay) open(runID string, term Terminal) *termSession {
	now := time.Now().UnixNano()
	s := &termSession{runID: runID, term: term, relay: t,
		in: make(chan []byte, termInputQueue), stop: make(chan struct{}),
		endCh: make(chan struct{})}
	s.tail.max = termTail
	s.lastOutput.Store(now)
	s.lastActive.Store(now)
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.sessions == nil {
		t.sessions = map[string]*termSession{}
	}
	t.sessions[runID] = s
	t.order = append(t.order, runID)
	return s
}

// reopen puts a new terminal behind s for a run's next attempt (s's last
// one has finished): the hub goes on seeing one terminal, its output
// numbered on from where the last attempt's ended, after note.
func (t *termRelay) reopen(s *termSession, term Terminal, note string) {
	now := time.Now().UnixNano()
	t.mu.Lock()
	s.mu.Lock()
	s.term = term
	s.stop = make(chan struct{})
	s.closed, s.ended = false, false
	s.tail.buf = nil
	s.seenLines = nil
	s.pending = append(s.pending, note...)
	s.mu.Unlock()
	s.typed.Store(false)
	s.sawOutput.Store(false)
	s.pasteMode.Store(false)
	s.lastOutput.Store(now)
	s.lastActive.Store(now)
	if t.sessions == nil {
		t.sessions = map[string]*termSession{}
	}
	// flush forgets a session once its output is out.
	if t.sessions[s.runID] != s {
		t.sessions[s.runID] = s
		if !slices.Contains(t.order, s.runID) {
			t.order = append(t.order, s.runID)
		}
	}
	t.mu.Unlock()
	t.wake()
}

func (t *termRelay) get(runID string) *termSession {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.sessions[runID]
}

// flush sends every run's pending output, oldest run first, in chunks of at
// most MaxTermChunk. A chunk leaves the queue only once written; the hub drops
// a chunk whose seq it already has. A run whose terminal closed is forgotten
// once its output is out.
func (t *termRelay) flush(write func(runnerwire.Envelope) error) error {
	t.mu.Lock()
	sessions := make([]*termSession, 0, len(t.order))
	for _, id := range t.order {
		sessions = append(sessions, t.sessions[id])
	}
	t.mu.Unlock()
	for _, s := range sessions {
		for {
			msg, commit := s.next()
			if commit == nil {
				break
			}
			if err := write(msg); err != nil {
				return err
			}
			commit()
		}
		if s.drained() {
			t.mu.Lock()
			// Again under t.mu: reopen may have given it a new terminal.
			if t.sessions[s.runID] == s && s.drained() {
				delete(t.sessions, s.runID)
				t.order = slices.DeleteFunc(t.order, func(id string) bool { return id == s.runID })
			}
			t.mu.Unlock()
		}
	}
	return nil
}

// termSession is one interactive run's terminal.
type termSession struct {
	runID string
	term  Terminal
	relay *termRelay
	in    chan []byte
	stop  chan struct{}
	endCh chan struct{}
	// lastOutput is when output last arrived, as UnixNano (for post-exit drain).
	lastOutput atomic.Int64
	// lastActive is when non-repaint output or user input last arrived, as
	// UnixNano (for the 20-minute quiet timeout, §7.2).
	lastActive atomic.Int64
	// typing: input from the hub reaches the program (remote typing allowed).
	typing atomic.Bool
	// typed: input from the hub reached it since this terminal opened.
	typed atomic.Bool
	// sawOutput: the program has written something since this terminal
	// opened; pasteMode: it last turned bracketed paste (mode 2004) on, not
	// off. typePrompt reads both.
	sawOutput atomic.Bool
	pasteMode atomic.Bool
	endOnce   sync.Once

	mu        sync.Mutex
	pending   []byte
	dropped   int
	dropGen   int // counts drops, so a chunk being written knows its bytes went
	seq       int64
	scheduled bool // a coalescing timer is running
	closed    bool // the program exited; no more input
	// ended: its last output has been read, so once pending is out the
	// session is done. Set after closed, at the end of finish: until then
	// the final screen may still be arriving.
	ended     bool
	tail      tailBuffer
	seenLines map[string]bool
}

func (s *termSession) requestEnd() {
	s.endOnce.Do(func() { close(s.endCh) })
}

func (s *termSession) recordInput() {
	s.typed.Store(true)
	s.lastActive.Store(time.Now().UnixNano())
	s.mu.Lock()
	clear(s.seenLines)
	s.mu.Unlock()
}

func (s *termSession) lastActivity() time.Time {
	return time.Unix(0, s.lastActive.Load())
}

func (s *termSession) waiting(agent string) bool {
	s.mu.Lock()
	raw := append([]byte(nil), s.tail.buf...)
	s.mu.Unlock()
	return screenWaiting(agent, raw)
}

func (s *termSession) recordVisibleLocked(p []byte) bool {
	text := plainText(p)
	if strings.TrimSpace(text) == "" {
		return false
	}
	if s.seenLines == nil || len(s.seenLines) > 512 {
		s.seenLines = map[string]bool{}
	}
	changed := false
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if !s.seenLines[line] {
			s.seenLines[line] = true
			changed = true
		}
	}
	return changed
}

// readLoop copies term's output into the pending buffer until term closes,
// reporting OSC 7501 states (deduplicated) as it goes. term is the
// session's terminal when the loop starts: a retry's reopen puts another
// behind the session.
func (s *termSession) readLoop(term Terminal, state func(string), wake func()) {
	var scanner oscScanner
	var paste pasteModeScanner
	last := ""
	buf := make([]byte, 32<<10)
	for {
		n, err := term.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			s.lastOutput.Store(time.Now().UnixNano())
			if on, found := paste.feed(chunk); found {
				s.pasteMode.Store(on)
			}
			s.sawOutput.Store(true)
			for _, payload := range scanner.feed(chunk) {
				if st := agentState(payload); st != "" && st != last {
					last = st
					state(st)
				}
			}
			s.output(chunk, wake)
		}
		if err != nil {
			return
		}
	}
}

// output queues a chunk of program output.
func (s *termSession) output(p []byte, wake func()) {
	s.mu.Lock()
	_, _ = s.tail.Write(p)
	if s.recordVisibleLocked(p) {
		s.lastActive.Store(time.Now().UnixNano())
	}
	s.pending = append(s.pending, p...)
	if over := len(s.pending) - maxPendingTerm; over > 0 {
		// The hub has been unreachable for a while: keep the newest output.
		s.pending = append(s.pending[:0:0], s.pending[over:]...)
		s.dropped += over
		s.dropGen++
	}
	now := len(s.pending) >= runnerwire.MaxTermChunk
	schedule := !now && !s.scheduled
	if schedule {
		s.scheduled = true
	}
	s.mu.Unlock()
	switch {
	case now:
		wake()
	case schedule:
		time.AfterFunc(termCoalesce, wake)
	}
}

// next is the session's next term_out message and what to do once it is
// written; commit is nil when there is nothing to send.
func (s *termSession) next() (runnerwire.Envelope, func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.scheduled = false
	if s.dropped > 0 {
		marker := fmt.Sprintf("\r\n\x1b[0m[nodevas: %d bytes of output dropped while the hub was unreachable]\r\n", s.dropped)
		seq := s.seq + 1
		return termOut(s.runID, seq, []byte(marker)), func() {
			s.mu.Lock()
			s.dropped, s.seq = 0, seq
			s.mu.Unlock()
		}
	}
	if len(s.pending) == 0 {
		return runnerwire.Envelope{}, nil
	}
	n := min(len(s.pending), runnerwire.MaxTermChunk)
	data := append([]byte(nil), s.pending[:n]...)
	seq := s.seq + 1
	gen := s.dropGen
	return termOut(s.runID, seq, data), func() {
		s.mu.Lock()
		// Output dropped while this was being written took the oldest
		// bytes, these among them; what is at the front now was not sent.
		if s.dropGen == gen {
			s.pending = append(s.pending[:0:0], s.pending[n:]...)
		}
		s.seq = seq
		s.mu.Unlock()
	}
}

func termOut(runID string, seq int64, data []byte) runnerwire.Envelope {
	return runnerwire.Envelope{Type: runnerwire.TypeTermOut, RunID: runID,
		Term: &runnerwire.TermChunk{Seq: seq, Data: data}}
}

// drained: the program is gone and all its output went out.
func (s *termSession) drained() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ended && len(s.pending) == 0 && s.dropped == 0
}

// input queues keystrokes for the program without blocking; false means the
// queue is full and they were dropped.
func (s *termSession) input(data []byte) bool {
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return true
	}
	select {
	case s.in <- append([]byte(nil), data...):
		return true
	default:
		return false
	}
}

// writeLoop types queued input into term, until stop closes (the
// session's term and stop when the loop starts; see readLoop).
func (s *termSession) writeLoop(term Terminal, stop <-chan struct{}) {
	for {
		select {
		case <-stop:
			return
		case data := <-s.in:
			if _, err := term.Write(data); err != nil {
				return
			}
		}
	}
}

func (s *termSession) resize(cols, rows int) error {
	s.mu.Lock()
	closed, term := s.closed, s.term
	s.mu.Unlock()
	if closed {
		return nil
	}
	return term.Resize(cols, rows)
}

// finish runs once the program has exited: it reads the last of its output,
// closes the terminal and stops taking input.
func (s *termSession) finish(readerDone <-chan struct{}) {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	close(s.stop)
	// A pseudo-terminal does not report end of output when its program exits
	// (the runner holds it open), so wait for the output to go quiet — for at
	// least one quiet period from now, not from the last output: the program's
	// final screen can still be in flight when Wait returns.
	start := time.Now()
	deadline := start.Add(termDrainMax)
	for time.Now().Before(deadline) {
		select {
		case <-readerDone:
			deadline = time.Time{}
			continue
		case <-time.After(termDrainQuiet / 3):
		}
		last := time.Unix(0, s.lastOutput.Load())
		if last.Before(start) {
			last = start
		}
		if time.Since(last) >= termDrainQuiet {
			break
		}
	}
	closed := make(chan struct{})
	go func() { _ = s.term.Close(); close(closed) }()
	select {
	case <-readerDone:
	case <-time.After(termCloseWait):
	}
	select {
	case <-closed:
	case <-time.After(termCloseWait):
	}
	s.mu.Lock()
	s.ended = true
	s.mu.Unlock()
	s.relay.wake()
}

// summary is the run's summary: that the session ended, and the last lines of
// its screen as plain text.
func (s *termSession) summary() string {
	s.mu.Lock()
	raw := append([]byte(nil), s.tail.buf...)
	s.mu.Unlock()
	text := "Interactive session ended"
	if tail := lastLines(plainText(raw), summaryLines); tail != "" {
		text += "\n\n" + tail
	}
	return truncateTail(text, runnerwire.MaxSummaryBytes)
}

// truncateTail cuts s to at most n bytes, keeping the first line and the end.
func truncateTail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	head, rest, _ := strings.Cut(s, "\n")
	keep := n - len(head) - len("\n?吒n")
	if keep <= 0 {
		return adapter.Truncate(s, n)
	}
	rest = rest[len(rest)-keep:]
	return head + "\n?吒n" + strings.ToValidUTF8(rest, "")
}

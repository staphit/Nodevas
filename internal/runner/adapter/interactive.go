package adapter

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"nodevas/internal/runnerwire"
)

// Interactive runs (W2.5): the agent's own TUI in a pseudo-terminal on the
// runner, which the dispatcher watches and types into through the hub. Same
// worktree, MCP server and permission settings as a headless run; the prompt
// goes in as the CLI's initial prompt instead of on stdin, and nothing parses
// stdout (it is a screen, not a stream).

// Interactive is an adapter that can also start its CLI's interactive TUI.
type Interactive interface {
	// InteractiveCommand builds the TUI's process; it does not start it. The
	// runner starts it attached to a pseudo-terminal, so Stdin, Stdout and
	// Stderr are left unset. It may write files into env.TempDir.
	InteractiveCommand(job runnerwire.Job, env RunEnv) (*exec.Cmd, error)
}

// TypedPrompter is an Interactive adapter that, for some starts, leaves the
// prompt off the command line: the runner types it into the TUI once the TUI
// is ready (its first output, then a quiet spell), as a person would.
type TypedPrompter interface {
	// TypedPrompt is the text to type, or "" when the command line carries
	// the prompt. It takes the RunEnv InteractiveCommand got, after that.
	TypedPrompt(job runnerwire.Job, env RunEnv) (string, error)
}

// SessionFinder is an Interactive adapter whose TUI picks its own session
// id, which the runner asks the CLI for once the TUI has exited, so that a
// follow-up can resume the session.
type SessionFinder interface {
	// SessionListCommand lists the CLI's recent sessions, run in the
	// worktree with the TUI's environment (the same data directory).
	SessionListCommand(job runnerwire.Job, env RunEnv) (*exec.Cmd, error)
	// FindSession picks out of that command's output the session the TUI
	// in workdir used, the TUI having started at start; "" when none.
	FindSession(out []byte, workdir string, start time.Time) string
}

// maxPromptArg is the longest initial prompt passed as an argument; a longer
// one goes in a file. Windows caps a whole command line at 32767 characters.
const maxPromptArg = 8 << 10

// TaskFileName is the file in the run's temp dir that holds the task when it
// cannot go on the command line.
const TaskFileName = "task.md"

// InteractivePrompt is what an interactive agent is told first: the runner's
// preamble, then the task. Unlike the headless preamble, someone may be
// watching and answering. A global agent's job gets GlobalInteractivePrompt.
func InteractivePrompt(job runnerwire.Job, branch string) string {
	if job.Global {
		return GlobalInteractivePrompt(job, branch)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "You are running interactively for Nodevas node %s", job.NodeID)
	if job.NodeTitle != "" {
		fmt.Fprintf(&b, " (%q)", job.NodeTitle)
	}
	fmt.Fprintf(&b, ", in a dedicated git worktree on branch %s. The person who dispatched this run "+
		"may be watching this terminal and may type to you.\n\n", branch)
	b.WriteString("Rules for this run:\n")
	if job.Coordinated {
		b.WriteString(coordinatedReadRule(job.NodeID, false))
	} else {
		fmt.Fprintf(&b, "1. First call the nodevas MCP tool claim_task with id %q, then read the task with get_node.\n", job.NodeID)
	}
	b.WriteString("2. Work only inside this worktree (the current directory). Do not touch other checkouts.\n")
	b.WriteString("3. Do not push, and do not open pull requests: the runner handles that after the session ends.\n")
	if job.Coordinated {
		b.WriteString("4. When you are done, finish with a short summary and say so; " +
			"the person updates the board, and the session ends when the person quits it.\n\n")
	} else {
		b.WriteString("4. When you are done, report the outcome with set_node_status and say so; " +
			"the session ends when the person quits it.\n\n")
	}
	b.WriteString("The task:\n\n")
	b.WriteString(job.Prompt)
	b.WriteString("\n")
	return b.String()
}

// initialPrompt is the prompt argument for binary: the prompt itself, or,
// when it cannot travel on the command line (a .cmd shim would refuse its
// characters, or it is too long), a short instruction to read it from a file
// in the run's temp dir. inFile reports the second case.
func initialPrompt(binary, prompt, tempDir string) (arg string, inFile bool, err error) {
	unsafe := isBatch(binary) && strings.ContainsAny(prompt, batchUnsafe)
	if !unsafe && len(prompt) <= maxPromptArg && !strings.ContainsRune(prompt, 0) {
		return prompt, false, nil
	}
	if tempDir == "" {
		return "", false, fmt.Errorf("the prompt cannot go on the command line and there is no temp dir for it")
	}
	path := filepath.Join(tempDir, TaskFileName)
	if err := os.WriteFile(path, []byte(prompt), 0o600); err != nil {
		return "", false, fmt.Errorf("writing the task file: %w", err)
	}
	return "Read your task from the file " + path + " and follow it.", true, nil
}

// InteractiveCommand starts Claude Code's TUI:
//
//	claude [--resume <id> | --session-id <uuid>] <prompt> --permission-mode <mode>
//	       --mcp-config <file> --strict-mcp-config [--model <id>]
//	       [--add-dir <temp dir>] --allowedTools <tool>...
//
// `claude [prompt]` starts an interactive session with an initial prompt
// (Claude Code 2.1.299's --help: "starts an interactive session by default").
// The prompt goes before --allowedTools because --allowedTools is variadic.
func (Claude) InteractiveCommand(job runnerwire.Job, env RunEnv) (*exec.Cmd, error) {
	if env.Binary == "" || env.Workdir == "" || env.TempDir == "" {
		return nil, fmt.Errorf("claude: binary, workdir and temp dir are required")
	}
	if err := validateSessionID("claude", "resume session id", env.Resume); err != nil {
		return nil, err
	}
	if err := validateSessionID("claude", "session id", env.SessionID); err != nil {
		return nil, err
	}
	mcpPath, err := writeMCPConfig(env)
	if err != nil {
		return nil, err
	}
	rawPrompt := InteractivePrompt(job, env.Branch)
	if env.Resume != "" {
		rawPrompt = ResumePrompt(job, env.Branch)
	}
	prompt, inFile, err := initialPrompt(env.Binary, rawPrompt, env.TempDir)
	if err != nil {
		return nil, fmt.Errorf("claude: %w", err)
	}
	mode := env.PermissionMode
	if mode == "" {
		mode = DefaultClaudePermissionMode
	}
	var args []string
	switch {
	case env.Resume != "":
		args = append(args, "--resume", env.Resume)
	case env.SessionID != "":
		args = append(args, "--session-id", env.SessionID)
	}
	args = append(args,
		prompt,
		"--permission-mode", mode,
		"--mcp-config", mcpPath,
		"--strict-mcp-config",
	)
	if job.Model != "" && job.Model != "default" {
		args = append(args, "--model", job.Model)
	}
	if inFile {
		// The task file is outside the worktree; without this, reading it
		// would need a permission prompt.
		args = append(args, "--add-dir", env.TempDir)
	}
	if ReadOnly(job) {
		// As headless (Command): the worktree's settings are not trusted.
		args = append(args, "--setting-sources", "user", "--disallowedTools", ClaudeReadOnlyDeny)
	}
	args = append(args, claudeAllowedTools(env, false)...)
	cmd := exec.Command(env.Binary, args...)
	cmd.Dir = env.Workdir
	cmd.Env = jobEnv(job, terminalEnv...)
	// Unlike headless claude, the prompt is on the command line: through a
	// .cmd shim it must go through the explicit cmd.exe command line.
	if err := wrapBatch(cmd); err != nil {
		return nil, fmt.Errorf("claude: %w", err)
	}
	return cmd, nil
}

// writeMCPConfig writes Claude Code's --mcp-config file into the temp dir:
// the nodevas server, or no server at all for a run with no board, which
// --strict-mcp-config then keeps to none.
func writeMCPConfig(env RunEnv) (string, error) {
	servers := map[string]MCPServer{"nodevas": env.MCP}
	if env.NoBoard {
		servers = map[string]MCPServer{}
	}
	config, err := json.Marshal(map[string]any{
		"mcpServers": servers,
	})
	if err != nil {
		return "", err
	}
	path := filepath.Join(env.TempDir, "mcp.json")
	if err := os.WriteFile(path, config, 0o600); err != nil {
		return "", fmt.Errorf("writing the MCP config: %w", err)
	}
	return path, nil
}

// InteractiveCommand starts the Codex TUI:
//
//	codex -s <sandbox> -C <worktree> [-m <model>]
//	      -c mcp_servers.nodevas.command='<nodevas>' -c mcp_servers.nodevas.args=[…]
//	      -c mcp_servers.nodevas.default_tools_approval_mode='approve'
//	      -c mcp_servers.nodevas.tool_timeout_sec=900
//	      <prompt>
//
// Checked against codex-cli 0.156.0's `codex --help` ("codex [OPTIONS]
// [PROMPT]": options are forwarded to the interactive CLI). Unlike exec, no
// approval_policy override: someone is at the terminal to approve. The
// top-level command has no --ignore-user-config (exec only), so the owner's
// config.toml always loads here.
func (Codex) InteractiveCommand(job runnerwire.Job, env RunEnv) (*exec.Cmd, error) {
	if env.Binary == "" || env.Workdir == "" {
		return nil, fmt.Errorf("codex: binary and workdir are required")
	}
	prompt, _, err := initialPrompt(env.Binary, InteractivePrompt(job, env.Branch), env.TempDir)
	if err != nil {
		return nil, fmt.Errorf("codex: %w", err)
	}
	sandbox := env.PermissionMode
	if sandbox == "" {
		sandbox = DefaultCodexSandbox
	}
	args := []string{"-s", sandbox, "-C", env.Workdir}
	if job.Model != "" && job.Model != "default" {
		args = append(args, "-m", job.Model)
	}
	args = append(append(args, codexMCPArgs(env)...), prompt)
	cmd := exec.Command(env.Binary, args...)
	cmd.Dir = env.Workdir
	cmd.Env = jobEnv(job, terminalEnv...)
	if err := wrapBatch(cmd); err != nil {
		return nil, fmt.Errorf("codex: %w", err)
	}
	return cmd, nil
}

// InteractiveCommand starts the Gemini CLI's TUI:
//
//	gemini --approval-mode <mode> --allowed-mcp-server-names nodevas [-m <model>]
//	       [--include-directories <temp dir>] -i <prompt>
//
// UNVERIFIED, like the headless Gemini adapter: -i/--prompt-interactive
// ("execute the prompt and continue in interactive mode") and
// --include-directories follow the CLI's documentation, not its --help.
func (Gemini) InteractiveCommand(job runnerwire.Job, env RunEnv) (*exec.Cmd, error) {
	if env.Binary == "" || env.Workdir == "" || env.TempDir == "" {
		return nil, fmt.Errorf("gemini: binary, workdir and temp dir are required")
	}
	settingsPath, err := writeGeminiSettings(job, env)
	if err != nil {
		return nil, err
	}
	prompt, inFile, err := initialPrompt(env.Binary, InteractivePrompt(job, env.Branch), env.TempDir)
	if err != nil {
		return nil, fmt.Errorf("gemini: %w", err)
	}
	mode := env.PermissionMode
	if mode == "" {
		mode = DefaultGeminiApprovalMode
	}
	args := []string{
		"--approval-mode", mode,
		"--allowed-mcp-server-names", geminiAllowedServer(env),
	}
	if job.Model != "" && job.Model != "default" {
		args = append(args, "-m", job.Model)
	}
	if inFile {
		args = append(args, "--include-directories", env.TempDir)
	}
	args = append(args, "-i", prompt)
	cmd := exec.Command(env.Binary, args...)
	cmd.Dir = env.Workdir
	cmd.Env = jobEnv(job, append(slices.Clone(terminalEnv), geminiSystemSettingsEnv+"="+settingsPath,
		geminiTrustWorkspace)...)
	if err := wrapBatch(cmd); err != nil {
		return nil, fmt.Errorf("gemini: %w", err)
	}
	return cmd, nil
}

// terminalEnv tells a TUI what it is drawing on: the hub's browser terminal
// is xterm.js, which speaks xterm-256color and truecolor.
var terminalEnv = []string{"TERM=xterm-256color", "COLORTERM=truecolor"}

// InteractiveCommand starts the OpenCode TUI:
//
//	opencode <worktree> [-m <provider/model>] (--prompt <prompt> | --session <id>)   (1.x)
//	opencode <worktree> --standalone (--prompt <prompt> | --session <id>)           (2.x)
//
// with OPENCODE_CONFIG_CONTENT as for a headless run, except that what a
// headless run denies is asked about: someone is at the terminal. Checked
// against opencode 1.18.23's `opencode --help` ("opencode [project]": start
// the TUI; --prompt: prompt to use). npm installs opencode as a .cmd shim on
// Windows, so a prompt cmd.exe cannot pass on goes in the task file; reading
// it, outside the worktree, is one of the things OpenCode asks about.
//
// A resumed session (--session <id>) gets no --prompt: in the live check of
// 2026-11-25 (opencode 1.18.20) the TUI reopened the session but never sent
// the prompt in 6 of 11 tries, each time the session had been made by the
// run just before. Typing it once the TUI was ready worked every time, so
// the runner does that (TypedPrompt).
//
// 2.x's TUI takes no -m, so the job's model goes in the config's model; a
// model OpenCode does not know there falls back to the default rather than
// failing. Without --standalone the TUI would use the shared background
// service and its environment instead of this run's (see OpenCode).
func (OpenCode) InteractiveCommand(job runnerwire.Job, env RunEnv) (*exec.Cmd, error) {
	if env.Binary == "" || env.Workdir == "" {
		return nil, fmt.Errorf("opencode: binary and workdir are required")
	}
	if err := validateSessionID("opencode", "resume session id", env.Resume); err != nil {
		return nil, err
	}
	config, err := openCodeConfig(env, true, ReadOnly(job))
	if err != nil {
		return nil, err
	}
	args := []string{env.Workdir}
	model := job.Model != "" && job.Model != "default"
	switch {
	case openCode2(env):
		args = append(args, "--standalone")
		if model {
			if config, err = withConfigKey(config, "model", job.Model); err != nil {
				return nil, err
			}
		}
	case model:
		args = append(args, "-m", job.Model)
	}
	if env.Resume != "" {
		// Resumed, the prompt is typed in by the runner (TypedPrompt).
		args = append(args, "--session", env.Resume)
	} else {
		prompt, _, err := initialPrompt(env.Binary, InteractivePrompt(job, env.Branch), env.TempDir)
		if err != nil {
			return nil, fmt.Errorf("opencode: %w", err)
		}
		args = append(args, "--prompt", prompt)
	}
	cmd := exec.Command(env.Binary, args...)
	cmd.Dir = env.Workdir
	cmd.Env = jobEnv(job, append(slices.Clone(terminalEnv), openCodeEnv(job, env, config)...)...)
	if err := wrapBatch(cmd); err != nil {
		return nil, fmt.Errorf("opencode: %w", err)
	}
	return cmd, nil
}

// TypedPrompt is the resume prompt for a resumed TUI (see InteractiveCommand),
// else "". As on the command line, a prompt that initialPrompt puts in the
// task file is typed as the instruction to read that file.
func (OpenCode) TypedPrompt(job runnerwire.Job, env RunEnv) (string, error) {
	if env.Resume == "" {
		return "", nil
	}
	prompt, _, err := initialPrompt(env.Binary, ResumePrompt(job, env.Branch), env.TempDir)
	if err != nil {
		return "", fmt.Errorf("opencode: %w", err)
	}
	return prompt, nil
}

// InteractiveCommand starts the Antigravity CLI's TUI:
//
//	agy -i=<prompt> --mode=<mode> [--dangerously-skip-permissions] [--model=<id>]
//	    --add-dir=<root> [--add-dir=<temp dir>]
//
// with the same customization root and RunMCPEnv as a headless run. Checked
// against agy 1.4.6's --help (-i/--prompt-interactive: "run an initial prompt
// interactively and continue the session"). The = forms keep a prompt that
// starts with a dash a value.
func (Antigravity) InteractiveCommand(job runnerwire.Job, env RunEnv) (*exec.Cmd, error) {
	if env.Binary == "" || env.Workdir == "" || env.TempDir == "" {
		return nil, fmt.Errorf("antigravity: binary, workdir and temp dir are required")
	}
	if err := validateSessionID("antigravity", "resume session id", env.Resume); err != nil {
		return nil, err
	}
	// Someone is at the terminal to answer agy's prompts: no gate.
	root, _, err := writeAntigravityRoot(env, false, false, false)
	if err != nil {
		return nil, err
	}
	modeArgs, err := antigravityModeArgs(env.PermissionMode)
	if err != nil {
		return nil, err
	}
	rawPrompt := InteractivePrompt(job, env.Branch)
	if env.Resume != "" {
		rawPrompt = ResumePrompt(job, env.Branch)
	}
	prompt, inFile, err := initialPrompt(env.Binary, rawPrompt, env.TempDir)
	if err != nil {
		return nil, fmt.Errorf("antigravity: %w", err)
	}
	args := append([]string{"-i=" + prompt}, modeArgs...)
	if job.Model != "" && job.Model != "default" {
		args = append(args, "--model="+job.Model)
	}
	if env.Resume != "" {
		args = append(args, "--conversation="+env.Resume)
	}
	args = append(args, "--add-dir="+root)
	if inFile {
		args = append(args, "--add-dir="+env.TempDir)
	}
	extra, err := antigravityEnv(job, env)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(env.Binary, args...)
	cmd.Dir = env.Workdir
	cmd.Env = jobEnv(job, append(slices.Clone(terminalEnv), extra...)...)
	if err := wrapBatch(cmd); err != nil {
		return nil, fmt.Errorf("antigravity: %w", err)
	}
	return cmd, nil
}

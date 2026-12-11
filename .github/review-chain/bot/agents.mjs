// One way to ask any of the agent CLIs installed on this machine a question:
// Claude Code, Codex, OpenCode, Antigravity. Each is started headless and
// read-only, with the prompt on stdin, and gives back its last answer as text.
//
// The flags are the ones the runner's adapters use (internal/runner/adapter),
// which were checked against real runs of each CLI.

import { spawn } from "node:child_process";
import { access, constants, readFile, rm } from "node:fs/promises";
import { delimiter, join } from "node:path";

export const AGENTS = {
  claude: { bin: "claude", label: "Claude Code" },
  codex: { bin: "codex", label: "Codex" },
  opencode: { bin: "opencode", label: "OpenCode" },
  agy: { bin: "agy", label: "Antigravity" },
};

// What a read-only Claude Code run may not use: a deny wins over every allow
// in the owner's settings.
const CLAUDE_READ_ONLY_DENY = "Edit,Write,MultiEdit,NotebookEdit,Bash,PowerShell,Monitor,WebFetch,WebSearch";

// Variables an agent sets for what it starts (its session, "I am the
// parent"), and tokens the agent has no use for.
const STRIPPED = new Set([
  "GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN",
  "CLAUDECODE", "CLAUDE_CODE_ENTRYPOINT", "CLAUDE_CODE_SESSION_ID",
  "CLAUDE_CODE_CHILD_SESSION", "CLAUDE_CODE_MESSAGING_SOCKET", "CLAUDE_CODE_MESSAGING_TOKEN",
  "CLAUDE_CODE_SESSION_ATTENDED", "CLAUDE_CODE_SSE_PORT", "CLAUDE_PID",
  "CODEX_THREAD_ID", "CODEX_SANDBOX",
  "OPENCODE_SESSION_ID", "OPENCODE",
  "GEMINI_SESSION_ID", "GEMINI_CLI",
  "COPILOT_AGENT_SESSION_ID", "GROK_SESSION_ID",
  "CURSOR_TRACE_ID", "CURSOR_AGENT",
]);

/** The environment an agent is started with: the caller's, less its tokens and its own agent session. */
export function childEnv(env = process.env) {
  const out = {};
  for (const [name, value] of Object.entries(env)) {
    const upper = name.toUpperCase();
    if (STRIPPED.has(upper) || upper.startsWith("NODEVAS_")) continue;
    out[name] = value;
  }
  return out;
}

/** The JSON objects of a stream that prints one per line; other lines are skipped. */
function jsonLines(text) {
  const out = [];
  for (const line of String(text).split(/\r?\n/)) {
    const trimmed = line.trim();
    if (!trimmed.startsWith("{")) continue;
    try {
      out.push(JSON.parse(trimmed));
    } catch {
      // A line cut short, or not JSON after all.
    }
  }
  return out;
}

const NO_ANSWER = "the agent printed no answer";
const answer = (text) => (String(text ?? "").trim() === "" ? { error: NO_ANSWER } : { text: String(text).trim() });

/**
 * How to start agent id for one read-only question in cwd.
 * Returns { args, env, stdin(prompt), read(stdout, { lastMessage }) }, read
 * giving { text } or { error }. outFile is where Codex writes its answer.
 */
export function invocation(id, { cwd, model, outFile }) {
  switch (id) {
    case "claude":
      return {
        args: [
          "-p",
          "--output-format", "json",
          "--permission-mode", "default",
          // The folder holds a pull request's files: its own settings, hooks
          // and MCP servers are not trusted, and the owner's MCP servers
          // (with their own credentials) are not the review's business.
          "--setting-sources", "user",
          "--strict-mcp-config",
          "--mcp-config", '{"mcpServers":{}}',
          "--no-session-persistence",
          ...(model ? ["--model", model] : []),
          // Last: the flag takes every argument after it as a tool.
          "--disallowedTools", CLAUDE_READ_ONLY_DENY,
        ],
        env: {},
        stdin: (prompt) => prompt,
        read(stdout) {
          const text = String(stdout).trim();
          try {
            const result = JSON.parse(text);
            if (result && typeof result === "object" && "result" in result) {
              return result.is_error ? { error: String(result.result) } : answer(result.result);
            }
          } catch {
            // Not the JSON envelope: take the words as they are.
          }
          return answer(text);
        },
      };
    case "codex":
      return {
        args: [
          "exec",
          "--json",
          "--color", "never",
          "-s", "read-only",
          "-C", cwd,
          // The folder is a scratch one, not a repository.
          "--skip-git-repo-check",
          "--ephemeral",
          // The owner's config.toml may list MCP servers: none of them here.
          "--ignore-user-config",
          // Headless, nobody can approve: what the sandbox refuses fails.
          "-c", "approval_policy='never'",
          "-o", outFile,
          ...(model ? ["-m", model] : []),
          "-",
        ],
        env: {},
        stdin: (prompt) => prompt,
        read(stdout, { lastMessage } = {}) {
          if (String(lastMessage ?? "").trim() !== "") return answer(lastMessage);
          const events = jsonLines(stdout);
          const messages = events.filter((e) => e.type === "item.completed" && e.item?.type === "agent_message");
          if (messages.length > 0) return answer(messages.at(-1).item.text);
          const failed = events.findLast((e) => e.type === "error" || e.type === "turn.failed");
          if (failed) return { error: String(failed.message ?? failed.error?.message ?? "the run failed") };
          return { error: NO_ANSWER };
        },
      };
    case "opencode":
      return {
        args: ["run", "--format", "json", "--dir", cwd, ...(model ? ["-m", model] : [])],
        env: {
          PWD: cwd,
          // An allow-list, with the catch-all first (the last rule that matches
          // wins): reading and searching, nothing else. A denied tool is not
          // offered to the model at all, which covers whatever the owner's own
          // config adds (an MCP server's tools, a plugin's). deny, not ask:
          // headless, an ask ends the session there and then.
          OPENCODE_CONFIG_CONTENT: JSON.stringify({
            permission: { "*": "deny", read: "allow", grep: "allow", glob: "allow", list: "allow", external_directory: "deny" },
            lsp: false,
            formatter: false,
          }),
          OPENCODE_DISABLE_PROJECT_CONFIG: "1",
          OPENCODE_DISABLE_AUTOUPDATE: "1",
        },
        stdin: (prompt) => prompt,
        read(stdout) {
          const events = jsonLines(stdout);
          const texts = events.filter((e) => e.type === "text" && typeof e.part?.text === "string").map((e) => e.part.text);
          if (texts.length > 0) return answer(texts.join("\n"));
          const failed = events.findLast((e) => e.type === "error");
          if (failed) return { error: String(failed.error?.message ?? failed.error?.type ?? "the run failed") };
          return { error: NO_ANSWER };
        },
      };
    case "agy":
      return {
        args: [
          "--input-format=stream-json",
          "--output-format=stream-json",
          "--mode=plan",
          ...(model ? [`--model=${model}`] : []),
          "--disable-slash-commands",
          "-p=",
        ],
        env: {},
        stdin: (prompt) => `${JSON.stringify({ event: "user", message: { content: prompt } })}\n`,
        read(stdout) {
          const result = jsonLines(stdout).findLast((e) => e.event === "result")?.result;
          if (!result) return { error: NO_ANSWER };
          if (result.status && result.status !== "SUCCESS") return { error: String(result.error ?? result.response ?? result.status) };
          return answer(result.response);
        },
      };
    default:
      throw new Error(`unknown agent ${JSON.stringify(id)} (one of ${Object.keys(AGENTS).join(", ")})`);
  }
}

/** Runs a program to its end. Never throws: { code, stdout, stderr, timedOut? }. */
export function start({ file, args, cwd, env, input, timeoutMs }) {
  return new Promise((resolve) => {
    let stdout = "";
    let stderr = "";
    let timedOut = false;
    let child;
    try {
      child = spawn(file, args, { cwd, env, stdio: ["pipe", "pipe", "pipe"] });
    } catch (err) {
      resolve({ code: null, stdout, stderr: String(err.message ?? err) });
      return;
    }
    const timer = timeoutMs
      ? setTimeout(() => {
          timedOut = true;
          child.kill("SIGTERM");
          setTimeout(() => child.kill("SIGKILL"), 5000).unref();
        }, timeoutMs)
      : null;
    child.stdout.on("data", (chunk) => (stdout += chunk));
    child.stderr.on("data", (chunk) => (stderr += chunk));
    child.on("error", (err) => {
      clearTimeout(timer);
      resolve({ code: null, stdout, stderr: `${stderr}${err.message}` });
    });
    child.on("close", (code) => {
      clearTimeout(timer);
      resolve({ code, stdout, stderr, timedOut });
    });
    child.stdin.on("error", () => {});
    child.stdin.end(input ?? "");
  });
}

/** The full path of a program on PATH, or null. */
export async function which(bin, env = process.env) {
  for (const dir of String(env.PATH ?? "").split(delimiter)) {
    if (!dir) continue;
    const candidate = join(dir, bin);
    try {
      await access(candidate, constants.X_OK);
      return candidate;
    } catch {
      // Not here.
    }
  }
  return null;
}

async function versionOf(path) {
  const { code, stdout } = await start({ file: path, args: ["--version"], env: childEnv(), timeoutMs: 15_000 });
  return code === 0 ? stdout.trim().split(/\r?\n/)[0] : "";
}

/** The agent CLIs installed here: [{ id, label, path, version }], in AGENTS' order. */
export async function detectAgents({ which: find = which, version = versionOf } = {}) {
  const found = [];
  for (const [id, agent] of Object.entries(AGENTS)) {
    const path = await find(agent.bin);
    if (path) found.push({ id, label: agent.label, path, version: await version(path) });
  }
  return found;
}

const tail = (text, lines = 3) => String(text).trim().split(/\r?\n/).slice(-lines).join(" | ").slice(0, 400);

/**
 * Asks agent id one question, read-only, in cwd. Returns { ok: true, text }
 * or { ok: false, error }. path: the CLI's full path (found on PATH when
 * left out).
 */
export async function runAgent(id, { prompt, cwd, model, path, timeoutMs = 20 * 60_000, env = process.env, start: run = start }) {
  const file = path ?? (await which(AGENTS[id]?.bin ?? id, env));
  if (!file) return { ok: false, error: `${AGENTS[id]?.label ?? id} is not installed on this machine` };
  const outFile = join(cwd, ".last-message");
  const how = invocation(id, { cwd, model, outFile });
  const result = await run({
    file,
    args: how.args,
    cwd,
    env: { ...childEnv(env), ...how.env },
    input: how.stdin(prompt),
    timeoutMs,
  });
  if (result.timedOut) return { ok: false, error: "timed out" };
  let lastMessage = "";
  if (id === "codex") {
    lastMessage = await readFile(outFile, "utf8").catch(() => "");
    await rm(outFile, { force: true }).catch(() => {});
  }
  const read = how.read(result.stdout, { lastMessage });
  if (result.code !== 0) {
    const why = read.error && read.error !== NO_ANSWER ? read.error : tail(result.stderr) || tail(result.stdout) || "no output";
    return { ok: false, error: `exit ${result.code}: ${why}` };
  }
  return read.error ? { ok: false, error: read.error } : { ok: true, text: read.text };
}

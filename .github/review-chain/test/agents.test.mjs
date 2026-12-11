import assert from "node:assert/strict";
import { test } from "node:test";

import { AGENTS, childEnv, detectAgents, invocation, runAgent } from "../bot/agents.mjs";

const at = { cwd: "/tmp/review", outFile: "/tmp/review/.last-message" };

test("every agent is started read-only, with the prompt on stdin", () => {
  const claude = invocation("claude", { ...at, model: "claude-opus-5-5" });
  assert.equal(claude.args[0], "-p");
  assert.deepEqual(claude.args.slice(claude.args.indexOf("--permission-mode"), claude.args.indexOf("--permission-mode") + 2), ["--permission-mode", "default"]);
  assert.ok(claude.args.includes("--strict-mcp-config"), "the owner's MCP servers are not the review's business");
  assert.deepEqual(claude.args.slice(claude.args.indexOf("--setting-sources"), claude.args.indexOf("--setting-sources") + 2), ["--setting-sources", "user"]);
  assert.deepEqual(claude.args.slice(-2), ["--disallowedTools", "Edit,Write,MultiEdit,NotebookEdit,Bash,PowerShell,Monitor,WebFetch,WebSearch"]);
  assert.deepEqual(claude.args.slice(claude.args.indexOf("--model"), claude.args.indexOf("--model") + 2), ["--model", "claude-opus-5-5"]);
  assert.equal(claude.stdin("hello"), "hello");

  const codex = invocation("codex", at);
  assert.equal(codex.args[0], "exec");
  assert.deepEqual(codex.args.slice(codex.args.indexOf("-s"), codex.args.indexOf("-s") + 2), ["-s", "read-only"]);
  assert.deepEqual(codex.args.slice(codex.args.indexOf("-C"), codex.args.indexOf("-C") + 2), ["-C", "/tmp/review"]);
  assert.ok(codex.args.includes("approval_policy='never'"));
  assert.deepEqual(codex.args.slice(codex.args.indexOf("-o"), codex.args.indexOf("-o") + 2), ["-o", "/tmp/review/.last-message"]);
  assert.equal(codex.args.at(-1), "-", "the prompt is read from stdin");
  assert.ok(!codex.args.includes("-m"));

  const opencode = invocation("opencode", { ...at, model: "opencode/some-model" });
  assert.deepEqual(opencode.args, ["run", "--format", "json", "--dir", "/tmp/review", "-m", "opencode/some-model"]);
  const config = JSON.parse(opencode.env.OPENCODE_CONFIG_CONTENT);
  // An allow-list: whatever tool the machine adds later (an MCP server's, a new built-in) is denied too.
  assert.deepEqual(Object.entries(config.permission)[0], ["*", "deny"], "the catch-all comes first: the last rule that matches wins");
  assert.deepEqual(
    Object.entries(config.permission).filter(([, value]) => value === "allow").map(([tool]) => tool).sort(),
    ["glob", "grep", "list", "read"],
  );
  assert.equal(config.permission.external_directory, "deny");
  assert.equal(opencode.env.OPENCODE_DISABLE_PROJECT_CONFIG, "1");
  assert.equal(opencode.env.OPENCODE_DISABLE_AUTOUPDATE, "1");

  const agy = invocation("agy", at);
  assert.ok(agy.args.includes("--output-format=stream-json"));
  assert.ok(!agy.args.includes("--dangerously-skip-permissions"));
  assert.deepEqual(JSON.parse(agy.stdin("hello")), { event: "user", message: { content: "hello" } });

  assert.throws(() => invocation("gpt", at), /unknown agent/);
});

test("each agent's output is read for its last answer", () => {
  const claude = invocation("claude", at);
  assert.deepEqual(claude.read('{"type":"result","subtype":"success","is_error":false,"result":"DONE"}\n'), { text: "DONE" });
  assert.deepEqual(claude.read('{"type":"result","is_error":true,"result":"Not logged in"}'), { error: "Not logged in" });
  assert.deepEqual(claude.read("plain words"), { text: "plain words" });

  const codex = invocation("codex", at);
  assert.deepEqual(codex.read("", { lastMessage: "from the file\n" }), { text: "from the file" });
  const codexStream = [
    '{"type":"thread.started","thread_id":"t"}',
    '{"type":"item.completed","item":{"id":"item_0","type":"error","message":"a config warning"}}',
    '{"type":"item.completed","item":{"id":"item_1","type":"agent_message","text":"first"}}',
    '{"type":"item.completed","item":{"id":"item_2","type":"agent_message","text":"last"}}',
  ].join("\n");
  assert.deepEqual(codex.read(codexStream, {}), { text: "last" });
  assert.deepEqual(codex.read('{"type":"error","message":"model not found"}', {}), { error: "model not found" });

  const opencode = invocation("opencode", at);
  const openStream = [
    '{"type":"step_start","part":{"type":"step-start"}}',
    '{"type":"text","part":{"type":"text","text":"thinking aloud"}}',
    '{"type":"tool_use","part":{"type":"tool"}}',
    '{"type":"text","part":{"type":"text","text":"{\\"verdict\\":\\"pass\\"}"}}',
    '{"type":"step_finish","part":{"reason":"stop"}}',
  ].join("\n");
  assert.deepEqual(opencode.read(openStream), { text: 'thinking aloud\n{"verdict":"pass"}' });
  assert.deepEqual(opencode.read('{"type":"error","error":{"type":"provider.no-route","message":"Model unavailable: x"}}'), {
    error: "Model unavailable: x",
  });

  const agy = invocation("agy", at);
  assert.deepEqual(agy.read('{"event":"init"}\n{"event":"result","result":{"status":"SUCCESS","response":"DONE\\n"}}'), { text: "DONE" });
  assert.deepEqual(agy.read('{"event":"result","result":{"status":"ERROR","error":"quota"}}'), { error: "quota" });
  assert.deepEqual(agy.read(""), { error: "the agent printed no answer" });
});

test("the agent is not handed the caller's tokens or its parent's session", () => {
  const env = childEnv({
    PATH: "/bin",
    HOME: "/home/me",
    GH_TOKEN: "x",
    GITHUB_TOKEN: "x",
    gh_enterprise_token: "x",
    CLAUDECODE: "1",
    CLAUDE_CODE_SESSION_ID: "s",
    CODEX_THREAD_ID: "t",
    OPENCODE: "1",
    NODEVAS_RUN_ID: "r",
    ANTHROPIC_API_KEY: "kept: the agent's own sign-in",
    CLAUDE_CONFIG_DIR: "/profiles/a",
  });
  assert.deepEqual(Object.keys(env).sort(), ["ANTHROPIC_API_KEY", "CLAUDE_CONFIG_DIR", "HOME", "PATH"]);
});

test("detect lists the agent CLIs on this machine", async () => {
  const found = await detectAgents({
    which: async (bin) => (bin === "claude" || bin === "opencode" ? `/usr/local/bin/${bin}` : null),
    version: async (path) => (path.endsWith("claude") ? "2.1.341 (Claude Code)" : "1.18.20"),
  });
  assert.deepEqual(found, [
    { id: "claude", label: AGENTS.claude.label, path: "/usr/local/bin/claude", version: "2.1.341 (Claude Code)" },
    { id: "opencode", label: AGENTS.opencode.label, path: "/usr/local/bin/opencode", version: "1.18.20" },
  ]);
});

test("runAgent starts the CLI, feeds the prompt and returns the answer", async () => {
  const seen = {};
  const result = await runAgent("claude", {
    prompt: "review this",
    cwd: "/tmp/review",
    path: "/usr/local/bin/claude",
    timeoutMs: 1000,
    env: { PATH: "/bin", GH_TOKEN: "x" },
    start: async ({ file, args, cwd, env, input, timeoutMs }) => {
      Object.assign(seen, { file, args, cwd, env, input, timeoutMs });
      return { code: 0, stdout: '{"type":"result","is_error":false,"result":"fine"}', stderr: "" };
    },
  });
  assert.deepEqual(result, { ok: true, text: "fine" });
  assert.equal(seen.file, "/usr/local/bin/claude");
  assert.equal(seen.cwd, "/tmp/review");
  assert.equal(seen.input, "review this");
  assert.equal(seen.env.GH_TOKEN, undefined);

  const failed = await runAgent("claude", {
    prompt: "x",
    cwd: "/tmp/review",
    path: "/usr/local/bin/claude",
    start: async () => ({ code: 1, stdout: "", stderr: "boom\nlast line" }),
  });
  assert.equal(failed.ok, false);
  assert.match(failed.error, /exit 1/);
  assert.match(failed.error, /last line/);

  const slow = await runAgent("claude", {
    prompt: "x",
    cwd: "/tmp/review",
    path: "/usr/local/bin/claude",
    start: async () => ({ code: null, stdout: "", stderr: "", timedOut: true }),
  });
  assert.deepEqual(slow, { ok: false, error: "timed out" });
});

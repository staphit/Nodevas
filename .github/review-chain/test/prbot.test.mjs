import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, statSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

import { minutes, parseArgs, pullNumber } from "../bot/prbot.mjs";

const prbot = join(dirname(fileURLToPath(import.meta.url)), "..", "bot", "prbot.mjs");
const run = (args, options = {}) => execFileSync(process.execPath, [prbot, ...args], { encoding: "utf8", stdio: ["ignore", "pipe", "pipe"], ...options });

test("flags that take a value take the next word, or what follows the equals sign", () => {
  assert.deepEqual(parseArgs(["7", "--agent", "codex", "--model=gpt-x", "--dry-run"], ["agent", "model"]), {
    flags: { agent: "codex", model: "gpt-x", "dry-run": true },
    words: ["7"],
  });
  assert.deepEqual(parseArgs(["--cwd", "/a b", "--", "--why", "is", "this"], ["cwd"]), { flags: { cwd: "/a b" }, words: ["--why", "is", "this"] });
  assert.throws(() => parseArgs(["--agent"], ["agent"]), /--agent needs a value/);
});

test("a pull request is named by its number", () => {
  assert.equal(pullNumber("14"), 14);
  assert.equal(pullNumber("#14"), 14);
  for (const bad of [undefined, "", "abc", "0", "-3", "1.5", "14; rm -rf /"]) assert.throws(() => pullNumber(bad), /by its number/);
});

test("a time limit is a whole number of minutes, within reason", () => {
  assert.equal(minutes(undefined), undefined);
  assert.equal(minutes("45"), 45);
  for (const bad of ["0", "-5", "1.5", "abc", "999", ""]) assert.throws(() => minutes(bad), /--timeout/);
});

test("help lists every command, and an unknown one is an error", () => {
  const help = run(["help"]);
  for (const command of ["status", "plan", "review", "approve", "sweep", "agents", "ask", "install"]) assert.match(help, new RegExp(`^  ${command}\\b`, "m"));
  assert.throws(() => run(["frobnicate"]), /unknown command/);
});

test("install copies the bot and writes a launcher that runs it", (t) => {
  const root = mkdtempSync(join(tmpdir(), "review-chain-install-"));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  const dir = join(root, "share", "prbot");
  const bin = join(root, "bin");
  run(["install", "--dir", dir, "--bin", bin]);
  for (const part of ["bot/prbot.mjs", "bot/prompt.md", "bot/agents.mjs", "lib/classify.mjs", "ci.mjs"]) assert.ok(existsSync(join(dir, part)), part);
  assert.equal(existsSync(join(dir, "test")), false);
  const launcher = join(bin, "prbot");
  assert.ok(statSync(launcher).mode & 0o100, "the launcher can be run");
  assert.match(readFileSync(launcher, "utf8"), /^#!\/bin\/sh\n/);
  assert.match(execFileSync(launcher, ["help"], { encoding: "utf8" }), /^prbot: review pull requests/);
  // Installing again replaces the copy.
  run(["install", "--dir", dir, "--bin", bin]);
  assert.ok(existsSync(join(dir, "bot", "prbot.mjs")));
});

test("install deletes nothing that is not its own", (t) => {
  const root = mkdtempSync(join(tmpdir(), "review-chain-install-"));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  // A folder that holds something else (a mistyped --dir, a home folder) is refused, untouched.
  const other = join(root, "documents");
  mkdirSync(other);
  writeFileSync(join(other, "thesis.txt"), "years of work\n");
  assert.throws(() => run(["install", "--dir", other, "--bin", join(root, "bin")]), /not a prbot install/);
  assert.equal(readFileSync(join(other, "thesis.txt"), "utf8"), "years of work\n");
  assert.equal(existsSync(join(other, "bot")), false);
  // A reinstall replaces the bot's own parts and leaves the rest of its folder alone.
  const dir = join(root, "prbot");
  run(["install", "--dir", dir, "--bin", join(root, "bin")]);
  writeFileSync(join(dir, "notes.txt"), "mine\n");
  writeFileSync(join(dir, "bot", "stale.mjs"), "// from an older version\n");
  run(["install", "--dir", dir, "--bin", join(root, "bin")]);
  assert.equal(readFileSync(join(dir, "notes.txt"), "utf8"), "mine\n");
  assert.equal(existsSync(join(dir, "bot", "stale.mjs")), false);
});

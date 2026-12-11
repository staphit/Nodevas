import assert from "node:assert/strict";
import { existsSync, readFileSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

// pull_request_target hands a fork's pull request a token that can write.
// That is safe only while the workflow never checks out or runs what the
// pull request brings, and never pastes its text into a shell.

const here = dirname(fileURLToPath(import.meta.url));
const path = resolve(here, "..", "..", "workflows", "review-chain.yml");
const present = existsSync(path);
const text = present ? readFileSync(path, "utf8") : "";
const lines = text.split(/\r?\n/);
const code = (line) => line.replace(/(^|\s)#.*$/, "");
const indent = (line) => line.length - line.trimStart().length;

/** The lines nested under the line at i, that line included. */
function block(i) {
  let end = i + 1;
  while (end < lines.length && (code(lines[end]).trim() === "" || indent(lines[end]) > indent(lines[i]))) end += 1;
  return lines.slice(i, end);
}

/** The job named name, as text. */
function job(name) {
  const start = lines.findIndex((line) => new RegExp(`^ {2}${name}:\\s*$`).test(code(line)));
  assert.notEqual(start, -1, `job ${name} not found`);
  return block(start).join("\n");
}

test("the chain's workflow runs from the default branch", { skip: !present }, () => {
  assert.match(text, /^\s+pull_request_target:/m);
  assert.doesNotMatch(text, /^\s+pull_request:/m, "pull_request would run the pull request's own copy of the workflow");
});

test("every checkout is the default branch's, and keeps no token", { skip: !present }, () => {
  const checkouts = lines.map((line, i) => (/^\s*(- )?uses:\s*actions\/checkout@/.test(code(line)) ? i : -1)).filter((i) => i !== -1);
  assert.ok(checkouts.length > 0);
  for (const i of checkouts) {
    let step = i;
    while (step > 0 && !code(lines[step]).trimStart().startsWith("- ")) step -= 1;
    const body = block(step).join("\n");
    assert.match(body, /ref:\s*\$\{\{\s*github\.event\.repository\.default_branch\s*\}\}/, `checkout at line ${i + 1}`);
    assert.match(body, /persist-credentials:\s*false/, `checkout at line ${i + 1}`);
  }
  // Nothing names the pull request's branch or commit as something to fetch or run.
  assert.doesNotMatch(text.replace(/^concurrency:[\s\S]*?^jobs:/m, "jobs:"), /head\.(sha|ref)|head_ref|refs\/pull/);
});

test("no expression is pasted into a script", { skip: !present }, () => {
  lines.forEach((line, i) => {
    if (!/^\s*(- )?run:/.test(code(line))) return;
    for (const scriptLine of block(i)) {
      assert.ok(!scriptLine.includes("${{"), `line ${i + 1}: an expression inside a run step: pass it through env instead`);
    }
  });
});

test("the job that reads the change cannot write, and the job that writes runs no code", { skip: !present }, () => {
  const decide = job("decide");
  assert.doesNotMatch(decide, /:\s*write\b/);
  assert.match(decide, /node \.github\/review-chain\/ci\.mjs/);
  const publish = job("publish");
  assert.match(publish, /statuses:\s*write/);
  assert.doesNotMatch(publish, /^\s*(- )?uses:/m, "the writing job uses no action and checks nothing out");
  assert.doesNotMatch(publish, /(^|[\s;&|(])(npm|npx|node|go)\s/m);
  assert.match(text, /^permissions:\s*\{\}\s*$/m, "no job inherits a token that can write");
});

test("every action is pinned to a commit", { skip: !present }, () => {
  for (const line of lines) {
    const uses = /^\s*(?:- )?uses:\s*(\S+)/.exec(code(line));
    if (uses) assert.match(uses[1], /@[0-9a-f]{40}$/, uses[1]);
  }
});

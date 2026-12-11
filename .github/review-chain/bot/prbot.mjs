#!/usr/bin/env node
// prbot: the review chain's bot, and one command for the agent CLIs on this
// machine. Run it inside a checkout of the repository it should work on.

import { existsSync, realpathSync } from "node:fs";
import { chmod, cp, mkdir, readFile, readdir, rm, writeFile } from "node:fs/promises";
import { homedir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

import { classify } from "../lib/classify.mjs";
import { renderPlan, splitPlan } from "../lib/plan.mjs";
import { parsePolicy } from "../lib/policy.mjs";
import { AGENTS, detectAgents, runAgent } from "./agents.mjs";
import { approve, judge, loadPolicy, reviewPull, statusRows, sweep } from "./core.mjs";
import { realHost } from "./host.mjs";

const here = dirname(fileURLToPath(import.meta.url));

const HELP = `prbot: review pull requests with the agent CLIs on this machine

Usage: prbot <command> [options]     (inside a checkout of the repository)

  status                     Open pull requests: risk, AI review, what each waits on
  plan [--pr <n>] [--base <ref>] [--policy <file>] [--json]
                             How this branch (or a pull request) could be cut into a
                             stack, so the owner reads only the layers that need a person
  review <n> [--agent <id>] [--model <id>] [--timeout <minutes>] [--dry-run] [--force]
                             Have an agent review a pull request, read-only, and report
                             on its head commit (a comment and a commit status)
  approve <n> [--revoke]     Record the owner's approval of the head commit, or take it back
  sweep [--dry-run]          Review what has no review yet, then merge what needs nobody
                             (merges only when the policy's mode is "enforce")
  agents                     The agent CLIs installed on this machine
  ask [--agent <id>] [--model <id>] [--cwd <dir>] <question>
                             One read-only question to an agent, in a folder
  install [--dir <folder>] [--bin <folder>]
                             Install this bot as the command "prbot"

Agents: ${Object.keys(AGENTS).join(", ")}. Rules: .github/review-chain/policy.json on the default branch.`;

/** Splits argv into flags ({ name: value | true }) and the words that are not flags. */
export function parseArgs(argv, valued = []) {
  const flags = {};
  const words = [];
  for (let i = 0; i < argv.length; i += 1) {
    const arg = argv[i];
    if (arg === "--") {
      words.push(...argv.slice(i + 1));
      break;
    }
    if (!arg.startsWith("--")) {
      words.push(arg);
      continue;
    }
    const [name, inline] = arg.slice(2).split(/=(.*)/s);
    if (!valued.includes(name)) {
      flags[name] = true;
    } else if (inline !== undefined) {
      flags[name] = inline;
    } else {
      i += 1;
      if (i >= argv.length) throw new Error(`--${name} needs a value`);
      flags[name] = argv[i];
    }
  }
  return { flags, words };
}

export function pullNumber(word) {
  const text = String(word ?? "").replace(/^#/, "");
  if (!/^[1-9][0-9]*$/.test(text)) throw new Error("name a pull request by its number");
  return Number(text);
}

/** --timeout's value in minutes, or undefined when it was not given. */
export function minutes(word) {
  if (word === undefined) return undefined;
  const text = String(word);
  if (!/^[1-9][0-9]{0,2}$/.test(text) || Number(text) > 240) throw new Error("--timeout takes a whole number of minutes, 1 to 240");
  return Number(text);
}

const pad = (text, width) => String(text).padEnd(width);
const n = (value) => Number(value).toLocaleString("en-US");
const cut = (text, max) => (String(text).length > max ? `${String(text).slice(0, max - 1)}…` : String(text));

async function readStdin() {
  let text = "";
  for await (const chunk of process.stdin) text += chunk;
  return text;
}

const commands = {
  async status(host) {
    const { mode, own, rows } = await statusRows(host);
    const repo = await host.repo();
    console.log(`${repo.nameWithOwner}: ${own ? `${mode} mode` : "no policy on the default branch (the fallback rules, observe only)"}`);
    if (mode === "observe") console.log("Nothing merges on its own; each line says what the chain would do.");
    if (rows.length === 0) {
      console.log("\nNo open pull requests.");
      return;
    }
    console.log(`\n${pad("PR", 6)}${pad("risk", 10)}${pad("lines", 9)}${pad("AI review", 11)}${pad("checks", 9)}${pad("waits on", 22)}title`);
    for (const row of rows) {
      const waits = { nobody: "nobody", review: "the AI review", owner: "the owner", author: "the author", stack: "the stack below it" }[row.waitingOn];
      console.log(
        `${pad(`#${row.number}`, 6)}${pad(row.tier, 10)}${pad(n(row.lines), 9)}${pad(row.review, 11)}${pad(row.checks, 9)}${pad(waits, 22)}${cut(row.title, 60)}${
          row.draft ? " (draft)" : ""
        }`,
      );
      console.log(`${pad("", 6)}${row.decision}${row.reviewNote ? `  [${row.reviewNote}]` : ""}`);
    }
  },

  async plan(host, { flags }) {
    const loaded = await loadPolicy(host);
    const { repo } = loaded;
    // --policy tries a rules file before it is merged. Only the default branch's copy ever judges a pull request.
    const policy = flags.policy ? parsePolicy(await readFile(resolve(flags.policy), "utf8")) : loaded.policy;
    const rules = flags.policy
      ? `Rules: ${flags.policy}, a local copy. Pull requests are judged by the default branch's.`
      : loaded.own
        ? ""
        : `Rules: none on ${repo.defaultBranch} yet, so the fallback (docs and tests are low risk). Try a file with --policy <file>.`;
    let files;
    let what;
    if (flags.pr) {
      const number = pullNumber(flags.pr);
      files = (await host.api.files(number)).map((f) => ({
        path: f.filename,
        previousPath: f.previous_filename,
        status: f.status,
        additions: f.additions,
        deletions: f.deletions,
      }));
      what = `#${number}`;
    } else {
      const base = flags.base ?? `origin/${repo.defaultBranch}`;
      files = await host.localChanges(base);
      what = `this branch against ${base}`;
    }
    if (files.length === 0) {
      console.log(`No committed changes in ${what}.`);
      return;
    }
    // A plan is for the owner's own work: who wrote it is not what is being asked.
    const classification = classify({ files, pr: { author: policy.owners[0], isFork: false } }, policy);
    const plan = splitPlan(classification, policy);
    if (flags.json) {
      console.log(JSON.stringify({ tier: classification.tier, ...plan }, null, 2));
      return;
    }
    if (rules) console.log(rules);
    console.log(`${what}: ${n(classification.stats.files)} files, ${n(classification.stats.lines)} changed lines; as one pull request it is ${classification.tier} risk.\n`);
    console.log(renderPlan(plan, { base: repo.defaultBranch }));
  },

  async review(host, { flags, words }) {
    const number = pullNumber(words[0]);
    await host.repo();
    const result = await reviewPull(host, number, {
      agent: flags.agent,
      model: flags.model,
      timeoutMinutes: minutes(flags.timeout),
      dryRun: flags["dry-run"] === true,
      force: flags.force === true,
    });
    if (result.skipped) {
      console.log(`#${number} was not reviewed: ${result.skipped}.`);
      return;
    }
    console.log(`#${number}: ${result.state} (${result.status.description})`);
    if (flags["dry-run"]) console.log(`\nNothing was posted. The comment would be:\n\n${result.comment}`);
    else console.log(`Reported on commit ${result.sha.slice(0, 7)}: a comment and the status ${result.status.context}.`);
    if (result.state !== "pass") process.exitCode = 2;
  },

  async approve(host, { flags, words }) {
    const number = pullNumber(words[0]);
    await host.repo();
    if (flags.revoke) {
      const done = await approve(host, number, { revoke: true });
      console.log(`Withdrew the approval of commit ${done.sha.slice(0, 7)} of #${number}.`);
      return;
    }
    const { plan } = await judge(host, number);
    if (plan?.detail) {
      console.log(`#${number}: ${plan.tier} risk, ${n(plan.detail.stats.lines)} changed lines. AI review: ${plan.detail.review.state}${plan.detail.review.summary ? ` (${plan.detail.review.summary})` : ""}.`);
      for (const reason of plan.detail.reasons.slice(0, 5)) console.log(`  - ${reason}`);
    }
    const done = await approve(host, number);
    console.log(`Approved commit ${done.sha.slice(0, 7)} of #${number}. A later push needs a new approval.`);
  },

  async sweep(host, { flags }) {
    await host.repo();
    const rows = await sweep(host, { dryRun: flags["dry-run"] === true });
    if (rows.length === 0) console.log("No open pull requests.");
    for (const row of rows) {
      console.log(`#${row.number} ${cut(row.title, 50)}: ${[row.tier && `${row.tier} risk`, row.reviewed && `AI review ${row.reviewed}`, row.note].filter(Boolean).join("; ")}`);
    }
    if (rows.some((row) => row.note.startsWith("error:"))) process.exitCode = 1;
  },

  async agents() {
    const found = await detectAgents();
    if (found.length === 0) console.log("No agent CLI found on PATH.");
    for (const agent of found) console.log(`${pad(agent.id, 10)}${pad(agent.label, 14)}${pad(agent.version, 28)}${agent.path}`);
  },

  async ask(_host, { flags, words }) {
    const question = words.length > 0 ? words.join(" ") : await readStdin();
    if (question.trim() === "") throw new Error("ask what? Give the question as words, or on stdin");
    const installed = (await detectAgents()).map((agent) => agent.id);
    const id = flags.agent ?? installed[0];
    if (!id) throw new Error("no agent CLI found on PATH");
    const result = await runAgent(id, { prompt: question, cwd: resolve(flags.cwd ?? process.cwd()), model: flags.model });
    if (!result.ok) throw new Error(`${AGENTS[id]?.label ?? id}: ${result.error}`);
    console.log(result.text);
  },

  async install(_host, { flags }) {
    const dir = resolve(flags.dir ?? join(homedir(), ".local", "share", "prbot"));
    const bin = resolve(flags.bin ?? join(homedir(), ".local", "bin"));
    const source = resolve(here, "..");
    if (dir === source) throw new Error("that is the folder this copy runs from");
    // Only an empty folder or an earlier install is written to, and only the
    // bot's own parts are replaced: a mistyped --dir must not cost anybody their files.
    const parts = ["lib", "bot", "ci.mjs"];
    const there = await readdir(dir).catch(() => []);
    if (there.length > 0 && !existsSync(join(dir, "bot", "prbot.mjs"))) {
      throw new Error(`${dir} holds other files and is not a prbot install: name an empty folder`);
    }
    await mkdir(dir, { recursive: true });
    for (const part of parts) {
      await rm(join(dir, part), { recursive: true, force: true });
      await cp(join(source, part), join(dir, part), { recursive: true });
    }
    await mkdir(bin, { recursive: true });
    const launcher = join(bin, "prbot");
    const quoted = `'${join(dir, "bot", "prbot.mjs").replaceAll("'", `'\\''`)}'`;
    await writeFile(launcher, `#!/bin/sh\nexec node ${quoted} "$@"\n`);
    await chmod(launcher, 0o755);
    console.log(`Installed in ${dir}\nCommand:   ${launcher}`);
  },
};

export async function main(argv) {
  const [name, ...rest] = argv;
  if (!name || name === "help" || name === "--help" || name === "-h") {
    console.log(HELP);
    return;
  }
  const command = commands[name];
  if (!command) throw new Error(`unknown command ${JSON.stringify(name)}. Run prbot help`);
  const args = parseArgs(rest, ["agent", "model", "timeout", "cwd", "pr", "base", "policy", "dir", "bin"]);
  await command(realHost(), args);
}

// Compared as real paths: under a symlinked folder (macOS's /var, a linked
// install) the two spell the same file differently.
const sameFile = (a, b) => {
  try {
    return realpathSync(a) === realpathSync(b);
  } catch {
    return false;
  }
};
if (process.argv[1] && sameFile(process.argv[1], fileURLToPath(import.meta.url))) {
  main(process.argv.slice(2)).catch((err) => {
    console.error(`prbot: ${err.message}`);
    process.exit(1);
  });
}

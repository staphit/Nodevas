import assert from "node:assert/strict";
import { test } from "node:test";

import { approve, judge, reviewPull, statusRows, sweep } from "../bot/core.mjs";
import { AI_REVIEW_CONTEXT, APPROVAL_CONTEXT, GATE_CONTEXT } from "../ci.mjs";
import { REVIEW_MARKER } from "../bot/review.mjs";

const SHA = "a".repeat(40);
const policyText = (mode = "enforce") =>
  JSON.stringify({
    version: 1,
    mode,
    owners: ["owner"],
    human: [{ name: "sign-in", paths: ["internal/auth/**"] }],
    low: [{ name: "docs", paths: ["docs/**"], deletable: true }],
    review: { agents: ["claude", "codex"] },
  });
const pull = (extra = {}) => ({
  number: 7,
  title: "Update the guide",
  body: "🤖 Generated with [Claude Code](https://claude.com/claude-code)",
  state: "open",
  draft: false,
  changed_files: 1,
  user: { login: "owner" },
  head: { sha: SHA, ref: "feat/x", repo: { full_name: "owner/repo" } },
  base: { ref: "main", repo: { full_name: "owner/repo" } },
  labels: [],
  ...extra,
});
const doc = { filename: "docs/a.md", status: "modified", additions: 3, deletions: 1 };
const code = { filename: "internal/engine/a.go", status: "modified", additions: 3, deletions: 1 };
const pass = JSON.stringify({ verdict: "pass", risk: "as_classified", summary: "Docs only.", findings: [] });
const actionsGate = { context: GATE_CONTEXT, state: "success", description: "No person needed", creator: { login: "github-actions[bot]" } };

/** A repository, a machine and GitHub, all in memory. */
function world({ pr = pull(), files = [doc], statuses = [], mode = "enforce", policy = true, answer = pass, checks = { state: "success" } } = {}) {
  const w = {
    pr,
    statuses: [...statuses],
    posted: [],
    comments: [],
    merged: [],
    asked: [],
    cleaned: 0,
    answer,
    checks,
    afterAgent: () => {},
  };
  w.host = {
    repo: async () => ({ nameWithOwner: "owner/repo", owner: "owner", defaultBranch: "main" }),
    viewer: async () => "owner",
    fileAtDefault: async (path) => (path.endsWith("policy.json") ? (policy ? policyText(mode) : null) : path === "REVIEW.md" ? "Every UI string is in i18n.ts." : null),
    promptTemplate: async () => "Review #{{number}} at {{tier}} risk.\n{{rules}}",
    api: {
      pull: async () => w.pr,
      files: async () => files,
      statuses: async () => w.statuses,
      comments: async () => [],
      openPullsByHead: async () => [],
      pullsForCommit: async () => [w.pr],
    },
    openPulls: async () => [w.pr],
    commitMessages: async () => [],
    installedAgents: async () => ["claude", "codex"],
    workspace: async () => ({ dir: "/tmp/ws", truncatedAt: 0, cleanup: async () => (w.cleaned += 1) }),
    runAgent: async (id, options) => {
      w.asked.push({ id, ...options });
      w.afterAgent();
      return typeof w.answer === "string" ? { ok: true, text: w.answer } : w.answer;
    },
    postStatus: async (sha, status) => {
      w.posted.push({ sha, ...status });
      w.statuses.unshift({ ...status, creator: { login: "owner" } });
    },
    upsertComment: async (number, marker, body) => w.comments.push({ number, marker, body }),
    checks: async () => w.checks,
    merge: async (number, sha) => w.merged.push({ number, sha }),
  };
  return w;
}

test("a review asks another agent than the author's, then reports on the commit", async () => {
  const w = world();
  const result = await reviewPull(w.host, 7);
  assert.equal(result.state, "pass");
  assert.equal(result.agent, "codex", "Claude wrote it, so Codex reads it");
  assert.equal(w.asked[0].cwd, "/tmp/ws");
  // The agent is told what counts as an answer, so one that stops short can be asked again.
  assert.equal(w.asked[0].accept(pass), true);
  assert.equal(w.asked[0].accept("## Objective\nReview the change."), false);
  assert.match(w.asked[0].nudge, /JSON/);
  assert.match(w.asked[0].prompt, /Review #7 at low risk\./);
  assert.match(w.asked[0].prompt, /Every UI string is in i18n\.ts\./);
  assert.deepEqual(w.posted, [{ sha: SHA, context: AI_REVIEW_CONTEXT, state: "success", description: "codex: no findings" }]);
  assert.equal(w.comments.length, 1);
  assert.equal(w.comments[0].marker, REVIEW_MARKER);
  assert.match(w.comments[0].body, /AI review: passed · Codex/);
  assert.equal(w.cleaned, 1);
});

test("findings fail the review; an agent that never answers is an error, not a pass", async () => {
  const finding = JSON.stringify({ verdict: "pass", findings: [{ severity: "important", file: "docs/a.md", line: 2, title: "Wrong command", detail: "d" }] });
  const failed = world({ answer: finding });
  assert.equal((await reviewPull(failed.host, 7)).state, "fail");
  assert.deepEqual([failed.posted[0].state, failed.posted[0].description], ["failure", "codex: 1 important"]);

  const silent = world({ answer: { ok: false, error: "timed out" } });
  assert.equal((await reviewPull(silent.host, 7)).state, "fail");
  assert.deepEqual([silent.posted[0].state, silent.posted[0].description], ["error", "codex: no review: timed out"]);
  assert.equal(silent.cleaned, 1);
});

test("a dry run writes nothing", async () => {
  const w = world();
  const result = await reviewPull(w.host, 7, { dryRun: true });
  assert.equal(result.state, "pass");
  assert.match(result.comment, /AI review: passed/);
  assert.deepEqual([w.posted, w.comments], [[], []]);
});

test("a pull request that moved on while it was read gets no report", async () => {
  const w = world();
  w.afterAgent = () => (w.pr = pull({ head: { sha: "b".repeat(40), ref: "feat/x", repo: { full_name: "owner/repo" } } }));
  const result = await reviewPull(w.host, 7);
  assert.match(result.skipped, /moved on/);
  assert.deepEqual([w.posted, w.comments], [[], []]);
});

test("drafts, reviewed commits and outsiders' changes are not reviewed unasked", async () => {
  assert.match((await reviewPull(world({ pr: pull({ draft: true }) }).host, 7)).skipped, /draft/);
  const done = world({ statuses: [{ context: AI_REVIEW_CONTEXT, state: "success", description: "x", creator: { login: "owner" } }] });
  assert.match((await reviewPull(done.host, 7)).skipped, /already reviewed/);
  assert.equal((await reviewPull(done.host, 7, { force: true })).state, "pass");

  const fork = world({ pr: pull({ head: { sha: SHA, ref: "x", repo: { full_name: "mallory/repo" } } }) });
  assert.match((await reviewPull(fork.host, 7)).skipped, /outside/);
  assert.equal(fork.asked.length, 0, "a stranger's files are not handed to an agent unasked");
  const stranger = world({ pr: pull({ user: { login: "someone" } }) });
  assert.match((await reviewPull(stranger.host, 7)).skipped, /outside/);
  assert.equal((await reviewPull(world({ pr: pull({ state: "closed" }) }).host, 7)).skipped, "it is not open");
});

test("the caller can name the agent and the model", async () => {
  const w = world();
  const result = await reviewPull(w.host, 7, { agent: "claude", model: "claude-opus-5-5" });
  assert.equal(result.agent, "claude");
  assert.equal(w.asked[0].model, "claude-opus-5-5");
  assert.equal(w.asked[0].timeoutMs, 20 * 60_000, "the policy's limit, unless the caller gives one");
  const slow = world();
  await reviewPull(slow.host, 7, { timeoutMinutes: 45 });
  assert.equal(slow.asked[0].timeoutMs, 45 * 60_000);
  assert.match(w.comments[0].body, /same agent/i);
});

test("observe mode reviews and merges nothing", async () => {
  const w = world({ mode: "observe", statuses: [actionsGate] });
  const rows = await sweep(w.host);
  assert.equal(rows[0].reviewed, "pass");
  assert.equal(rows[0].merged, false);
  assert.match(rows[0].note, /observe/);
  assert.deepEqual(w.merged, []);
});

test("enforce mode merges a low-risk change once the review, the gate and the checks all agree", async () => {
  const w = world({ statuses: [actionsGate] });
  const rows = await sweep(w.host);
  assert.equal(rows[0].merged, true);
  assert.deepEqual(w.merged, [{ number: 7, sha: SHA }]);
});

test("nothing merges on the bot's word alone", async () => {
  // No gate from the workflow.
  const noGate = world();
  assert.match((await sweep(noGate.host))[0].note, /workflow's gate/);
  // A gate somebody else posted.
  const forged = world({ statuses: [{ ...actionsGate, creator: { login: "owner" } }] });
  assert.match((await sweep(forged.host))[0].note, /workflow's gate/);
  // An observing gate left over from before the policy enforced.
  const stale = world({ statuses: [{ ...actionsGate, description: "(observe) Would pass: no person needed" }] });
  assert.match((await sweep(stale.host))[0].note, /workflow's gate/);
  // Checks still running, or red.
  const running = world({ statuses: [actionsGate], checks: { state: "pending", detail: "Go" } });
  assert.match((await sweep(running.host))[0].note, /checks/);
  // Ordinary code: the owner's.
  const ordinary = world({ files: [code], statuses: [actionsGate] });
  assert.match((await sweep(ordinary.host))[0].note, /owner/);
  // A layer of a stack.
  const stacked = world({ pr: pull({ base: { ref: "feat/base", repo: { full_name: "owner/repo" } } }), statuses: [actionsGate] });
  assert.match((await sweep(stacked.host))[0].note, /stack/);
  // A repository with no policy of its own.
  const none = world({ policy: false, statuses: [actionsGate] });
  assert.match((await sweep(none.host))[0].note, /observe/);
  for (const w of [noGate, forged, stale, running, ordinary, stacked, none]) assert.deepEqual(w.merged, []);
});

test("a dry sweep says what it would do", async () => {
  const w = world({ statuses: [actionsGate] });
  const rows = await sweep(w.host, { dryRun: true });
  assert.match(rows[0].note, /would review/);
  assert.deepEqual([w.asked, w.posted, w.merged], [[], [], []]);
});

test("the owner's approval is a status on the commit they looked at", async () => {
  const w = world({ files: [code] });
  const result = await approve(w.host, 7);
  assert.equal(result.sha, SHA);
  assert.deepEqual(w.posted, [{ sha: SHA, context: APPROVAL_CONTEXT, state: "success", description: "Approved by owner" }]);
  assert.equal((await judge(w.host, 7)).plan.merge, true);

  // Taking it back is a newer status on the same commit.
  await approve(w.host, 7, { revoke: true });
  assert.deepEqual(w.posted.at(-1), { sha: SHA, context: APPROVAL_CONTEXT, state: "failure", description: "Approval withdrawn by owner" });
  assert.equal((await judge(w.host, 7)).plan.merge, false);

  const other = world({ files: [code] });
  other.host.viewer = async () => "someone";
  await assert.rejects(() => approve(other.host, 7), /not one of the owners/);
  assert.deepEqual(other.posted, []);
});

test("status lists every open pull request with what it waits on", async () => {
  const w = world({ files: [code] });
  const { mode, rows } = await statusRows(w.host);
  assert.equal(mode, "enforce");
  assert.deepEqual(
    rows.map((r) => [r.number, r.tier, r.review, r.waitingOn, r.checks]),
    [[7, "standard", "none", "owner", "success"]],
  );
  assert.match(rows[0].decision, /Needs the owner/);
});

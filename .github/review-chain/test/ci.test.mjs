import assert from "node:assert/strict";
import { test } from "node:test";

import { AI_REVIEW_CONTEXT, APPROVAL_CONTEXT, GATE_CONTEXT, decide } from "../ci.mjs";
import { MARKER } from "../lib/render.mjs";

const policyText = (mode = "enforce") =>
  JSON.stringify({
    version: 1,
    mode,
    owners: ["owner"],
    human: [{ name: "sign-in", paths: ["internal/auth/**"] }],
    low: [{ name: "docs", paths: ["docs/**"], deletable: true }],
  });

const SHA = "a".repeat(40);
const pull = (extra = {}) => ({
  number: 7,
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
const status = (context, state, login = "owner", description = "") => ({ context, state, description, creator: { login } });

function fake({ pr = pull(), files = [doc], statuses = [], comments = [], byHead = [], forCommit = [pr] } = {}) {
  const calls = [];
  const api = {
    pull: async (n) => (calls.push(`pull ${n}`), pr),
    files: async () => files,
    statuses: async () => statuses,
    comments: async () => comments,
    openPullsByHead: async (head) => (calls.push(`byHead ${head}`), byHead),
    pullsForCommit: async () => forCommit,
  };
  return { api, calls };
}

const run = (world, { eventName = "pull_request_target", event, mode } = {}) =>
  decide({
    eventName,
    event: event ?? { action: "opened", pull_request: { number: 7 } },
    repo: "owner/repo",
    defaultBranch: "main",
    policyText: policyText(mode),
    api: world.api,
  });

const gateOf = (plan) => plan.statuses.find((s) => s.context === GATE_CONTEXT);

test("a low-risk change waits for the AI review, then needs nobody", async () => {
  const waiting = await run(fake());
  assert.equal(waiting.pr, 7);
  assert.equal(waiting.sha, SHA);
  assert.equal(gateOf(waiting).state, "pending");
  assert.deepEqual(waiting.labels, { add: ["risk: low"], remove: [] });
  assert.ok(waiting.comment.body.startsWith(MARKER));
  assert.equal(waiting.comment.id, null);

  const passed = await run(fake({ statuses: [status(AI_REVIEW_CONTEXT, "success", "owner", "claude: no findings")] }));
  assert.equal(gateOf(passed).state, "success");
  assert.match(gateOf(passed).description, /No person needed/);
  assert.equal(passed.merge, true);
});

test("only the newest AI review of an owner counts", async () => {
  const forged = await run(fake({ statuses: [status(AI_REVIEW_CONTEXT, "success", "mallory")] }));
  assert.equal(gateOf(forged).state, "pending");
  // GitHub lists a commit's statuses newest first.
  const newerFails = await run(
    fake({ statuses: [status(AI_REVIEW_CONTEXT, "failure", "owner", "claude: 1 important"), status(AI_REVIEW_CONTEXT, "success")] }),
  );
  assert.equal(gateOf(newerFails).state, "failure");
  assert.match(gateOf(newerFails).description, /1 important/);
  const running = await run(fake({ statuses: [status(AI_REVIEW_CONTEXT, "pending"), status(AI_REVIEW_CONTEXT, "success")] }));
  assert.equal(gateOf(running).state, "pending");
});

test("ordinary code waits for the owner until the owner approves this commit", async () => {
  const waiting = await run(fake({ files: [code], statuses: [status(AI_REVIEW_CONTEXT, "success")] }));
  assert.equal(gateOf(waiting).state, "pending");
  assert.match(gateOf(waiting).description, /Needs the owner/);
  assert.deepEqual(waiting.labels.add, ["risk: standard"]);
  assert.equal(waiting.merge, false);

  const approved = await run(fake({ files: [code], statuses: [status(APPROVAL_CONTEXT, "success")] }));
  assert.equal(gateOf(approved).state, "success");
  assert.equal(approved.merge, true);
  const notOwner = await run(fake({ files: [code], statuses: [status(APPROVAL_CONTEXT, "success", "mallory")] }));
  assert.equal(gateOf(notOwner).state, "pending");
});

test("a fork or a stranger always needs the owner", async () => {
  const fork = pull({ head: { sha: SHA, ref: "x", repo: { full_name: "mallory/repo" } } });
  const plan = await run(fake({ pr: fork, statuses: [status(AI_REVIEW_CONTEXT, "success")] }));
  assert.equal(gateOf(plan).state, "pending");
  assert.deepEqual(plan.labels.add, ["risk: human"]);
  const gone = pull({ head: { sha: SHA, ref: "x", repo: null } });
  assert.deepEqual((await run(fake({ pr: gone }))).labels.add, ["risk: human"]);
  const stranger = pull({ user: { login: "someone" } });
  assert.deepEqual((await run(fake({ pr: stranger }))).labels.add, ["risk: human"]);
});

test("a file list cut short needs the owner", async () => {
  const plan = await run(fake({ pr: pull({ changed_files: 5000 }), files: [doc] }));
  assert.deepEqual(plan.labels.add, ["risk: human"]);
  assert.match(gateOf(plan).description, /could not be read in full/);
});

test("a layer of a stack names the pull request it waits for", async () => {
  const world = fake({
    pr: pull({ base: { ref: "feat/base", repo: { full_name: "owner/repo" } } }),
    statuses: [status(AI_REVIEW_CONTEXT, "success")],
    byHead: [{ number: 6 }],
  });
  const plan = await run(world);
  assert.equal(gateOf(plan).state, "pending");
  assert.match(gateOf(plan).description, /#6/);
  assert.ok(world.calls.includes("byHead owner:feat/base"));
  assert.equal(plan.merge, false);
});

test("risk labels follow the change, and the comment is edited in place", async () => {
  const pr = pull({ labels: [{ name: "risk: human" }, { name: "risk: low" }, { name: "bug" }] });
  const mine = { id: 55, user: { login: "github-actions[bot]", type: "Bot" }, body: `${MARKER}\nold` };
  const theirs = { id: 44, user: { login: "mallory", type: "User" }, body: `${MARKER}\nfake` };
  const plan = await run(fake({ pr, comments: [theirs, mine] }));
  assert.deepEqual(plan.labels, { add: [], remove: ["risk: human"] });
  assert.equal(plan.comment.id, 55);
  // Nothing to write when the comment already says this.
  const same = await run(fake({ pr, comments: [{ ...mine, body: plan.comment.body }] }));
  assert.equal(same.comment, null);
});

test("observe mode posts a passing status that says what would happen", async () => {
  const plan = await run(fake({ files: [code] }), { mode: "observe" });
  assert.equal(gateOf(plan).state, "success");
  assert.match(gateOf(plan).description, /^\(observe\) Would wait/);
  assert.equal(plan.merge, false);
  assert.match(plan.comment.body, /observe mode/i);
});

test("a status event re-judges the pull request whose head it is on", async () => {
  const event = { context: AI_REVIEW_CONTEXT, sha: SHA, state: "success" };
  const plan = await run(fake({ statuses: [status(AI_REVIEW_CONTEXT, "success")] }), { eventName: "status", event });
  assert.equal(plan.pr, 7);
  assert.equal(gateOf(plan).state, "success");
  // Other statuses, and commits that are no open pull request's head, are not its business.
  assert.equal(await run(fake(), { eventName: "status", event: { ...event, context: "ci/other" } }), null);
  const stale = fake({ forCommit: [pull({ head: { sha: "b".repeat(40), ref: "x", repo: { full_name: "owner/repo" } } })] });
  assert.equal(await run(stale, { eventName: "status", event }), null);
  assert.equal(await run(fake({ forCommit: [] }), { eventName: "status", event }), null);
});

test("a closed pull request is left alone", async () => {
  assert.equal(await run(fake({ pr: pull({ state: "closed" }) })), null);
});

test("a policy that does not load stops everything", async () => {
  const plan = await decide({
    eventName: "pull_request_target",
    event: { action: "opened", pull_request: { number: 7 } },
    repo: "owner/repo",
    defaultBranch: "main",
    policyText: '{"version":1,"mode":"enforce","owners":["owner"],"lwo":[]}',
    api: fake().api,
  });
  assert.equal(gateOf(plan).state, "error");
  assert.match(gateOf(plan).description, /unknown key "lwo"/);
  assert.equal(plan.merge, false);
  assert.deepEqual(plan.labels, { add: [], remove: [] });
});

test("text from a pull request cannot write markup into the comment", async () => {
  const nasty = { filename: "docs/x_test.md", status: "modified", additions: 1, deletions: 0 };
  const removed = { filename: "internal/a](http:evil) @owner <img src=x> `b`_test.go", status: "removed", additions: 0, deletions: 9 };
  const text = JSON.stringify({
    version: 1,
    mode: "enforce",
    owners: ["owner"],
    low: [{ name: "tests", paths: ["**/*_test.go"] }, { name: "docs", paths: ["docs/**"] }],
  });
  const plan = await decide({
    eventName: "pull_request_target",
    event: { action: "opened", pull_request: { number: 7 } },
    repo: "owner/repo",
    defaultBranch: "main",
    policyText: text,
    api: fake({ pr: pull({ changed_files: 2 }), files: [nasty, removed] }).api,
  });
  const body = plan.comment.body;
  assert.match(body, /removes or renames/);
  assert.doesNotMatch(body, /\]\(http/);
  assert.doesNotMatch(body, /<img/);
  assert.doesNotMatch(body, /(^|[^\\])@owner/);
});

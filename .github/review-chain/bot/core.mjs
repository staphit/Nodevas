// What the bot does, apart from how it reaches GitHub, git and the agent CLIs
// (bot/host.mjs): judge a pull request, have an agent review it, record the
// owner's approval, and merge what needs nobody.
//
// It judges with the same code the workflow runs (ci.mjs), on the default
// branch's policy. It merges only when its own answer, the workflow's gate
// and the checks all say yes: no single one of them is enough.

import { AI_REVIEW_CONTEXT, APPROVAL_CONTEXT, GATE_CONTEXT, decide } from "../ci.mjs";
import { DEFAULT_POLICY, parsePolicy } from "../lib/policy.mjs";
import { NUDGE, REVIEW_MARKER, authorAgent, buildPrompt, outcomeOf, parseReview, pickReviewer, renderReview } from "./review.mjs";

export const POLICY_PATH = ".github/review-chain/policy.json";
const ACTIONS = "github-actions[bot]";
const WAITS_ON = {
  nobody: "nobody",
  review: "the AI review",
  owner: "the owner",
  author: "the author",
  stack: "the stack below it",
};

const same = (a, b) => String(a ?? "").toLowerCase() === String(b ?? "").toLowerCase();
const isOwner = (policy, login) => policy.owners.some((owner) => same(owner, login));

/**
 * The repository's policy, from its default branch. A repository without one
 * gets the fallback: its owner is the only owner, and nothing merges.
 */
export async function loadPolicy(host) {
  const repo = await host.repo();
  const text = await host.fileAtDefault(POLICY_PATH);
  if (text !== null) return { repo, policyText: text, policy: parsePolicy(text), own: true };
  const policyText = JSON.stringify({ ...DEFAULT_POLICY, owners: [repo.owner] });
  return { repo, policyText, policy: parsePolicy(policyText), own: false };
}

/** The chain's answer for one pull request, as the workflow would give it. */
export async function judge(host, number, loaded) {
  const { repo, policyText, policy, own } = loaded ?? (await loadPolicy(host));
  const plan = await decide({
    eventName: "pull_request_target",
    event: { pull_request: { number } },
    repo: repo.nameWithOwner,
    defaultBranch: repo.defaultBranch,
    policyText,
    api: host.api,
  });
  return { plan, policy, repo, own };
}

/**
 * Has an agent review a pull request, and reports on the commit it read: a
 * comment (edited in place) and the status review-chain/ai-review.
 *
 * Returns { state: "pass" | "fail", agent, description, sha, comment, status }
 * or { skipped: why }. agent, model, timeoutMinutes: instead of the policy's.
 * dryRun: write nothing. force: review a draft, a commit already reviewed, or
 * a change from outside the owners.
 */
export async function reviewPull(host, number, { agent, model, timeoutMinutes, dryRun = false, force = false } = {}) {
  const loaded = await loadPolicy(host);
  const { policy, repo } = loaded;
  const pr = await host.api.pull(number);
  if (pr.state !== "open") return { skipped: "it is not open" };
  if (pr.draft && !force) return { skipped: "it is a draft" };
  // A stranger's files can be written to mislead whoever reads them, and an
  // agent that reads them could be talked into quoting this machine's files
  // in a public comment. The owner reads those changes anyway.
  const outside = !pr.head.repo || !same(pr.head.repo.full_name, repo.nameWithOwner) || !isOwner(policy, pr.user?.login);
  if (outside && !force) {
    return { skipped: "it comes from outside the owners, and its files are not handed to an agent unasked (--force reviews it anyway)" };
  }
  const sha = pr.head.sha;
  const prior = (await host.api.statuses(sha)).find((s) => s.context === AI_REVIEW_CONTEXT && isOwner(policy, s.creator?.login));
  if (prior && prior.state !== "pending" && !force) return { skipped: `already reviewed this commit (${prior.description})` };

  const { plan } = await judge(host, number, loaded);
  const author = authorAgent({ body: pr.body, commits: await host.commitMessages(number) });
  const reviewer = pickReviewer({ installed: await host.installedAgents(), preferred: policy.review.agents, author, forced: agent });
  if (!reviewer) throw new Error(`none of the review agents is installed on this machine (${policy.review.agents.join(", ")})`);
  const useModel = model ?? policy.review.models[reviewer.id];

  const workspace = await host.workspace(pr, policy.review.maxDiffBytes);
  let result;
  try {
    const prompt = buildPrompt({
      template: await host.promptTemplate(),
      pr,
      classification: { tier: plan?.tier ?? "human", reasons: plan?.detail?.reasons ?? [] },
      rules: await host.fileAtDefault("REVIEW.md"),
      truncatedAt: workspace.truncatedAt,
    });
    result = await host.runAgent(reviewer.id, {
      prompt,
      cwd: workspace.dir,
      model: useModel,
      timeoutMs: (timeoutMinutes ?? policy.review.timeoutMinutes) * 60_000,
      // An agent that finishes without a review it can be held to is asked once more.
      accept: (text) => parseReview(text).ok,
      nudge: NUDGE,
    });
  } finally {
    await workspace.cleanup();
  }

  const truncated = workspace.truncatedAt > 0;
  const parsed = result.ok ? parseReview(result.text) : null;
  const outcome = outcomeOf(parsed, { truncated, error: result.error });
  const comment = renderReview({ agent: reviewer.id, model: useModel, sha, parsed, outcome, sameAsAuthor: reviewer.sameAsAuthor, truncated });
  const status = {
    context: AI_REVIEW_CONTEXT,
    // error: the agent gave no usable review; failure: it read the change and objects.
    state: outcome.state === "pass" ? "success" : parsed?.ok ? "failure" : "error",
    description: `${reviewer.id}: ${outcome.description}`.slice(0, 140),
  };
  const summary = { state: outcome.state, agent: reviewer.id, description: outcome.description, sha, comment, status };
  if (dryRun) return summary;

  // The review is of one commit. If the branch moved meanwhile, it says nothing about what is there now.
  const now = await host.api.pull(number);
  if (now.state !== "open" || now.head.sha !== sha) {
    return { skipped: "the pull request moved on while it was read, so nothing was reported" };
  }
  await host.upsertComment(number, REVIEW_MARKER, comment);
  await host.postStatus(sha, status);
  return summary;
}

/**
 * Records the owner's approval of a pull request's head commit, or (revoke)
 * takes it back: the newest status on the commit is the one that counts.
 * Only an owner can.
 */
export async function approve(host, number, { revoke = false } = {}) {
  const { policy } = await loadPolicy(host);
  const viewer = await host.viewer();
  if (!isOwner(policy, viewer)) throw new Error(`${viewer} is not one of the owners (${policy.owners.join(", ")})`);
  const pr = await host.api.pull(number);
  if (pr.state !== "open") throw new Error(`#${number} is not open`);
  await host.postStatus(
    pr.head.sha,
    revoke
      ? { context: APPROVAL_CONTEXT, state: "failure", description: `Approval withdrawn by ${viewer}` }
      : { context: APPROVAL_CONTEXT, state: "success", description: `Approved by ${viewer}` },
  );
  return { number, sha: pr.head.sha, revoked: revoke };
}

/** Whether the workflow itself said this commit may merge, in enforce mode. */
function workflowGatePassed(statuses) {
  const newest = statuses.find((s) => s.context === GATE_CONTEXT);
  return Boolean(newest) && newest.creator?.login === ACTIONS && newest.state === "success" && !String(newest.description ?? "").startsWith("(observe)");
}

/**
 * One pass over the open pull requests: review what has no review of its head
 * commit, then merge what needs nobody. Returns a row per pull request:
 * { number, title, tier, reviewed, merged, note }.
 */
export async function sweep(host, { dryRun = false } = {}) {
  const loaded = await loadPolicy(host);
  const { policy, own } = loaded;
  const rows = [];
  for (const open of await host.openPulls()) {
    const row = { number: open.number, title: open.title, tier: null, reviewed: null, merged: false, note: "" };
    rows.push(row);
    try {
      let { plan } = await judge(host, open.number, loaded);
      if (!plan?.detail) {
        row.note = "not judged";
        continue;
      }
      row.tier = plan.tier;
      if (plan.detail.draft) {
        row.note = "draft";
        continue;
      }
      if (plan.detail.review.state === "none") {
        if (dryRun) {
          row.note = "would review";
          continue;
        }
        const review = await reviewPull(host, open.number);
        if (review.skipped) {
          row.note = `not reviewed: ${review.skipped}`;
          continue;
        }
        row.reviewed = review.state;
        ({ plan } = await judge(host, open.number, loaded));
      } else {
        row.reviewed = plan.detail.review.state;
      }

      if (!own || policy.mode !== "enforce") {
        row.note = `observe mode, nothing merges on its own. ${plan.detail.would.description}`;
        continue;
      }
      if (!plan.merge) {
        row.note = `waits on ${WAITS_ON[plan.detail.waitingOn]}: ${plan.detail.would.description}`;
        continue;
      }
      if (!plan.detail.baseIsDefault) {
        row.note = "approved, and waits on the stack below it: only a pull request into the default branch is merged";
        continue;
      }
      if (!workflowGatePassed(await host.api.statuses(plan.sha))) {
        row.note = "waits on the workflow's gate for this commit";
        continue;
      }
      const checks = await host.checks(plan.sha);
      if (checks.state !== "success") {
        row.note = `waits on the checks (${checks.state}${checks.detail ? `: ${checks.detail}` : ""})`;
        continue;
      }
      if (dryRun) {
        row.note = "would merge";
        continue;
      }
      await host.merge(open.number, plan.sha);
      row.merged = true;
      row.note = "merged";
    } catch (err) {
      row.note = `error: ${err.message}`;
    }
  }
  return rows;
}

/** A row per open pull request: what the chain says and what it waits on. */
export async function statusRows(host) {
  const loaded = await loadPolicy(host);
  const rows = [];
  for (const open of await host.openPulls()) {
    const { plan } = await judge(host, open.number, loaded);
    if (!plan?.detail) continue;
    rows.push({
      number: open.number,
      title: open.title,
      tier: plan.tier,
      lines: plan.detail.stats.lines,
      draft: plan.detail.draft,
      review: plan.detail.review.state,
      reviewNote: plan.detail.review.summary ?? "",
      waitingOn: plan.detail.waitingOn,
      decision: plan.detail.would.description,
      checks: (await host.checks(plan.sha)).state,
    });
  }
  return { mode: loaded.own ? loaded.policy.mode : "observe", own: loaded.own, rows };
}

// The review chain's step in GitHub Actions: read a pull request, decide, and
// print what to write back (a commit status, risk labels, one comment).
//
// It runs in a job whose token can only read, from the default branch's copy
// of this folder. It never checks out or runs the pull request's code: all it
// knows of the change is what GitHub's API says about it. Another job, with
// a token that can write and no code to run, posts what this prints.

import { readFileSync, realpathSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";

import { classify } from "./lib/classify.mjs";
import { gate } from "./lib/gate.mjs";
import { parsePolicy, PolicyError } from "./lib/policy.mjs";
import { MARKER, renderComment, renderPolicyError } from "./lib/render.mjs";

export const GATE_CONTEXT = "review-chain/gate";
export const AI_REVIEW_CONTEXT = "review-chain/ai-review";
export const APPROVAL_CONTEXT = "review-chain/approval";
export const RISK_LABELS = { low: "risk: low", standard: "risk: standard", human: "risk: human" };

const BOT_LOGIN = "github-actions[bot]";
// GitHub lists at most 3000 changed files; past that the list is cut short.
const MAX_FILES = 3000;

const sameLogin = (a, b) => String(a ?? "").toLowerCase() === String(b ?? "").toLowerCase();

/** The newest status of a context that an owner posted (GitHub lists newest first). */
function ownersStatus(statuses, context, owners) {
  return statuses.find((s) => s.context === context && owners.some((login) => sameLogin(login, s.creator?.login)));
}

/** The pull request an event is about, or null when it is none of ours. */
async function pullOf({ eventName, event, api }) {
  if (eventName === "pull_request_target" || eventName === "pull_request") {
    const number = event.pull_request?.number;
    return Number.isInteger(number) ? api.pull(number) : null;
  }
  if (eventName === "status") {
    if (event.context !== AI_REVIEW_CONTEXT && event.context !== APPROVAL_CONTEXT) return null;
    const candidates = await api.pullsForCommit(event.sha);
    const found = candidates.find((pr) => pr.state === "open" && pr.head?.sha === event.sha);
    return found ? api.pull(found.number) : null;
  }
  return null;
}

/**
 * What to write back for one event, or null for nothing.
 *
 * Returns { pr, sha, merge, tier, statuses: [{ context, state, description }],
 * labels: { add, remove }, comment: { id, body } | null, detail }.
 */
export async function decide({ eventName, event, repo, defaultBranch, policyText, api }) {
  const pr = await pullOf({ eventName, event, api });
  if (!pr || pr.state !== "open") return null;
  const sha = pr.head.sha;
  const comments = await api.comments(pr.number);
  const mine = comments.find((c) => c.user?.type === "Bot" && c.user?.login === BOT_LOGIN && String(c.body ?? "").startsWith(MARKER));
  const comment = (body) => (mine && mine.body === body ? null : { id: mine?.id ?? null, body });

  let policy;
  try {
    policy = parsePolicy(policyText);
  } catch (err) {
    if (!(err instanceof PolicyError)) throw err;
    return {
      pr: pr.number,
      sha,
      merge: false,
      tier: null,
      statuses: [{ context: GATE_CONTEXT, state: "error", description: err.message.slice(0, 140) }],
      labels: { add: [], remove: [] },
      comment: comment(renderPolicyError(err.message)),
      detail: null,
    };
  }

  const listed = await api.files(pr.number);
  const files = listed.map((f) => ({
    path: f.filename,
    previousPath: f.previous_filename,
    status: f.status,
    additions: f.additions,
    deletions: f.deletions,
  }));
  const truncated = (pr.changed_files ?? files.length) > files.length || files.length >= MAX_FILES;
  const isFork = !pr.head.repo || !sameLogin(pr.head.repo.full_name, repo);
  const classification = classify({ files, pr: { author: pr.user?.login, isFork }, truncated }, policy);

  const statuses = await api.statuses(sha);
  const reviewed = ownersStatus(statuses, AI_REVIEW_CONTEXT, policy.owners);
  const review = {
    state: reviewed?.state === "success" ? "pass" : reviewed?.state === "failure" || reviewed?.state === "error" ? "fail" : "none",
    summary: reviewed?.description || undefined,
  };
  const approved = ownersStatus(statuses, APPROVAL_CONTEXT, policy.owners)?.state === "success";

  const baseIsDefault = pr.base.ref === defaultBranch && sameLogin(pr.base.repo?.full_name ?? repo, repo);
  let below = null;
  if (!baseIsDefault) {
    const owner = repo.split("/")[0];
    below = (await api.openPullsByHead(`${owner}:${pr.base.ref}`))[0]?.number ?? null;
  }

  const decision = gate({ mode: policy.mode, classification, pr: { draft: pr.draft === true, baseIsDefault, below }, review, approved });

  const want = RISK_LABELS[classification.tier];
  const have = (pr.labels ?? []).map((label) => label.name);
  const labels = {
    add: have.includes(want) ? [] : [want],
    remove: Object.values(RISK_LABELS).filter((name) => name !== want && have.includes(name)),
  };

  return {
    pr: pr.number,
    sha,
    merge: decision.merge,
    tier: classification.tier,
    statuses: [{ context: GATE_CONTEXT, state: decision.state, description: decision.description }],
    labels,
    comment: comment(renderComment({ classification, decision, review, mode: policy.mode, sha })),
    // For the bot and for the run's log; the publishing job reads none of it.
    detail: {
      mode: policy.mode,
      reasons: classification.reasons,
      stats: classification.stats,
      autoEligible: classification.autoEligible,
      review,
      approved,
      draft: pr.draft === true,
      baseIsDefault,
      below,
      waitingOn: decision.waitingOn,
      would: decision.would,
    },
  };
}

/** GitHub's REST API, as much of it as decide() reads. */
export function githubApi({ repo, token, fetchImpl = fetch, base = "https://api.github.com" }) {
  async function get(path) {
    const res = await fetchImpl(`${base}${path}`, {
      headers: {
        accept: "application/vnd.github+json",
        "x-github-api-version": "2022-11-28",
        "user-agent": "review-chain",
        ...(token ? { authorization: `Bearer ${token}` } : {}),
      },
    });
    if (!res.ok) throw new Error(`GET ${path}: ${res.status} ${res.statusText}`);
    return res.json();
  }
  async function all(path, limit) {
    const out = [];
    for (let page = 1; out.length < limit; page += 1) {
      const batch = await get(`${path}${path.includes("?") ? "&" : "?"}per_page=100&page=${page}`);
      out.push(...batch);
      if (batch.length < 100) break;
    }
    return out;
  }
  const r = `/repos/${repo}`;
  return {
    pull: (number) => get(`${r}/pulls/${number}`),
    files: (number) => all(`${r}/pulls/${number}/files`, MAX_FILES),
    statuses: (sha) => all(`${r}/commits/${sha}/statuses`, 300),
    comments: (number) => all(`${r}/issues/${number}/comments`, 1000),
    openPullsByHead: (head) => get(`${r}/pulls?state=open&head=${encodeURIComponent(head)}&per_page=5`),
    pullsForCommit: (sha) => get(`${r}/commits/${sha}/pulls?per_page=30`),
  };
}

async function main() {
  const env = process.env;
  const repo = env.GITHUB_REPOSITORY;
  const event = JSON.parse(readFileSync(env.GITHUB_EVENT_PATH, "utf8"));
  const here = dirname(fileURLToPath(import.meta.url));
  const plan = await decide({
    eventName: env.GITHUB_EVENT_NAME,
    event,
    repo,
    defaultBranch: event.repository?.default_branch ?? env.REVIEW_CHAIN_DEFAULT_BRANCH ?? "main",
    policyText: readFileSync(resolve(here, "policy.json"), "utf8"),
    api: githubApi({ repo, token: env.GITHUB_TOKEN }),
  });
  process.stdout.write(`${JSON.stringify(plan)}\n`);
}

// Compared as real paths, so a symlinked folder cannot turn the run into a silent no-op.
const isEntry = () => {
  try {
    return realpathSync(process.argv[1]) === realpathSync(fileURLToPath(import.meta.url));
  } catch {
    return false;
  }
};
if (process.argv[1] && isEntry()) {
  main().catch((err) => {
    console.error(err.stack ?? String(err));
    process.exit(1);
  });
}

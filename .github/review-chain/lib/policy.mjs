// The review chain's policy: which changes need the owner, which need nobody.
// It is read from the default branch only, never from the pull request it
// judges, and a typo refuses the whole file: a policy that half-loads would
// quietly ask for less.

import { globToRegExp } from "./glob.mjs";

export const AGENT_IDS = ["claude", "codex", "opencode", "agy"];

const DEFAULT_LIMITS = { lowMaxLines: 800, lowMaxFiles: 40, standardAutoMaxLines: 0 };
const DEFAULT_REVIEW = { agents: ["claude", "codex", "opencode"], models: {}, timeoutMinutes: 20, maxDiffBytes: 400_000 };

export class PolicyError extends Error {}

const fail = (message) => {
  throw new PolicyError(`review-chain policy: ${message}`);
};

function onlyKeys(object, allowed, where) {
  if (object === null || typeof object !== "object" || Array.isArray(object)) fail(`${where} must be an object`);
  for (const key of Object.keys(object)) {
    if (!allowed.includes(key)) fail(`unknown key ${JSON.stringify(key)} in ${where}`);
  }
}

const isStrings = (value) => Array.isArray(value) && value.every((v) => typeof v === "string" && v.trim() !== "");

function groups(value, where, keys) {
  if (value === undefined) return [];
  if (!Array.isArray(value)) fail(`${where} must be a list`);
  return value.map((group, i) => {
    const at = `${where}[${i}]`;
    onlyKeys(group, keys, at);
    if (typeof group.name !== "string" || group.name.trim() === "") fail(`${at}.name must be a short name`);
    if (!isStrings(group.paths) || group.paths.length === 0) fail(`${at}.paths must list at least one pattern`);
    for (const pattern of group.paths) {
      try {
        globToRegExp(pattern);
      } catch (err) {
        fail(`${at}.paths: ${err.message}`);
      }
    }
    if (group.deletable !== undefined && typeof group.deletable !== "boolean") fail(`${at}.deletable must be true or false`);
    return { name: group.name.trim(), paths: [...group.paths], deletable: group.deletable === true };
  });
}

function count(value, fallback, where) {
  if (value === undefined) return fallback;
  if (!Number.isInteger(value) || value < 0) fail(`${where} must be a whole number, 0 or more`);
  return value;
}

/** Checks and fills in a policy object. */
export function normalizePolicy(raw, { requireOwners = true } = {}) {
  onlyKeys(raw, ["version", "mode", "owners", "human", "low", "limits", "review"], "the policy");
  if (raw.version !== 1) fail(`version must be 1`);
  if (raw.mode !== "observe" && raw.mode !== "enforce") fail(`mode must be "observe" or "enforce"`);
  if (!isStrings(raw.owners) || (requireOwners && raw.owners.length === 0)) fail(`owners must list at least one login`);

  const limits = raw.limits ?? {};
  onlyKeys(limits, Object.keys(DEFAULT_LIMITS), "limits");
  const review = raw.review ?? {};
  onlyKeys(review, Object.keys(DEFAULT_REVIEW), "review");
  const agents = review.agents ?? DEFAULT_REVIEW.agents;
  if (!isStrings(agents) || agents.length === 0 || agents.some((id) => !AGENT_IDS.includes(id))) {
    fail(`review.agents must list some of ${AGENT_IDS.join(", ")}`);
  }
  const models = review.models ?? {};
  onlyKeys(models, AGENT_IDS, "review.models");
  for (const [id, model] of Object.entries(models)) {
    if (typeof model !== "string" || model.trim() === "") fail(`review.models.${id} must be a model id`);
  }

  return {
    version: 1,
    mode: raw.mode,
    owners: raw.owners.map((login) => login.trim()),
    human: groups(raw.human, "human", ["name", "paths"]),
    low: groups(raw.low, "low", ["name", "paths", "deletable"]),
    limits: {
      lowMaxLines: count(limits.lowMaxLines, DEFAULT_LIMITS.lowMaxLines, "limits.lowMaxLines"),
      lowMaxFiles: count(limits.lowMaxFiles, DEFAULT_LIMITS.lowMaxFiles, "limits.lowMaxFiles"),
      standardAutoMaxLines: count(limits.standardAutoMaxLines, DEFAULT_LIMITS.standardAutoMaxLines, "limits.standardAutoMaxLines"),
    },
    review: {
      agents: [...agents],
      models: { ...models },
      timeoutMinutes: count(review.timeoutMinutes, DEFAULT_REVIEW.timeoutMinutes, "review.timeoutMinutes") || DEFAULT_REVIEW.timeoutMinutes,
      maxDiffBytes: count(review.maxDiffBytes, DEFAULT_REVIEW.maxDiffBytes, "review.maxDiffBytes") || DEFAULT_REVIEW.maxDiffBytes,
    },
  };
}

/** A policy from the text of policy.json. Throws PolicyError on anything it does not know. */
export function parsePolicy(text) {
  let raw;
  try {
    raw = JSON.parse(text);
  } catch (err) {
    fail(`not valid JSON (${err.message})`);
  }
  return normalizePolicy(raw);
}

// For a repository that has no policy of its own: the bot can still say how
// risky a change looks, and nothing merges on its word (no owners, observe).
export const DEFAULT_POLICY = normalizePolicy(
  {
    version: 1,
    mode: "observe",
    owners: [],
    low: [
      { name: "docs", paths: ["docs/**", "**/*.md"], deletable: true },
      { name: "tests", paths: ["**/*_test.go", "**/*.test.{js,jsx,mjs,ts,tsx}", "**/test_*.py", "**/*_test.py"] },
    ],
  },
  { requireOwners: false },
);

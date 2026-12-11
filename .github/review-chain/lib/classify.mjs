// How risky a change is, from what it touches and how much: no model is
// asked. Three tiers:
//
//   low       docs, tests, UI text and the like: an AI review is enough
//   standard  ordinary code: the owner reads it
//   human     sign-in, stored data, what runs agents, CI, releases, and this
//             chain itself: the owner reads it, and no setting changes that
//
// The AI review can only ever ask for more than this says, never for less.

import { matchesAny, normalize } from "./glob.mjs";
import { sensitivePath } from "./sensitive.mjs";

export const TIERS = ["low", "standard", "human"];
const rank = (tier) => TIERS.indexOf(tier);

export const SENSITIVE_GROUP = "build, CI, scripts or agent configuration";
const ORDINARY_GROUP = "ordinary code";

/** The tier of one path, and the policy group that put it there. */
export function classifyFile(path, policy) {
  const p = normalize(path);
  if (sensitivePath(p)) return { tier: "human", group: SENSITIVE_GROUP, deletable: false };
  for (const group of policy.human) {
    if (matchesAny(group.paths, p)) return { tier: "human", group: group.name, deletable: false };
  }
  for (const group of policy.low) {
    if (matchesAny(group.paths, p)) return { tier: "low", group: group.name, deletable: group.deletable };
  }
  return { tier: "standard", group: ORDINARY_GROUP, deletable: true };
}

const plural = (n, one, many = `${one}s`) => `${n.toLocaleString("en-US")} ${n === 1 ? one : many}`;

function groupReason(group) {
  const files = plural(group.files, "file");
  if (group.tier === "human") return `${files} in ${group.name}`;
  return `${files} of ${group.name}`;
}

/**
 * The tier of a whole change.
 *
 * files: [{ path, previousPath?, status, additions, deletions }], status
 * being GitHub's: added, modified, removed, renamed, copied, changed.
 * pr: { author, isFork }. truncated: the file list is known to be cut short.
 */
export function classify({ files, pr, truncated = false }, policy) {
  const judged = files.map((file) => {
    const after = classifyFile(file.path, policy);
    const before = file.previousPath ? classifyFile(file.previousPath, policy) : null;
    // A rename moves a file out of one rule and into another: both count.
    const verdict = before && rank(before.tier) > rank(after.tier) ? before : after;
    // A file goes away when it is removed, and at its old path when it is
    // renamed. That is guarded when the rule it leaves, or the one it lands
    // in, keeps its files: a test renamed into docs is still a test removed.
    const leaves = file.status === "removed" || file.status === "renamed" || before !== null;
    const guarded = leaves && (!after.deletable || (before !== null && !before.deletable));
    return {
      path: normalize(file.path),
      previousPath: file.previousPath ? normalize(file.previousPath) : undefined,
      status: file.status,
      additions: file.additions ?? 0,
      deletions: file.deletions ?? 0,
      tier: verdict.tier,
      group: verdict.group,
      deletable: verdict.deletable,
      guarded,
    };
  });

  const stats = { files: judged.length, lines: 0, additions: 0, deletions: 0 };
  const byGroup = new Map();
  for (const file of judged) {
    stats.additions += file.additions;
    stats.deletions += file.deletions;
    const key = `${file.tier}\n${file.group}`;
    const group = byGroup.get(key) ?? { tier: file.tier, name: file.group, files: 0, lines: 0, guarded: 0, paths: [] };
    group.files += 1;
    group.guarded += file.guarded ? 1 : 0;
    group.lines += file.additions + file.deletions;
    group.paths.push(file.path);
    byGroup.set(key, group);
  }
  stats.lines = stats.additions + stats.deletions;
  // Riskiest first; within a tier, the rule that matched the most.
  const groups = [...byGroup.values()].sort((a, b) => rank(b.tier) - rank(a.tier) || b.lines - a.lines || a.name.localeCompare(b.name));

  let tier = judged.reduce((worst, file) => (rank(file.tier) > rank(worst) ? file.tier : worst), "low");
  const reasons = groups.filter((group) => group.tier === tier).map(groupReason);

  // What keeps a change from skipping a person whatever its size. In a human
  // change the owner reads everything anyway, so it adds nothing there.
  const raise = [];
  const gone = judged.filter((file) => file.guarded);
  if (tier !== "human" && gone.length > 0) {
    raise.push(`removes or renames ${plural(gone.length, "file")}: ${gone.slice(0, 3).map((f) => f.previousPath ?? f.path).join(", ")}`);
  }
  if (tier === "low") {
    if (stats.lines > policy.limits.lowMaxLines) {
      raise.push(`too large to skip a person: ${plural(stats.lines, "changed line")} (limit ${policy.limits.lowMaxLines})`);
    }
    if (stats.files > policy.limits.lowMaxFiles) {
      raise.push(`too large to skip a person: ${plural(stats.files, "file")} (limit ${policy.limits.lowMaxFiles})`);
    }
  }
  const heldBack = raise.length > 0;
  if (heldBack) {
    if (tier === "low") tier = "standard";
    reasons.unshift(...raise);
  }

  // Who and what is being judged decides before any path does.
  const hold = [];
  if (judged.length === 0 || truncated) hold.push("the changed files could not be read in full");
  if (pr.isFork) hold.push("it comes from a fork");
  else if (!policy.owners.some((login) => login.toLowerCase() === String(pr.author ?? "").toLowerCase())) {
    hold.push("its author is not one of the owners");
  }
  if (hold.length > 0) {
    if (tier !== "human") reasons.length = 0;
    tier = "human";
    reasons.unshift(...hold);
  }

  const small = policy.limits.standardAutoMaxLines > 0 && stats.lines <= policy.limits.standardAutoMaxLines;
  // Removing ordinary code is an ordinary change: only a guarded removal or a
  // low-risk change over its own size limit holds a small one back.
  const autoEligible = tier === "low" || (tier === "standard" && small && !heldBack);

  return { tier, autoEligible, reasons, groups, files: judged, stats };
}

// How a large change could be cut into a stack of pull requests, so that the
// owner reads only the layers that need a person.
//
// It groups the changed files by the policy rule that matched them. That is a
// starting point, not a recipe: every layer must still build and pass its
// tests on top of the layers below it, which only whoever cuts the commits
// can make true.

import { TIERS } from "./classify.mjs";

const rank = (tier) => TIERS.indexOf(tier);
const n = (value) => value.toLocaleString("en-US");

/**
 * classification: classify()'s result. Returns { layers, totalLines,
 * ownerLines, autoLines }; layers go from the bottom of the stack (lowest
 * risk) to the top, each { tier, name, files, lines, paths, needsOwner, parts, note }.
 */
export function splitPlan(classification, policy) {
  const { lowMaxLines, lowMaxFiles } = policy.limits;
  const layers = classification.groups
    .map((group) => {
      // A low-risk layer over the size limit is still low risk: it only has to be cut again.
      const parts = group.tier === "low" ? Math.max(Math.ceil(group.lines / Math.max(lowMaxLines, 1)), Math.ceil(group.files / Math.max(lowMaxFiles, 1)), 1) : 1;
      const guarded = group.guarded ?? 0;
      return {
        tier: group.tier,
        name: group.name,
        files: group.files,
        lines: group.lines,
        paths: group.paths,
        // The gate sends a low-risk change to the owner when it removes or renames a file its rule keeps.
        needsOwner: group.tier !== "low" || guarded > 0,
        parts,
        note: [
          guarded > 0 && group.tier === "low" ? `removes or renames ${n(guarded)} ${guarded === 1 ? "file" : "files"} its rule keeps, so the owner reads it` : "",
          parts > 1 ? `cut it into about ${n(parts)} layers: one pull request skips a person only up to ${n(lowMaxLines)} lines and ${n(lowMaxFiles)} files` : "",
        ]
          .filter(Boolean)
          .join("; "),
      };
    })
    // What needs nobody goes to the bottom, where it can merge at once.
    .sort((a, b) => Number(a.needsOwner) - Number(b.needsOwner) || rank(a.tier) - rank(b.tier) || b.lines - a.lines || a.name.localeCompare(b.name));
  const totalLines = layers.reduce((sum, layer) => sum + layer.lines, 0);
  const ownerLines = layers.filter((layer) => layer.needsOwner).reduce((sum, layer) => sum + layer.lines, 0);
  return { layers, totalLines, ownerLines, autoLines: totalLines - ownerLines };
}

const WHO = { true: "the owner reads it", false: "AI review only" };

/** The plan as text for a terminal. */
export function renderPlan(plan, { base, maxPaths = 6 }) {
  const out = [];
  const pct = plan.totalLines === 0 ? 0 : Math.round((plan.ownerLines / plan.totalLines) * 100);
  if (plan.layers.length <= 1) {
    const only = plan.layers[0];
    out.push(only ? `Nothing to split: every file is ${only.name} (${only.tier} risk, ${WHO[only.needsOwner]}).` : "Nothing to split: no changed files.");
    return out.join("\n");
  }
  out.push(`Suggested stack on ${base}, bottom first:`, "");
  plan.layers.forEach((layer, i) => {
    out.push(`${i + 1}. ${layer.name}  [${layer.tier} risk · ${n(layer.files)} ${layer.files === 1 ? "file" : "files"} · ${n(layer.lines)} lines · ${WHO[layer.needsOwner]}]`);
    if (layer.note) out.push(`   ${layer.note}`);
    for (const path of layer.paths.slice(0, maxPaths)) out.push(`   ${path}`);
    if (layer.paths.length > maxPaths) out.push(`   …and ${n(layer.paths.length - maxPaths)} more`);
  });
  out.push(
    "",
    `Split this way, the owner reads ${n(plan.ownerLines)} of ${n(plan.totalLines)} changed lines (${pct}%); the rest needs an AI review only.`,
    "",
    "Each layer has to build and pass its tests on the layers below it, so move files between layers",
    "where the code needs it (a test goes with the code it tests when it cannot pass without it).",
    "Low-risk layers need no person wherever they sit: at the bottom they merge at once, higher up",
    "they wait for the layers below and then merge without the owner.",
    "",
    "With GitHub's stacked pull requests (gh extension install github/gh-stack):",
    `  gh stack init --base ${base} <branch-1> <branch-2> …   # one branch per layer, bottom first`,
    "  gh stack submit --auto --open                          # push every layer and open its pull request",
    "Without them, open each pull request with the branch below it as its base (gh pr create --base <branch-below>).",
  );
  return out.join("\n");
}

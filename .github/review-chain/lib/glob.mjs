// A small glob matcher for repository paths (forward slashes, no leading "./").
//
//   **/   any number of folders, none included      **/*.md  matches README.md
//   **    anything, slashes included                docs/**  matches docs/a/b.md
//   *     anything but a slash
//   ?     one character, not a slash
//   {a,b} either
//
// Everything else is literal and case matters. A pattern that does not parse
// throws: a policy with a typo must fail loudly, never match nothing quietly.

const cache = new Map();

export function globToRegExp(glob) {
  if (typeof glob !== "string" || glob === "") throw new Error("empty glob");
  let re = "";
  let depth = 0;
  for (let i = 0; i < glob.length; ) {
    const c = glob[i];
    if (c === "*" && glob[i + 1] === "*") {
      if (glob[i + 2] === "/") {
        re += "(?:[^/]+/)*";
        i += 3;
      } else {
        re += ".*";
        i += 2;
      }
    } else if (c === "*") {
      re += "[^/]*";
      i += 1;
    } else if (c === "?") {
      re += "[^/]";
      i += 1;
    } else if (c === "{") {
      re += "(?:";
      depth += 1;
      i += 1;
    } else if (c === "}" && depth > 0) {
      re += ")";
      depth -= 1;
      i += 1;
    } else if (c === "," && depth > 0) {
      re += "|";
      i += 1;
    } else {
      re += c.replace(/[.+^$()|[\]\\{}]/g, "\\$&");
      i += 1;
    }
  }
  if (depth !== 0) throw new Error(`unbalanced "{" in glob ${JSON.stringify(glob)}`);
  return new RegExp(`^${re}$`);
}

/** Whether path matches the glob. */
export function matches(glob, path) {
  let re = cache.get(glob);
  if (!re) {
    re = globToRegExp(glob);
    cache.set(glob, re);
  }
  return re.test(path);
}

/** Whether path matches any of the globs. */
export const matchesAny = (globs, path) => globs.some((glob) => matches(glob, path));

/** A path as the matchers want it: forward slashes, no leading "./". */
export const normalize = (path) => String(path).replaceAll("\\", "/").replace(/^(\.\/)+/, "");

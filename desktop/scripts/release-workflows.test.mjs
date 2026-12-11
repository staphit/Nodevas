import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { test } from "node:test";

// actions/checkout leaves the job's token in the clone's git config unless
// told not to, where every later step can read it: npm ci, the web build,
// electron-builder. A job whose token can write (publish a release, push an
// image) checks out with persist-credentials: false, and hands the token
// only to the step that needs it.

const workflows = resolve(import.meta.dirname, "..", "..", ".github", "workflows");

const indent = (line) => line.length - line.trimStart().length;
const code = (line) => line.replace(/(^|\s)#.*$/, "");
const blank = (line) => code(line).trim() === "";

/** The line at i and every line nested under it. */
function block(lines, i) {
  let end = i + 1;
  while (end < lines.length && (blank(lines[end]) || indent(lines[end]) > indent(lines[i]))) end += 1;
  return lines.slice(i, end);
}

/** Whether the permissions key at i grants any write scope. */
const grantsWrite = (lines, i) => block(lines, i).some((line) => /:\s*write\b|\bwrite-all\b/.test(code(line)));

/**
 * The jobs of a workflow: { name, start, body, writes }, start being the
 * job's line index and writes whether its token can write. A job without
 * permissions of its own gets the workflow's; a workflow without any gets
 * the repository's default, which may be write.
 */
function jobsOf(text) {
  const lines = text.split(/\r?\n/);
  const top = lines.findIndex((line) => /^permissions:/.test(line));
  const workflowWrites = top === -1 || grantsWrite(lines, top);
  const jobs = lines.findIndex((line) => /^jobs:/.test(line));
  const found = [];
  if (jobs === -1) return found;
  for (let j = jobs + 1; j < lines.length; j += 1) {
    const job = /^ {2}([\w-]+):\s*$/.exec(code(lines[j]));
    if (!job) continue;
    const body = block(lines, j);
    const own = body.findIndex((line) => /^ {4}permissions:/.test(line));
    const writes = own === -1 ? workflowWrites : grantsWrite(body, own);
    found.push({ name: job[1], start: j, body, writes });
  }
  return found;
}

/** The jobs of a workflow whose token can write. */
const writingJobs = (text) => jobsOf(text).filter((job) => job.writes);

/** The checkouts of a workflow that keep a token able to write: "job: line". */
export function checkoutsKeepingWriteToken(text) {
  const found = [];
  for (const { name, start, body } of writingJobs(text)) {
    body.forEach((line, k) => {
      if (!/^\s*(- )?uses:\s*actions\/checkout@/.test(code(line))) return;
      // The step: the "- " line the uses key belongs to.
      let step = k;
      while (step > 0 && !code(body[step]).trimStart().startsWith("- ")) step -= 1;
      const persists = !block(body, step).some((l) => /^\s*persist-credentials:\s*false\b/.test(code(l)));
      if (persists) found.push(`${name}: line ${start + k + 1}`);
    });
  }
  return found;
}

// persist-credentials only keeps the token out of git config. The runner
// holds a job's token in memory from the job's first step, and every step
// runs as an administrator (Windows) or with sudo (macOS, Linux): a
// compromised build dependency can read it there, as the tj-actions
// compromise did. So a job whose token can write runs no project or
// dependency code: building happens in a job that can only read, and a
// separate job publishes what it built.
const buildTool = /(^|[\s;&|(])(npm|npx|pnpm|yarn|node|go|electron-builder)\s/;

/** The run steps of a job that start a build tool: "job: line". */
function buildSteps({ name, start, body }) {
  const found = [];
  body.forEach((line, k) => {
    if (!/^\s*(- )?run:/.test(code(line))) return;
    const script = block(body, k).map((l, i) => {
      const text = code(l);
      return i === 0 ? text.replace(/^\s*(- )?run:\s*[|>]?[-+]?/, " ") : text;
    });
    if (script.some((l) => buildTool.test(l))) found.push(`${name}: line ${start + k + 1}`);
  });
  return found;
}

/** The run steps of jobs able to write that start a build tool: "job: line". */
export function writersRunningBuildCode(text) {
  return writingJobs(text).flatMap(buildSteps);
}

// Signing and notarization credentials (a Developer ID certificate and its
// password, an Apple ID app password) are worth more than any job token:
// they outlive the run, and whoever holds them can ship code as the
// project. Every step of a job can read the secrets the job is handed from
// the runner's memory, so a job that names one runs no project or
// dependency code: it checks nothing out, sets up no toolchain and starts
// no build tool. It signs, with Apple's own tools, what a job without
// secrets built. And it runs in the release environment, whose required
// reviewer approves every use: environment secrets reach only its jobs.
const secretRef = /\bsecrets\.(?!GITHUB_TOKEN\b)\w/;
const untrustedAction = /^\s*(- )?uses:\s*(\.\/|actions\/(checkout|setup-node|setup-go|setup-python|cache)@)/;

/** The jobs naming a secret other than their token. */
const secretHolders = (text) => jobsOf(text).filter(({ body }) => body.some((line) => secretRef.test(code(line))));

const byLine = (a, b) => Number(a.split(" line ")[1]) - Number(b.split(" line ")[1]);

/** The steps of jobs holding a secret that run project or dependency code: "job: line". */
export function secretHoldersRunningUntrustedCode(text) {
  const found = [];
  for (const job of secretHolders(text)) {
    job.body.forEach((line, k) => {
      if (untrustedAction.test(code(line))) found.push(`${job.name}: line ${job.start + k + 1}`);
    });
    found.push(...buildSteps(job));
  }
  return found.sort(byLine);
}

/** The jobs holding a secret outside the release environment. */
export function secretHoldersOutsideRelease(text) {
  return secretHolders(text)
    .filter(({ body }) => !body.some((line) => /^ {4}environment:\s*release\s*$/.test(code(line))))
    .map(({ name }) => name);
}

test("the check finds a checkout that keeps a token able to write", () => {
  const workflow = (permissions, withBlock) =>
    [
      "permissions:",
      `  contents: ${permissions}`,
      "jobs:",
      "  build:",
      "    runs-on: ubuntu-latest",
      "    steps:",
      "      - name: Check out source",
      "        uses: actions/checkout@0123456789abcdef0123456789abcdef01234567 # v7",
      ...withBlock,
      "      - run: npm ci",
    ].join("\n");
  assert.deepEqual(checkoutsKeepingWriteToken(workflow("write", [])), ["build: line 8"]);
  assert.deepEqual(checkoutsKeepingWriteToken(workflow("write", ["        with:", "          fetch-depth: 0"])), [
    "build: line 8",
  ]);
  assert.deepEqual(
    checkoutsKeepingWriteToken(workflow("write", ["        with:", "          persist-credentials: false"])),
    [],
  );
  assert.deepEqual(checkoutsKeepingWriteToken(workflow("read", [])), []);
  // A job's own permissions win over the workflow's.
  const own = workflow("read", []).replace("    runs-on:", "    permissions:\n      packages: write\n    runs-on:");
  assert.deepEqual(checkoutsKeepingWriteToken(own), ["build: line 10"]);
});

test("no job that can write leaves its token to the steps after checkout", () => {
  const found = [];
  for (const name of readdirSync(workflows).filter((file) => /\.ya?ml$/.test(file)).sort()) {
    for (const where of checkoutsKeepingWriteToken(readFileSync(join(workflows, name), "utf8"))) {
      found.push(`${name} ${where}`);
    }
  }
  assert.deepEqual(found, []);
});

test("the check finds a job able to write that runs build code", () => {
  const workflow = (permissions, steps) =>
    [
      "permissions:",
      `  contents: ${permissions}`,
      "jobs:",
      "  release:",
      "    runs-on: ubuntu-latest",
      "    steps:",
      "      - name: Set up Go",
      "        uses: actions/setup-go@0123456789abcdef0123456789abcdef01234567 # v7",
      "        with:",
      "          go-version-file: go.mod",
      ...steps,
    ].join("\n");
  const build = ["      - name: Build", "        run: |", "          mkdir -p out", "          CGO_ENABLED=0 go build ./cmd/x"];
  assert.deepEqual(writersRunningBuildCode(workflow("write", build)), ["release: line 12"]);
  assert.deepEqual(writersRunningBuildCode(workflow("write", ["      - run: npm ci --prefix web"])), [
    "release: line 11",
  ]);
  assert.deepEqual(writersRunningBuildCode(workflow("read", build)), []);
  // Publishing alone, and words that only look like a tool, are fine.
  const publish = [
    "      - name: Publish",
    "        run: |",
    "          # npm ci ran in the build job",
    '          gh release upload "${tag}" dist/nodevas-* --clobber',
    '          echo "go.mod and node_modules stay behind"',
  ];
  assert.deepEqual(writersRunningBuildCode(workflow("write", publish)), []);
  // A job's own permissions win over the workflow's.
  const own = workflow("write", build).replace("    runs-on:", "    permissions:\n      contents: read\n    runs-on:");
  assert.deepEqual(writersRunningBuildCode(own), []);
});

test("no job that can write runs project or dependency code", () => {
  const found = [];
  for (const name of readdirSync(workflows).filter((file) => /\.ya?ml$/.test(file)).sort()) {
    for (const where of writersRunningBuildCode(readFileSync(join(workflows, name), "utf8"))) {
      found.push(`${name} ${where}`);
    }
  }
  assert.deepEqual(found, []);
});

test("the check finds a job holding signing secrets that runs untrusted code", () => {
  const workflow = (steps, extra = []) =>
    [
      "permissions:",
      "  contents: read",
      "jobs:",
      "  sign:",
      "    runs-on: macos-14",
      ...extra,
      "    steps:",
      ...steps,
      "      - name: Sign",
      "        env:",
      "          CSC_LINK: ${{ secrets.MAC_CSC_LINK }}",
      '        run: codesign --sign "${identity}" app',
    ].join("\n");
  const checkout = ["      - uses: actions/checkout@0123456789abcdef0123456789abcdef01234567 # v7"];
  assert.deepEqual(secretHoldersRunningUntrustedCode(workflow(checkout)), ["sign: line 7"]);
  assert.deepEqual(secretHoldersRunningUntrustedCode(workflow(["      - run: npm ci --prefix desktop"])), [
    "sign: line 7",
  ]);
  const node = ["      - uses: actions/setup-node@0123456789abcdef0123456789abcdef01234567 # v7"];
  assert.deepEqual(secretHoldersRunningUntrustedCode(workflow(node)), ["sign: line 7"]);
  assert.deepEqual(secretHoldersRunningUntrustedCode(workflow(["      - uses: ./.github/actions/sign"])), [
    "sign: line 7",
  ]);
  // Downloading what another job built and signing it with Apple's tools is fine.
  const download = ["      - uses: actions/download-artifact@0123456789abcdef0123456789abcdef01234567 # v8"];
  assert.deepEqual(secretHoldersRunningUntrustedCode(workflow(download)), []);
  // The job's own token is not such a secret.
  const token = workflow(checkout).replace("secrets.MAC_CSC_LINK", "secrets.GITHUB_TOKEN");
  assert.deepEqual(secretHoldersRunningUntrustedCode(token), []);
  assert.deepEqual(secretHoldersOutsideRelease(workflow(download)), ["sign"]);
  assert.deepEqual(secretHoldersOutsideRelease(workflow(download, ["    environment: release"])), []);
});

test("no job holding signing secrets runs project or dependency code", () => {
  const found = [];
  for (const name of readdirSync(workflows).filter((file) => /\.ya?ml$/.test(file)).sort()) {
    const text = readFileSync(join(workflows, name), "utf8");
    for (const where of secretHoldersRunningUntrustedCode(text)) found.push(`${name} ${where}`);
    for (const job of secretHoldersOutsideRelease(text)) found.push(`${name} ${job}: outside the release environment`);
  }
  assert.deepEqual(found, []);
});

// Signing left the build job; the release still publishes what was signed,
// not the unsigned build.
test("the macOS release publishes what its signing job made", () => {
  const text = readFileSync(join(workflows, "release-macos.yml"), "utf8");
  const jobs = Object.fromEntries(jobsOf(text).map((job) => [job.name, job.body.join("\n")]));
  assert.ok(jobs["sign-macos"], "release-macos.yml has a sign-macos job");
  assert.match(jobs["sign-macos"], /needs:\s*build-macos/);
  assert.match(jobs["publish-macos"], /needs:[^\n]*sign-macos/);
  assert.match(jobs["publish-macos"], /name:\s*macos-signed/);
  assert.doesNotMatch(jobs["build-macos"], /secrets\./, "the build job is handed no secret");
});

// A signed or published artifact is only as trustworthy as every job that
// made it: the jobs that sign or publish (they hold a signing secret or a
// token that can write) and every job they need, whose output they sign or
// publish. The rules below cover all of them.

/** The jobs a job needs: "needs: a", "needs: [a, b]" or a list under needs. */
function needsOf(body) {
  const at = body.findIndex((line) => /^ {4}needs:/.test(code(line)));
  if (at === -1) return [];
  const inline = code(body[at]).replace(/^ {4}needs:/, "").trim();
  const items = inline
    ? inline.replace(/^\[|\]$/g, "").split(",")
    : block(body, at)
        .slice(1)
        .map((line) => code(line).trim().replace(/^- /, ""));
  return items.map((name) => name.trim().replace(/^(["'])(.*)\1$/, "$2")).filter(Boolean);
}

/** The jobs whose output is signed or published. */
function signedOrPublishedJobs(text) {
  const jobs = jobsOf(text);
  const byName = new Map(jobs.map((job) => [job.name, job]));
  const covered = new Set();
  const cover = (name) => {
    if (covered.has(name) || !byName.has(name)) return;
    covered.add(name);
    needsOf(byName.get(name).body).forEach(cover);
  };
  for (const job of jobs) {
    if (job.writes || job.body.some((line) => secretRef.test(code(line)))) cover(job.name);
  }
  return jobs.filter((job) => covered.has(job.name));
}

/** A step's with: inputs, a block scalar's lines joined. */
function inputsOf(lines) {
  const at = lines.findIndex((line) => /^\s*(- )?with:\s*$/.test(code(line)));
  if (at === -1) return {};
  const nested = block(lines, at).slice(1);
  const first = nested.find((line) => !blank(line));
  const inputs = {};
  nested.forEach((line, k) => {
    if (blank(line) || indent(line) !== indent(first)) return;
    const pair = /^\s*([\w-]+):\s*(.*?)\s*$/.exec(code(line));
    if (!pair) return;
    let value = pair[2];
    if (/^[|>][-+]?$/.test(value)) {
      value = block(nested, k)
        .slice(1)
        .map((l) => code(l).trim())
        .filter(Boolean)
        .join("\n");
    }
    inputs[pair[1]] = value.replace(/^(["'])(.*)\1$/, "$2");
  });
  return inputs;
}

/** The steps of a job: { action, inputs, line }, line being where its uses key is (or the step, without one). */
function stepsOf({ start, body }) {
  const at = body.findIndex((line) => /^ {4}steps:\s*$/.test(code(line)));
  if (at === -1) return [];
  const list = block(body, at);
  const first = list.slice(1).find((line) => !blank(line));
  const steps = [];
  list.forEach((line, k) => {
    if (k === 0 || blank(line) || indent(line) !== indent(first) || !code(line).trimStart().startsWith("- ")) return;
    const lines = block(list, k);
    const uses = Math.max(0, lines.findIndex((l) => /^\s*(- )?uses:/.test(code(l))));
    const action = /^\s*(?:- )?uses:\s*([^@\s]+)/.exec(code(lines[uses]))?.[1] ?? "";
    steps.push({ action, inputs: inputsOf(lines), line: start + at + k + uses + 1 });
  });
  return steps;
}

// Any run on the default branch can write the Actions cache a tag's run
// restores: every workflow of the repository shares it, and a step can read
// its job's cache token from the runner's memory. Go trusts the module
// sources and build outputs a cache hands it, and BuildKit the layers, so a
// cache another run wrote would go into a signed or published artifact. A
// job whose output is signed or published restores no cache: it downloads
// its dependencies again and checks them against go.sum and the lockfiles.

// The cache inputs a step can leave out and still get a cache.
const cacheDefaults = {
  "actions/setup-go": { cache: "true" },
  "actions/setup-node": { "package-manager-cache": "true" },
  "docker/setup-qemu-action": { "cache-image": "true" },
};
const cacheSwitch = /^(cache|[\w-]+-cache|cache-image|cache-binary)$/;
const switchedOn = (value) => !/^(false)?$/i.test(value);

/** The steps of jobs whose output is signed or published that restore a cache: "job: line". */
export function cachesInPublishingJobs(text) {
  const found = [];
  for (const job of signedOrPublishedJobs(text)) {
    for (const { action, inputs, line } of stepsOf(job)) {
      const all = { ...cacheDefaults[action], ...inputs };
      // setup-buildx caches the buildx it downloads, and downloads one only for a version.
      if (action === "docker/setup-buildx-action" && all.version && all["cache-binary"] === undefined) {
        all["cache-binary"] = "true";
      }
      const restores =
        /^actions\/cache(\/restore)?$/.test(action) ||
        Object.entries(all).some(([input, value]) => cacheSwitch.test(input) && switchedOn(value));
      if (restores) found.push(`${job.name}: line ${line}`);
    }
    // build-push-action's input, bake-action's *.cache-from, or docker buildx build's flag.
    job.body.forEach((line, k) => {
      if (/(^|[\s.-])cache-from\b/.test(code(line))) found.push(`${job.name}: line ${job.start + k + 1}`);
    });
  }
  return found.sort(byLine);
}

// A tag can be repointed, a digest cannot (see the Dockerfile). A job whose
// output is signed or published runs no third-party image by tag: whoever
// can repoint the tag runs code in the job, and setup-qemu runs its image
// privileged on the runner itself. Some images run without the step naming
// them: setup-qemu's (tonistiigi/binfmt:latest), setup-buildx's
// docker-container driver (moby/buildkit:buildx-stable-1), and the SBOM
// scanner BuildKit runs for an sbom attestation unless given a generator
// (docker/buildkit-syft-scanner:stable-1), whose output is published with
// the image.
const byDigest = /@sha256:[0-9a-f]{64}(?![0-9a-f])/;

/** Whether attestation settings (one per line) ask for an SBOM without naming its generator. */
const sbomWithoutGenerator = (value) =>
  value
    .split("\n")
    .some(
      (item) => /(^|[\s,=])type=sbom\b/.test(item) && !/\bgenerator=/.test(item) && !/\bdisabled=true\b/.test(item),
    );

/** The third-party images that jobs whose output is signed or published run by tag: "job: line". */
export function imagesByTagInPublishingJobs(text) {
  const found = new Set();
  for (const job of signedOrPublishedJobs(text)) {
    const at = (line) => found.add(`${job.name}: line ${line}`);
    job.body.forEach((line, k) => {
      const src = code(line);
      const refs = [
        /^\s*(?:- )?(?:image|container):\s*(\S.*)$/.exec(src)?.[1],
        /^\s*(?:- )?uses:\s*(docker:\/\/\S+)/.exec(src)?.[1],
        ...[...src.matchAll(/\b(?:image|generator)=([^\s,"']+)/g)].map((match) => match[1]),
        /\bdocker\s+(?:container\s+)?(?:run|pull|create)\b/.test(src) ? src : undefined,
      ];
      // docker buildx build --sbom=true, or --attest type=sbom.
      const sbomFlag = /--sbom\b(?![=\s]+false\b)/.test(src) ? `type=sbom,${src}` : /--attest\b/.test(src) ? src : "";
      if (refs.some((ref) => ref !== undefined && !byDigest.test(ref)) || sbomWithoutGenerator(sbomFlag)) {
        at(job.start + k + 1);
      }
    });
    for (const { action, inputs, line } of stepsOf(job)) {
      if (action === "docker/setup-qemu-action" && !inputs.image) at(line);
      const driver = inputs.driver || "docker-container";
      const ownImage = /\bimage=/.test(inputs["driver-opts"] ?? "");
      if (action === "docker/setup-buildx-action" && !["docker", "remote"].includes(driver) && !ownImage) at(line);
      // build-push-action and bake-action: sbom is shorthand for --attest type=sbom,<sbom>.
      const sbom = inputs.sbom && switchedOn(inputs.sbom) ? `type=sbom,${inputs.sbom}` : "";
      const attests = `${sbom}\n${inputs.attests ?? ""}`;
      if (/^docker\/(build-push|bake)-action$/.test(action) && sbomWithoutGenerator(attests)) at(line);
    }
  }
  return [...found].sort(byLine);
}

/** The images a Dockerfile builds from by tag, not digest: "line N". */
export function dockerfileImagesByTag(text) {
  const stages = new Set();
  const found = [];
  text.split(/\r?\n/).forEach((line, i) => {
    const syntax = /^#\s*syntax\s*=\s*(\S+)/i.exec(line);
    const from = /^\s*FROM\s+(?:--\S+\s+)*(\S+)(?:\s+AS\s+(\S+))?/i.exec(line);
    const copy = /^\s*COPY\s+(?:--\S+\s+)*?--from=(\S+)/i.exec(line);
    const image = syntax?.[1] ?? from?.[1] ?? copy?.[1];
    if (image !== undefined) {
      const stage = stages.has(image.toLowerCase()) || /^\d+$/.test(image) || image === "scratch";
      if (!stage && !byDigest.test(image)) found.push(`line ${i + 1}`);
    }
    if (from?.[2]) stages.add(from[2].toLowerCase());
  });
  return found;
}

/** A build job, a job that signs what it built, and a test job that does neither, each with these steps. */
const signedRelease = (steps) =>
  [
    "permissions:",
    "  contents: read",
    "jobs:",
    "  build:",
    "    runs-on: ubuntu-latest",
    "    steps:",
    ...steps,
    "  sign:",
    "    needs: [build]",
    "    runs-on: macos-14",
    "    steps:",
    "      - name: Sign",
    "        env:",
    "          CSC_LINK: ${{ secrets.MAC_CSC_LINK }}",
    '        run: codesign --sign "${identity}" app',
    "  test:",
    "    runs-on: ubuntu-latest",
    "    steps:",
    ...steps,
  ].join("\n");

test("the check finds a cache in a job whose output is signed or published", () => {
  const go = (...extra) => [
    "      - name: Set up Go",
    "        uses: actions/setup-go@0123456789abcdef0123456789abcdef01234567 # v7",
    "        with:",
    "          go-version-file: go.mod",
    ...extra,
  ];
  // setup-go caches unless told not to. The test job, whose output nothing
  // signs or publishes, may keep its cache.
  assert.deepEqual(cachesInPublishingJobs(signedRelease(go())), ["build: line 8"]);
  assert.deepEqual(cachesInPublishingJobs(signedRelease(go("          cache: true"))), ["build: line 8"]);
  assert.deepEqual(cachesInPublishingJobs(signedRelease(go("          cache: false"))), []);
  // setup-node: an explicit cache, or the one it turns on from package.json.
  const node = (...extra) => [
    "      - uses: actions/setup-node@0123456789abcdef0123456789abcdef01234567 # v7",
    "        with:",
    '          node-version: "22"',
    ...extra,
  ];
  assert.deepEqual(cachesInPublishingJobs(signedRelease(node("          package-manager-cache: false"))), []);
  assert.deepEqual(cachesInPublishingJobs(signedRelease(node())), ["build: line 7"]);
  const npmCache = node(
    "          package-manager-cache: false",
    "          cache: npm",
    "          cache-dependency-path: |",
    "            web/package-lock.json",
  );
  assert.deepEqual(cachesInPublishingJobs(signedRelease(npmCache)), ["build: line 7"]);
  const restore = ["      - uses: actions/cache/restore@0123456789abcdef0123456789abcdef01234567 # v6"];
  assert.deepEqual(cachesInPublishingJobs(signedRelease(restore)), ["build: line 7"]);
  // setup-qemu caches its image unless told not to.
  const qemu = (...extra) => ["      - uses: docker/setup-qemu-action@0123456789abcdef0123456789abcdef01234567", ...extra];
  assert.deepEqual(cachesInPublishingJobs(signedRelease(qemu())), ["build: line 7"]);
  assert.deepEqual(cachesInPublishingJobs(signedRelease(qemu("        with:", "          cache-image: false"))), []);
  // A BuildKit cache.
  const image = [
    "      - uses: docker/build-push-action@0123456789abcdef0123456789abcdef01234567",
    "        with:",
    "          push: true",
    "          cache-from: type=gha",
  ];
  assert.deepEqual(cachesInPublishingJobs(signedRelease(image)), ["build: line 10"]);
  const bake = [
    "      - uses: docker/bake-action@0123456789abcdef0123456789abcdef01234567",
    "        with:",
    "          set: |",
    "            *.cache-from=type=gha",
  ];
  assert.deepEqual(cachesInPublishingJobs(signedRelease(bake)), ["build: line 10"]);
  // A job whose token can write is covered on its own.
  const writer = ["permissions:", "  packages: write", "jobs:", "  image:", "    steps:", ...image].join("\n");
  assert.deepEqual(cachesInPublishingJobs(writer), ["image: line 9"]);
});

test("no job whose output is signed or published restores a cache", () => {
  const found = [];
  for (const name of readdirSync(workflows).filter((file) => /\.ya?ml$/.test(file)).sort()) {
    for (const where of cachesInPublishingJobs(readFileSync(join(workflows, name), "utf8"))) {
      found.push(`${name} ${where}`);
    }
  }
  assert.deepEqual(found, []);
});

test("the check finds a third-party image run by tag in a job whose output is published", () => {
  const digest = `@sha256:${"a".repeat(64)}`;
  // setup-qemu's default image is tonistiigi/binfmt:latest.
  const qemu = (...extra) => ["      - uses: docker/setup-qemu-action@0123456789abcdef0123456789abcdef01234567", ...extra];
  assert.deepEqual(imagesByTagInPublishingJobs(signedRelease(qemu())), ["build: line 7"]);
  const qemuTag = qemu("        with:", "          image: tonistiigi/binfmt:qemu-v10.2.3");
  assert.deepEqual(imagesByTagInPublishingJobs(signedRelease(qemuTag)), ["build: line 9"]);
  const qemuDigest = qemu("        with:", `          image: tonistiigi/binfmt:qemu-v10.2.3${digest}`);
  assert.deepEqual(imagesByTagInPublishingJobs(signedRelease(qemuDigest)), []);
  // setup-buildx's docker-container driver runs moby/buildkit:buildx-stable-1 unless given an image.
  const buildx = (...extra) => [
    "      - uses: docker/setup-buildx-action@0123456789abcdef0123456789abcdef01234567",
    ...extra,
  ];
  assert.deepEqual(imagesByTagInPublishingJobs(signedRelease(buildx())), ["build: line 7"]);
  const buildxTag = buildx("        with:", "          driver-opts: image=moby/buildkit:v0.35.2");
  assert.deepEqual(imagesByTagInPublishingJobs(signedRelease(buildxTag)), ["build: line 9"]);
  const buildxDigest = buildx("        with:", "          driver-opts: |", `            image=moby/buildkit:v0.35.2${digest}`);
  assert.deepEqual(imagesByTagInPublishingJobs(signedRelease(buildxDigest)), []);
  assert.deepEqual(imagesByTagInPublishingJobs(signedRelease(buildx("        with:", "          driver: docker"))), []);
  // An SBOM attestation runs docker/buildkit-syft-scanner:stable-1 unless given a generator.
  const image = (...extra) => [
    "      - uses: docker/build-push-action@0123456789abcdef0123456789abcdef01234567",
    "        with:",
    "          push: true",
    ...extra,
  ];
  assert.deepEqual(imagesByTagInPublishingJobs(signedRelease(image("          sbom: true"))), ["build: line 7"]);
  assert.deepEqual(imagesByTagInPublishingJobs(signedRelease(image("          sbom: false"))), []);
  assert.deepEqual(imagesByTagInPublishingJobs(signedRelease(image("          attests: type=sbom"))), ["build: line 7"]);
  const scanner = "docker/buildkit-syft-scanner:1.13.0";
  assert.deepEqual(imagesByTagInPublishingJobs(signedRelease(image(`          sbom: generator=${scanner}`))), [
    "build: line 10",
  ]);
  assert.deepEqual(imagesByTagInPublishingJobs(signedRelease(image(`          sbom: generator=${scanner}${digest}`))), []);
  const flag = ["      - run: docker buildx build --push --sbom=true ."];
  assert.deepEqual(imagesByTagInPublishingJobs(signedRelease(flag)), ["build: line 7"]);
  const pinnedFlag = [`      - run: docker buildx build --push --attest type=sbom,generator=${scanner}${digest} .`];
  assert.deepEqual(imagesByTagInPublishingJobs(signedRelease(pinnedFlag)), []);
  // An image a step runs, a service container, and docker run.
  assert.deepEqual(imagesByTagInPublishingJobs(signedRelease(["      - uses: docker://alpine:3.22"])), ["build: line 7"]);
  assert.deepEqual(imagesByTagInPublishingJobs(signedRelease([`      - uses: docker://alpine:3.22${digest}`])), []);
  assert.deepEqual(imagesByTagInPublishingJobs(signedRelease(["      - run: docker run --rm alpine:3.22 true"])), [
    "build: line 7",
  ]);
  const service = signedRelease([]).replace(
    "    runs-on: ubuntu-latest",
    "    runs-on: ubuntu-latest\n    services:\n      db:\n        image: postgres:17",
  );
  assert.deepEqual(imagesByTagInPublishingJobs(service), ["build: line 8"]);
  // A job that nothing signed or published needs is not covered here.
  const unpublished = signedRelease(qemu()).replace("needs: [build]", "needs: []");
  assert.deepEqual(imagesByTagInPublishingJobs(unpublished), []);
});

test("jobs whose output is signed or published run third-party images only by digest", () => {
  const found = [];
  for (const name of readdirSync(workflows).filter((file) => /\.ya?ml$/.test(file)).sort()) {
    for (const where of imagesByTagInPublishingJobs(readFileSync(join(workflows, name), "utf8"))) {
      found.push(`${name} ${where}`);
    }
  }
  assert.deepEqual(found, []);
});

test("the check finds a Dockerfile image named by tag", () => {
  const digest = `@sha256:${"b".repeat(64)}`;
  const dockerfile = (base) =>
    [
      `# syntax=docker/dockerfile:1${digest}`,
      `FROM --platform=$BUILDPLATFORM ${base} AS build`,
      "RUN make",
      "FROM scratch",
      "COPY --from=build /out /",
      "COPY --from=0 /out /again",
    ].join("\n");
  assert.deepEqual(dockerfileImagesByTag(dockerfile(`golang:1.26${digest}`)), []);
  assert.deepEqual(dockerfileImagesByTag(dockerfile("golang:1.26")), ["line 2"]);
  assert.deepEqual(dockerfileImagesByTag("# syntax=docker/dockerfile:1\nFROM scratch"), ["line 1"]);
  assert.deepEqual(dockerfileImagesByTag("FROM scratch\nCOPY --link --from=busybox:1 /bin/sh /sh"), ["line 2"]);
});

// container.yml's build job publishes the image the Dockerfile describes.
test("the published hub image builds from images pinned by digest", () => {
  const dockerfile = readFileSync(resolve(import.meta.dirname, "..", "..", "Dockerfile"), "utf8");
  assert.deepEqual(dockerfileImagesByTag(dockerfile), []);
});

// scripts/install.sh compares the time a runner build was pushed with the
// day of the last runner security fix (SECURITY_FLOOR), and reads that time
// from the manifest's org.opencontainers.image.created in exactly this form.
// The workflow writes it itself, so the form does not hang on what oras
// stamps when nobody says.
test("runner binaries are published with the push time install.sh reads", () => {
  const lines = readFileSync(join(workflows, "container.yml"), "utf8").split(/\r?\n/).map(code);
  const text = lines.join("\n");
  assert.match(text, /created="\$\(date -u \+%Y-%m-%dT%H:%M:%SZ\)"/);
  assert.match(text, /--annotation "org\.opencontainers\.image\.created=\$\{created\}"/);
  const pushes = lines.flatMap((line, i) => (/\boras push\b/.test(line) ? [i] : []));
  assert.equal(pushes.length, 2);
  for (const i of pushes) {
    // A push is one command over a few continued lines.
    let end = i;
    while (/\\\s*$/.test(lines[end])) end += 1;
    assert.match(lines.slice(i, end + 1).join("\n"), /"\$\{annotations\[@\]\}"/, `line ${i + 1}`);
  }
});

// The official golang image runs with GOTOOLCHAIN=local: one older than
// go.mod's go line cannot build the module at all (the hub image then stops
// being published, security fixes included), and a newer one builds the hub
// with a Go that CI neither tested nor scanned.
test("the hub image is built with the Go version go.mod names", () => {
  const root = resolve(import.meta.dirname, "..", "..");
  const want = /^go (\d+\.\d+(?:\.\d+)?)$/m.exec(readFileSync(join(root, "go.mod"), "utf8"))?.[1];
  assert.ok(want, "go.mod has a go line");
  const dockerfile = readFileSync(join(root, "Dockerfile"), "utf8");
  const built = [...dockerfile.matchAll(/^FROM\s+(?:--platform=\S+\s+)?golang:(\d+\.\d+(?:\.\d+)?)\b/gm)].map((m) => m[1]);
  assert.deepEqual(built, [want]);
});

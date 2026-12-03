import test from "node:test";
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const POLICY_SCRIPT = path.join(__dirname, "release-policy.sh");

function runGit(cwd, args) {
  return execFileSync("git", args, {
    cwd,
    encoding: "utf8",
    stdio: ["ignore", "pipe", "pipe"],
    env: {
      ...process.env,
      GIT_AUTHOR_NAME: "Vernier Test",
      GIT_AUTHOR_EMAIL: "test@vernier.local",
      GIT_COMMITTER_NAME: "Vernier Test",
      GIT_COMMITTER_EMAIL: "test@vernier.local",
    },
  }).trim();
}

function createRepoFixture(t) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "vernier-release-policy-"));
  t.after(() => {
    fs.rmSync(root, { recursive: true, force: true });
  });

  const bareDir = path.join(root, "origin.git");
  const workDir = path.join(root, "work");
  fs.mkdirSync(bareDir, { recursive: true });
  fs.mkdirSync(workDir, { recursive: true });

  runGit(bareDir, ["init", "--bare", "--initial-branch=main"]);
  runGit(workDir, ["init", "--initial-branch=main"]);
  runGit(workDir, ["remote", "add", "origin", bareDir]);

  let commitSeq = 0;
  function commitAndPush(message, fileContent) {
    commitSeq += 1;
    fs.writeFileSync(path.join(workDir, "version.txt"), fileContent ?? `commit-${commitSeq}\n`);
    runGit(workDir, ["add", "version.txt"]);
    runGit(workDir, ["commit", "-m", message]);
    runGit(workDir, ["push", "origin", "main"]);
    return runGit(workDir, ["rev-parse", "HEAD"]);
  }

  return { root, bareDir, workDir, commitAndPush };
}

function parseKeyValues(text) {
  const out = {};
  for (const rawLine of text.split(/\r?\n/)) {
    const line = rawLine.trim();
    if (!line) continue;
    const eq = line.indexOf("=");
    if (eq === -1) continue;
    out[line.slice(0, eq)] = line.slice(eq + 1);
  }
  return out;
}

function runPolicy(cwd, version, envOverrides = {}) {
  const stdout = execFileSync("bash", [POLICY_SCRIPT, version], {
    cwd,
    encoding: "utf8",
    stdio: ["ignore", "pipe", "pipe"],
    env: {
      ...process.env,
      GITHUB_EVENT_NAME: "push",
      GITHUB_REF: "refs/heads/main",
      GITHUB_OUTPUT: "",
      ...envOverrides,
    },
  });
  return parseKeyValues(stdout);
}

test("stable first push enables both versioned and rolling releases", (t) => {
  const { root, workDir, commitAndPush } = createRepoFixture(t);
  commitAndPush("release 0.1.0", "0.1.0\n");

  const ghOutputPath = path.join(root, "github_output.txt");
  const res = runPolicy(workDir, "0.1.0", { GITHUB_OUTPUT: ghOutputPath });

  assert.equal(res.version, "0.1.0");
  assert.equal(res.tag, "v0.1.0");
  assert.equal(res.versioned, "true");
  assert.equal(res.rolling, "true");
  assert.equal(res.prerelease, "false");

  const fileOutputs = parseKeyValues(fs.readFileSync(ghOutputPath, "utf8"));
  assert.equal(fileOutputs.versioned, "true");
  assert.equal(fileOutputs.rolling, "true");
  assert.equal(fileOutputs.prerelease, "false");
});

test("beta and rc pushes isolate prerelease from rolling latest", (t) => {
  const { workDir, commitAndPush } = createRepoFixture(t);
  commitAndPush("release 0.1.0", "0.1.0\n");
  runGit(workDir, ["tag", "v0.1.0"]);
  runGit(workDir, ["push", "origin", "v0.1.0"]);

  commitAndPush("release 0.2.0-beta.1", "0.2.0-beta.1\n");
  const betaRes = runPolicy(workDir, "0.2.0-beta.1");
  assert.equal(betaRes.versioned, "true");
  assert.equal(betaRes.rolling, "false");
  assert.equal(betaRes.prerelease, "true");

  runGit(workDir, ["tag", "v0.2.0-beta.1"]);
  runGit(workDir, ["push", "origin", "v0.2.0-beta.1"]);

  commitAndPush("release 0.2.0-rc.1", "0.2.0-rc.1\n");
  const rcRes = runPolicy(workDir, "0.2.0-rc.1");
  assert.equal(rcRes.versioned, "true");
  assert.equal(rcRes.rolling, "false");
  assert.equal(rcRes.prerelease, "true");

  // Unchanged prerelease push skips both versioned and rolling.
  runGit(workDir, ["tag", "v0.2.0-rc.1"]);
  runGit(workDir, ["push", "origin", "v0.2.0-rc.1"]);
  commitAndPush("docs tweak during rc", "0.2.0-rc.1-docs\n");
  const unchangedRc = runPolicy(workDir, "0.2.0-rc.1");
  assert.equal(unchangedRc.versioned, "false");
  assert.equal(unchangedRc.rolling, "false");
  assert.equal(unchangedRc.prerelease, "true");
});

test("unchanged version push skips versioned release", (t) => {
  const { workDir, commitAndPush } = createRepoFixture(t);
  commitAndPush("release 0.1.0", "0.1.0\n");
  runGit(workDir, ["tag", "-a", "v0.1.0", "-m", "Vernier v0.1.0"]);
  runGit(workDir, ["push", "origin", "v0.1.0"]);

  commitAndPush("docs tweak without version bump", "0.1.0-docs\n");
  const res = runPolicy(workDir, "0.1.0");
  assert.equal(res.versioned, "false");
  assert.equal(res.prerelease, "false");
  assert.equal(res.rolling, "true");
});

test("pull_request event disables both versioned and rolling releases", (t) => {
  const { workDir, commitAndPush } = createRepoFixture(t);
  commitAndPush("feature commit", "0.2.0\n");

  const prRes = runPolicy(workDir, "0.2.0", {
    GITHUB_EVENT_NAME: "pull_request",
    GITHUB_REF: "refs/pull/42/merge",
  });
  assert.equal(prRes.versioned, "false");
  assert.equal(prRes.rolling, "false");
  assert.equal(prRes.prerelease, "false");

  const branchRes = runPolicy(workDir, "0.2.0", {
    GITHUB_EVENT_NAME: "push",
    GITHUB_REF: "refs/heads/feature/ci",
  });
  assert.equal(branchRes.versioned, "false");
  assert.equal(branchRes.rolling, "false");
});

test("rerun of older commit never regresses rolling latest", (t) => {
  const { workDir, commitAndPush } = createRepoFixture(t);
  const shaV1 = commitAndPush("release 0.1.0", "0.1.0\n");
  runGit(workDir, ["tag", "-a", "v0.1.0", "-m", "Vernier v0.1.0"]);
  runGit(workDir, ["push", "origin", "v0.1.0"]);

  commitAndPush("release 0.2.0", "0.2.0\n");
  runGit(workDir, ["tag", "-a", "v0.2.0", "-m", "Vernier v0.2.0"]);
  runGit(workDir, ["push", "origin", "v0.2.0"]);

  // Simulate GitHub Actions re-running the workflow on the older v0.1.0 commit.
  runGit(workDir, ["checkout", "--detach", shaV1]);

  const rerunRes = runPolicy(workDir, "0.1.0");
  assert.equal(rerunRes.rolling, "false");
  assert.equal(rerunRes.versioned, "true");
  assert.equal(rerunRes.prerelease, "false");
});

test("higher stable tag prevents older version on main from regressing latest", (t) => {
  const { workDir, commitAndPush } = createRepoFixture(t);
  commitAndPush("release 0.2.0", "0.2.0\n");
  runGit(workDir, ["tag", "v0.2.0"]);
  runGit(workDir, ["push", "origin", "v0.2.0"]);

  commitAndPush("hotfix 0.1.9", "0.1.9\n");
  const res = runPolicy(workDir, "0.1.9");
  assert.equal(res.versioned, "true");
  assert.equal(res.rolling, "false");
  assert.equal(res.prerelease, "false");
});

test("regressive pre-release after stable or higher pre-release is rejected", (t) => {
  const { workDir, commitAndPush } = createRepoFixture(t);
  commitAndPush("release 0.1.0", "0.1.0\n");
  runGit(workDir, ["tag", "v0.1.0"]);
  runGit(workDir, ["push", "origin", "v0.1.0"]);

  // Pushing 0.1.0-beta.2 after stable v0.1.0 must fail (0.1.0-beta.2 < 0.1.0).
  commitAndPush("bad beta 0.1.0-beta.2", "0.1.0-beta.2\n");
  assert.throws(() => {
    runPolicy(workDir, "0.1.0-beta.2");
  });

  // Pushing 0.2.0-rc.1 succeeds, then pushing lower 0.2.0-beta.2 must fail.
  const rcSha = commitAndPush("release 0.2.0-rc.1", "0.2.0-rc.1\n");
  const rcRes = runPolicy(workDir, "0.2.0-rc.1");
  assert.equal(rcRes.versioned, "true");
  runGit(workDir, ["tag", "v0.2.0-rc.1", rcSha]);
  runGit(workDir, ["push", "origin", "v0.2.0-rc.1"]);

  commitAndPush("regressive 0.2.0-beta.2", "0.2.0-beta.2\n");
  assert.throws(() => {
    runPolicy(workDir, "0.2.0-beta.2");
  });

  // Idempotent re-run on the already-tagged v0.2.0-rc.1 commit remains allowed.
  runGit(workDir, ["checkout", "--detach", rcSha]);
  const rerunRc = runPolicy(workDir, "0.2.0-rc.1");
  assert.equal(rerunRc.versioned, "true");
  assert.equal(rerunRc.prerelease, "true");
});

test("invalid semver input exits with non-zero status", (t) => {
  const { workDir, commitAndPush } = createRepoFixture(t);
  commitAndPush("init", "0.1.0\n");

  assert.throws(() => {
    runPolicy(workDir, "not-a-version");
  });
});

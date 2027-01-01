// Tests for push-base.sh. Run: node --test scripts/ci/push-base.test.mjs
// Uses real temporary git repositories (bare origin + clone) to verify normal
// multi-commit pushes, fetched force-pushed commits, and empty-tree fallbacks.
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { afterEach, beforeEach, describe, it } from "node:test";
import { fileURLToPath } from "node:url";
import { shell, shellPath } from "../test-support.mjs";

const repo = path.resolve(
	path.dirname(fileURLToPath(import.meta.url)),
	"../..",
);
const script = path.join(repo, "scripts/ci/push-base.sh");

const GIT_ENV = {
	GIT_CONFIG_GLOBAL: "/dev/null",
	GIT_CONFIG_SYSTEM: "/dev/null",
	// Background maintenance could still write to a repository being deleted.
	GIT_CONFIG_COUNT: "1",
	GIT_CONFIG_KEY_0: "maintenance.auto",
	GIT_CONFIG_VALUE_0: "false",
	GIT_AUTHOR_NAME: "Test",
	GIT_AUTHOR_EMAIL: "test@example.com",
	GIT_COMMITTER_NAME: "Test",
	GIT_COMMITTER_EMAIL: "test@example.com",
};

const ALL_ZEROS = "0000000000000000000000000000000000000000";

let root;
let originDir;
let workDir;

/**
 * Runs a git command with isolated configuration and asserts it succeeds.
 * @param {string[]} args Arguments passed to git.
 * @param {string} [cwd] Working directory for the command.
 * @param {string} [input] Text for git's stdin.
 * @returns {string} Trimmed stdout from git.
 */
function git(args, cwd = workDir, input = "") {
	const result = spawnSync("git", args, {
		cwd,
		input,
		encoding: "utf8",
		env: { ...process.env, ...GIT_ENV },
	});
	assert.equal(
		result.status,
		0,
		`git ${args.join(" ")} failed: ${result.stdout}${result.stderr}`,
	);
	return result.stdout.trim();
}

/**
 * Commits a file straight to the index; push-base.sh never reads the files.
 * @param {string} dir Repository directory.
 * @param {string} file Path relative to dir.
 * @param {string} content File contents.
 * @param {string} message Commit message.
 * @returns {string} New HEAD commit SHA.
 */
function commitFile(dir, file, content, message) {
	const blob = git(["hash-object", "-w", "--stdin"], dir, content);
	git(["update-index", "--add", "--cacheinfo", `100644,${blob},${file}`], dir);
	git(["commit", "-m", message], dir);
	return git(["rev-parse", "HEAD"], dir);
}

/**
 * Runs push-base.sh in the given repository.
 * @param {string[]} args Arguments passed to push-base.sh.
 * @param {string} [cwd] Working directory.
 * @returns {import("node:child_process").SpawnSyncReturns<string>}
 */
function runPushBase(args, cwd = workDir) {
	return spawnSync(shell("bash"), [script, ...args], {
		cwd,
		encoding: "utf8",
		env: {
			...process.env,
			...GIT_ENV,
			PATH: shellPath(),
		},
	});
}

beforeEach(() => {
	root = fs.mkdtempSync(path.join(os.tmpdir(), "push-base-"));
	originDir = path.join(root, "origin.git");
	workDir = path.join(root, "work");

	git(["init", "--bare", "-b", "main", originDir], root);
	git(["clone", originDir, workDir], root);
	commitFile(workDir, "README.md", "hello\n", "initial commit");
	git(["branch", "-M", "main"]);
	git(["push", "-u", "origin", "main"]);
});

afterEach(() => fs.rmSync(root, { recursive: true, force: true }));

describe("push-base.sh", () => {
	it("returns before for a multi-commit push so the diff includes every commit", () => {
		const before = git(["rev-parse", "HEAD"]);
		commitFile(workDir, "a.txt", "one\n", "first commit");
		commitFile(workDir, "b.txt", "two\n", "second commit");
		commitFile(workDir, "c.txt", "three\n", "third commit");

		const result = runPushBase([before]);
		assert.equal(result.status, 0, result.stdout + result.stderr);
		const base = result.stdout.trim();
		assert.equal(base, before);

		const changed = git(["diff", "--name-only", base, "HEAD"]).split("\n");
		assert.deepEqual(changed.sort(), ["a.txt", "b.txt", "c.txt"]);
	});

	it("falls back to an empty-tree commit for an all-zeros before SHA", () => {
		commitFile(workDir, "dir/file.txt", "data\n", "add file");

		const result = runPushBase([ALL_ZEROS]);
		assert.equal(result.status, 0, result.stdout + result.stderr);
		assert.match(result.stderr, /empty tree/);
		const base = result.stdout.trim();
		assert.match(base, /^[0-9a-f]{40}$/);

		const changed = git(["diff", "--name-only", base, "HEAD"]).split("\n");
		const tracked = git(["ls-files"]).split("\n");
		assert.deepEqual(changed.sort(), tracked.sort());
	});

	it("falls back to an empty-tree commit for a SHA that never existed", () => {
		commitFile(workDir, "other.txt", "data\n", "add other");
		const missing = "1234567890abcdef1234567890abcdef12345678";

		const result = runPushBase([missing]);
		assert.equal(result.status, 0, result.stdout + result.stderr);
		assert.match(result.stderr, /empty tree/);
		const base = result.stdout.trim();
		assert.match(base, /^[0-9a-f]{40}$/);

		const changed = git(["diff", "--name-only", base, "HEAD"]).split("\n");
		const tracked = git(["ls-files"]).split("\n");
		assert.deepEqual(changed.sort(), tracked.sort());
	});

	it("fetches a commit that only origin still has after a force push", () => {
		git(["config", "uploadpack.allowAnySHA1InWant", "true"], originDir);
		const initial = git(["rev-parse", "HEAD"]);
		const removed = commitFile(workDir, "old.txt", "old\n", "removed commit");
		git(["push", "origin", "main"]);

		git(["reset", "--hard", initial]);
		commitFile(workDir, "new.txt", "new\n", "replacement commit");
		git(["push", "--force", "origin", "main"]);

		const freshDir = path.join(root, "fresh");
		// A local clone would copy the removed commit too.
		git(["clone", "--no-local", originDir, freshDir], root);
		const local = spawnSync("git", ["cat-file", "-e", removed], {
			cwd: freshDir,
		});
		assert.notEqual(local.status, 0, "the clone must not have the commit yet");

		const result = runPushBase([removed], freshDir);
		assert.equal(result.status, 0, result.stdout + result.stderr);
		assert.equal(result.stdout.trim(), removed);

		const changed = git(["diff", "--name-only", removed, "HEAD"], freshDir)
			.split("\n")
			.sort();
		assert.deepEqual(changed, ["new.txt", "old.txt"]);
	});
});

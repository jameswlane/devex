// Tests for the release tag push script. Run: pnpm release:test
// Uses real git repositories with a bare origin and server-side hooks to
// verify per-tag pushes, retries, and error reporting.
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
const script = path.join(repo, "scripts/release/push-tags.sh");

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

const TAGS = [
	"v0.1.0",
	"packages/package-manager-brew/v0.5.0",
	"packages/package-manager-apt/v0.5.0",
];

let root;
let originDir;
let workDir;
let attemptsLog;
let receivesLog;

/**
 * Runs a git command with isolated configuration and asserts it succeeds.
 * @param {string[]} args Arguments passed to git.
 * @param {string} [cwd] Working directory for the command.
 * @returns {string} Trimmed stdout from git.
 */
function git(args, cwd = workDir) {
	const result = spawnSync("git", args, {
		cwd,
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
 * Installs an executable hook script in the bare origin repository.
 * @param {string} name Hook filename, such as "update" or "post-receive".
 * @param {string} content Full shell script body.
 */
function installHook(name, content) {
	const hookPath = path.join(originDir, "hooks", name);
	fs.writeFileSync(hookPath, content, { mode: 0o755 });
}

/**
 * Installs an update hook that logs every attempted ref and rejects configured tags.
 * @param {{ rejectOnce?: string[], rejectAlways?: string[] }} [options]
 */
function installUpdateHook({ rejectOnce = [], rejectAlways = [] } = {}) {
	const onceRefs = rejectOnce.map((tag) => `refs/tags/${tag}`).join(" ");
	const alwaysRefs = rejectAlways.map((tag) => `refs/tags/${tag}`).join(" ");
	const seenDir = path.join(root, "seen");
	fs.mkdirSync(seenDir, { recursive: true });

	installHook(
		"update",
		`#!/usr/bin/env bash
ref="$1"
printf '%s\\n' "$ref" >> "${attemptsLog}"

for always in ${alwaysRefs}; do
	if [ "$ref" = "$always" ]; then
		echo "Internal Server Error" >&2
		exit 1
	fi
done

for once in ${onceRefs}; do
	if [ "$ref" = "$once" ]; then
		marker="${seenDir}/$(printf '%s' "$ref" | tr '/' '_')"
		if [ ! -f "$marker" ]; then
			touch "$marker"
			echo "Internal Server Error" >&2
			exit 1
		fi
	fi
done
`,
	);
}

/**
 * Runs push-tags.sh in the temporary work repository with zero retry delays.
 * @param {string[]} tags Tag names passed to the script.
 * @returns {import("node:child_process").SpawnSyncReturns<string>}
 */
function runPushTags(tags) {
	return spawnSync(shell("bash"), [script, ...tags], {
		cwd: workDir,
		encoding: "utf8",
		env: {
			...process.env,
			...GIT_ENV,
			PATH: shellPath(),
			PUSH_TAGS_RETRY_DELAYS: "0 0 0",
		},
	});
}

/**
 * Returns non-empty lines from a log file, or an empty array if absent.
 * @param {string} filePath Absolute path to the log file.
 * @returns {string[]}
 */
function readLines(filePath) {
	if (!fs.existsSync(filePath)) {
		return [];
	}
	return fs.readFileSync(filePath, "utf8").trim().split("\n").filter(Boolean);
}

/**
 * Lists tags currently present in the bare origin repository.
 * @returns {string[]}
 */
function remoteTags() {
	const output = git(["tag", "-l"], originDir);
	return output ? output.split("\n") : [];
}

beforeEach(() => {
	root = fs.mkdtempSync(path.join(os.tmpdir(), "push-tags-"));
	originDir = path.join(root, "origin.git");
	workDir = path.join(root, "work");
	attemptsLog = path.join(root, "attempts.log");
	receivesLog = path.join(root, "receives.log");

	git(["init", "--bare", originDir], root);
	git(["init", workDir], root);
	git(["remote", "add", "origin", originDir]);
	git(["commit", "--allow-empty", "-m", "initial commit"]);
	for (const tag of TAGS) {
		git(["tag", tag]);
	}

	installHook(
		"post-receive",
		`#!/usr/bin/env bash
count=0
while read -r _old _new _ref; do
	count=$((count + 1))
done
printf '%s\\n' "$count" >> "${receivesLog}"
`,
	);
	installUpdateHook();
});

afterEach(() => fs.rmSync(root, { recursive: true, force: true }));

describe("push-tags.sh", () => {
	it("pushes every tag, each in its own push", () => {
		const result = runPushTags(TAGS);
		assert.equal(result.status, 0, result.stdout + result.stderr);
		assert.deepEqual(remoteTags().sort(), [...TAGS].sort());
		assert.deepEqual(readLines(receivesLog), ["1", "1", "1"]);
	});

	it("retries a tag rejected once and lands it along with later tags", () => {
		const flaky = TAGS[1];
		installUpdateHook({ rejectOnce: [flaky] });

		const result = runPushTags(TAGS);
		assert.equal(result.status, 0, result.stdout + result.stderr);
		assert.deepEqual(remoteTags().sort(), [...TAGS].sort());
		assert.deepEqual(
			readLines(attemptsLog).filter((ref) => ref === `refs/tags/${flaky}`),
			[`refs/tags/${flaky}`, `refs/tags/${flaky}`],
		);
	});

	it("pushes other tags and reports a permanently rejected tag after 4 attempts", () => {
		const broken = TAGS[1];
		const others = TAGS.filter((tag) => tag !== broken);
		installUpdateHook({ rejectAlways: [broken] });

		const result = runPushTags(TAGS);
		assert.equal(result.status, 1);
		assert.deepEqual(remoteTags().sort(), [...others].sort());
		assert.equal(
			readLines(attemptsLog).filter((ref) => ref === `refs/tags/${broken}`)
				.length,
			4,
		);

		const errorLines = result.stdout
			.split("\n")
			.filter((line) => line.startsWith("::error::"));
		assert.equal(errorLines.length, 1);
		assert.ok(errorLines[0].includes(broken));
		for (const tag of others) {
			assert.ok(
				!errorLines[0].includes(tag),
				`error annotation should not name pushed tag ${tag}`,
			);
		}
	});
});

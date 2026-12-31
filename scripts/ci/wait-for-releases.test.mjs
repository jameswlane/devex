// Tests for wait-for-releases.sh. Run: node --test scripts/ci/wait-for-releases.test.mjs
// Uses a fake gh command on PATH to exercise active runs, late-arriving runs,
// transient/permanent gh failures, unreadable output, and timeouts.
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { afterEach, beforeEach, describe, it } from "node:test";
import { fileURLToPath } from "node:url";
import { isolatedPath, shell } from "../test-support.mjs";

const repo = path.resolve(
	path.dirname(fileURLToPath(import.meta.url)),
	"../..",
);
const script = path.join(repo, "scripts/ci/wait-for-releases.sh");

const cwd = process.cwd();
let root;

/**
 * Installs a fake gh in the temporary directory that gives one response per
 * call and repeats the last one. It counts its calls in the file "calls".
 * @param {Array<{status?: number, output: string}>} responses
 */
function setResponses(responses) {
	const cases = responses.map(({ status = 0, output }, i) => {
		const call = i === responses.length - 1 ? "*" : i;
		return `${call}) echo '${output.trim()}'; exit ${status} ;;`;
	});
	fs.writeFileSync("calls", "0");
	fs.writeFileSync(
		"bin/gh",
		`#!/bin/sh
n=$(cat calls)
echo "$((n + 1))" > calls
case "$n" in
${cases.join("\n")}
esac
`,
		{ mode: 0o755 },
	);
}

/**
 * Returns how many times the fake gh command was called.
 * @returns {number}
 */
function callCount() {
	return Number(fs.readFileSync("calls", "utf8").trim());
}

/**
 * Runs wait-for-releases.sh with short timeouts and the fake gh on PATH.
 * @param {Record<string, string>} [env]
 * @returns {import("node:child_process").SpawnSyncReturns<string>}
 */
function runWait(env = {}) {
	return spawnSync(shell("bash"), [script], {
		encoding: "utf8",
		env: {
			PATH: isolatedPath(
				path.join(root, "bin"),
				path.dirname(process.execPath),
			),
			GITHUB_REPOSITORY: "jameswlane/devex",
			GITHUB_SHA: "abc1234",
			WAIT_TIMEOUT_SECONDS: "15",
			WAIT_QUIET_SECONDS: "2",
			WAIT_POLL_INTERVAL: "1",
			...env,
		},
	});
}

beforeEach(() => {
	root = fs.mkdtempSync(path.join(os.tmpdir(), "wait-releases-"));
	process.chdir(root);
	fs.mkdirSync("bin");
});

afterEach(() => process.chdir(cwd));
afterEach(() => fs.rmSync(root, { recursive: true, force: true }));

describe("wait-for-releases.sh", () => {
	it("waits while a release workflow is active and exits 0 once idle", () => {
		setResponses([
			{
				output: JSON.stringify([
					{ name: "goreleaser", status: "in_progress" },
					{ name: "CI", status: "in_progress" },
				]),
			},
			{
				output: JSON.stringify([
					{ name: "goreleaser", status: "completed" },
					{ name: "CI", status: "in_progress" },
				]),
			},
		]);

		const res = runWait();
		assert.equal(res.status, 0, res.stdout + res.stderr);
		assert.match(res.stdout, /goreleaser: in_progress/);
		assert.match(res.stdout, /have been idle for 2 seconds/);
		assert.ok(callCount() >= 2, `expected >= 2 polls, got ${callCount()}`);
	});

	it("resets the quiet period when a release run appears late", () => {
		setResponses([
			{ output: "[]" },
			{
				output: JSON.stringify([
					{ name: "Sync Registry Database", status: "queued" },
				]),
			},
			{
				output: JSON.stringify([
					{ name: "Sync Registry Database", status: "completed" },
				]),
			},
		]);

		const res = runWait({ WAIT_QUIET_SECONDS: "3", WAIT_POLL_INTERVAL: "1" });
		assert.equal(res.status, 0, res.stdout + res.stderr);
		assert.match(res.stdout, /Sync Registry Database: queued/);
		assert.ok(callCount() >= 3, `expected >= 3 polls, got ${callCount()}`);
	});

	it("exits 1 with an error annotation on timeout", () => {
		setResponses([
			{
				output: JSON.stringify([
					{ name: "release components", status: "in_progress" },
				]),
			},
		]);

		const res = runWait({ WAIT_TIMEOUT_SECONDS: "2", WAIT_POLL_INTERVAL: "1" });
		assert.equal(res.status, 1);
		assert.match(
			res.stdout,
			/^::error::Timed out waiting for release workflows for abc1234/m,
		);
	});

	it("survives a failed gh call and unreadable output, then succeeds", () => {
		setResponses([
			{ status: 1, output: "HTTP 502 Bad Gateway\n" },
			{ status: 0, output: "not valid json\n" },
			{ output: "[]" },
		]);

		const res = runWait();
		assert.equal(res.status, 0, res.stdout + res.stderr);
		assert.match(res.stderr, /gh run list failed/);
		assert.match(res.stderr, /Could not parse gh run list output/);
		assert.ok(callCount() >= 3, `expected >= 3 polls, got ${callCount()}`);
	});

	it("exits 1 when gh keeps failing until the deadline", () => {
		setResponses([{ status: 1, output: "API unavailable\n" }]);

		const res = runWait({ WAIT_TIMEOUT_SECONDS: "2", WAIT_POLL_INTERVAL: "1" });
		assert.equal(res.status, 1);
		assert.match(res.stderr, /gh run list failed/);
		assert.match(
			res.stdout,
			/^::error::Timed out waiting for release workflows for abc1234/m,
		);
	});
});

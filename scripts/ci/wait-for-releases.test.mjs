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

let root;
let counterFile;
let responsesDir;

/**
 * Writes per-call response files read by the pure-shell fake gh command.
 * Once past the last entry, the final response repeats.
 * @param {Array<{status?: number, output: string}>} responses
 */
function setResponses(responses) {
	fs.rmSync(responsesDir, { recursive: true, force: true });
	fs.mkdirSync(responsesDir, { recursive: true });
	fs.writeFileSync(
		path.join(responsesDir, "max"),
		String(responses.length - 1),
	);
	for (let i = 0; i < responses.length; i++) {
		fs.writeFileSync(path.join(responsesDir, `out-${i}`), responses[i].output);
		fs.writeFileSync(
			path.join(responsesDir, `code-${i}`),
			String(responses[i].status ?? 0),
		);
	}
	fs.writeFileSync(counterFile, "0");
}

/**
 * Returns how many times the fake gh command was called.
 * @returns {number}
 */
function callCount() {
	return Number(fs.readFileSync(counterFile, "utf8").trim());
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
			FAKE_COUNTER: counterFile,
			FAKE_RESPONSES_DIR: responsesDir,
			...env,
		},
	});
}

beforeEach(() => {
	root = fs.mkdtempSync(path.join(os.tmpdir(), "wait-releases-"));
	counterFile = path.join(root, "count");
	responsesDir = path.join(root, "responses");
	const binDir = path.join(root, "bin");
	fs.mkdirSync(binDir, { recursive: true });

	const fakeGh = path.join(binDir, "gh");
	fs.writeFileSync(
		fakeGh,
		`#!/bin/sh
n=$(cat "$FAKE_COUNTER")
printf '%s' "$((n + 1))" > "$FAKE_COUNTER"
max=$(cat "$FAKE_RESPONSES_DIR/max")
if [ "$n" -gt "$max" ]; then
	n="$max"
fi
cat "$FAKE_RESPONSES_DIR/out-$n"
exit "$(cat "$FAKE_RESPONSES_DIR/code-$n")"
`,
		{ mode: 0o755 },
	);
});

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

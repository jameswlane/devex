// Tests for check-cli-version.sh. Run: node --test scripts/ci/check-cli-version.test.mjs
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import path from "node:path";
import { describe, it } from "node:test";
import { fileURLToPath } from "node:url";
import { shell } from "../test-support.mjs";

const repo = path.resolve(
	path.dirname(fileURLToPath(import.meta.url)),
	"../..",
);
const script = path.join(repo, "scripts/ci/check-cli-version.sh");

/**
 * Runs check-cli-version.sh with the given arguments.
 * @param {string[]} args Arguments passed to the script.
 * @returns {import("node:child_process").SpawnSyncReturns<string>}
 */
function run(args) {
	return spawnSync(shell("bash"), [script, ...args], {
		encoding: "utf8",
	});
}

describe("check-cli-version.sh", () => {
	it("accepts an equal version for both exact and at-least", () => {
		for (const mode of ["exact", "at-least"]) {
			const res = run([mode, "v0.95.28", "devex version 0.95.28"]);
			assert.equal(res.status, 0, res.stdout + res.stderr);
		}
	});

	it("accepts a newer version for at-least and rejects it for exact", () => {
		const atLeast = run(["at-least", "v0.95.28", "devex version 0.95.29"]);
		assert.equal(atLeast.status, 0, atLeast.stdout + atLeast.stderr);

		const newerMinor = run(["at-least", "v0.95.28", "devex version 0.96.0"]);
		assert.equal(newerMinor.status, 0, newerMinor.stdout + newerMinor.stderr);

		const newerMajor = run(["at-least", "v0.95.28", "devex version 1.0.0"]);
		assert.equal(newerMajor.status, 0, newerMajor.stdout + newerMajor.stderr);

		const exact = run(["exact", "v0.95.28", "devex version 0.95.29"]);
		assert.equal(exact.status, 1);
		assert.match(
			exact.stdout,
			/^::error::Expected v0\.95\.28, got: devex version 0\.95\.29/m,
		);
	});

	it("rejects an older version for both exact and at-least", () => {
		const atLeast = run(["at-least", "v0.95.28", "devex version 0.95.27"]);
		assert.equal(atLeast.status, 1);
		assert.match(
			atLeast.stdout,
			/^::error::Expected at least v0\.95\.28, got: devex version 0\.95\.27/m,
		);

		const exact = run(["exact", "v0.95.28", "devex version 0.95.27"]);
		assert.equal(exact.status, 1);
		assert.match(
			exact.stdout,
			/^::error::Expected v0\.95\.28, got: devex version 0\.95\.27/m,
		);
	});

	it("compares version components numerically rather than as text", () => {
		const newer = run(["at-least", "v0.95.9", "devex version 0.95.28"]);
		assert.equal(newer.status, 0, newer.stdout + newer.stderr);

		const older = run(["at-least", "v0.95.28", "devex version 0.95.9"]);
		assert.equal(older.status, 1);
		assert.match(older.stdout, /^::error::Expected at least v0\.95\.28, got:/m);

		const minorNewer = run(["at-least", "v0.9.99", "devex version 0.10.0"]);
		assert.equal(minorNewer.status, 0, minorNewer.stdout + minorNewer.stderr);
	});

	it("rejects a longer patch number in exact mode instead of matching a prefix", () => {
		const res = run(["exact", "v0.95.2", "devex version 0.95.27"]);
		assert.equal(res.status, 1);
		assert.match(
			res.stdout,
			/^::error::Expected v0\.95\.2, got: devex version 0\.95\.27/m,
		);
	});

	it("fails when the output has no release version", () => {
		for (const output of [
			"",
			"devex version dev",
			"something else",
			"devex version 0.95.28-rc.1",
			"devex version 0.95.29-SNAPSHOT-1a2b3c4",
			"devex version 0.95.28.1",
		]) {
			const res = run(["at-least", "v0.95.28", output]);
			assert.equal(res.status, 1, `output=${JSON.stringify(output)}`);
			assert.match(res.stdout, /^::error::Expected at least v0\.95\.28, got:/m);
			assert.equal(run(["exact", "v0.95.28", output]).status, 1);
		}
	});

	it("exits 2 on wrong usage", () => {
		for (const args of [
			[],
			["exact", "v0.95.28"],
			["exact", "v0.95.28", "devex version 0.95.28", "extra"],
			["unknown", "v0.95.28", "devex version 0.95.28"],
			["exact", "not-a-version", "devex version 0.95.28"],
		]) {
			const res = run(args);
			assert.equal(res.status, 2, `args=${JSON.stringify(args)}`);
		}
	});
});

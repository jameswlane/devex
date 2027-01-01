/* eslint-disable security/detect-non-literal-fs-filename -- for Codacy: the tests open paths they build themselves */
// Tests for the rules the repository settings rely on. Run: pnpm ci:test
// This job runs without node_modules, so the workflows are read as text.
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { describe, it } from "node:test";
import { fileURLToPath } from "node:url";

const workflows = path.resolve(
	path.dirname(fileURLToPath(import.meta.url)),
	"../../.github/workflows",
);
const read = (name) => fs.readFileSync(path.join(workflows, name), "utf8");

describe("CI Result job", () => {
	const ci = read("ci.yml");
	const gate = ci.slice(ci.indexOf("\n  ci-result:\n"));

	it("waits for every other CI job", () => {
		const jobs = [
			...ci.slice(ci.indexOf("\njobs:\n")).matchAll(/^ {2}([\w-]+):$/gm),
		].map((match) => match[1]);
		const needs = [...gate.matchAll(/^ {6}- ([\w-]+)$/gm)].map(
			(match) => match[1],
		);
		assert.ok(jobs.length > 1, "CI workflow defines jobs");
		assert.deepEqual(
			needs.sort(),
			jobs.filter((job) => job !== "ci-result").sort(),
		);
	});

	const script = gate
		.slice(gate.indexOf("        run: |\n") + "        run: |\n".length)
		.replace(/^ {10}/gm, "");
	for (const [result, passes] of [
		["success", true],
		["skipped", true],
		["failure", false],
		["cancelled", false],
	]) {
		it(`${passes ? "passes" : "fails"} when a job is ${result}`, {
			skip: process.platform === "win32" && "the job runs on Linux",
		}, () => {
			const run = spawnSync("bash", ["-e", "-c", script], {
				encoding: "utf8",
				env: {
					...process.env,
					NEEDS: JSON.stringify({
						first: { result: "success" },
						second: { result },
					}),
				},
			});
			assert.ok(run.stdout.includes(`second: ${result}`), run.stdout);
			assert.equal(run.status === 0, passes, run.stderr);
		});
	}
});

it("pins every action to a full commit and names its version", () => {
	// The repository setting rejects a run that uses an action by tag or branch. Dependabot keeps the
	// version comment up to date.
	const pinned = /@[0-9a-f]{40} +# v\d+\.\d+\.\d+$/;
	const unpinned = fs.readdirSync(workflows).flatMap((name) =>
		[...read(name).matchAll(/^\s*(?:- )?uses: (.+)$/gm)]
			.map((match) => match[1].trim())
			.filter((use) => !use.startsWith("./") && !pinned.test(use))
			.map((use) => `${name}: ${use}`),
	);
	assert.deepEqual(unpinned, []);
});

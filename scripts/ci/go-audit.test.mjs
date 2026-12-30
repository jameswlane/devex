// Run: node --test scripts/ci/go-audit.test.mjs
import assert from "node:assert/strict";
import { describe, it } from "node:test";
import { folderOf, mergeFindings, renderSummary } from "./go-audit.mjs";

const finding = (file, linter, severity = "low") => ({
	file,
	line: 1,
	linter,
	severity,
	text: "text",
});

describe("folderOf", () => {
	for (const [file, letter] of [
		["apps/cli/internal/commands/setup/steps.go", "A"],
		["apps/cli/internal/installer/stream/stream.go", "B"],
		["apps/cli/internal/installers/errors.go", "B"],
		["apps/cli/cmd/main.go", "C"],
		["packages/tool-git/git_config.go", "D"],
		["packages/plugin-sdk/sdk.go", "D"],
		["packages/package-manager-apt/gpg.go", "E"],
		["packages/system-setup/main.go", "F"],
		["packages/desktop-kde/desktop.go", "F"],
	]) {
		it(`puts ${file} in ${letter}`, () => assert.equal(folderOf(file), letter));
	}

	it("rejects a file outside the report folders", () =>
		assert.throws(() => folderOf("packages/new-thing/main.go")));
});

describe("mergeFindings", () => {
	const shared = "apps/cli/cmd/main.go";
	const windows = "apps/cli/cmd/main_windows.go";
	const report = (files, ...findings) => ({ files: new Set(files), findings });

	it("reports a finding several systems share once", () => {
		const bug = finding(shared, "nilerr", "high");
		assert.deepEqual(
			mergeFindings([report([shared], bug), report([shared], { ...bug })]),
			[bug],
		);
	});

	it("keeps a bug that only one system has", () => {
		const bug = finding(shared, "nilerr", "high");
		assert.deepEqual(mergeFindings([report([shared]), report([shared], bug)]), [
			bug,
		]);
	});

	for (const linter of [
		"unused",
		"unparam",
		"deadcode",
		"deadcode (tests only)",
	]) {
		it(`drops ${linter} code that another system uses`, () =>
			assert.deepEqual(
				mergeFindings([
					report([shared], finding(shared, linter)),
					report([shared]),
				]),
				[],
			));

		it(`keeps ${linter} code in a file only one system builds`, () => {
			const dead = finding(windows, linter);
			assert.deepEqual(
				mergeFindings([report([shared]), report([shared, windows], dead)]),
				[dead],
			);
		});
	}

	const testsOnly = {
		...finding(shared, "deadcode (tests only)"),
		text: "func f is called only by tests",
	};
	for (const elsewhere of [
		{ ...finding(shared, "deadcode"), text: "func f is never called" },
		{ ...finding(shared, "unused"), text: "func f is unused" },
	]) {
		it(`keeps a function only some systems' tests call and others report as ${elsewhere.linter}`, () => {
			for (const order of [
				[testsOnly, elsewhere],
				[elsewhere, testsOnly],
			]) {
				assert.deepEqual(
					mergeFindings(order.map((found) => report([shared], found))),
					[testsOnly],
				);
			}
		});
	}

	it("drops unused fields on one line that differ by system", () =>
		assert.deepEqual(
			mergeFindings(
				["field a is unused", "field b is unused"].map((text) =>
					report([shared], { ...finding(shared, "unused"), text }),
				),
			),
			[],
		));
});

describe("renderSummary", () => {
	it("counts by folder, severity and check", () => {
		const summary = renderSummary([
			finding("packages/tool-git/a.go", "nilerr", "high"),
			finding("packages/tool-git/b.go", "deadcode"),
			finding("apps/cli/cmd/main.go", "deadcode"),
		]);
		assert.match(summary, /^\| D\. .* \| 1 \| 0 \| 1 \| 2 \|$/m);
		assert.match(summary, /^\| \*\*Total\*\* \| 1 \| 0 \| 2 \| \*\*3\*\* \|$/m);
		assert.match(
			summary,
			/^\| deadcode \| low \| 0 \| 0 \| 1 \| 1 \| 0 \| 0 \| 2 \|$/m,
		);
	});
});

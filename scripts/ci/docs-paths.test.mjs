/* eslint-disable security/detect-non-literal-fs-filename -- for Codacy: the tests open paths they build themselves */
// Guards that tracked markdown documentation does not reference legacy
// home-directory .devex paths (#840).
// Run: node --test scripts/ci/docs-paths.test.mjs
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { describe, it } from "node:test";
import { fileURLToPath } from "node:url";

const repoRoot = path.resolve(
	path.dirname(fileURLToPath(import.meta.url)),
	"../..",
);

const homeDevexPathPattern =
	/(?<![A-Za-z0-9_])(?:(?:~|\$HOME|\$\{HOME\}|\/home\/[^/\s"'`]+|\/Users\/[^/\s"'`]+|\/root)\/\.devex|%USERPROFILE%[\\/]\.devex)(?![A-Za-z0-9_-])/;

function trackedDocFiles() {
	const raw = execFileSync("git", ["ls-files", "-z", "--", "*.md", "*.mdx"], {
		cwd: repoRoot,
		encoding: "utf8",
	});
	return raw
		.split("\0")
		.filter(
			(file) => file.length > 0 && path.basename(file) !== "CHANGELOG.md",
		);
}

function findViolations(files) {
	const violations = [];
	for (const file of files) {
		const content = fs.readFileSync(path.join(repoRoot, file), "utf8");
		const lines = content.split(/\r?\n/);
		for (let i = 0; i < lines.length; i++) {
			if (homeDevexPathPattern.test(lines[i])) {
				violations.push(`${file}:${i + 1}: ${lines[i].trim()}`);
			}
		}
	}
	return violations;
}

describe("docs home-directory .devex paths", () => {
	it("matches home-directory .devex paths and ignores project/backup paths", () => {
		const shouldMatch = [
			"~/.devex",
			"~/.devex/config.yaml",
			"$HOME/.devex",
			// biome-ignore lint/suspicious/noTemplateCurlyInString: literal shell variable syntax
			"${HOME}/.devex/logs",
			"/home/alice/.devex",
			"/home/alice/.devex/plugins",
			"/Users/alice/.devex/config.yaml",
			"/root/.devex",
			"%USERPROFILE%\\.devex",
			"%USERPROFILE%\\.devex\\config.yaml",
		];
		for (const sample of shouldMatch) {
			assert.match(sample, homeDevexPathPattern, `expected match: ${sample}`);
		}

		const shouldNotMatch = [
			".devex/ci.yaml",
			"PROJECT/.devex/ci.yaml",
			"~/.devex-backup-20250101",
			"~/.devex_setup",
			"/home/alice/.devex-backup-1",
			"~/.config/devex",
			"~/.local/share/devex",
		];
		for (const sample of shouldNotMatch) {
			assert.doesNotMatch(
				sample,
				homeDevexPathPattern,
				`unexpected match: ${sample}`,
			);
		}
	});

	it("finds no home-directory .devex paths in tracked markdown files", () => {
		const files = trackedDocFiles();
		assert.ok(files.length > 0, "no tracked *.md or *.mdx files found");
		const violations = findViolations(files);
		assert.deepEqual(
			violations,
			[],
			`Found home-directory .devex paths in docs:\n${violations.join("\n")}`,
		);
	});
});

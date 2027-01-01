/* eslint-disable security/detect-non-literal-fs-filename -- for Codacy: the tests open paths they build themselves */
// Tests for CI plugin matrix selection. Run: pnpm ci:test
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { after, before, describe, it } from "node:test";
import { fileURLToPath } from "node:url";
import {
	recorderAdopters,
	SDKTEST_IMPORT,
	selectPlugins,
	supportsPlatform,
} from "./plugin-matrix.mjs";

const repo = path.resolve(
	path.dirname(fileURLToPath(import.meta.url)),
	"../..",
);
const script = path.join(repo, "scripts/ci/plugin-matrix.mjs");
const adopterTest = `package main\n\nimport (\n\t${SDKTEST_IMPORT}\n)\n`;

let root;
/**
 * Writes a fixture file beneath the temporary repository root.
 * @param {string} file Path relative to the fixture root.
 * @param {string} [content]
 */
function write(file, content = "") {
	const target = path.join(root, file);
	fs.mkdirSync(path.dirname(target), { recursive: true });
	fs.writeFileSync(target, content);
}

before(() => {
	root = fs.mkdtempSync(path.join(os.tmpdir(), "plugin-matrix-"));
	write("packages/plugin-sdk/sdktest/recorder_test.go", adopterTest);
	write("packages/plugin-sdk/main.go");
	write("packages/desktop-adopter/main.go");
	write("packages/desktop-adopter/command_contract_test.go", adopterTest);
	write("packages/nested-adopter/main.go");
	write("packages/nested-adopter/internal/fake_test.go", adopterTest);
	write("packages/plain-plugin/main.go");
	write("packages/plain-plugin/main_test.go", "package main\n");
	write("packages/node-plugin/package.json", "{}");
	write("packages/turbo-go/package.json", "{}");
	write("packages/turbo-next/package.json", "{}");
	write("packages/vendored/main.go");
	write("packages/vendored/node_modules/x/a_test.go", adopterTest);
	write("packages/vendored/notes.go", adopterTest);
	write("packages/not-a-plugin/README.md");
	write("packages/not-a-plugin/a_test.go", adopterTest);
});

after(() => fs.rmSync(root, { recursive: true, force: true }));

describe("recorderAdopters", () => {
	it("finds plugins whose tests import sdktest, at any depth", () => {
		assert.deepEqual(recorderAdopters(root), [
			"desktop-adopter",
			"nested-adopter",
		]);
	});
});

describe("selectPlugins", () => {
	it("selects only changed plugins for a plugin-only change", () => {
		assert.deepEqual(
			selectPlugins({
				root,
				sdkChanged: false,
				changedFiles: [
					"packages/plain-plugin/main.go",
					"packages/node-plugin/index.js",
					"packages/plain-plugin/README.md",
				],
			}),
			["node-plugin", "plain-plugin"],
		);
	});

	it("selects every adopter for an SDK-only change", () => {
		assert.deepEqual(
			selectPlugins({
				root,
				sdkChanged: true,
				changedFiles: ["packages/plugin-sdk/execution.go"],
			}),
			["desktop-adopter", "nested-adopter"],
		);
	});

	it("unions adopters with changed plugins without duplicates", () => {
		assert.deepEqual(
			selectPlugins({
				root,
				sdkChanged: true,
				changedFiles: [
					"packages/plugin-sdk/sdk.go",
					"packages/desktop-adopter/main.go",
					"packages/plain-plugin/main.go",
				],
			}),
			["desktop-adopter", "nested-adopter", "plain-plugin"],
		);
	});

	it("ignores the SDK, non-plugin directories, and files outside packages", () => {
		assert.deepEqual(
			selectPlugins({
				root,
				sdkChanged: false,
				changedFiles: [
					"packages/plugin-sdk/sdk.go",
					"packages/not-a-plugin/a_test.go",
					"apps/cli/main.go",
					"packages/README.md",
					"",
				],
			}),
			[],
		);
	});
});

describe("supportsPlatform", () => {
	it("reads only the platforms section of metadata.yaml", () => {
		write(
			"packages/plain-plugin/metadata.yaml",
			"name: plain\nplatforms:\n  linux:\n    distros:\n      - debian\n# Comment\n  windows:\n    distros: []\nsupports:\n  darwin: true\n",
		);
		assert.ok(supportsPlatform(root, "plain-plugin", "linux"));
		assert.ok(supportsPlatform(root, "plain-plugin", "windows"));
		assert.ok(!supportsPlatform(root, "plain-plugin", "darwin"));
	});

	it("rejects a plugin without metadata", () => {
		assert.ok(!supportsPlatform(root, "node-plugin", "darwin"));
	});
});

describe("command line", () => {
	it("keeps only the plugins that support --platform", () => {
		const select = (...args) =>
			JSON.parse(
				execFileSync(process.execPath, [script, ...args], {
					input: "packages/desktop-gnome/main.go\n",
				}),
			);
		assert.deepEqual(select("--sdk", "false", "--platform", "darwin"), []);
		const macos = select("--sdk", "true", "--platform", "darwin");
		for (const plugin of [
			"package-manager-brew",
			"package-manager-macports",
			"package-manager-mas",
			"package-manager-mise",
			"system-setup",
			"tool-shell",
		]) {
			assert.ok(macos.includes(plugin), `${plugin} is selected`);
		}
		for (const plugin of ["package-manager-apt", "package-manager-winget"]) {
			assert.ok(!macos.includes(plugin), `${plugin} is not selected`);
		}
	});

	it("tests every plugin that supports Windows there after an SDK change", () => {
		const packages = path.join(repo, "packages");
		const supported = fs.readdirSync(packages).filter((name) => {
			const file = path.join(packages, name, "metadata.yaml");
			return (
				fs.existsSync(file) &&
				/^ +windows:/m.test(fs.readFileSync(file, "utf8"))
			);
		});
		assert.ok(supported.includes("package-manager-winget"));
		const selected = JSON.parse(
			execFileSync(
				process.execPath,
				[script, "--sdk", "true", "--platform", "windows"],
				{ input: "packages/plugin-sdk/execution.go\n" },
			),
		);
		assert.deepEqual(selected, supported.sort());
	});

	it("prints a JSON matrix for the repository", () => {
		const output = execFileSync(process.execPath, [script, "--sdk", "false"], {
			input:
				"packages/desktop-gnome/main.go\npackages/tool-agents/main.go\napps/cli/main.go\n",
		});
		assert.deepEqual(JSON.parse(output), ["desktop-gnome", "tool-agents"]);
	});

	it("selects the repository's recorder adopters for SDK changes", () => {
		const selected = JSON.parse(
			execFileSync(process.execPath, [script, "--sdk", "true"], {
				input: "packages/plugin-sdk/execution.go\n",
			}),
		);
		for (const plugin of [
			"desktop-budgie",
			"desktop-gnome",
			"desktop-kde",
			"package-manager-apt",
			"package-manager-brew",
			"package-manager-chocolatey",
			"package-manager-dnf",
			"package-manager-macports",
			"package-manager-mas",
			"package-manager-npm",
			"package-manager-pnpm",
			"package-manager-scoop",
			"package-manager-snap",
			"package-manager-vendor",
			"package-manager-windows-feature",
			"package-manager-winget",
			"package-manager-yay",
			"package-manager-yum",
			"tool-github",
			"tool-gitlab",
		]) {
			assert.ok(selected.includes(plugin), `${plugin} is selected`);
		}
		assert.ok(!selected.includes("plugin-sdk"));
	});

	it("rejects missing or invalid option values", () => {
		for (const args of [
			[],
			["--sdk"],
			["--sdk", "yes"],
			["--sdk", "true", "--platform"],
			["--sdk", "true", "--platform", "macos"],
		]) {
			assert.throws(
				() =>
					execFileSync(process.execPath, [script, ...args], {
						input: "",
						stdio: "pipe",
					}),
				(error) => error.status === 2,
			);
		}
	});
});

it("excludes shared Turbo configuration workspaces from the executable plugin matrix", () => {
	assert.deepEqual(
		selectPlugins({
			root,
			sdkChanged: false,
			changedFiles: [
				"packages/turbo-go/turbo.json",
				"packages/turbo-next/package.json",
				"packages/plain-plugin/main.go",
			],
		}),
		["plain-plugin"],
	);
});

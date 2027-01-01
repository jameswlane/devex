/* eslint-disable security/detect-non-literal-fs-filename -- for Codacy: the tests open paths they build themselves */
// Guards that every plugin manifest declares the same license as its
// package.json. The registry copies the manifest's license (#965).
// Run: pnpm ci:test
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { describe, it } from "node:test";
import { fileURLToPath } from "node:url";

const packages = path.resolve(
	path.dirname(fileURLToPath(import.meta.url)),
	"../../packages",
);

const plugins = fs
	.readdirSync(packages, { withFileTypes: true })
	.filter(
		(entry) =>
			entry.isDirectory() &&
			fs.existsSync(path.join(packages, entry.name, "metadata.yaml")),
	)
	.map((entry) => entry.name);

// The manifest's top-level `license:` value, unquoted.
function manifestLicense(plugin) {
	const text = fs.readFileSync(
		path.join(packages, plugin, "metadata.yaml"),
		"utf8",
	);
	const lines = [...text.matchAll(/^license:[ \t]*(.*?)[ \t]*$/gm)];
	assert.equal(
		lines.length,
		1,
		`${plugin}/metadata.yaml needs exactly one top-level license line`,
	);
	return lines[0][1].replace(/^(["'])(.*)\1$/, "$2");
}

describe("plugin manifest licenses", () => {
	it("finds plugin manifests", () => {
		assert.ok(plugins.length > 0, "no packages/*/metadata.yaml found");
	});

	for (const plugin of plugins) {
		it(`${plugin} declares the package.json license`, () => {
			const pkg = JSON.parse(
				fs.readFileSync(path.join(packages, plugin, "package.json"), "utf8"),
			);
			assert.equal(pkg.license, "Apache-2.0", `${plugin}/package.json`);
			assert.equal(
				manifestLicense(plugin),
				pkg.license,
				`${plugin}/metadata.yaml license differs from package.json`,
			);
		});
	}
});

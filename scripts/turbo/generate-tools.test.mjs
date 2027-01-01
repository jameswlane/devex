/* eslint-disable security/detect-non-literal-fs-filename -- for Codacy: the tests open paths they build themselves */
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import {
	mkdir,
	mkdtemp,
	readdir,
	readFile,
	realpath,
	rm,
	writeFile,
} from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import { afterEach, test } from "node:test";
import { fileURLToPath } from "node:url";
import { generateTools } from "../../apps/web/scripts/generate-tools.mjs";
import { linkDirectory } from "../test-support.mjs";

const fixtures = [];
afterEach(async () => {
	await Promise.all(
		fixtures
			.splice(0)
			.map((root) => rm(root, { recursive: true, force: true })),
	);
});
async function fixture() {
	const root = await realpath(
		await mkdtemp(path.join(os.tmpdir(), "devex-catalog-")),
	);
	fixtures.push(root);
	const inputDirectory = path.join(root, "input");
	const outputDirectory = path.join(root, "output");
	await mkdir(inputDirectory);
	return { inputDirectory, outputDirectory };
}
const application = `name: Example
description: An example application
category: Development
install:
  - provider: apt
    platforms: [linux]
    apt:
      packages: [example]
`;

test("catalog generation is recursive, deterministic, and preserves install metadata", async () => {
	const options = await fixture();
	await mkdir(path.join(options.inputDirectory, "nested"));
	await writeFile(
		path.join(options.inputDirectory, "nested/app.yaml"),
		`${application}    official: true
  - provider: dnf
    platforms: [fedora]
    dnf:
      packages: [example]
default: true
desktop_environments: [gnome]
tags: [development]
`,
	);
	await writeFile(path.join(options.inputDirectory, "README.md"), "Ignored");
	const catalog = await generateTools(options);
	assert.equal(catalog.tools.length, 1);
	assert.deepEqual(catalog.tools[0], {
		name: "Example",
		description: "An example application",
		category: "Development",
		type: "application",
		official: false,
		default: true,
		tags: ["development"],
		desktopEnvironments: ["gnome"],
		platforms: {
			install: [
				{
					provider: "apt",
					platforms: ["linux"],
					official: true,
					apt: { packages: ["example"] },
				},
				{
					provider: "dnf",
					platforms: ["fedora"],
					dnf: { packages: ["example"] },
				},
			],
		},
	});
	assert.deepEqual(catalog.categories, ["Development"]);
	assert.deepEqual(catalog.stats, {
		total: 1,
		applications: 1,
		plugins: 0,
		platforms: { linux: 1, macos: 0, windows: 0, total: 1 },
	});
	const output = path.join(options.outputDirectory, "tools.json");
	const first = await readFile(output, "utf8");
	await generateTools(options);
	assert.equal(await readFile(output, "utf8"), first);
});

test("omitted platforms applies to each OS and download providers preserve options.url", async () => {
	const options = await fixture();
	await writeFile(
		path.join(options.inputDirectory, "app.yaml"),
		`name: Download
description: Downloaded tool
category: Tools
install:
  - provider: curlpipe
    curlpipe:
      options:
        url: https://example.com/tool
`,
	);
	const catalog = await generateTools(options);
	assert.equal(catalog.tools[0].platforms.install[0].provider, "curlpipe");
	assert.equal(
		catalog.tools[0].platforms.install[0].curlpipe.options.url,
		"https://example.com/tool",
	);
	assert.equal(catalog.stats.platforms.total, 3);
});

for (const [name, invalid, expected] of [
	...[
		"tags: [1]",
		"tags: scalar",
		"tags: null",
		"desktop_environments: [true]",
		"desktop_environments: {}",
		"official: 1",
		"default: 'false'",
		"default: null",
		"    official: 'true'",
	].map((metadata) => [
		`invalid ${metadata}`,
		`${application}${metadata}\n`,
		/app.yaml: .*must be/,
	]),
	["malformed YAML", "name: [", /app.yaml/],
	["empty YAML", "", /empty|nonempty name/],
	["missing required metadata", "name: Example\n", /description/],
	[
		"missing install array",
		"name: Example\ndescription: Example\ncategory: Tools\n",
		/nonempty install array/,
	],
	[
		"invalid provider",
		application.replace("provider: apt", "provider: 42"),
		/provider/,
	],
]) {
	test(`${name} fails without replacing the existing catalog`, async () => {
		const options = await fixture();
		const input = path.join(options.inputDirectory, "app.yaml");
		await writeFile(input, application);
		await generateTools(options);
		const output = path.join(options.outputDirectory, "tools.json");
		const previous = await readFile(output, "utf8");
		await writeFile(input, invalid);
		await assert.rejects(generateTools(options), expected);
		assert.equal(await readFile(output, "utf8"), previous);
	});
}

test("duplicate names fail rather than silently dropping a source", async () => {
	const options = await fixture();
	await writeFile(path.join(options.inputDirectory, "first.yaml"), application);
	await writeFile(
		path.join(options.inputDirectory, "second.yaml"),
		application,
	);
	await assert.rejects(
		generateTools(options),
		/Duplicate application: Example/,
	);
});

test("missing or empty source directories fail rather than caching an empty catalog", async () => {
	const options = await fixture();
	await assert.rejects(generateTools(options), /No application YAML/);
	await rm(options.inputDirectory, { recursive: true });
	await assert.rejects(generateTools(options), /ENOENT/);
});

test("CLI generation resolves its paths independently of the working directory", async () => {
	// Run a copy with the same relative layout, avoiding writes to the shared checkout.
	const options = await fixture();
	const root = options.inputDirectory;
	const web = path.join(root, "apps/web");
	await mkdir(path.join(web, "scripts"), { recursive: true });
	await mkdir(path.join(root, "apps/cli/config/applications"), {
		recursive: true,
	});
	const original = fileURLToPath(
		new URL("../../apps/web/scripts/generate-tools.mjs", import.meta.url),
	);
	// ESM resolves js-yaml from the real script's dependencies via an absolute URL.
	const yaml = import.meta.resolve("js-yaml");
	await writeFile(
		path.join(web, "scripts/generate-tools.mjs"),
		(await readFile(original, "utf8")).replace(
			'"js-yaml"',
			JSON.stringify(yaml),
		),
	);
	await writeFile(
		path.join(root, "apps/cli/config/applications/app.yaml"),
		application,
	);
	// Exercise a symlinked ancestor even on Linux, where tmpdir is usually canonical.
	const alias = path.join(path.dirname(root), "linked-input");
	linkDirectory(root, alias);
	const script = path.join(alias, "apps/web/scripts/generate-tools.mjs");
	const success = spawnSync(process.execPath, [script], {
		cwd: os.tmpdir(),
		encoding: "utf8",
	});
	assert.equal(success.status, 0, success.stderr);
	assert.equal(
		JSON.parse(
			await readFile(path.join(web, "app/generated/tools.json"), "utf8"),
		).tools.length,
		1,
	);
	await writeFile(
		path.join(root, "apps/cli/config/applications/app.yaml"),
		"name: [",
	);
	const failure = spawnSync(process.execPath, [script], {
		cwd: os.tmpdir(),
		encoding: "utf8",
	});
	assert.equal(failure.status, 1);
	assert.match(failure.stderr, /app.yaml/);
});

test("concurrent generators publish a complete catalog and leave no temporary files", async () => {
	const options = await fixture();
	await writeFile(path.join(options.inputDirectory, "app.yaml"), application);
	const results = await Promise.all(
		Array.from({ length: 20 }, () => generateTools(options)),
	);
	assert.deepEqual(
		JSON.parse(
			await readFile(path.join(options.outputDirectory, "tools.json"), "utf8"),
		),
		results[0],
	);
	assert.deepEqual(await readdir(options.outputDirectory), ["tools.json"]);
});

test("a failed publication cleans up its temporary file", async () => {
	const options = await fixture();
	await writeFile(path.join(options.inputDirectory, "app.yaml"), application);
	// A directory at the destination deterministically forces rename to fail.
	await mkdir(path.join(options.outputDirectory, "tools.json"), {
		recursive: true,
	});
	await assert.rejects(generateTools(options), /EISDIR|EPERM|EEXIST/);
	assert.deepEqual(await readdir(options.outputDirectory), ["tools.json"]);
});

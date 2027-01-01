/* eslint-disable security/detect-non-literal-fs-filename -- for Codacy: the script opens paths it builds itself */
// Selects the plugin modules CI tests. A changed plugin is always selected; a
// shared SDK change also selects every recorder adopter, discovered from test
// imports so new contract suites join the matrix without editing the workflow.
//
// Usage: git diff --name-only BASE..HEAD | node scripts/ci/plugin-matrix.mjs --sdk true
// Add --platform darwin or --platform windows to keep only plugins whose metadata.yaml lists that platform.
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

export const SDKTEST_IMPORT =
	'"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"';
const NON_PLUGIN_DIRS = new Set(["plugin-sdk", "turbo-go", "turbo-next"]);
const PLATFORMS = new Set(["linux", "darwin", "windows"]);
const SKIPPED_DIRS = new Set(["node_modules", "dist", "vendor", "testdata"]);

/**
 * Reports whether packages/<name> is a plugin module CI tests: not the SDK or a shared Turbo configuration workspace,
 * and it has a main.go or package.json.
 * @param {string} root Repository root.
 * @param {string} name Directory name under packages/.
 * @returns {boolean}
 */
function isPlugin(root, name) {
	const dir = path.join(root, "packages", name);
	return (
		!NON_PLUGIN_DIRS.has(name) &&
		// nosemgrep: javascript_pathtraversal_rule-non-literal-fs-filename -- the path comes from this repository
		(fs.existsSync(path.join(dir, "main.go")) ||
			// nosemgrep: javascript_pathtraversal_rule-non-literal-fs-filename -- the path comes from this repository
			fs.existsSync(path.join(dir, "package.json")))
	);
}

/**
 * Reports whether any Go test file beneath dir imports sdktest. Hidden
 * directories and node_modules, dist, vendor, and testdata are skipped.
 * @param {string} dir Directory to search recursively.
 * @returns {boolean}
 */
function importsSdktest(dir) {
	// nosemgrep: javascript_pathtraversal_rule-non-literal-fs-filename -- the path comes from this repository
	for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
		if (entry.name.startsWith(".") || SKIPPED_DIRS.has(entry.name)) continue;
		const target = path.join(dir, entry.name);
		if (entry.isDirectory()) {
			if (importsSdktest(target)) return true;
		} else if (
			entry.isFile() &&
			entry.name.endsWith("_test.go") &&
			/"github\.com\/jameswlane\/devex\/packages\/plugin-sdk\/sdktest["/]/.test(
				// nosemgrep: javascript_pathtraversal_rule-non-literal-fs-filename -- the path comes from this repository
				fs.readFileSync(target, "utf8"),
			)
		) {
			return true;
		}
	}
	return false;
}

/**
 * Lists plugin directories whose Go tests import sdktest, sorted by name.
 * @param {string} root Repository root.
 * @returns {string[]}
 */
export function recorderAdopters(root) {
	const packages = path.join(root, "packages");
	// nosemgrep: javascript_pathtraversal_rule-non-literal-fs-filename -- the path comes from this repository
	return fs
		.readdirSync(packages, { withFileTypes: true })
		.filter((entry) => entry.isDirectory() && isPlugin(root, entry.name))
		.map((entry) => entry.name)
		.filter((name) => importsSdktest(path.join(packages, name)))
		.sort();
}

/**
 * Returns the sorted, unique plugin directories to test: every changed plugin,
 * plus every recorder adopter when the SDK changed.
 * @param {{root: string, changedFiles: string[], sdkChanged: boolean}} options
 * @returns {string[]}
 */
export function selectPlugins({ root, changedFiles, sdkChanged }) {
	const selected = new Set(sdkChanged ? recorderAdopters(root) : []);
	for (const file of changedFiles) {
		const match = /^packages\/([^/]+)\//.exec(file.trim());
		if (match && isPlugin(root, match[1])) selected.add(match[1]);
	}
	return [...selected].sort();
}

/**
 * Reports whether a plugin's metadata.yaml lists platform under its top-level
 * platforms key. Reads the file as text because CI runs this before installing
 * any packages, such as a YAML parser.
 * @param {string} root Repository root.
 * @param {string} name Directory name under packages/.
 * @param {string} platform Platform key, such as "darwin".
 * @returns {boolean}
 */
export function supportsPlatform(root, name, platform) {
	const file = path.join(root, "packages", name, "metadata.yaml");
	// nosemgrep: javascript_pathtraversal_rule-non-literal-fs-filename -- the path comes from this repository
	if (!fs.existsSync(file)) return false;
	// nosemgrep: javascript_pathtraversal_rule-non-literal-fs-filename -- the path comes from this repository
	const lines = fs.readFileSync(file, "utf8").split(/\r?\n/);
	const start = lines.findIndex((line) => /^platforms:/.test(line));
	if (start === -1) return false;
	for (const line of lines.slice(start + 1)) {
		if (/^[^\s#]/.test(line)) return false;
		if (line.startsWith(`  ${platform}:`)) return true;
	}
	return false;
}

/**
 * Reads changed paths from stdin and prints the JSON plugin matrix. Exits 2
 * unless --sdk is given exactly "true" or "false" and --platform, when given,
 * names a known platform.
 */
function main() {
	const args = process.argv.slice(2);
	const option = (name) => {
		const flag = args.indexOf(name);
		return flag === -1 ? undefined : (args[flag + 1] ?? "");
	};
	const value = option("--sdk");
	const platform = option("--platform");
	if (
		(value !== "true" && value !== "false") ||
		(platform !== undefined && !PLATFORMS.has(platform))
	) {
		console.error(
			"usage: plugin-matrix.mjs --sdk true|false [--platform linux|darwin|windows] < changed-files",
		);
		process.exit(2);
	}
	const root = path.resolve(
		path.dirname(fileURLToPath(import.meta.url)),
		"..",
		"..",
	);
	// nosemgrep: javascript_pathtraversal_rule-non-literal-fs-filename -- the path comes from this repository
	const changedFiles = fs
		.readFileSync(0, "utf8")
		.split("\n")
		.filter((line) => line.trim() !== "");
	const plugins = selectPlugins({
		root,
		changedFiles,
		sdkChanged: value === "true",
	}).filter((name) => !platform || supportsPlatform(root, name, platform));
	process.stdout.write(`${JSON.stringify(plugins)}\n`);
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
	main();
}

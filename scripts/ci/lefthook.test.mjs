// Tests for lefthook.yml pre-commit hooks. Run: node --test scripts/ci/lefthook.test.mjs
// Uses a temporary git repository with a copy of lefthook.yml and fake gofmt
// and goimports commands on PATH so the real repository is untouched.
import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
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
const windows = process.platform === "win32";
const cwd = process.cwd();

// Logs its name and arguments, and fails when FAKE_FAIL names it.
const FAKE_FORMATTER = `#!/bin/sh
name=$(basename "$0")
echo "$name $*" >> "$FAKE_LOG"
[ "$name" != "$FAKE_FAIL" ]
`;

let root;

/**
 * Finds a command on PATH.
 * @param {string} name
 * @returns {string} Full path.
 */
function find(name) {
	const output = execFileSync(windows ? "where.exe" : "which", [name], {
		encoding: "utf8",
	});
	return output.split(/\r?\n/)[0];
}

const lefthook = find("lefthook");
const gitDir = path.dirname(find("git"));

/**
 * Returns an environment without hook git variables and the user's git config.
 * @param {Record<string, string>} [extra]
 * @returns {NodeJS.ProcessEnv}
 */
function cleanEnv(extra = {}) {
	const env = {
		...process.env,
		GIT_CONFIG_GLOBAL: "/dev/null",
		GIT_CONFIG_SYSTEM: "/dev/null",
		...extra,
	};
	delete env.GIT_DIR;
	delete env.GIT_INDEX_FILE;
	delete env.GIT_WORK_TREE;
	return env;
}

/**
 * Runs a git command inside the temporary repository and asserts exit 0.
 * @param {string[]} args
 */
function git(args) {
	const result = spawnSync("git", args, {
		cwd: path.join(root, "repo"),
		encoding: "utf8",
		env: cleanEnv({
			GIT_AUTHOR_NAME: "Test",
			GIT_AUTHOR_EMAIL: "test@example.com",
			GIT_COMMITTER_NAME: "Test",
			GIT_COMMITTER_EMAIL: "test@example.com",
		}),
	});
	assert.equal(
		result.status,
		0,
		`git ${args.join(" ")} failed: ${result.stdout}${result.stderr}`,
	);
	return result.stdout;
}

/**
 * Runs one pre-commit command in the temporary repository with only the fakes,
 * git and the system shell tools on PATH.
 * @param {string} command Name in lefthook.yml.
 * @param {string} [fail] Fake command that must fail.
 * @param {string[]} tools Folders of other tools the command needs.
 * @returns {import("node:child_process").SpawnSyncReturns<string> & {calls: string[]}}
 */
function runHook(command, fail = "", ...tools) {
	const result = spawnSync(
		lefthook,
		["run", "pre-commit", "--no-auto-install", "--command", command],
		{
			cwd: path.join(root, "repo"),
			encoding: "utf8",
			env: cleanEnv({
				PATH: isolatedPath(path.join(root, "bin"), gitDir, ...tools),
				FAKE_LOG: path.join(root, "calls.log"),
				FAKE_FAIL: fail,
				LEFTHOOK_VERBOSE: "1",
			}),
		},
	);
	const calls = fs.readFileSync("calls.log", "utf8").split("\n");
	return { ...result, calls: calls.filter(Boolean) };
}

beforeEach(() => {
	root = fs.mkdtempSync(path.join(os.tmpdir(), "lefthook-test-"));
	process.chdir(root);
	fs.mkdirSync("repo/packages/x", { recursive: true });
	fs.mkdirSync("bin");
	fs.copyFileSync(path.join(repo, "lefthook.yml"), "repo/lefthook.yml");
	fs.writeFileSync("repo/packages/x/main.go", "package main\n");
	fs.writeFileSync("bin/gofmt", FAKE_FORMATTER, { mode: 0o755 });
	fs.writeFileSync("calls.log", "");

	git(["init", "-q"]);
	git(["add", "packages/x/main.go"]);
});

afterEach(() => process.chdir(cwd));
afterEach(() => fs.rmSync(root, { recursive: true, force: true }));

describe("lefthook hooks for packages", () => {
	const manifest = {
		name: "@devex/x",
		version: "1.0.0",
		description: "Test plugin",
	};
	for (const [label, contents, error] of [
		["accepts a valid manifest", JSON.stringify(manifest), ""],
		["rejects invalid JSON", "{", "Invalid JSON"],
		...Object.keys(manifest).map((field) => [
			`rejects a missing ${field}`,
			JSON.stringify({ ...manifest, [field]: undefined }),
			"Missing required fields",
		]),
	]) {
		it(label, () => {
			fs.writeFileSync("repo/packages/x/package.json", contents);
			git(["add", "packages/x/package.json"]);
			const res = runHook(
				"plugin-package-json-check",
				"",
				path.dirname(process.execPath),
			);
			const output = res.stdout + res.stderr;
			assert.equal(res.status, error ? 1 : 0, output);
			if (error)
				assert.ok(output.includes(`${error} in ./x/package.json`), output);
		});
	}

	const both = ["gofmt -w ./x/main.go", "goimports -w ./x/main.go"];
	const installGoimports = () =>
		fs.writeFileSync("bin/goimports", FAKE_FORMATTER, { mode: 0o755 });

	it("passes when both gofmt and goimports succeed", () => {
		installGoimports();
		const res = runHook("plugin-go-fmt");
		assert.equal(res.status, 0, res.stdout + res.stderr);
		assert.deepEqual(res.calls, both);
	});

	it("fails when goimports exits non-zero", () => {
		installGoimports();
		const res = runHook("plugin-go-fmt", "goimports");
		assert.notEqual(res.status, 0, res.stdout + res.stderr);
		assert.deepEqual(res.calls, both);
	});

	it("fails when gofmt exits non-zero", () => {
		installGoimports();
		const res = runHook("plugin-go-fmt", "gofmt");
		assert.notEqual(res.status, 0, res.stdout + res.stderr);
		assert.deepEqual(res.calls, both.slice(0, 1));
	});

	it("fails when goimports is missing from PATH", (t) => {
		const installed = spawnSync(shell("sh"), ["-c", "command -v goimports"], {
			env: cleanEnv({ PATH: isolatedPath(gitDir) }),
		});
		if (installed.status === 0) return t.skip("a system folder has goimports");
		const res = runHook("plugin-go-fmt");
		assert.notEqual(res.status, 0, res.stdout + res.stderr);
		assert.deepEqual(res.calls, both.slice(0, 1));
	});

	it("fails plugin-go-mod-tidy when an earlier module fails even if a later one succeeds", () => {
		fs.mkdirSync("repo/packages/a");
		fs.mkdirSync("repo/packages/b");
		fs.writeFileSync("repo/packages/a/go.mod", "module a\n");
		fs.writeFileSync("repo/packages/b/go.mod", "module b\n");
		git(["add", "packages/a/go.mod", "packages/b/go.mod"]);
		fs.writeFileSync(
			"bin/go",
			`#!/bin/sh
dir=$(basename "$PWD")
echo "go $dir $*" >> "$FAKE_LOG"
[ "$dir" != a ]
`,
			{ mode: 0o755 },
		);

		const res = runHook("plugin-go-mod-tidy");
		assert.notEqual(res.status, 0, res.stdout + res.stderr);
		assert.deepEqual(res.calls, ["go a mod tidy"]);
	});
});

describe("lefthook go-lint hook for apps/cli", () => {
	function setupCliStubs(goos) {
		fs.writeFileSync(
			"bin/go",
			`#!/bin/sh
if [ "$1" = "env" ] && [ "$2" = "GOOS" ]; then
  echo "${goos}"
  exit 0
fi
exit 1
`,
			{ mode: 0o755 },
		);
		fs.writeFileSync(
			"bin/golangci-lint",
			`#!/bin/sh
echo "GOOS=\${GOOS:-} golangci-lint $*" >> "$FAKE_LOG"
`,
			{ mode: 0o755 },
		);
	}

	function stageCliFiles(files) {
		fs.mkdirSync("repo/apps/cli/test/e2e", { recursive: true });
		fs.mkdirSync("repo/apps/cli/test/e2e-native", { recursive: true });
		fs.mkdirSync("repo/apps/cli/test/e2e-try", { recursive: true });
		fs.mkdirSync("repo/apps/cli/internal/help", { recursive: true });
		fs.writeFileSync("repo/apps/cli/test/e2e/foo_test.go", "package p\n");
		fs.writeFileSync(
			"repo/apps/cli/test/e2e-native/bar_test.go",
			"package p\n",
		);
		fs.writeFileSync("repo/apps/cli/test/e2e-try/baz_test.go", "package p\n");
		fs.writeFileSync("repo/apps/cli/internal/help/help.go", "package p\n");
		git(["add", ...files.map((file) => `apps/cli/${file}`)]);
	}

	it("stages lint fixes only for staged files and restores unstaged edits", () => {
		setupCliStubs("linux");
		stageCliFiles(["internal/help/help.go"]);
		fs.writeFileSync("repo/apps/cli/internal/help/other.go", "package p\n");
		git(["add", "apps/cli/internal/help/other.go"]);
		git(["commit", "-qm", "initial"]);
		const staged = "package p\n\nvar staged = 1\n";
		fs.writeFileSync("repo/apps/cli/internal/help/help.go", staged);
		git(["add", "apps/cli/internal/help/help.go"]);
		fs.appendFileSync("repo/apps/cli/internal/help/help.go", "// local\n");
		fs.appendFileSync(
			"bin/golangci-lint",
			`
for file in internal/help/*.go; do
  sed 's/package p/package fixed/' "$file" > tmp && mv tmp "$file" || exit 1
done
`,
		);
		const res = runHook("go-lint");
		assert.equal(res.status, 0, res.stdout + res.stderr);
		const fixed = "package fixed\n\nvar staged = 1\n";
		assert.equal(git(["show", ":apps/cli/internal/help/help.go"]), fixed);
		assert.equal(
			fs.readFileSync("repo/apps/cli/internal/help/help.go", "utf8"),
			`${fixed}// local\n`,
		);
		assert.equal(
			git(["show", ":apps/cli/internal/help/other.go"]),
			"package p\n",
		);
		assert.equal(
			fs.readFileSync("repo/apps/cli/internal/help/other.go", "utf8"),
			"package fixed\n",
		);
	});

	it("blocks the commit when native lint fails on Windows", () => {
		setupCliStubs("windows");
		stageCliFiles(["internal/help/help.go", "test/e2e/foo_test.go"]);
		fs.appendFileSync("bin/golangci-lint", "exit 1\n");
		const res = runHook("go-lint");
		assert.equal(res.status, 1, res.stdout + res.stderr);
		assert.deepEqual(res.calls, [
			"GOOS= golangci-lint run --fix --build-tags=e2e ./internal/help",
		]);
	});

	for (const goos of ["linux", "windows"]) {
		it(`preserves package arguments on ${goos}`, () => {
			setupCliStubs(goos);
			fs.mkdirSync("repo/apps/cli/with space", { recursive: true });
			fs.writeFileSync("repo/apps/cli/with space/a b.go", "package p\n");
			const files = ["with space/a b.go"];
			const packages = ["./with space"];
			if (!windows) {
				fs.mkdirSync("repo/apps/cli/with\\slash");
				fs.writeFileSync("repo/apps/cli/with\\slash/a.go", "package p\n");
				files.push("with\\slash/a.go");
				packages.push("./with\\slash");
			}
			stageCliFiles(files);
			fs.appendFileSync(
				"bin/golangci-lint",
				'shift 3\nprintf "%s\\n" "$@" >> "$FAKE_LOG"\n',
			);
			const res = runHook("go-lint");
			assert.equal(res.status, 0, res.stdout + res.stderr);
			assert.deepEqual(res.calls.slice(1).sort(), packages.sort());
		});
	}

	it("routes only ./test/e2e to GOOS=linux on Windows", () => {
		setupCliStubs("windows");
		stageCliFiles(["test/e2e/foo_test.go"]);
		const res = runHook("go-lint");
		assert.equal(res.status, 0, res.stdout + res.stderr);
		assert.deepEqual(res.calls, [
			"GOOS=linux golangci-lint run --fix --build-tags=e2e ./test/e2e",
		]);
	});

	it("splits ./test/e2e from normal and native e2e packages on Windows", () => {
		setupCliStubs("windows");
		stageCliFiles([
			"test/e2e/foo_test.go",
			"test/e2e-native/bar_test.go",
			"test/e2e-try/baz_test.go",
			"internal/help/help.go",
		]);
		const res = runHook("go-lint");
		assert.equal(res.status, 0, res.stdout + res.stderr);
		assert.deepEqual(res.calls, [
			"GOOS= golangci-lint run --fix --build-tags=e2e ./internal/help ./test/e2e-native ./test/e2e-try",
			"GOOS=linux golangci-lint run --fix --build-tags=e2e ./test/e2e",
		]);
	});

	it("runs only native lint when only normal packages are staged on Windows", () => {
		setupCliStubs("windows");
		stageCliFiles(["internal/help/help.go"]);
		const res = runHook("go-lint");
		assert.equal(res.status, 0, res.stdout + res.stderr);
		assert.deepEqual(res.calls, [
			"GOOS= golangci-lint run --fix --build-tags=e2e ./internal/help",
		]);
	});

	it("normalizes package paths in a single pass on Linux", () => {
		setupCliStubs("linux");
		stageCliFiles(["test/e2e/foo_test.go", "internal/help/help.go"]);
		const res = runHook("go-lint");
		assert.equal(res.status, 0, res.stdout + res.stderr);
		assert.deepEqual(res.calls, [
			"GOOS= golangci-lint run --fix --build-tags=e2e ./internal/help ./test/e2e",
		]);
	});
});

// Tests for lefthook.yml pre-commit hooks. Run: node --test scripts/ci/lefthook.test.mjs
// Uses a temporary git repository with a copy of lefthook.yml and fake gofmt
// and goimports commands on PATH so the real repository is untouched.
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { afterEach, beforeEach, describe, it } from "node:test";
import { fileURLToPath } from "node:url";
import { isolatedPath } from "../test-support.mjs";

const repo = path.resolve(
	path.dirname(fileURLToPath(import.meta.url)),
	"../..",
);
const windows = process.platform === "win32";

let root;
let workDir;
let fakeBin;
let logFile;

/**
 * Resolves an executable on the current PATH.
 * @param {string} name Command name without extension.
 * @returns {string} Full path to the executable.
 */
function resolveExecutable(name) {
	const exts = windows ? [".exe", ".cmd", ".bat", ""] : [""];
	for (const dir of (process.env.PATH || "").split(path.delimiter)) {
		if (!dir) continue;
		for (const ext of exts) {
			const candidate = path.join(dir, name + ext);
			if (fs.existsSync(candidate)) return candidate;
		}
	}
	throw new Error(`Required tool not found on PATH: ${name}`);
}

const lefthookBin = resolveExecutable("lefthook");
const gitDir = path.dirname(resolveExecutable("git"));

/**
 * Returns a clean environment with hook git variables removed.
 * @param {Record<string, string>} [extra]
 * @returns {NodeJS.ProcessEnv}
 */
function cleanEnv(extra = {}) {
	const env = { ...process.env, ...extra };
	delete env.GIT_DIR;
	delete env.GIT_INDEX_FILE;
	delete env.GIT_WORK_TREE;
	return env;
}

/**
 * Installs a fake shell command that appends its name and arguments to FAKE_LOG
 * and exits with the given status code.
 * @param {string} name Command name.
 * @param {number} [exitCode]
 */
function installFake(name, exitCode = 0) {
	fs.mkdirSync(fakeBin, { recursive: true });
	const file = path.join(fakeBin, name);
	fs.writeFileSync(
		file,
		`#!/bin/sh
printf '%s\\n' "${name} $*" >> "$FAKE_LOG"
exit ${exitCode}
`,
		{ mode: 0o755 },
	);
}

/**
 * Runs a git command inside workDir and asserts exit 0.
 * @param {string[]} args
 */
function git(args) {
	const result = spawnSync("git", args, {
		cwd: workDir,
		encoding: "utf8",
		env: cleanEnv({
			GIT_CONFIG_GLOBAL: "/dev/null",
			GIT_CONFIG_SYSTEM: "/dev/null",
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
}

/**
 * Runs `lefthook run pre-commit --commands plugin-go-fmt` in workDir with only
 * fakeBin, git, and system shell tools on PATH.
 * @returns {import("node:child_process").SpawnSyncReturns<string> & {calls: string[]}}
 */
function runPluginGoFmt() {
	const result = spawnSync(
		lefthookBin,
		["run", "pre-commit", "--no-auto-install", "--command", "plugin-go-fmt"],
		{
			cwd: workDir,
			encoding: "utf8",
			env: cleanEnv({
				PATH: isolatedPath(fakeBin, gitDir),
				FAKE_LOG: logFile,
				LEFTHOOK_VERBOSE: "1",
			}),
		},
	);
	const calls = fs.existsSync(logFile)
		? fs.readFileSync(logFile, "utf8").trim().split("\n").filter(Boolean)
		: [];
	return { ...result, calls };
}

beforeEach(() => {
	root = fs.mkdtempSync(path.join(os.tmpdir(), "lefthook-test-"));
	workDir = path.join(root, "repo");
	fakeBin = path.join(root, "bin");
	logFile = path.join(root, "calls.log");
	fs.mkdirSync(path.join(workDir, "packages/x"), { recursive: true });
	fs.copyFileSync(
		path.join(repo, "lefthook.yml"),
		path.join(workDir, "lefthook.yml"),
	);
	fs.writeFileSync(path.join(workDir, "packages/x/main.go"), "package main\n");

	git(["init", "-q"]);
	git(["add", "packages/x/main.go"]);
});

afterEach(() => fs.rmSync(root, { recursive: true, force: true }));

describe("lefthook plugin-go-fmt", () => {
	it("passes when both gofmt and goimports succeed", () => {
		installFake("gofmt", 0);
		installFake("goimports", 0);

		const res = runPluginGoFmt();
		assert.equal(res.status, 0, res.stdout + res.stderr);
		assert.deepEqual(res.calls, [
			"gofmt -w ./x/main.go",
			"goimports -w ./x/main.go",
		]);
	});

	it("fails when goimports exits non-zero", () => {
		installFake("gofmt", 0);
		installFake("goimports", 1);

		const res = runPluginGoFmt();
		assert.notEqual(res.status, 0, res.stdout + res.stderr);
		assert.deepEqual(res.calls, [
			"gofmt -w ./x/main.go",
			"goimports -w ./x/main.go",
		]);
	});

	it("fails when goimports is missing from PATH", () => {
		installFake("gofmt", 0);

		const res = runPluginGoFmt();
		assert.notEqual(res.status, 0, res.stdout + res.stderr);
		assert.deepEqual(res.calls, ["gofmt -w ./x/main.go"]);
	});

	it("fails plugin-go-mod-tidy when an earlier module fails even if a later one succeeds", () => {
		fs.mkdirSync(path.join(workDir, "packages/a"), { recursive: true });
		fs.mkdirSync(path.join(workDir, "packages/b"), { recursive: true });
		fs.writeFileSync(path.join(workDir, "packages/a/go.mod"), "module a\n");
		fs.writeFileSync(path.join(workDir, "packages/b/go.mod"), "module b\n");
		git(["add", "packages/a/go.mod", "packages/b/go.mod"]);

		fs.mkdirSync(fakeBin, { recursive: true });
		fs.writeFileSync(
			path.join(fakeBin, "go"),
			`#!/bin/sh
dir=$(basename "$PWD")
printf '%s\\n' "go $dir $*" >> "$FAKE_LOG"
[ "$dir" = "a" ] && exit 1
exit 0
`,
			{ mode: 0o755 },
		);

		const res = spawnSync(
			lefthookBin,
			[
				"run",
				"pre-commit",
				"--no-auto-install",
				"--command",
				"plugin-go-mod-tidy",
			],
			{
				cwd: workDir,
				encoding: "utf8",
				env: cleanEnv({
					PATH: isolatedPath(fakeBin, gitDir),
					FAKE_LOG: logFile,
				}),
			},
		);
		assert.notEqual(res.status, 0, res.stdout + res.stderr);
		const calls = fs
			.readFileSync(logFile, "utf8")
			.trim()
			.split("\n")
			.filter(Boolean);
		assert.deepEqual(calls, ["go a mod tidy"]);
	});
});

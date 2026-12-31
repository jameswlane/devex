// Run: node --test scripts/ci/repo-lint.test.mjs
import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { describe, it } from "node:test";
import { fileURLToPath } from "node:url";
import { batchArgs, runChecks, selectShellFiles } from "./repo-lint.mjs";

const repo = path.resolve(
	path.dirname(fileURLToPath(import.meta.url)),
	"../..",
);

const defaultFiles = async (patterns) => {
	if (patterns.includes("*.go")) return ["apps/cli/cmd/main.go"];
	if (patterns.includes("*.sh")) {
		return [
			"apps/cli/assets/themes/gnome/nord.sh",
			"apps/cli/scripts/docker.sh",
			"apps/get/public/install",
		];
	}
	if (patterns.includes(".github/workflows/*.yml")) {
		return [".github/workflows/ci.yml"];
	}
	return [];
};

describe("repo-lint", () => {
	it("reports a failing check and still runs later checks", async () => {
		const ran = [];
		const exec = async (cmd) => {
			ran.push(cmd);
			if (cmd === "yamllint") {
				const err = new Error("exit 1");
				err.stdout = "bad.yml:1:1 [error] syntax error";
				throw err;
			}
			return { stdout: "", stderr: "" };
		};

		const { ok, results } = await runChecks({
			cwd: "/repo",
			exec,
			listFiles: defaultFiles,
		});

		assert.equal(ok, false);
		assert.deepEqual(ran, [
			"gofmt",
			"shellcheck",
			"yamllint",
			"biome",
			"arbitre",
		]);
		const yaml = results.find((r) => r.name === "yamllint");
		assert.equal(yaml.ok, false);
		assert.match(yaml.output, /syntax error/);
		assert.equal(results.find((r) => r.name === "arbitre").ok, true);
	});

	it("fails when a required tool is missing", async () => {
		const exec = async (cmd) => {
			if (cmd === "biome") {
				const err = new Error("spawn biome ENOENT");
				err.code = "ENOENT";
				throw err;
			}
			return { stdout: "", stderr: "" };
		};

		const { ok, results } = await runChecks({
			cwd: "/repo",
			exec,
			listFiles: defaultFiles,
		});

		assert.equal(ok, false);
		const biome = results.find((r) => r.name === "biome");
		assert.equal(biome.ok, false);
		assert.match(biome.output, /biome/);
	});

	it("fails when gofmt lists unformatted files despite exiting 0", async () => {
		const exec = async (cmd) => {
			if (cmd === "gofmt") {
				return { stdout: "packages/plugin-sdk/cache.go\n", stderr: "" };
			}
			return { stdout: "", stderr: "" };
		};

		const { ok, results } = await runChecks({
			cwd: "/repo",
			exec,
			listFiles: defaultFiles,
		});

		assert.equal(ok, false);
		const gofmt = results.find((r) => r.name === "gofmt");
		assert.equal(gofmt.ok, false);
		assert.match(gofmt.output, /packages\/plugin-sdk\/cache\.go/);
	});

	it("does not pass excluded GNOME theme fragments to shellcheck", async () => {
		let shellcheckArgs = [];
		const exec = async (cmd, args) => {
			if (cmd === "shellcheck") shellcheckArgs = args;
			return { stdout: "", stderr: "" };
		};

		const { ok } = await runChecks({
			cwd: "/repo",
			exec,
			listFiles: defaultFiles,
		});

		assert.equal(ok, true);
		assert.ok(shellcheckArgs.includes("apps/cli/scripts/docker.sh"));
		assert.ok(shellcheckArgs.includes("apps/get/public/install"));
		assert.ok(!shellcheckArgs.includes("apps/cli/assets/themes/gnome/nord.sh"));
	});

	it("fails when a file list is unexpectedly empty", async () => {
		const exec = async () => ({ stdout: "", stderr: "" });
		const { ok, results } = await runChecks({
			cwd: "/repo",
			exec,
			listFiles: async () => [],
		});

		assert.equal(ok, false);
		assert.equal(results.find((r) => r.name === "gofmt").ok, false);
		assert.equal(results.find((r) => r.name === "shellcheck").ok, false);
		assert.equal(results.find((r) => r.name === "arbitre").ok, false);
	});

	it("checks tracked .yaml workflows and names that git would quote", async (t) => {
		const cwd = fs.mkdtempSync(path.join(os.tmpdir(), "repo-lint-"));
		t.after(() => fs.rmSync(cwd, { recursive: true, force: true }));
		const files = [".github/workflows/a.yml", ".github/workflows/b.yaml"];
		execFileSync("git", ["init", "-q"], { cwd });
		// Listing only reads the index, so the files don't have to exist.
		const blob = "e69de29bb2d1d6434b8b29ae775ad8c2e48c5391";
		for (const file of [...files, "café.go", "run.sh"]) {
			const entry = `100644,${blob},${file}`;
			execFileSync("git", ["update-index", "--add", "--cacheinfo", entry], {
				cwd,
			});
		}

		const args = {};
		const exec = async (cmd, cmdArgs) => {
			if (cmd === "git") {
				return {
					stdout: execFileSync(cmd, cmdArgs, { cwd, encoding: "utf8" }),
				};
			}
			args[cmd] = cmdArgs;
			return { stdout: "", stderr: "" };
		};
		const { ok } = await runChecks({ cwd, exec });

		assert.equal(ok, true);
		assert.deepEqual(args.gofmt, ["-l", "café.go"]);
		assert.deepEqual(args.arbitre, ["--profile", "correctness", ...files]);
	});

	it("splits long argument lists into batches and filters theme fragments", () => {
		assert.deepEqual(batchArgs(["a.go", "b.go", "c.go"], 9), [
			["a.go", "b.go"],
			["c.go"],
		]);
		assert.deepEqual(
			selectShellFiles([
				"apps/cli/assets/themes/gnome/catppuccin.sh",
				"scripts/ci/test-plugin.sh",
			]),
			["scripts/ci/test-plugin.sh"],
		);
	});

	it("rejects pipelines without pipefail via .github/arbitre.yaml", (t) => {
		// arbitre discovers .github/arbitre.yaml from the linted file's git root,
		// not from cwd in stdin mode, so stage a temp git repo with the repo config
		// while keeping cwd at the repo root so mise's shellcheck resolves.
		const dir = fs.mkdtempSync(path.join(os.tmpdir(), "arbitre-rule-"));
		const cwd = process.cwd();
		process.chdir(dir);
		t.after(() => {
			process.chdir(cwd);
			fs.rmSync(dir, { recursive: true, force: true });
		});
		execFileSync("git", ["init", "-q"], { cwd: dir });
		fs.mkdirSync(".github/workflows", { recursive: true });
		fs.copyFileSync(
			path.join(repo, ".github/arbitre.yaml"),
			path.join(dir, ".github/arbitre.yaml"),
		);

		const badFile = path.join(dir, ".github/workflows/bad.yml");
		fs.writeFileSync(
			".github/workflows/bad.yml",
			[
				"name: test",
				"on: push",
				"jobs:",
				"  build:",
				"    runs-on: ubuntu-latest",
				"    steps:",
				"      - run: node x.mjs | tee out.txt",
				"",
			].join("\n"),
		);
		const bad = spawnSync("arbitre", ["--profile", "correctness", badFile], {
			cwd: repo,
			encoding: "utf8",
		});
		assert.equal(bad.status, 1, bad.stdout + bad.stderr);
		assert.match(bad.stdout + bad.stderr, /pipeline-without-pipefail/);

		const goodFile = path.join(dir, ".github/workflows/good.yml");
		fs.writeFileSync(
			".github/workflows/good.yml",
			[
				"name: test",
				"on: push",
				"jobs:",
				"  build:",
				"    runs-on: ubuntu-latest",
				"    steps:",
				"      - shell: bash",
				"        run: node x.mjs | tee out.txt",
				"",
			].join("\n"),
		);
		const good = spawnSync("arbitre", ["--profile", "correctness", goodFile], {
			cwd: repo,
			encoding: "utf8",
		});
		assert.equal(good.status, 0, good.stdout + good.stderr);
	});
});

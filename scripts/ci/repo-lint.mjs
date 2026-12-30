// Runs the repository-wide lint checks that CI enforces on every pull request.
// Every check runs even when an earlier one fails; the script exits 1 if any
// check fails, if a required tool is missing, or if a file list is empty.
//
// Usage: mise run lint:repo
import { execFile } from "node:child_process";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";

const execFileAsync = promisify(execFile);

// Stay well below the Windows 32,767-character CreateProcess command-line limit.
export const MAX_ARG_CHARS = 8000;

// Shell fragments sourced by another script, not standalone scripts.
export const GNOME_THEME_PREFIX = "apps/cli/assets/themes/gnome/";

/**
 * Splits a list of file paths into batches whose joined argument length stays
 * within maxChars.
 * @param {string[]} items
 * @param {number} [maxChars]
 * @returns {string[][]}
 */
export function batchArgs(items, maxChars = MAX_ARG_CHARS) {
	const batches = [];
	let current = [];
	let length = 0;
	for (const item of items) {
		const added = item.length + (current.length > 0 ? 1 : 0);
		if (current.length > 0 && length + added > maxChars) {
			batches.push(current);
			current = [item];
			length = item.length;
		} else {
			current.push(item);
			length += added;
		}
	}
	if (current.length > 0) batches.push(current);
	return batches;
}

/**
 * Excludes sourced GNOME theme fragments from the shellcheck file list.
 * @param {string[]} files
 * @returns {string[]}
 */
export function selectShellFiles(files) {
	return files.filter(
		(file) => !file.replaceAll("\\", "/").startsWith(GNOME_THEME_PREFIX),
	);
}

/**
 * Runs a command and returns a structured result without throwing.
 * @param {Function} exec
 * @param {string} command
 * @param {string[]} args
 * @param {string} cwd
 * @returns {Promise<{ok: boolean, stdout: string, output: string}>}
 */
async function invoke(exec, command, args, cwd) {
	try {
		const { stdout = "", stderr = "" } = await exec(command, args, {
			cwd,
			encoding: "utf8",
			maxBuffer: 64 * 1024 * 1024,
		});
		return {
			ok: true,
			stdout,
			output: [stdout, stderr].filter(Boolean).join("\n").trim(),
		};
	} catch (error) {
		if (error?.code === "ENOENT") {
			return {
				ok: false,
				stdout: "",
				output: `missing required tool: ${command}`,
			};
		}
		const output = [error?.stdout, error?.stderr]
			.map((chunk) => (typeof chunk === "string" ? chunk.trim() : ""))
			.filter(Boolean)
			.join("\n");
		return {
			ok: false,
			stdout: typeof error?.stdout === "string" ? error.stdout : "",
			output: output || error?.message || `${command} failed`,
		};
	}
}

/**
 * Lists tracked files matching the given git pathspecs.
 * @param {Function} exec
 * @param {string} cwd
 * @param {string[]} patterns
 * @returns {Promise<string[]>}
 */
async function gitLsFiles(exec, cwd, patterns) {
	// -z: without it, git quotes names that aren't plain ASCII.
	const { stdout = "" } = await exec(
		"git",
		["ls-files", "-z", "--", ...patterns],
		{ cwd, encoding: "utf8", maxBuffer: 64 * 1024 * 1024 },
	);
	return stdout.split("\0").filter(Boolean);
}

/**
 * Runs all repository lint checks, continuing through failures.
 * @param {{
 *   cwd: string,
 *   exec?: Function,
 *   listFiles?: (patterns: string[]) => Promise<string[]>,
 *   maxArgChars?: number,
 * }} options
 * @returns {Promise<{ok: boolean, results: {name: string, ok: boolean, output: string}[]}>}
 */
export async function runChecks({
	cwd,
	exec = execFileAsync,
	listFiles = (patterns) => gitLsFiles(exec, cwd, patterns),
	maxArgChars = MAX_ARG_CHARS,
}) {
	const checks = [
		{
			name: "gofmt",
			run: async () => {
				const files = await listFiles(["*.go"]);
				if (files.length === 0) {
					return { ok: false, output: "no tracked *.go files found" };
				}
				const unformatted = [];
				for (const batch of batchArgs(files, maxArgChars)) {
					const res = await invoke(exec, "gofmt", ["-l", ...batch], cwd);
					if (!res.ok) return { ok: false, output: res.output };
					const listed = res.stdout
						.split(/\r?\n/)
						.map((line) => line.trim())
						.filter(Boolean);
					unformatted.push(...listed);
				}
				if (unformatted.length > 0) {
					return {
						ok: false,
						output: `Unformatted Go files:\n${unformatted.join("\n")}`,
					};
				}
				return { ok: true, output: "" };
			},
		},
		{
			name: "shellcheck",
			run: async () => {
				const tracked = await listFiles(["*.sh", "apps/get/public/install"]);
				const files = selectShellFiles(tracked);
				if (files.length === 0) {
					return { ok: false, output: "no tracked shell scripts found" };
				}
				const outputs = [];
				let ok = true;
				for (const batch of batchArgs(files, maxArgChars)) {
					const res = await invoke(
						exec,
						"shellcheck",
						["-x", "-P", "SCRIPTDIR", ...batch],
						cwd,
					);
					if (!res.ok) {
						ok = false;
						if (res.output) outputs.push(res.output);
					}
				}
				return { ok, output: outputs.join("\n") };
			},
		},
		{
			name: "yamllint",
			run: async () => {
				const res = await invoke(exec, "yamllint", ["."], cwd);
				return { ok: res.ok, output: res.output };
			},
		},
		{
			name: "biome",
			run: async () => {
				const res = await invoke(
					exec,
					"biome",
					["check", "--diagnostic-level=error", "--max-diagnostics=50", "."],
					cwd,
				);
				return { ok: res.ok, output: res.output };
			},
		},
		{
			name: "arbitre",
			run: async () => {
				const files = await listFiles([
					".github/workflows/*.yml",
					".github/workflows/*.yaml",
				]);
				if (files.length === 0) {
					return { ok: false, output: "no tracked workflow files found" };
				}
				const res = await invoke(
					exec,
					"arbitre",
					["--profile", "correctness", ...files],
					cwd,
				);
				return { ok: res.ok, output: res.output };
			},
		},
	];

	const results = [];
	for (const check of checks) {
		try {
			const res = await check.run();
			results.push({ name: check.name, ok: res.ok, output: res.output });
		} catch (error) {
			results.push({
				name: check.name,
				ok: false,
				output: error?.message || String(error),
			});
		}
	}

	return { ok: results.every((result) => result.ok), results };
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
	const root = path.resolve(
		path.dirname(fileURLToPath(import.meta.url)),
		"../..",
	);
	const { ok, results } = await runChecks({ cwd: root });
	for (const result of results) {
		if (result.ok) {
			console.log(`ok   ${result.name}`);
		} else {
			console.error(`FAIL ${result.name}`);
			if (result.output) console.error(result.output);
		}
	}
	if (!ok) {
		const failed = results
			.filter((result) => !result.ok)
			.map((result) => result.name);
		console.error(`\nFailed checks: ${failed.join(", ")}`);
		process.exit(1);
	}
}

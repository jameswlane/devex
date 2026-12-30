// Audits every Go module for likely bugs (golangci-lint with .golangci.audit.yml)
// and dead code (deadcode). It reports findings and never fails because of them;
// it fails when a tool can't run, so an empty report is never a broken one.
//
// All modules are loaded together through a temporary go.work, once per
// operating system. Code counts as dead only if no system uses it.
//
// Usage: mise run audit:go
// Writes summary.md and findings.txt to .go-audit.
import { execFile } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";

const run = promisify(execFile);
const MODULE_PREFIX = "github.com/jameswlane/devex";
const SEVERITIES = ["high", "medium", "low"];
// The e2e specs need Unix system calls.
const SYSTEMS = [
	{ goos: "linux", tags: "e2e" },
	{ goos: "darwin", tags: "e2e" },
	{ goos: "windows", tags: "" },
];
// A finding from these holds only if every system that builds the file reports it.
const NEEDS_EVERY_SYSTEM = new Set([
	"unused",
	"unparam",
	"deadcode",
	"deadcode (tests only)",
]);
// Systems can disagree on why a function is dead. The first of these wins.
const DEAD_FUNCTION = ["deadcode (tests only)", "unused", "deadcode"];
// deadcode has no path filter. Same reasons as in .golangci.audit.yml.
const SKIPPED_PATHS =
	/(^|\/)testdata\/|^apps\/cli\/internal\/mocks\/|^apps\/cli\/internal\/backup\/remote\/xid\//;
// Code written for tests is expected to have only tests as callers.
const TEST_SUPPORT =
	/_test\.go$|^apps\/cli\/internal\/testhelper\/|^packages\/plugin-sdk\/(sdktest\/|security_testing\.go$)/;

export const FOLDERS = [
	["A", "`apps/cli/internal/commands`", /^apps\/cli\/internal\/commands\//],
	[
		"B",
		"`apps/cli/internal/tui`, `installers`, `installer`",
		/^apps\/cli\/internal\/(tui|installers|installer)\//,
	],
	["C", "Rest of `apps/cli`", /^apps\/cli\//],
	["E", "`packages/package-manager-*`", /^packages\/package-manager-/],
	[
		"F",
		"`packages/desktop-*`, `system-setup`",
		/^packages\/(desktop-|system-setup\/)/,
	],
	[
		"D",
		"`packages/plugin-sdk`, `turbo-*`, `tool-*`",
		/^packages\/(plugin-sdk|turbo-[^/]*|tool-[^/]*)\//,
	],
].sort(([a], [b]) => a.localeCompare(b));

/**
 * Returns the letter of the report folder a file belongs to.
 * @param {string} file Path relative to the repository root.
 * @returns {string}
 */
export function folderOf(file) {
	// C also matches A and B, which come first.
	const folder = FOLDERS.find(([, , pattern]) => pattern.test(file));
	if (!folder) throw new Error(`${file} belongs to no report folder`);
	return folder[0];
}

/**
 * Merges the findings of each system into one list without duplicates.
 * @param {{files: Set<string>, findings: object[]}[]} reports One per system; files are the ones it builds.
 * @returns {object[]}
 */
export function mergeFindings(reports) {
	const merged = new Map();
	for (const { findings } of reports) {
		for (const [key, finding] of new Map(findings.map((f) => [keyOf(f), f]))) {
			const entry = merged.get(key) ?? { count: 0, finding };
			entry.count++;
			if (
				DEAD_FUNCTION.indexOf(finding.linter) <
				DEAD_FUNCTION.indexOf(entry.finding.linter)
			) {
				entry.finding = finding;
			}
			merged.set(key, entry);
		}
	}
	return [...merged.values()]
		.filter(
			({ finding, count }) =>
				!NEEDS_EVERY_SYSTEM.has(finding.linter) ||
				count === reports.filter(({ files }) => files.has(finding.file)).length,
		)
		.map(({ finding }) => finding)
		.sort(
			(a, b) =>
				SEVERITIES.indexOf(a.severity) - SEVERITIES.indexOf(b.severity) ||
				a.file.localeCompare(b.file) ||
				a.line - b.line ||
				a.linter.localeCompare(b.linter),
		);
}

function keyOf({ file, line, linter, text }) {
	if (DEAD_FUNCTION.includes(linter) && text.startsWith("func ")) {
		return `${file}:${line}:dead function`;
	}
	return `${file}:${line}:${linter}:${text}`;
}

/**
 * Renders the counts by folder and severity, then by folder and check.
 * @param {object[]} findings
 * @returns {string} Markdown.
 */
export function renderSummary(findings) {
	const count = (matches) =>
		findings.filter((finding) => matches(finding)).length;
	const lines = [
		"### Go audit",
		"",
		"| Folder | High | Medium | Low | Total |",
		"|---|---:|---:|---:|---:|",
	];
	for (const [letter, name] of FOLDERS) {
		const inFolder = (finding) => folderOf(finding.file) === letter;
		const cells = SEVERITIES.map((severity) =>
			count((finding) => finding.severity === severity && inFolder(finding)),
		);
		lines.push(
			`| ${letter}. ${name} | ${cells.join(" | ")} | ${count(inFolder)} |`,
		);
	}
	const totals = SEVERITIES.map((severity) =>
		count((finding) => finding.severity === severity),
	);
	lines.push(`| **Total** | ${totals.join(" | ")} | **${findings.length}** |`);
	lines.push(
		"",
		"High can hide a failure or do the wrong thing. Medium can't be canceled or loses error details. Low is dead code.",
		"",
		`| Check | Severity | ${FOLDERS.map(([letter]) => letter).join(" | ")} | Total |`,
		`|---|---|${"---:|".repeat(FOLDERS.length + 1)}`,
	);
	const checks = Map.groupBy(findings, ({ linter }) => linter);
	for (const [linter, found] of [...checks].sort(
		([, a], [, b]) => b.length - a.length,
	)) {
		const cells = FOLDERS.map(
			([letter]) =>
				found.filter(({ file }) => folderOf(file) === letter).length,
		);
		lines.push(
			`| ${linter} | ${found[0].severity} | ${cells.join(" | ")} | ${found.length} |`,
		);
	}
	return `${lines.join("\n")}\n`;
}

async function audit(root) {
	process.chdir(root);
	const modules = fs
		.globSync("{apps,packages}/**/go.mod", {
			exclude: ["**/node_modules"],
		})
		.map((file) => path.dirname(file).replaceAll("\\", "/"))
		.sort();
	fs.mkdirSync(".go-audit", { recursive: true });
	try {
		const goVersion = /^go (\S+)$/m.exec(
			fs.readFileSync("apps/cli/go.mod", "utf8"),
		)[1];
		const uses = modules.map(
			(dir) => `\t${JSON.stringify(path.join(root, dir))}`,
		);
		fs.writeFileSync(
			".go-audit/go.work",
			`go ${goVersion}\n\nuse (\n${uses.join("\n")}\n)\n`,
		);
		const patterns = modules.map((dir) => `./${dir}/...`);
		const reports = [];
		// One system at a time: each lint run needs about 4 GB.
		for (const { goos, tags } of SYSTEMS) {
			const env = {
				...process.env,
				GOWORK: path.resolve(".go-audit/go.work"),
				GOOS: goos,
				CGO_ENABLED: "0",
			};
			const tool = async (name, args) =>
				(await run(name, args, { env, maxBuffer: 1 << 30 })).stdout;
			const withTags = tags ? [`-tags=${tags}`] : [];
			const dead = (...args) =>
				tool("deadcode", [
					"-json",
					`-filter=^${MODULE_PREFIX}`,
					...args,
					...withTags,
					...patterns,
				]).then(JSON.parse);
			const [listed, linted, unreachable, outsideTests] = await Promise.all([
				tool("go", [
					"list",
					"-test",
					...withTags,
					"-f",
					"{{$d := .Dir}}{{range .GoFiles}}{{$d}}/{{.}}\n{{end}}{{range .TestGoFiles}}{{$d}}/{{.}}\n{{end}}{{range .XTestGoFiles}}{{$d}}/{{.}}\n{{end}}",
					...patterns,
				]),
				tool("golangci-lint", [
					"run",
					"--config=.golangci.audit.yml",
					"--allow-parallel-runners",
					"--issues-exit-code=0",
					"--show-stats=false",
					"--output.json.path=stdout",
					...(tags ? [`--build-tags=${tags}`] : []),
					...patterns,
				]),
				dead("-test"),
				dead(),
			]);
			const issues = JSON.parse(linted).Issues ?? [];
			const broken = issues.filter(
				({ FromLinter }) => FromLinter === "typecheck",
			);
			if (broken.length > 0) {
				throw new Error(
					`golangci-lint can't compile the code for ${goos}: ${broken[0].Text}`,
				);
			}
			const relative = (file) =>
				path.relative(root, path.resolve(root, file)).replaceAll("\\", "/");
			const findings = issues.map(({ FromLinter, Text, Severity, Pos }) => ({
				file: relative(Pos.Filename),
				line: Pos.Line,
				linter: FromLinter,
				severity: Severity,
				text: Text.replaceAll(/\s+/g, " "),
			}));
			const functions = (packages) =>
				(packages ?? []).flatMap(({ Funcs }) =>
					Funcs.map(({ Name, Position }) => ({
						file: relative(Position.File),
						line: Position.Line,
						name: Name,
					})),
				);
			const nobody = functions(unreachable);
			const seen = new Set(nobody.map(({ file, line }) => `${file}:${line}`));
			// unused already names these.
			const reported = new Set(
				findings
					.filter(({ linter }) => linter === "unused")
					.map(({ file, line }) => `${file}:${line}`),
			);
			for (const { file, line, name } of nobody) {
				if (SKIPPED_PATHS.test(file) || reported.has(`${file}:${line}`))
					continue;
				findings.push({
					file,
					line,
					linter: "deadcode",
					severity: "low",
					text: `func ${name} is never called`,
				});
			}
			for (const { file, line, name } of functions(outsideTests)) {
				if (
					SKIPPED_PATHS.test(file) ||
					TEST_SUPPORT.test(file) ||
					/ForTest(ing|s)?$/.test(name) ||
					seen.has(`${file}:${line}`)
				) {
					continue;
				}
				findings.push({
					file,
					line,
					linter: "deadcode (tests only)",
					severity: "low",
					text: `func ${name} is called only by tests`,
				});
			}
			const files = new Set(listed.trim().split("\n").map(relative));
			// mergeFindings would drop these without a word.
			const unknown = findings.find(({ file }) => !files.has(file));
			if (unknown) {
				throw new Error(`go list doesn't know ${unknown.file} on ${goos}`);
			}
			reports.push({ files, findings });
			console.error(`${goos}: ${findings.length} findings`);
		}
		const findings = mergeFindings(reports);
		const summary = renderSummary(findings);
		fs.writeFileSync(".go-audit/summary.md", summary);
		fs.writeFileSync(
			".go-audit/findings.txt",
			findings
				.map(
					({ file, line, severity, linter, text }) =>
						`${file}:${line}: ${severity}: ${linter}: ${text}\n`,
				)
				.join(""),
		);
		return summary;
	} finally {
		fs.rmSync(".go-audit/go.work", { force: true });
		fs.rmSync(".go-audit/go.work.sum", { force: true });
	}
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
	const root = path.resolve(
		path.dirname(fileURLToPath(import.meta.url)),
		"../..",
	);
	console.log(await audit(root));
}

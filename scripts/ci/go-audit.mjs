// Audits every Go module for likely bugs (golangci-lint with .golangci.audit.yml)
// and dead code (deadcode). It fails on a finding that go-audit-baseline.txt
// doesn't list, and when a tool can't run.
//
// All modules are loaded together through a temporary go.work, once per
// operating system. Code counts as dead only if no system uses it.
//
// Usage: mise run audit:go [--update-baseline]
// Writes summary.md and findings.txt to .go-audit. --update-baseline accepts
// every current finding and drops the ones that are gone.
import { execFile } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";

const run = promisify(execFile);
const BASELINE = "scripts/ci/go-audit-baseline.txt";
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
	/_test\.go$|^apps\/cli\/internal\/(testhelper|security\/policytest)\/|^packages\/plugin-sdk\/(sdktest|settingsfile\/settingsfiletest)\//;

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

function keyOf({ file, line, column, linter, text }) {
	if (DEAD_FUNCTION.includes(linter) && text.startsWith("func ")) {
		return `${file}:${line}:dead function`;
	}
	return `${file}:${line}:${column}:${linter}:${text}`;
}

/**
 * Returns the baseline line of a finding. It has no line numbers, so code can
 * move within its file.
 * @param {object} finding
 * @returns {string}
 */
export function baselineEntry({ file, linter, text }) {
	return `${file}: ${linter}: ${text.replaceAll(/ \(lines? [^)]*\)/g, "")}`;
}

/**
 * Compares findings with the baseline. A line covers one finding, so a second
 * finding with the same text needs a second line.
 * @param {object[]} findings
 * @param {string[]} baseline
 * @returns {{added: object[], gone: string[]}} Findings without a line, and lines without a finding.
 */
export function compareWithBaseline(findings, baseline) {
	const left = new Map();
	for (const entry of baseline) left.set(entry, (left.get(entry) ?? 0) + 1);
	const added = findings.filter((finding) => {
		const entry = baselineEntry(finding);
		const count = left.get(entry) ?? 0;
		if (count > 0) left.set(entry, count - 1);
		return count === 0;
	});
	const gone = [...left].flatMap(([entry, count]) => Array(count).fill(entry));
	return { added, gone };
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

function describe({ file, line, severity, linter, text }) {
	return `${file}:${line}: ${severity}: ${linter}: ${text}`;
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
				GOARCH: "amd64", // as in CI, so every machine gets the same findings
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
				column: Pos.Column,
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
		fs.writeFileSync(".go-audit/summary.md", renderSummary(findings));
		fs.writeFileSync(
			".go-audit/findings.txt",
			findings.map((finding) => `${describe(finding)}\n`).join(""),
		);
		return findings;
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
	const findings = await audit(root);
	console.log(fs.readFileSync(".go-audit/summary.md", "utf8"));
	if (process.argv.includes("--update-baseline")) {
		const entries = findings
			.map(baselineEntry)
			.sort((a, b) => a.localeCompare(b, "en"));
		fs.writeFileSync(BASELINE, entries.map((entry) => `${entry}\n`).join(""));
		console.log(`${BASELINE} now lists ${entries.length} findings.`);
	} else {
		const baseline = fs.readFileSync(BASELINE, "utf8").split("\n");
		const { added, gone } = compareWithBaseline(
			findings,
			baseline.filter(Boolean),
		);
		if (gone.length > 0) {
			console.log(
				`${gone.length} baseline findings are gone. Remove them with: mise run audit:go --update-baseline`,
			);
			console.log(`${gone.join("\n")}\n`);
		}
		if (added.length > 0) {
			const list = added.map(describe).join("\n");
			const heading = `${added.length} findings are not in ${BASELINE}`;
			fs.appendFileSync(
				".go-audit/summary.md",
				`\n${heading}:\n\n\`\`\`text\n${list}\n\`\`\`\n`,
			);
			console.error(`${heading}:\n${list}`);
			console.error(
				"Fix them. If one is right as it is, say why in a comment on that line (//nolint:gosec // reason). deadcode has no such comment; use --update-baseline.",
			);
			process.exitCode = 1;
		}
	}
}

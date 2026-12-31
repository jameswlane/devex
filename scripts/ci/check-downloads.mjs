// Verifies that external download URLs referenced by the CLI E2E test fixtures
// are reachable before the container suite starts, retrying transient failures.
//
// Usage: node scripts/ci/check-downloads.mjs
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

export const MISE_INSTALL_URL = "https://mise.run";

// Needed for every mise install. The mise archive is left out: the installer
// itself retries it and falls back to another host.
export const MISE_INSTALLER_URLS = [
	MISE_INSTALL_URL,
	"https://mise.jdx.dev/releases.tsv",
	"https://github.com/jdx/mise/releases/latest/download/install.sh.sig",
];

// The suite gets the plugins it doesn't build from here.
export const REGISTRY_URL = "https://registry.devex.sh/api/v1/registry.json";

// Maps mise tool@version pairs used in E2E fixtures to their download URLs.
export const MISE_TOOL_URLS = {
	"shfmt@3.13.1":
		"https://github.com/mvdan/sh/releases/download/v3.13.1/shfmt_v3.13.1_linux_amd64",
	"shfmt@3.12.0":
		"https://github.com/mvdan/sh/releases/download/v3.12.0/shfmt_v3.12.0_linux_amd64",
	"jq@1.7.1":
		"https://github.com/jqlang/jq/releases/download/jq-1.7.1/jq-linux-amd64",
	"node@22.14.0":
		"https://nodejs.org/dist/v22.14.0/node-v22.14.0-linux-x64.tar.gz",
	"python@3.12.10":
		"https://github.com/astral-sh/python-build-standalone/releases/download/20250529/cpython-3.12.10%2B20250529-x86_64-unknown-linux-gnu-install_only_stripped.tar.gz",
};

const GITHUB_RELEASE_URL_RE =
	/https:\/\/github\.com\/[^\s"'`<>]+\/releases\/download\/[^\s"'`<>]+/g;

export const DEFAULT_TIMEOUT_MS = 10_000;
export const DEFAULT_INTERVAL_MS = 15_000;
export const DEFAULT_DEADLINE_MS = 10 * 60 * 1000;

/**
 * Recursively collects sorted .yaml/.yml file paths under dir.
 * @param {string} dir Directory to walk.
 * @returns {string[]}
 */
function walkYamlFiles(dir) {
	const files = [];
	for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
		const target = path.join(dir, entry.name);
		if (entry.isDirectory()) {
			files.push(...walkYamlFiles(target));
		} else if (
			entry.isFile() &&
			(entry.name.endsWith(".yaml") || entry.name.endsWith(".yml"))
		) {
			files.push(target);
		}
	}
	return files.sort();
}

/**
 * Extracts mise tool/version pairs from a YAML fixture without external deps.
 * @param {string} content YAML file text.
 * @returns {Array<{tool: string, version: string}>}
 */
export function extractMisePairs(content) {
	const pairs = [];
	const lines = content.split(/\r?\n/);
	let miseIndent = -1;
	let toolsIndent = -1;
	let current = null;

	const flush = () => {
		if (current?.tool) {
			pairs.push({ tool: current.tool, version: current.version ?? "" });
		}
		current = null;
	};

	const unquote = (value) => value.trim().replace(/^["']|["']$/g, "");

	for (const rawLine of lines) {
		const line = rawLine.replace(/\s+#.*$/, "");
		if (!line.trim() || /^\s*#/.test(rawLine)) continue;

		const indent = line.search(/\S/);
		if (miseIndent !== -1 && indent <= miseIndent) {
			flush();
			miseIndent = -1;
			toolsIndent = -1;
		}
		if (toolsIndent !== -1 && indent <= toolsIndent) {
			flush();
			toolsIndent = -1;
		}

		if (miseIndent === -1) {
			if (/^\s*mise:\s*$/.test(line)) {
				miseIndent = indent;
			}
			continue;
		}

		if (toolsIndent === -1) {
			if (/^\s*tools:\s*$/.test(line)) {
				toolsIndent = indent;
			}
			continue;
		}

		const itemMatch = /^\s*-\s+(.*)$/.exec(line);
		const body = itemMatch ? itemMatch[1] : line.trim();
		if (itemMatch) {
			flush();
			current = {};
		}
		if (!current) continue;

		const kv = /^(tool|version):\s*(.+)$/.exec(body);
		if (kv) {
			current[kv[1]] = unquote(kv[2]);
		}
	}

	flush();
	return pairs;
}

/**
 * Collects every download URL referenced by E2E fixture configs plus mise.run.
 * Throws if a fixture lists a mise tool/version pair not present in miseMap.
 * @param {string} configsDir Path to apps/cli/test/e2e/testdata/configs.
 * @param {Record<string, string>} [miseMap]
 * @returns {string[]} Sorted unique URLs.
 */
export function collectDownloadUrls(configsDir, miseMap = MISE_TOOL_URLS) {
	const urls = new Set(MISE_INSTALLER_URLS);
	for (const file of walkYamlFiles(configsDir)) {
		const content = fs.readFileSync(file, "utf8");
		for (const match of content.matchAll(GITHUB_RELEASE_URL_RE)) {
			urls.add(match[0]);
		}
		for (const { tool, version } of extractMisePairs(content)) {
			const key = `${tool}@${version}`;
			const url = miseMap[key];
			if (!url) {
				throw new Error(
					`Unmapped mise tool/version ${key} in ${path.relative(configsDir, file)}`,
				);
			}
			urls.add(url);
		}
	}
	return [...urls].sort();
}

/**
 * Lists the release files of every plugin that has a Linux build.
 * @param {{plugins: Record<string, {platforms?: Record<string, {url: string}>}>}} registry
 * @returns {string[]} Sorted unique URLs.
 */
export function pluginUrls(registry) {
	const urls = Object.values(registry?.plugins ?? {})
		.map((plugin) => plugin.platforms?.["linux-amd64"]?.url)
		.filter(Boolean);
	if (urls.length === 0) throw new Error("the registry lists no Linux plugins");
	return [...new Set(urls)].sort();
}

/**
 * Downloads the plugin registry index, trying again until deadlineMs.
 * @param {{
 *   fetchImpl?: typeof fetch,
 *   sleep?: (ms: number) => Promise<void>,
 *   now?: () => number,
 *   timeoutMs?: number,
 *   intervalMs?: number,
 *   deadlineMs?: number,
 * }} [options]
 * @returns {Promise<string[]>} Plugin release files.
 */
export async function fetchPluginUrls({
	fetchImpl = fetch,
	sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms)),
	now = () => Date.now(),
	timeoutMs = DEFAULT_TIMEOUT_MS,
	intervalMs = DEFAULT_INTERVAL_MS,
	deadlineMs = DEFAULT_DEADLINE_MS,
} = {}) {
	const deadline = now() + deadlineMs;
	for (;;) {
		try {
			const response = await fetchImpl(REGISTRY_URL, {
				headers: { "X-DevEx-CI": "1" },
				signal: AbortSignal.timeout(timeoutMs),
			});
			if (response.status !== 200) throw new Error(`HTTP ${response.status}`);
			return pluginUrls(await response.json());
		} catch (error) {
			const remaining = deadline - now();
			if (remaining <= 0) {
				throw new Error(`${REGISTRY_URL}: ${error?.message || error}`);
			}
			await sleep(Math.min(intervalMs, remaining));
		}
	}
}

/**
 * Probes one URL with a ranged GET and reads the first chunk within timeoutMs.
 * @param {string} url
 * @param {{ fetchImpl?: typeof fetch, timeoutMs?: number }} [options]
 * @returns {Promise<{ok: boolean, fatal: boolean, reason: string}>}
 */
export async function checkUrl(
	url,
	{ fetchImpl = fetch, timeoutMs = DEFAULT_TIMEOUT_MS } = {},
) {
	const controller = new AbortController();
	let timer;
	const timeoutPromise = new Promise((_, reject) => {
		timer = setTimeout(() => {
			const err = new Error(`timed out after ${timeoutMs}ms`);
			controller.abort(err);
			reject(err);
		}, timeoutMs);
	});

	const probe = (async () => {
		const response = await fetchImpl(url, {
			method: "GET",
			headers: { Range: "bytes=0-0" },
			redirect: "follow",
			signal: controller.signal,
		});
		if (response.status === 404 || response.status === 410) {
			await response.body?.cancel?.().catch(() => {});
			return { ok: false, fatal: true, reason: `HTTP ${response.status}` };
		}
		if (response.status !== 200 && response.status !== 206) {
			await response.body?.cancel?.().catch(() => {});
			return { ok: false, fatal: false, reason: `HTTP ${response.status}` };
		}
		const reader = response.body?.getReader();
		const chunk = await reader?.read();
		await reader?.cancel().catch(() => {});
		if (!chunk?.value?.length) {
			return { ok: false, fatal: false, reason: "empty response" };
		}
		return { ok: true, fatal: false, reason: `HTTP ${response.status}` };
	})();
	// Prevent an unhandled rejection if the timeout wins the race first.
	probe.catch(() => {});

	try {
		return await Promise.race([probe, timeoutPromise]);
	} catch (error) {
		return {
			ok: false,
			fatal: false,
			reason: error?.message || String(error),
		};
	} finally {
		clearTimeout(timer);
	}
}

/**
 * Checks all URLs concurrently, retrying only unreachable ones until deadlineMs.
 * Fails immediately if any URL returns 404 or 410.
 * @param {string[]} urls
 * @param {{
 *   fetchImpl?: typeof fetch,
 *   sleep?: (ms: number) => Promise<void>,
 *   now?: () => number,
 *   timeoutMs?: number,
 *   intervalMs?: number,
 *   deadlineMs?: number,
 * }} [options]
 * @returns {Promise<{ok: boolean, failures: Array<{url: string, reason: string}>}>}
 */
export async function waitForDownloads(
	urls,
	{
		fetchImpl = fetch,
		sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms)),
		now = () => Date.now(),
		timeoutMs = DEFAULT_TIMEOUT_MS,
		intervalMs = DEFAULT_INTERVAL_MS,
		deadlineMs = DEFAULT_DEADLINE_MS,
	} = {},
) {
	const deadline = now() + deadlineMs;
	const pending = new Set(urls);
	const lastError = new Map();

	while (pending.size > 0) {
		const batch = [...pending];
		const outcomes = await Promise.all(
			batch.map(async (url) => ({
				url,
				result: await checkUrl(url, { fetchImpl, timeoutMs }),
			})),
		);

		let sawFatal = false;
		for (const { url, result } of outcomes) {
			if (result.ok) {
				pending.delete(url);
				lastError.delete(url);
			} else {
				lastError.set(url, result.reason);
				if (result.fatal) sawFatal = true;
			}
		}

		if (pending.size === 0) {
			return { ok: true, failures: [] };
		}
		if (sawFatal) {
			break;
		}
		const remaining = deadline - now();
		if (remaining <= 0) {
			break;
		}
		await sleep(Math.min(intervalMs, remaining));
	}

	return {
		ok: false,
		failures: [...pending].map((url) => ({
			url,
			reason: lastError.get(url) ?? "unknown error",
		})),
	};
}

/**
 * Entry point for CLI usage.
 */
async function main() {
	const root = path.resolve(
		path.dirname(fileURLToPath(import.meta.url)),
		"../..",
	);
	const configsDir = path.join(root, "apps/cli/test/e2e/testdata/configs");
	const deadline = Date.now() + DEFAULT_DEADLINE_MS;
	const urls = collectDownloadUrls(configsDir);
	try {
		urls.push(...(await fetchPluginUrls()));
	} catch (error) {
		console.log(`::error::Plugin registry unreachable: ${error.message}`);
		process.exit(1);
	}
	const { ok, failures } = await waitForDownloads(urls, {
		deadlineMs: deadline - Date.now(),
	});
	if (!ok) {
		for (const { url, reason } of failures) {
			console.log(`::error::Download unreachable: ${url} (${reason})`);
		}
		process.exit(1);
	}
	console.log(`All ${urls.length} E2E download URL(s) are reachable:`);
	for (const url of urls) {
		console.log(`  ok ${url}`);
	}
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
	await main();
}

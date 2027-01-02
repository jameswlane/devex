// Verifies that external download URLs referenced by the CLI E2E test fixtures
// are reachable before the container suite starts, retrying transient failures.
//
// Usage: git grep -h -e '' -- apps/cli/test/e2e/testdata/configs | node scripts/ci/check-downloads.mjs [--released]
// --released also checks the published plugins. Only a run with a released CLI
// downloads them; other runs build every plugin from source.
import { text } from "node:stream/consumers";
import { fileURLToPath } from "node:url";

export const MISE_INSTALL_URL =
	"https://github.com/jdx/mise/releases/latest/download/install.sh";

// Needed for every mise install. The mise archive is left out: the installer
// itself retries it and falls back to another host.
export const MISE_INSTALLER_URLS = [
	MISE_INSTALL_URL,
	"https://mise.jdx.dev/releases.tsv",
	"https://github.com/jdx/mise/releases/latest/download/install.sh.sig",
];

// Hosts of the npm and pip packages and of Docker's apt repository in the suite.
export const PACKAGE_HOST_URLS = [
	"https://registry.npmjs.org/marked/latest",
	"https://pypi.org/simple/cowsay/",
	"https://download.docker.com/linux/debian/gpg",
	"https://download.docker.com/linux/ubuntu/gpg",
];

const REGISTRY_ORIGIN = "https://registry.devex.sh/";
export const REGISTRY_URL = `${REGISTRY_ORIGIN}api/v1/registry.json`;

// Keeps a request out of the registry's download counts.
const CI_HEADER = { "X-DevEx-CI": "1" };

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

/** @type {(a: string, b: string) => number} */
const byText = (a, b) => a.localeCompare(b);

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
		const line = rawLine.split(" #")[0];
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

		const text = line.trim();
		const isItem = text.startsWith("- ");
		const body = isItem ? text.slice(2).trim() : text;
		if (isItem) {
			flush();
			current = {};
		}
		if (!current) continue;

		for (const key of ["tool", "version"]) {
			if (body.startsWith(`${key}:`)) {
				current[key] = unquote(body.slice(key.length + 1));
			}
		}
	}

	flush();
	return pairs;
}

/**
 * Collects the download URLs in the E2E test configs and the fixed ones above.
 * Throws if a config lists a mise tool/version pair not present in MISE_TOOL_URLS.
 * @param {string} configs Text of the YAML test configs.
 * @returns {string[]} Sorted unique URLs.
 */
export function collectDownloadUrls(configs) {
	const urls = new Set([...MISE_INSTALLER_URLS, ...PACKAGE_HOST_URLS]);
	for (const match of configs.matchAll(GITHUB_RELEASE_URL_RE)) {
		urls.add(match[0]);
	}
	for (const { tool, version } of extractMisePairs(configs)) {
		const url = MISE_TOOL_URLS[`${tool}@${version}`];
		if (!url) {
			throw new Error(
				`Add the download URL of ${tool}@${version} to MISE_TOOL_URLS in scripts/ci/check-downloads.mjs`,
			);
		}
		urls.add(url);
	}
	return [...urls].sort(byText);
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
	return [...new Set(urls)].sort(byText);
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
				headers: CI_HEADER,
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
 * @returns {Promise<{ok: boolean, reason: string}>}
 */
export async function checkUrl(
	url,
	{ fetchImpl = fetch, timeoutMs = DEFAULT_TIMEOUT_MS } = {},
) {
	const controller = new AbortController();
	const timer = setTimeout(
		() => controller.abort(new Error(`timed out after ${timeoutMs}ms`)),
		timeoutMs,
	);
	try {
		const response = await fetchImpl(url, {
			headers: {
				Range: "bytes=0-0",
				...(url.startsWith(REGISTRY_ORIGIN) && CI_HEADER),
			},
			signal: controller.signal,
		});
		const reason = `HTTP ${response.status}`;
		if (response.status !== 200 && response.status !== 206) {
			return { ok: false, reason };
		}
		const chunk = await response.body?.getReader().read();
		if (!chunk?.value?.length) return { ok: false, reason: "empty response" };
		return { ok: true, reason };
	} catch (error) {
		return { ok: false, reason: error?.message || String(error) };
	} finally {
		clearTimeout(timer);
		// Drops the rest of the file; one byte is enough.
		controller.abort();
	}
}

/**
 * Checks all URLs concurrently, retrying only unreachable ones until deadlineMs.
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

		for (const { url, result } of outcomes) {
			if (result.ok) {
				pending.delete(url);
				lastError.delete(url);
			} else {
				lastError.set(url, result.reason);
			}
		}

		if (pending.size === 0) {
			return { ok: true, failures: [] };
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
	const deadline = Date.now() + DEFAULT_DEADLINE_MS;
	const urls = collectDownloadUrls(await text(process.stdin));
	try {
		const plugins = await fetchPluginUrls();
		if (process.argv.includes("--released")) urls.push(...plugins);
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

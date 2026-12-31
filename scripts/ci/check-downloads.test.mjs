// Tests for check-downloads.mjs. Run: node --test scripts/ci/check-downloads.test.mjs
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { describe, it } from "node:test";
import { fileURLToPath } from "node:url";
import {
	collectDownloadUrls,
	fetchPluginUrls,
	MISE_INSTALL_URL,
	pluginUrls,
	waitForDownloads,
} from "./check-downloads.mjs";

/**
 * Creates a fake Response-like object with a single-chunk ReadableStream body.
 * @param {number} status
 * @returns {{status: number, body: ReadableStream<Uint8Array>}}
 */
function makeResponse(status) {
	return {
		status,
		body: new ReadableStream({
			start(controller) {
				controller.enqueue(new Uint8Array([0x41]));
				controller.close();
			},
		}),
	};
}

describe("check-downloads", () => {
	it("succeeds immediately when every URL is reachable", async () => {
		const calls = [];
		const sleeps = [];
		const result = await waitForDownloads(
			["https://example.test/a", "https://example.test/b"],
			{
				fetchImpl: async (url, init) => {
					calls.push({ url, range: init.headers.Range });
					return makeResponse(206);
				},
				sleep: async (ms) => {
					sleeps.push(ms);
				},
				now: () => 0,
			},
		);

		assert.equal(result.ok, true);
		assert.deepEqual(result.failures, []);
		assert.equal(sleeps.length, 0);
		assert.deepEqual(calls, [
			{ url: "https://example.test/a", range: "bytes=0-0" },
			{ url: "https://example.test/b", range: "bytes=0-0" },
		]);
	});

	it("marks only registry requests as CI traffic", async () => {
		const marked = [];
		await waitForDownloads(
			["https://registry.devex.sh/api/v1/x", "https://example.test/x"],
			{
				fetchImpl: async (url, init) => {
					if (init.headers["X-DevEx-CI"] === "1") marked.push(url);
					return makeResponse(206);
				},
			},
		);
		assert.deepEqual(marked, ["https://registry.devex.sh/api/v1/x"]);
	});

	it("retries only the URL that returned 502 and succeeds on 206", async () => {
		const counts = new Map();
		let clock = 0;
		const sleeps = [];
		const result = await waitForDownloads(
			["https://example.test/ok", "https://example.test/flaky"],
			{
				fetchImpl: async (url) => {
					const n = (counts.get(url) ?? 0) + 1;
					counts.set(url, n);
					if (url.endsWith("/flaky") && n === 1) {
						return makeResponse(502);
					}
					return makeResponse(206);
				},
				sleep: async (ms) => {
					sleeps.push(ms);
					clock += ms;
				},
				now: () => clock,
				intervalMs: 15_000,
				deadlineMs: 60_000,
			},
		);

		assert.equal(result.ok, true);
		assert.equal(counts.get("https://example.test/ok"), 1);
		assert.equal(counts.get("https://example.test/flaky"), 2);
		assert.deepEqual(sleeps, [15_000]);
	});

	it("times out a hanging request and succeeds on retry", async () => {
		let attempts = 0;
		let clock = 0;
		const result = await waitForDownloads(["https://example.test/slow"], {
			fetchImpl: async (_url, { signal }) => {
				attempts++;
				if (attempts === 1) {
					return await new Promise((_resolve, reject) => {
						signal.addEventListener("abort", () => reject(signal.reason), {
							once: true,
						});
					});
				}
				return makeResponse(200);
			},
			sleep: async (ms) => {
				clock += ms;
			},
			now: () => clock,
			timeoutMs: 25,
			intervalMs: 100,
			deadlineMs: 1000,
		});

		assert.equal(result.ok, true);
		assert.equal(attempts, 2);
	});

	it("fails with last status when a URL stays down until the deadline", async () => {
		let clock = 0;
		let attempts = 0;
		const result = await waitForDownloads(["https://example.test/down"], {
			fetchImpl: async () => {
				attempts++;
				return makeResponse(503);
			},
			sleep: async (ms) => {
				clock += ms;
			},
			now: () => clock,
			intervalMs: 15_000,
			deadlineMs: 30_000,
		});

		assert.equal(result.ok, false);
		assert.equal(attempts, 3);
		assert.deepEqual(result.failures, [
			{ url: "https://example.test/down", reason: "HTTP 503" },
		]);
	});

	it("treats an empty 200 as unreachable", async () => {
		let clock = 0;
		const result = await waitForDownloads(["https://example.test/empty"], {
			fetchImpl: async () => new Response(""),
			sleep: async (ms) => {
				clock += ms;
			},
			now: () => clock,
			intervalMs: 10,
			deadlineMs: 10,
		});
		assert.deepEqual(result, {
			ok: false,
			failures: [
				{ url: "https://example.test/empty", reason: "empty response" },
			],
		});
	});

	const registry = {
		plugins: {
			git: {
				platforms: { "linux-amd64": { url: "https://example.test/git" } },
			},
			mas: {
				platforms: { "darwin-arm64": { url: "https://example.test/mas" } },
			},
		},
	};

	it("lists Linux plugin files after the registry recovers from a 502", async () => {
		let attempts = 0;
		let clock = 0;
		const urls = await fetchPluginUrls({
			fetchImpl: async () => {
				attempts++;
				return attempts === 1
					? new Response("bad gateway", { status: 502 })
					: Response.json(registry);
			},
			sleep: async (ms) => {
				clock += ms;
			},
			now: () => clock,
		});
		assert.deepEqual(urls, ["https://example.test/git"]);
		assert.equal(attempts, 2);
	});

	it("fails when the registry stays down or lists no Linux plugin", async () => {
		let clock = 0;
		await assert.rejects(
			fetchPluginUrls({
				fetchImpl: async () => new Response("", { status: 503 }),
				sleep: async (ms) => {
					clock += ms;
				},
				now: () => clock,
				deadlineMs: 30_000,
			}),
			/registry\.json: HTTP 503/,
		);
		assert.throws(() => pluginUrls({ plugins: {} }), /no Linux plugins/);
	});

	it("tries again when a new release file is not there yet", async () => {
		let attempts = 0;
		let clock = 0;
		const result = await waitForDownloads(["https://example.test/new"], {
			fetchImpl: async () => makeResponse(++attempts === 1 ? 404 : 206),
			sleep: async (ms) => {
				clock += ms;
			},
			now: () => clock,
		});
		assert.equal(result.ok, true);
		assert.equal(attempts, 2);
	});

	it("collects URLs from real E2E fixtures and rejects an unmapped mise pair", () => {
		const realUrls = collectDownloadUrls(
			execFileSync(
				"git",
				["grep", "-h", "-e", "", "--", "apps/cli/test/e2e/testdata/configs"],
				{
					cwd: fileURLToPath(new URL("../../", import.meta.url)),
					encoding: "utf8",
				},
			),
		);
		assert.ok(realUrls.includes(MISE_INSTALL_URL));
		assert.ok(
			realUrls.some((u) => u.includes("/mvdan/sh/releases/download/v3.13.1/")),
		);
		assert.ok(
			realUrls.some((u) =>
				u.includes("/BurntSushi/ripgrep/releases/download/"),
			),
		);

		const unmapped = [
			"applications:",
			"  - name: demo",
			"    install:",
			"      - provider: mise",
			"        mise:",
			"          tools:",
			"            - tool: deno",
			'              version: "2.1.0"',
		].join("\n");
		assert.throws(() => collectDownloadUrls(unmapped), /deno@2\.1\.0/);
	});
});

/**
 * @vitest-environment node
 */

import { NextRequest } from "next/server";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

// How the tools route loads, caches and falls back on registry data. The cache
// lives in the module, so every test imports a fresh copy of the route.

const CACHE_MS = 5 * 60 * 1000;

function app(name: string, extra: Record<string, unknown> = {}) {
	return {
		name,
		description: `${name} description`,
		category: "Development",
		official: false,
		default: false,
		platforms: { install: [{ provider: "apt", platforms: ["linux"] }] },
		tags: [],
		...extra,
	};
}

function registryPage(
	data: Record<string, unknown>,
	pagination?: { page: number; totalPages: number },
) {
	return Response.json({ data, pagination });
}

async function loadRoute() {
	vi.resetModules();
	const { GET } = await import("../route");
	return async (query = "") => {
		const response = await GET(
			new NextRequest(`http://localhost/api/tools${query}`),
		);
		return { response, data: await response.json() };
	};
}

describe("/api/tools registry loading", () => {
	const mockFetch = vi.mocked(fetch);

	beforeEach(() => {
		vi.useFakeTimers({ toFake: ["Date"] });
		vi.spyOn(console, "error").mockImplementation(() => {});
	});

	afterEach(() => {
		vi.useRealTimers();
		vi.restoreAllMocks();
		mockFetch.mockReset();
	});

	it("loads every registry page, not only the first", async () => {
		mockFetch.mockImplementation(async (input) => {
			const page = Number(new URL(String(input)).searchParams.get("page") ?? 1);
			return registryPage(
				{
					applications: [app(`app-${page}`)],
					plugins: page === 1 ? [{ name: "plug", description: "p" }] : [],
				},
				{ page, totalPages: 3 },
			);
		});
		const get = await loadRoute();

		const { data } = await get();

		expect(data.tools.map((tool: { name: string }) => tool.name)).toEqual([
			"app-1",
			"app-2",
			"app-3",
			"plug",
		]);
		expect(data.stats).toMatchObject({ applications: 3, plugins: 1 });
		expect((await get("?search=app-3")).data.pagination.total).toBe(1);
	});

	it("reports an app as official only when the registry says so", async () => {
		mockFetch.mockImplementation(async () =>
			registryPage({
				applications: [
					app("community", { official: false }),
					app("vendor", { official: true }),
					app("unknown", { official: undefined }),
				],
			}),
		);
		const get = await loadRoute();

		const { data } = await get();

		expect(
			data.tools.map((t: { name: string; official: boolean }) => [
				t.name,
				t.official,
			]),
		).toEqual([
			["community", false],
			["vendor", true],
			["unknown", false],
		]);
	});

	it("fills in fields the registry leaves out", async () => {
		mockFetch.mockImplementation(async () =>
			registryPage({
				applications: [{ name: "bare", description: "Bare app" }],
				plugins: [
					{ name: "mac-only", description: "p", platforms: ["darwin"] },
					{ name: "no-platforms", description: "p" },
				],
			}),
		);
		const get = await loadRoute();

		const { data } = await get();

		expect(data.tools[0]).toMatchObject({
			category: "Other",
			default: false,
			platforms: {},
			tags: [],
		});
		expect(data.tools[1].platforms.install[0].platforms).toEqual(["macos"]);
		expect(data.tools[2].platforms.install).toEqual([]);
		expect(
			(await get("?platform=macos")).data.tools.map(
				(t: { name: string }) => t.name,
			),
		).toEqual(["mac-only"]);
	});

	it("reuses loaded data for five minutes, then reloads it", async () => {
		mockFetch.mockImplementation(async () =>
			registryPage({ applications: [app("first")] }),
		);
		const get = await loadRoute();
		await get();
		mockFetch.mockImplementation(async () =>
			registryPage({ applications: [app("second")] }),
		);

		vi.setSystemTime(Date.now() + CACHE_MS - 1);
		expect((await get()).data.tools[0].name).toBe("first");
		expect(mockFetch).toHaveBeenCalledTimes(1);

		vi.setSystemTime(Date.now() + 1);
		expect((await get()).data.tools[0].name).toBe("second");
	});

	it.each([
		[
			"the registry is unreachable",
			async () => Promise.reject(new TypeError("fetch failed")),
		],
		[
			"the registry returns an error",
			async () => new Response("", { status: 500 }),
		],
		["the registry returns invalid JSON", async () => new Response("<html>")],
	])("answers 503 without a cache header when %s", async (_name, failure) => {
		mockFetch.mockImplementation(failure);
		const get = await loadRoute();

		const { response, data } = await get();

		// An empty 200 would be cached by the CDN for a day
		expect(response.status).toBe(503);
		expect(response.headers.get("CDN-Cache-Control")).toBeNull();
		expect(data.code).toBe("NETWORK_ERROR");
		expect(data.tools).toBeUndefined();
	});

	it("does not serve a partial list when a later page fails", async () => {
		mockFetch.mockImplementation(async (input) =>
			new URL(String(input)).searchParams.get("page") === "2"
				? new Response("", { status: 429 })
				: registryPage(
						{ applications: [app("app-1")] },
						{ page: 1, totalPages: 2 },
					),
		);
		const get = await loadRoute();

		expect((await get()).response.status).toBe(503);
	});

	it("keeps serving the last good data when a reload fails", async () => {
		mockFetch.mockImplementation(async () =>
			registryPage({ applications: [app("kept")] }),
		);
		const get = await loadRoute();
		await get();

		vi.setSystemTime(Date.now() + CACHE_MS);
		mockFetch.mockRejectedValue(new TypeError("fetch failed"));
		const { response, data } = await get();

		expect(response.status).toBe(200);
		expect(data.tools[0].name).toBe("kept");
	});
});

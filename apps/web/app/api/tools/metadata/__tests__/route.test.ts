/**
 * @vitest-environment node
 */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const CACHE_MS = 5 * 60 * 1000;

// The cache lives in the module, so every test imports a fresh copy
async function loadRoute() {
	vi.resetModules();
	const { GET } = await import("../route");
	return async () => {
		const response = await GET();
		return { response, data: await response.json() };
	};
}

describe("/api/tools/metadata", () => {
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

	it("collects sorted, unique categories from every registry page", async () => {
		mockFetch.mockImplementation(async (input) => {
			const page = Number(new URL(String(input)).searchParams.get("page") ?? 1);
			return Response.json({
				data:
					page === 1
						? {
								applications: [
									{ name: "a", category: "Editors" },
									{ name: "b", category: "Editors" },
									{ name: "c" },
								],
								plugins: [{ name: "p" }],
								configs: [{ name: "d", category: "Shell" }],
							}
						: { applications: [{ name: "e", category: "Databases" }] },
				pagination: { page, totalPages: 2 },
			});
		});
		const get = await loadRoute();

		expect((await get()).data.categories).toEqual([
			"Databases",
			"Editors",
			"Plugin",
			"Shell",
		]);
	});

	it("omits the Plugin category when there are no plugins", async () => {
		mockFetch.mockImplementation(async () =>
			Response.json({ data: { applications: [{ category: "Editors" }] } }),
		);
		const get = await loadRoute();

		expect((await get()).data.categories).toEqual(["Editors"]);
	});

	it("prefers the registry's own statistics", async () => {
		const stats = {
			total: {
				applications: 122,
				plugins: 42,
				configs: 4,
				stacks: 2,
				all: 170,
			},
			platforms: { linux: 118, macos: 91, windows: 65 },
		};
		mockFetch.mockImplementation(async () =>
			Response.json({ data: { applications: [{ name: "a" }] }, stats }),
		);
		const get = await loadRoute();

		expect((await get()).data.stats).toEqual(stats);
	});

	it("counts the items itself when the registry sends no statistics", async () => {
		mockFetch.mockImplementation(async () =>
			Response.json({
				data: {
					applications: [{ name: "a" }, { name: "b" }],
					plugins: [{ name: "p" }],
					stacks: [{ name: "s" }],
				},
			}),
		);
		const get = await loadRoute();

		expect((await get()).data.stats).toEqual({
			total: { applications: 2, plugins: 1, configs: 0, stacks: 1, all: 4 },
			platforms: { linux: 0, macos: 0, windows: 0 },
		});
	});

	it("answers 503 without a cache header when the registry is down", async () => {
		mockFetch.mockRejectedValue(new TypeError("fetch failed"));
		const get = await loadRoute();

		const { response, data } = await get();

		// ToolSearch reads stats.platforms, so a 200 with empty stats crashes it
		expect(response.status).toBe(503);
		expect(response.headers.get("CDN-Cache-Control")).toBeNull();
		expect(data.code).toBe("NETWORK_ERROR");
	});

	it("caches for five minutes and keeps the last good data on failure", async () => {
		mockFetch.mockImplementation(async () =>
			Response.json({ data: { applications: [{ category: "Editors" }] } }),
		);
		const get = await loadRoute();
		await get();
		await get();
		expect(mockFetch).toHaveBeenCalledTimes(1);

		vi.setSystemTime(Date.now() + CACHE_MS);
		mockFetch.mockImplementation(async () => new Response("", { status: 500 }));
		const { response, data } = await get();

		expect(mockFetch).toHaveBeenCalledTimes(2);
		expect(response.status).toBe(200);
		expect(data.categories).toEqual(["Editors"]);
	});
});

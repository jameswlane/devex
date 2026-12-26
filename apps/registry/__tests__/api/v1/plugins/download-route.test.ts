import { NextRequest } from "next/server";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { db, statements } from "@/__tests__/database";

vi.mock("@/lib/download-stats", () => ({
	recordDownload: vi.fn(),
}));

import { GET } from "@/app/api/v1/plugins/[id]/download/[platform]/route";
import { recordDownload } from "@/lib/download-stats";
import { redis } from "@/lib/redis";

const now = new Date("2026-10-27T00:00:00.000Z");
const latestUrl = "https://example.com/latest.tar.gz";
const pinnedUrl = "https://example.com/pinned.tar.gz";
const plugin = {
	id: "plugin-1",
	name: "package-manager-apt",
	shortName: "apt",
	description: "APT support",
	type: "package-manager",
	priority: 50,
	status: "active",
	version: "1.10.0",
	latestVersion: "1.10.0",
	supports: {},
	platforms: ["linux"],
	githubUrl: null,
	githubPath: null,
	lastSynced: now,
	downloadCount: 10,
	lastDownload: null,
	binaries: {
		"linux-amd64": {
			url: latestUrl,
			checksum: "a".repeat(64),
			size: 100,
			format: "tar.gz",
		},
	},
	sdkVersion: "1.0.0",
	apiVersion: "1.0.0",
	provides: [],
	roles: [],
	requires: [],
	dependencies: [],
	conflicts: [],
	author: null,
	license: "MIT",
	homepage: null,
	repository: null,
	createdAt: now,
	updatedAt: now,
};
const pinnedVersion = {
	id: "version-1",
	pluginId: plugin.id,
	version: "1.9.0",
	tag: "v1.9.0",
	prerelease: false,
	binaries: {
		"linux-amd64": {
			url: pinnedUrl,
			checksum: "b".repeat(64),
			size: 90,
			format: "tar.gz",
		},
	},
	checksumsUrl: null,
	releaseUrl: null,
	commitSha: null,
	sdkVersion: "1.0.0",
	apiVersion: "1.0.0",
	provides: [],
	roles: [],
	requires: [],
	source: "webhook",
	publishedAt: now,
	createdAt: now,
	updatedAt: now,
};

function request(
	version?: string,
	headers?: Record<string, string>,
): NextRequest {
	const url = new URL(
		"http://localhost/api/v1/plugins/package-manager-apt/download/linux-amd64",
	);
	if (version !== undefined) url.searchParams.set("version", version);
	return new NextRequest(url, { headers });
}

const params = {
	params: Promise.resolve({
		id: plugin.name,
		platform: "linux-amd64",
	}),
};

describe("GET /api/v1/plugins/[id]/download/[platform]", () => {
	beforeEach(async () => {
		vi.clearAllMocks();
		await redis.disconnect();
		await db.orm.public.Plugin.create(plugin);
		await db.orm.public.PluginVersion.create(pinnedVersion);
		statements.length = 0;
	});

	it("counts concurrent downloads without losing increments", async () => {
		const responses = await Promise.all(
			Array.from({ length: 8 }, () => GET(request(), params)),
		);
		expect(
			responses
				.map((r) => Number(r.headers.get("X-Download-Count")))
				.sort((a, b) => a - b),
		).toEqual([11, 12, 13, 14, 15, 16, 17, 18]);
		expect((await db.orm.public.Plugin.firstOrThrow()).downloadCount).toBe(18);
	});
	it("downloads by short name", async () => {
		const response = await GET(request(), {
			params: Promise.resolve({ id: "apt", platform: "linux-amd64" }),
		});

		expect(response.status).toBe(302);
		expect(response.headers.get("location")).toBe(latestUrl);
		// The counter is updated on the resolved plugin, not the requested name
		expect(
			await db.orm.public.Plugin.where({ id: plugin.id }).first(),
		).toMatchObject({ downloadCount: 11, lastDownload: expect.any(Date) });
	});

	it("prefers the real plugin over a legacy row named after its short name", async () => {
		await db.orm.public.Plugin.create({
			...plugin,
			id: "legacy",
			name: "apt",
			latestVersion: null,
			binaries: {},
		});
		const response = await GET(request(), {
			params: Promise.resolve({ id: "apt", platform: "linux-amd64" }),
		});

		expect(response.status).toBe(302);
		expect(response.headers.get("location")).toBe(latestUrl);
	});

	it("reports the updated count when the plugin lookup is cached", async () => {
		const first = await GET(request(), params);
		const second = await GET(request(), params);

		// The second lookup is served from the cache, with a stale count of 10
		expect(
			statements.filter(
				(sql) => sql.startsWith("SELECT") && sql.includes('"plugins"'),
			),
		).toHaveLength(1);
		expect(first.headers.get("X-Download-Count")).toBe("11");
		expect(second.headers.get("X-Download-Count")).toBe("12");
	});

	it("keeps latest-binary redirect and counter behavior without version", async () => {
		const response = await GET(request(), params);

		expect(response.status).toBe(302);
		expect(response.headers.get("Cache-Control")).toBe(
			"no-cache, no-store, must-revalidate",
		);
		expect(response.headers.get("location")).toBe(latestUrl);
		expect(response.headers.get("X-Plugin-Version")).toBe("1.10.0");
		expect(response.headers.get("X-Download-Count")).toBe("11");
		expect(statements.some((sql) => sql.includes("plugin_versions"))).toBe(
			false,
		);
		expect(statements.filter((sql) => sql.startsWith("UPDATE"))).toHaveLength(
			1,
		);
		// Counted toward the rolling 24-hour total too
		expect(recordDownload).toHaveBeenCalledTimes(1);
	});

	it.each(["1", "true"])(
		"redirects without counting a CI download (X-DevEx-CI: %s)",
		async (value) => {
			const response = await GET(
				request(undefined, { "X-DevEx-CI": value }),
				params,
			);

			expect(response.status).toBe(302);
			expect(response.headers.get("location")).toBe(latestUrl);
			expect(response.headers.get("X-Download-Count")).toBe("10");
			expect(statements.some((sql) => sql.startsWith("UPDATE"))).toBe(false);
			expect(recordDownload).not.toHaveBeenCalled();
		},
	);

	it("counts a download whose CI marker is not set", async () => {
		const response = await GET(
			request(undefined, { "X-DevEx-CI": "0" }),
			params,
		);

		expect(response.status).toBe(302);
		expect(statements.filter((sql) => sql.startsWith("UPDATE"))).toHaveLength(
			1,
		);
	});

	it("uses a pinned PluginVersion binary and preserves counters", async () => {
		const response = await GET(request("v1.9.0"), params);

		expect(response.status).toBe(302);
		expect(response.headers.get("location")).toBe(pinnedUrl);
		expect(response.headers.get("X-Plugin-Version")).toBe("1.9.0");
		expect(response.headers.get("X-Download-Count")).toBe("11");
		expect(response.headers.get("X-Plugin-Version")).toBe("1.9.0");
		expect(
			statements.filter((sql) => sql.includes("plugin_versions")),
		).toHaveLength(1);
		expect(statements.filter((sql) => sql.startsWith("UPDATE"))).toHaveLength(
			1,
		);
	});

	it("serves a pinned release for a platform the current release dropped", async () => {
		await db.orm.public.Plugin.where({ id: plugin.id }).updateFirst({
			platforms: ["macos"],
		});
		statements.length = 0;

		const response = await GET(request("1.9.0"), params);

		expect(response.status).toBe(302);
		expect(response.headers.get("location")).toBe(pinnedUrl);
	});

	it("still rejects an unsupported platform without a pinned version", async () => {
		await db.orm.public.Plugin.where({ id: plugin.id }).updateFirst({
			platforms: ["macos"],
		});
		statements.length = 0;

		const response = await GET(request(), params);

		expect(response.status).toBe(404);
		expect(statements.some((sql) => sql.startsWith("UPDATE"))).toBe(false);
	});

	it("supports latest as an explicit download version", async () => {
		await db.orm.public.PluginVersion.where({
			id: pinnedVersion.id,
		}).updateFirst({
			version: "1.10.0",
		});
		statements.length = 0;

		const response = await GET(request("latest"), params);

		expect(response.status).toBe(302);
		expect(response.headers.get("X-Plugin-Version")).toBe("1.10.0");
		expect(
			statements.filter((sql) => sql.includes("plugin_versions")),
		).toHaveLength(1);
	});

	it("returns 404 and does not count an unknown pinned version", async () => {
		const response = await GET(request("2.0.0"), params);

		expect(response.status).toBe(404);
		expect(statements.some((sql) => sql.startsWith("UPDATE"))).toBe(false);
	});

	it("returns 400 and does not count an invalid pinned version", async () => {
		const response = await GET(request("not-semver"), params);

		expect(response.status).toBe(400);
		expect(statements.some((sql) => sql.includes("plugin_versions"))).toBe(
			false,
		);
		expect(statements.some((sql) => sql.startsWith("UPDATE"))).toBe(false);
	});

	describe("on macOS", () => {
		const darwinUrl = "https://example.com/darwin-arm64.tar.gz";
		const pinnedDarwinUrl = "https://example.com/pinned-darwin-arm64.tar.gz";
		const darwinParams = {
			params: Promise.resolve({ id: plugin.name, platform: "darwin-arm64" }),
		};
		const darwinBinary = (url: string) => ({
			url,
			checksum: "c".repeat(64),
			size: 100,
			format: "tar.gz",
		});

		beforeEach(async () => {
			// Platforms are stored as "macos"; the route key says "darwin"
			await db.orm.public.Plugin.where({ id: plugin.id }).updateFirst({
				platforms: ["macos", "linux"],
				binaries: { "darwin-arm64": darwinBinary(darwinUrl) },
			});
			statements.length = 0;
			await db.orm.public.PluginVersion.where({
				id: pinnedVersion.id,
			}).updateFirst({
				binaries: { "darwin-arm64": darwinBinary(pinnedDarwinUrl) },
			});
			statements.length = 0;
		});

		it("downloads the latest darwin binary without a pinned version", async () => {
			const response = await GET(request(), darwinParams);

			expect(response.status).toBe(302);
			expect(response.headers.get("location")).toBe(darwinUrl);
			expect(statements.filter((sql) => sql.startsWith("UPDATE"))).toHaveLength(
				1,
			);
		});

		it("downloads a pinned darwin binary", async () => {
			const response = await GET(request("1.9.0"), darwinParams);

			expect(response.status).toBe(302);
			expect(response.headers.get("location")).toBe(pinnedDarwinUrl);
		});
	});

	it.each([
		"https://registry.devex.sh/api/v1/plugins/package-manager-apt/download/linux-amd64",
		"http://localhost/api/v1/plugins/apt/download/linux-amd64?version=1.0.0",
	])("refuses to redirect back into the download route (%s)", async (url) => {
		await db.orm.public.Plugin.where({ id: plugin.id }).updateFirst({
			binaries: { "linux-amd64": { url, checksum: "", size: 1 } },
		});
		statements.length = 0;

		const response = await GET(request(), params);

		expect(response.status).toBe(502);
		expect(response.headers.get("location")).toBeNull();
		expect(statements.some((sql) => sql.startsWith("UPDATE"))).toBe(false);
		expect(recordDownload).not.toHaveBeenCalled();
	});
});

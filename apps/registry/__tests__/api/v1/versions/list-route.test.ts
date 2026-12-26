import { NextRequest } from "next/server";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { db, statements } from "@/__tests__/database";

vi.mock("@/lib/error-handler", () => ({
	safeDatabase: vi.fn((operation: () => Promise<unknown>) => operation()),
	withErrorHandling: vi.fn((handler: unknown) => handler),
}));

import { GET } from "@/app/api/v1/plugins/[id]/versions/route";
import { redis } from "@/lib/redis";

const plugin = {
	id: "plugin-1",
	name: "package-manager-apt",
	shortName: "apt",
	latestVersion: "1.10.0",
	description: "apt",
	type: "package-manager",
};

const publishedAt = new Date("2026-10-27T00:00:00.000Z");
const binaries = {
	"linux-amd64": {
		url: "https://example.com/amd64",
		checksum: "a".repeat(64),
		size: 100,
		format: "tar.gz",
	},
};
const releases = [
	{
		version: "1.9.0",
		tag: "v1.9.0",
		prerelease: false,
		publishedAt,
		binaries,
	},
	{
		version: "1.10.0",
		tag: "v1.10.0",
		prerelease: false,
		publishedAt,
		binaries: {
			...binaries,
			"darwin-arm64": {
				...binaries["linux-amd64"],
				url: "https://example.com/arm64",
			},
		},
	},
];

function request(include?: string): NextRequest {
	const url = new URL(
		"http://localhost/api/v1/plugins/package-manager-apt/versions",
	);
	if (include) url.searchParams.set("include", include);
	return new NextRequest(url);
}

function params(id = "package-manager-apt") {
	return { params: Promise.resolve({ id }) };
}

describe("GET /api/v1/plugins/[id]/versions", () => {
	beforeEach(async () => {
		vi.clearAllMocks();
		await redis.disconnect();
		await db.orm.public.Plugin.create(plugin);
		await db.orm.public.PluginVersion.createAll(
			[
				...releases,
				{
					...releases[0],
					version: "1.0.0-rc.1",
					tag: "v1.0.0-rc.1",
					prerelease: true,
				},
			].map((row) => ({ ...row, pluginId: plugin.id })),
		);
		statements.length = 0;
	});

	it("lists stable versions newest first with their platforms", async () => {
		const response = await GET(request(), params());
		const body = await response.json();

		expect(response.status).toBe(200);
		expect(response.headers.get("Cache-Control")).toBe(
			"public, max-age=60, s-maxage=240, must-revalidate",
		);
		expect(response.headers.get("Vercel-Cache-Tag")).toBe(
			"plugin:package-manager-apt,plugins,registry",
		);
		expect(
			body.versions.map((item: { version: string }) => item.version),
		).toEqual(["1.10.0", "1.9.0"]);
		expect(body.versions[0]).toEqual({
			version: "1.10.0",
			tag: "v1.10.0",
			prerelease: false,
			publishedAt: publishedAt.toISOString(),
			platforms: ["linux-amd64", "darwin-arm64"],
		});
		expect(statements.at(-1)?.split("WHERE")[1]).toContain("prerelease");
	});

	it("includes prereleases only when requested and sorts them by semver", async () => {
		await db.orm.public.PluginVersion.create({
			pluginId: plugin.id,
			version: "1.0.0",
			tag: "v1.0.0",
			prerelease: false,
			publishedAt,
			binaries,
		});
		const response = await GET(request("prerelease"), params());
		const body = await response.json();

		expect(
			body.versions.map((item: { version: string }) => item.version),
		).toEqual(["1.10.0", "1.9.0", "1.0.0", "1.0.0-rc.1"]);
		expect(statements.at(-1)?.split("WHERE")[1]).not.toContain("prerelease");
	});

	it("resolves a plugin by shortName after a name miss", async () => {
		const response = await GET(request(), params("apt"));

		expect(response.status).toBe(200);
		expect(
			(await response.json()).versions.map(
				(v: { version: string }) => v.version,
			),
		).toEqual(["1.10.0", "1.9.0"]);
	});

	it("returns 404 for an unknown plugin without querying versions", async () => {
		const response = await GET(request(), params("unknown"));

		expect(response.status).toBe(404);
		expect(statements.some((sql) => sql.includes("plugin_versions"))).toBe(
			false,
		);
	});
});

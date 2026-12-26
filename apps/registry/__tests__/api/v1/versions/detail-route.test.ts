import { NextRequest } from "next/server";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { db, statements } from "@/__tests__/database";

vi.mock("@/lib/error-handler", () => ({
	safeDatabase: vi.fn((operation: () => Promise<unknown>) => operation()),
	withErrorHandling: vi.fn((handler: unknown) => handler),
}));

import { GET } from "@/app/api/v1/plugins/[id]/versions/[version]/route";
import { redis } from "@/lib/redis";

const plugin = {
	id: "plugin-1",
	name: "package-manager-apt",
	shortName: "apt",
	latestVersion: "1.10.0",
	description: "apt",
	type: "package-manager",
};
const versionDetail = {
	version: "1.10.0",
	tag: "packages/package-manager-apt/v1.10.0",
	prerelease: false,
	publishedAt: new Date("2026-10-27T00:00:00.000Z"),
	releaseUrl: "https://github.com/jameswlane/devex/releases/tag/v1.10.0",
	checksumsUrl: "https://example.com/checksums.txt",
	commitSha: "e4b080e81501ec61c8400df004bc55cb10eee34d",
	sdkVersion: "1.0.0",
	apiVersion: "1.0.0",
	binaries: {
		"linux-amd64": {
			url: "https://example.com/amd64.tar.gz",
			checksum: "a".repeat(64),
			size: 100,
			format: "tar.gz",
			archiveEntry: "devex-plugin-apt",
		},
	},
};

function request(version: string): NextRequest {
	return new NextRequest(
		`http://localhost/api/v1/plugins/package-manager-apt/versions/${version}`,
	);
}

function params(version: string, id = "package-manager-apt") {
	return { params: Promise.resolve({ id, version }) };
}

describe("GET /api/v1/plugins/[id]/versions/[version]", () => {
	beforeEach(async () => {
		vi.clearAllMocks();
		await redis.disconnect();
		await db.orm.public.Plugin.create(plugin);
		await db.orm.public.PluginVersion.create({
			pluginId: plugin.id,
			...versionDetail,
		});
		statements.length = 0;
	});

	it("returns the full release record", async () => {
		const response = await GET(request("1.10.0"), params("1.10.0"));
		const body = await response.json();

		expect(response.status).toBe(200);
		expect(response.headers.get("Cache-Control")).toBe(
			"public, max-age=60, s-maxage=240, must-revalidate",
		);
		expect(response.headers.get("Vercel-Cache-Tag")).toBe(
			"plugin:package-manager-apt,plugins,registry",
		);
		expect(body).toEqual({
			plugin: plugin.name,
			...versionDetail,
			provides: [],
			roles: [],
			requires: [],
			// "1.0.0" is not an integer protocol version.
			api_version: null,
			publishedAt: versionDetail.publishedAt.toISOString(),
			meta: expect.any(Object),
		});
		expect(statements.at(-1)).toContain("commitSha");
	});

	it("resolves latest through Plugin.latestVersion", async () => {
		const response = await GET(request("latest"), params("latest"));

		expect(response.status).toBe(200);
		expect(await response.json()).toMatchObject({
			plugin: plugin.name,
			version: "1.10.0",
		});
	});

	it("accepts a leading v on a concrete version", async () => {
		const response = await GET(request("v1.10.0"), params("v1.10.0"));

		expect(response.status).toBe(200);
		expect(await response.json()).toMatchObject({
			plugin: plugin.name,
			version: "1.10.0",
		});
	});

	it("allows fetching a prerelease directly", async () => {
		await db.orm.public.PluginVersion.create({
			pluginId: plugin.id,
			...versionDetail,
			version: "1.11.0-rc.1",
			tag: "v1.11.0-rc.1",
			prerelease: true,
		});

		const response = await GET(request("1.11.0-rc.1"), params("1.11.0-rc.1"));
		const body = await response.json();

		expect(response.status).toBe(200);
		expect(body.prerelease).toBe(true);
		expect(body.version).toBe("1.11.0-rc.1");
	});

	it("returns 404 when the requested version does not exist", async () => {
		const response = await GET(request("2.0.0"), params("2.0.0"));

		expect(response.status).toBe(404);
	});

	it("returns 404 when latest has never been recorded", async () => {
		await db.orm.public.Plugin.where({ id: plugin.id }).updateFirst({
			latestVersion: null,
		});
		const response = await GET(request("latest"), params("latest"));

		expect(response.status).toBe(404);
		expect(statements.some((sql) => sql.includes("plugin_versions"))).toBe(
			false,
		);
	});

	it("returns 400 for an invalid version before querying the database", async () => {
		const response = await GET(request("not-semver"), params("not-semver"));

		expect(response.status).toBe(400);
		expect(statements).toEqual([]);
		expect(statements.some((sql) => sql.includes("plugin_versions"))).toBe(
			false,
		);
	});

	it("returns 404 for an unknown plugin", async () => {
		const response = await GET(request("1.10.0"), params("1.10.0", "unknown"));

		expect(response.status).toBe(404);
		expect(statements.some((sql) => sql.includes("plugin_versions"))).toBe(
			false,
		);
	});
});

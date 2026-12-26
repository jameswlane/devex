import {
	beforeStatement,
	connectionError,
	db,
	pg,
	statements,
} from "@/__tests__/database";
/**
 * @vitest-environment node
 */

import { NextRequest } from "next/server";
import {
	afterEach,
	beforeAll,
	beforeEach,
	describe,
	expect,
	it,
	vi,
} from "vitest";
import { GET } from "./route";

// Legacy rows may have neither a version nor binary metadata. Reproduce
// those rows only in this file's database, which has no other consumers.
beforeAll(async () => {
	await pg.exec(`ALTER TABLE plugins
 ALTER COLUMN version DROP NOT NULL, ALTER COLUMN version DROP DEFAULT,
 ALTER COLUMN binaries DROP NOT NULL, ALTER COLUMN binaries DROP DEFAULT`);
});

// Mock logger to suppress console output during tests
vi.mock("@/lib/logger", () => ({
	createApiError: vi.fn((error: any) => ({ error })),
	logDatabaseError: vi.fn(),
	logger: {
		info: vi.fn(),
		error: vi.fn(),
		warn: vi.fn(),
		debug: vi.fn(),
	},
}));

// Mock rate limiting
vi.mock("@/lib/rate-limit", () => ({
	withRateLimit: (handler: any) => handler,
	RATE_LIMIT_CONFIGS: {
		registry: {},
	},
}));

// Mock configuration; keep the real URLs so base_url is tested as shipped
vi.mock("@/lib/config", async (importOriginal) => ({
	REGISTRY_CONFIG: {
		...(await importOriginal<typeof import("@/lib/config")>()).REGISTRY_CONFIG,
		DEFAULT_CACHE_DURATION: 3600,
		CDN_CACHE_DURATION: 7200,
		REGISTRY_VERSION: "1.0.0",
	},
}));

describe("/api/v1/registry.json", () => {
	beforeEach(() => {
		vi.clearAllMocks();
	});

	afterEach(() => {});

	it("should return registry response with plugins", async () => {
		const mockPlugins = [
			{
				id: "test-plugin-1",
				name: "apt",
				type: "package-manager",
				description: "APT package manager",
				platforms: ["linux"],
				githubPath: "packages/package-manager-apt",
				githubUrl: "https://github.com/jameswlane/devex",
				status: "active",
				priority: 10,
				supports: {},
			},
		];

		await db.orm.public.Plugin.createAll(mockPlugins);

		const request = new NextRequest(
			"https://registry.devex.sh/api/v1/registry.json",
		);
		const response = await GET(request);
		const data = await response.json();

		expect(response.status).toBe(200);
		expect(data.base_url).toBe("https://registry.devex.sh/api/v1/plugins");
		expect(data).toHaveProperty("plugins");
		expect(data).toHaveProperty("last_updated");
		expect(data.plugins).toHaveProperty("package-manager-apt");
	});

	it("restores the registry version and per-plugin fields (#512)", async () => {
		await db.orm.public.Plugin.createAll([
			{
				id: "test-plugin-1",
				name: "tool-shell",
				type: "tool",
				description: "Shell configuration plugin",
				platforms: ["linux"],
				version: "0.2.4",
				githubPath: "packages/tool-shell",
				githubUrl: "https://github.com/jameswlane/devex",
				status: "active",
				priority: 7,
				supports: { setup: true, switch: true },
				dependencies: [],
				conflicts: [],
			},
			{
				id: "test-plugin-2",
				name: "tool-git",
				type: "tool",
				description: "Git plugin",
				platforms: ["linux"],
				githubPath: "packages/tool-git",
				githubUrl: "https://github.com/jameswlane/devex",
				status: "active",
				priority: 5,
				supports: {},
				dependencies: [],
				conflicts: [],
			},
		]);

		const response = await GET(
			new NextRequest("https://registry.devex.sh/api/v1/registry.json"),
		);
		const data = await response.json();

		expect(data.version).toBe("1.0.0");
		expect(data.plugins["tool-shell"]).toMatchObject({
			type: "tool",
			priority: 7,
			status: "active",
			supports: { setup: true, switch: true },
			release_tag: "packages/tool-shell/v0.2.4",
		});
		expect(data.plugins["tool-git"]).not.toHaveProperty("release_tag");
	});

	it("reports the recorded release tag over the fallback (#512)", async () => {
		await db.orm.public.Plugin.createAll([
			{
				id: "test-plugin-1",
				name: "tool-shell",
				type: "tool",
				description: "Shell configuration plugin",
				platforms: ["linux"],
				version: "0.2.4",
				githubPath: "packages/tool-shell",
				status: "active",
				priority: 7,
				supports: {},
				dependencies: [],
				conflicts: [],
			},
		]);

		await db.orm.public.PluginVersion.createAll([
			{ pluginId: "test-plugin-1", version: "0.2.4", tag: "recorded-tag" },
		]);

		const response = await GET(
			new NextRequest("https://registry.devex.sh/api/v1/registry.json"),
		);
		const data = await response.json();

		expect(data.plugins["tool-shell"].release_tag).toBe("recorded-tag");
	});

	it("should handle database errors gracefully", async () => {
		beforeStatement.mockImplementation(() => {
			throw connectionError();
		});
		const request = new NextRequest(
			"https://registry.devex.sh/api/v1/registry.json",
		);
		const response = await GET(request);

		expect(response.status).toBe(500);
	});

	it("should normalize plugin names correctly", async () => {
		const mockPlugins = [
			{
				id: "test-plugin-1",
				name: "apt",
				type: "package-manager",
				description: "APT package manager",
				platforms: ["linux"],
				githubPath: "packages/package-manager-apt",
				githubUrl: "https://github.com/jameswlane/devex",
				status: "active",
				priority: 10,
				supports: {},
			},
			{
				id: "test-plugin-2",
				name: "gnome",
				type: "desktop-environment",
				description: "GNOME desktop environment",
				platforms: ["linux"],
				githubPath: "packages/desktop-gnome",
				githubUrl: "https://github.com/jameswlane/devex",
				status: "active",
				priority: 10,
				supports: {},
			},
		];

		await db.orm.public.Plugin.createAll(mockPlugins);

		const request = new NextRequest(
			"https://registry.devex.sh/api/v1/registry.json",
		);
		const response = await GET(request);
		const data = await response.json();

		expect(data.plugins).toHaveProperty("package-manager-apt");
		expect(data.plugins).toHaveProperty("desktop-gnome");
		expect(data.plugins["package-manager-apt"].name).toBe(
			"package-manager-apt",
		);
		expect(data.plugins["desktop-gnome"].name).toBe("desktop-gnome");
	});

	it("should include proper cache headers", async () => {
		const request = new NextRequest(
			"https://registry.devex.sh/api/v1/registry.json",
		);
		const response = await GET(request);

		expect(response.headers.get("Cache-Control")).toBe(
			"public, max-age=60, s-maxage=240, must-revalidate",
		);
		expect(response.headers.get("Vercel-Cache-Tag")).toBe("plugins,registry");
		expect(response.headers.get("CDN-Cache-Control")).toBe(
			"public, max-age=240, must-revalidate",
		);
		expect(response.headers.get("X-Registry-Source")).toBe("database");
		expect(response.headers.get("X-Registry-Version")).toBe("1.0.0");
	});
});

// Test the helper functions separately
describe("extractPluginNameFromPath", () => {
	beforeEach(() => {
		vi.clearAllMocks();
	});

	it("should handle null githubPath and fall back to plugin name", async () => {
		// Test that null githubPath uses the short name as fallback
		await db.orm.public.Plugin.createAll([
			{
				id: "test-plugin-1",
				name: "apt",
				type: "package-manager",
				description: "Test plugin",
				platforms: ["linux"],
				githubPath: null,
				githubUrl: "https://github.com/jameswlane/devex",
				status: "active",
				priority: 10,
				supports: {},
			},
		]);

		const request = new NextRequest(
			"https://registry.devex.sh/api/v1/registry.json",
		);
		const response = await GET(request);
		const data = await response.json();

		// Should successfully return with short name when githubPath is null
		expect(response.status).toBe(200);
		expect(data.plugins).toHaveProperty("apt");
		expect(data.plugins["apt"].name).toBe("apt");
	});

	it("should extract name from valid githubPath", async () => {
		await db.orm.public.Plugin.createAll([
			{
				id: "extract-path-test-plugin",
				name: "test",
				type: "package-manager",
				description: "Test plugin",
				platforms: ["linux"],
				version: "1.0.0",
				githubPath: "packages/package-manager-test",
				githubUrl: "https://github.com/jameswlane/devex",
				status: "active",
				priority: 10,
				supports: {},
			},
		]);

		const request = new NextRequest(
			`https://registry.devex.sh/api/v1/registry.json?test=extract-path&t=${Date.now()}`,
		);
		const response = await GET(request);
		const data = await response.json();

		// Should extract full name from githubPath
		expect(response.status).toBe(200);
		expect(data.plugins).toHaveProperty("package-manager-test");
		expect(data.plugins["package-manager-test"].name).toBe(
			"package-manager-test",
		);
	});
});

describe("version handling", () => {
	beforeEach(() => {
		// Ensure clean mocks for each test in this describe block
		vi.clearAllMocks();
	});

	it("should use version from database field", async () => {
		const mockPlugins = [
			{
				id: "version-test-plugin-1",
				name: "apt",
				type: "package-manager",
				description: "APT package manager",
				platforms: ["linux"],
				version: "1.2.3",
				githubPath: "packages/package-manager-apt",
				githubUrl: "https://github.com/jameswlane/devex",
				status: "active",
				priority: 10,
				supports: {},
			},
		];

		await db.orm.public.Plugin.createAll(mockPlugins);

		const request = new NextRequest(
			`https://registry.devex.sh/api/v1/registry.json?test=version-extract&t=${Date.now()}`,
		);
		const response = await GET(request);
		const data = await response.json();

		expect(response.status).toBe(200);
		expect(data.plugins).toBeDefined();
		expect(data.plugins["package-manager-apt"]).toBeDefined();
		expect(data.plugins["package-manager-apt"].version).toBe("1.2.3");
	});

	it('should return "latest" when version is not set', async () => {
		const mockPlugins = [
			{
				id: "latest-test-plugin-1",
				name: "apt",
				type: "package-manager",
				description: "APT package manager",
				platforms: ["linux"],
				githubPath: "packages/package-manager-apt",
				githubUrl: "https://github.com/jameswlane/devex",
				status: "active",
				priority: 10,
				supports: {},
			},
		];

		await db.orm.public.Plugin.createAll(mockPlugins);

		expect(
			await db.orm.public.Plugin.where({ id: "latest-test-plugin-1" }).first(),
		).toMatchObject({ version: null, binaries: null });
		const request = new NextRequest(
			`https://registry.devex.sh/api/v1/registry.json?test=latest-version&t=${Date.now()}`,
		);
		const response = await GET(request);
		const data = await response.json();

		expect(response.status).toBe(200);
		expect(data.plugins).toBeDefined();
		expect(data.plugins["package-manager-apt"]).toBeDefined();
		expect(data.plugins["package-manager-apt"].version).toBe("latest");
	});

	it.each([
		["limit=abc"],
		["limit=-1"],
		["limit=0"],
		["offset=-5"],
		["offset=abc"],
	])("returns a 400 for %s without querying plugins (#484)", async (query) => {
		const { createApiError } = (await import("@/lib/logger")) as any;

		await GET(
			new NextRequest(
				`https://registry.devex.sh/api/v1/registry.json?${query}`,
			),
		);

		expect(createApiError).toHaveBeenCalledWith(
			"Invalid pagination parameters",
			400,
			undefined,
			expect.objectContaining({ issues: expect.any(Array) }),
			"/api/v1/registry.json",
		);
		expect(statements).toEqual([]);
	});
});

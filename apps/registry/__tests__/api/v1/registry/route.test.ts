import type { NextRequest } from "next/server";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { application, db, plugin, statements } from "@/__tests__/database";

// Mock Redis to avoid connection warnings
vi.mock("@/lib/redis", () => ({
	redis: {
		get: vi.fn(),
		set: vi.fn(),
		incr: vi.fn(),
		expire: vi.fn(),
		del: vi.fn(),
		exists: vi.fn(),
		mget: vi.fn(),
		mset: vi.fn(),
		ping: vi.fn(),
		disconnect: vi.fn(),
	},
	upstashRedis: {},
	ioRedisClient: {},
	createRedisStore: vi.fn(() => ({
		get: vi.fn(),
		set: vi.fn(),
		incr: vi.fn(),
		expire: vi.fn(),
		del: vi.fn(),
		exists: vi.fn(),
		mget: vi.fn(),
		mset: vi.fn(),
		ping: vi.fn(),
		disconnect: vi.fn(),
	})),
}));

// Rolling 24h download total, shared with /api/v1/stats
vi.mock("@/lib/download-stats", () => ({
	getDailyDownloads: vi.fn().mockResolvedValue(42),
}));

// Mock db-health
vi.mock("@/lib/db-health", () => ({
	dbCircuitBreaker: {
		execute: vi.fn((fn: () => Promise<unknown>) => fn()),
	},
	dbHealthMonitor: {
		checkHealth: vi.fn(),
	},
}));

// Mock rate limiting - define the mock implementation inline
vi.mock("@/lib/rate-limit", () => ({
	withRateLimit: vi.fn((handler) => handler),
	RATE_LIMIT_CONFIGS: {
		registry: { windowMs: 60000, maxRequests: 100 },
	},
}));

// Mock logger
vi.mock("@/lib/logger", () => ({
	logger: { debug: vi.fn(), info: vi.fn(), warn: vi.fn(), error: vi.fn() },
	logDatabaseError: vi.fn(),
	createApiError: vi.fn(() => new Response("Error", { status: 500 })),
}));

// Import route handler after all mocks are set up
import { GET } from "@/app/api/v1/registry/route";

const createMockRequest = (params: Record<string, string> = {}) => {
	const url = new URL("http://localhost/api/v1/registry");
	Object.entries(params).forEach(([key, value]) => {
		url.searchParams.set(key, value);
	});

	return {
		nextUrl: url,
	} as NextRequest;
};

describe("/api/v1/registry", () => {
	beforeEach(() => {
		vi.clearAllMocks();
	});

	describe("GET", () => {
		it("should return paginated registry data with default parameters", async () => {
			const req = createMockRequest();

			await db.orm.public.Plugin.create(mockPlugin);
			await db.orm.public.Application.create(mockApplication);
			await db.orm.public.Config.create(mockConfig);
			await db.orm.public.Stack.create(mockStack);
			const response = await GET(req);
			const data = await response.json();

			expect(response.status).toBe(200);
			expect(response.headers.get("Cache-Control")).toBe(
				"public, max-age=60, must-revalidate",
			);
			expect(response.headers.get("Vercel-CDN-Cache-Control")).toBe(
				"public, s-maxage=3600, stale-while-revalidate=86400",
			);
			expect(response.headers.get("Vercel-Cache-Tag")).toBe("plugins,registry");
			expect(data.base_url).toBe("https://registry.devex.sh/api/v1/plugins");
			expect(data).toHaveProperty("data");
			expect(data).toHaveProperty("pagination");
			expect(data).toHaveProperty("stats");
			expect(data.pagination.page).toBe(1);
			expect(data.pagination.limit).toBe(50);
		});

		it("reports live stats with the same definition as /api/v1/stats (#483)", async () => {
			await db.orm.public.Plugin.createAll(
				Array.from({ length: 25 }, (_, i) => ({
					...plugin(`p${i}`),
					status: i < 20 ? "active" : "deprecated",
					downloadCount: 1520,
				})),
			);
			await db.orm.public.Application.createAll(
				Array.from({ length: 40 }, (_, i) => ({
					...application(`a${i}`),
					supportsLinux: i < 36,
					supportsMacOS: i < 17,
					supportsWindows: i < 14,
				})),
			);
			await db.orm.public.Config.createAll(
				[0, 1, 2].map((i) => ({
					...mockConfig,
					name: `c${i}`,
					downloadCount: i === 0 ? 100 : 0,
				})),
			);
			await db.orm.public.Stack.createAll(
				[0, 1].map((i) => ({ ...mockStack, name: `s${i}`, downloadCount: 29 })),
			);
			const response = await GET(createMockRequest({ resource: "plugins" }));
			const data = await response.json();

			expect(data.stats.total).toEqual({
				applications: 40,
				plugins: 20,
				configs: 3,
				stacks: 2,
				all: 65,
			});
			expect(data.stats.platforms).toEqual({
				linux: 36,
				macos: 17,
				windows: 14,
			});
			expect(data.stats.activity).toEqual({
				totalDownloads: 38158,
				dailyDownloads: 42,
			});
		});

		it("should handle custom pagination parameters", async () => {
			const req = createMockRequest({ page: "2", limit: "25" });

			await db.orm.public.Plugin.createAll(
				Array.from({ length: 26 }, (_, i) => plugin(`p${i}`)),
			);
			const response = await GET(req);
			const data = await response.json();

			expect(data.pagination.page).toBe(2);
			expect(data.pagination.limit).toBe(25);
		});

		it("should filter by resource type", async () => {
			const req = createMockRequest({ resource: "plugins" });

			await db.orm.public.Plugin.create(mockPlugin);
			await db.orm.public.Application.create(mockApplication);
			const response = await GET(req);
			expect((await response.clone().json()).data.applications).toEqual([]);
			expect(response.status).toBe(200);
		});

		it("should enforce pagination limits", async () => {
			const req = createMockRequest({ limit: "200" });

			const response = await GET(req);
			const data = await response.json();
			expect(data.pagination.limit).toBe(100);
		});

		it("should include proper headers", async () => {
			const req = createMockRequest();

			const response = await GET(req);

			expect(response.headers.get("X-Registry-Source")).toBeDefined();
			expect(response.headers.get("X-Registry-Version")).toBeDefined();
			expect(response.headers.get("X-Pagination-Page")).toBe("1");
			expect(response.headers.get("X-Pagination-Limit")).toBe("50");
			expect(response.headers.get("Cache-Control")).toContain("public");
		});
	});

	describe("invalid query parameters (#484)", () => {
		it.each([
			[{ page: "abc" }],
			[{ limit: "abc" }],
			[{ page: "0" }],
			[{ limit: "-1" }],
			[{ resource: "bogus" }],
		])("returns 400 for %o without querying the database", async (params) => {
			const { createApiError } = (await import("@/lib/logger")) as any;
			createApiError.mockReturnValueOnce(
				new Response("Bad Request", { status: 400 }),
			);

			const response = await GET(createMockRequest(params));

			expect(response.status).toBe(400);
			expect(createApiError).toHaveBeenCalledWith(
				expect.any(String),
				400,
				undefined,
				expect.objectContaining({ issues: expect.any(Array) }),
				"/api/v1/registry",
			);
			expect(statements).toEqual([]);
		});
	});
});

// Mock data for tests
const mockPlugin = {
	name: "test-plugin",
	description: "Test plugin",
	type: "package-manager",
	priority: 50,
	status: "active",
	supports: { linux: true },
	platforms: ["linux"],
	githubUrl: "https://github.com/test/plugin",
	githubPath: "/path/to/plugin",
	downloadCount: 100,
	lastDownload: new Date(),
};

const mockApplication = {
	name: "test-app",
	description: "Test application",
	category: "development",
	official: true,
	default: false,
	tags: ["test"],
	desktopEnvironments: ["gnome"],
	githubPath: "/path/to/app",
	platforms: { install: [{ provider: "apt" }] },
};

const mockConfig = {
	name: "test-config",
	description: "Test config",
	category: "system",
	type: "yaml",
	platforms: ["linux"],
	content: { key: "value" },
	schema: null,
	githubPath: "/path/to/config",
	downloadCount: 50,
	lastDownload: new Date(),
};

const mockStack = {
	name: "test-stack",
	description: "Test stack",
	category: "web",
	applications: ["test-app"],
	configs: ["test-config"],
	plugins: ["test-plugin"],
	platforms: ["linux"],
	desktopEnvironments: ["gnome"],
	prerequisites: [],
	githubPath: "/path/to/stack",
	downloadCount: 25,
	lastDownload: new Date(),
};

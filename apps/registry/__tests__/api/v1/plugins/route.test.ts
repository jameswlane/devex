import type { NextRequest } from "next/server";
import { beforeEach, describe, expect, it, type Mock, vi } from "vitest";
import {
	beforeStatement,
	clearDatabase,
	connectionError,
	db,
	pg,
	plugin,
	statements,
} from "@/__tests__/database";

vi.mock("@/lib/transformation-service", () => ({
	transformationService: {
		transformPlugins: vi.fn(),
	},
}));

vi.mock("@/lib/validation", () => ({
	validatePaginationParams: vi.fn(() => ({
		success: true,
		data: { page: 1, limit: 50 },
	})),
	validateSearchQuery: vi.fn((val) => val),
}));

vi.mock("@/lib/filter-values", async (importOriginal) => ({
	...(await importOriginal<typeof import("@/lib/filter-values")>()),
	listPluginTypes: vi.fn(async () => [
		"installer",
		"package-manager",
		"system",
		"utility",
	]),
}));

vi.mock("@/lib/logger", () => ({
	logger: { debug: vi.fn(), info: vi.fn(), warn: vi.fn(), error: vi.fn() },
	createApiError: vi.fn(() => new Response("Error", { status: 500 })),
	logDatabaseError: vi.fn(),
}));

vi.mock("@/lib/config", () => ({
	REGISTRY_CONFIG: {
		pagination: {
			defaultLimit: 50,
			maxLimit: 100,
		},
	},
}));

// Import route handler after all mocks are set up
import { GET } from "@/app/api/v1/plugins/route";

// Get references to the mocked modules
const { transformationService: mockTransformationService } = (await import(
	"@/lib/transformation-service"
)) as unknown as any;
const { validatePaginationParams } = (await import(
	"@/lib/validation"
)) as unknown as any;

const createMockRequest = (params: Record<string, string> = {}) => {
	const url = new URL("http://localhost/api/v1/plugins");
	Object.entries(params).forEach(([key, value]) => {
		url.searchParams.set(key, value);
	});

	return {
		url: url.toString(),
	} as NextRequest;
};

const mockPlugin = {
	id: "plugin-1",
	name: "test-plugin",
	description: "Test plugin for package management",
	type: "package-manager",
	priority: 50,
	status: "active",
	supports: {
		linux: true,
		macos: true,
		windows: false,
	},
	platforms: ["linux", "macos"],
	githubUrl: "https://github.com/test/plugin",
	githubPath: "/path/to/plugin",
	downloadCount: 1500,
	lastDownload: new Date("2024-01-15"),
	createdAt: new Date(),
	updatedAt: new Date(),
	lastSynced: new Date(),
};

const mockFormattedPlugin = {
	name: "test-plugin",
	description: "Test plugin for package management",
	type: "package-manager",
	priority: 50,
	status: "active",
	supports: {
		linux: true,
		macos: true,
		windows: false,
	},
	platforms: ["linux", "macos"],
	githubUrl: "https://github.com/test/plugin",
	downloadCount: 1500,
	lastDownload: "2024-01-15T00:00:00.000Z",
};

const transformedNames = () =>
	mockTransformationService.transformPlugins.mock.calls[0][0].map(
		(row: { name: string }) => row.name,
	);
async function seedPage(size: number) {
	await clearDatabase();
	await db.orm.public.Plugin.createAll(
		Array.from({ length: size }, (_, i) =>
			plugin(`item-${String(i).padStart(4, "0")}`),
		),
	);
	mockTransformationService.transformPlugins.mockImplementationOnce(
		(rows: unknown[]) => rows,
	);
}
describe("/api/v1/plugins", () => {
	beforeEach(async () => {
		vi.clearAllMocks();

		await db.orm.public.Plugin.create(mockPlugin);
		statements.length = 0;
		mockTransformationService.transformPlugins.mockResolvedValue([
			mockFormattedPlugin,
		]);
		validatePaginationParams.mockReturnValue({
			success: true,
			data: { page: 1, limit: 50 },
		});
	});

	describe("GET", () => {
		it("should return paginated plugins with default parameters", async () => {
			const req = createMockRequest();

			const response = await GET(req);
			const data = await response.json();

			expect(response.status).toBe(200);
			expect(response.headers.get("Cache-Control")).toBe(
				"public, max-age=60, s-maxage=240, must-revalidate",
			);
			expect(response.headers.get("Vercel-Cache-Tag")).toBe("plugins,registry");
			expect(data).toHaveProperty("items");
			expect(data).toHaveProperty("pagination");
			expect(data).toHaveProperty("meta");

			expect(data.items).toHaveLength(1);
			expect(data.items[0]).toEqual(mockFormattedPlugin);

			expect(data.pagination).toEqual({
				total: 1,
				count: 1,
				limit: 50,
				offset: 0,
				page: 1,
				totalPages: 1,
				hasNext: false,
				hasPrevious: false,
			});

			expect(data.meta.source).toBe("database");
			expect(data.meta.version).toBe("2.1.0");
		});

		it("should handle pagination parameters correctly", async () => {
			validatePaginationParams.mockReturnValue({
				success: true,
				data: { page: 3, limit: 20 },
			});
			await seedPage(150);

			const req = createMockRequest({ page: "3", limit: "20" });
			const response = await GET(req);
			const data = await response.json();

			expect(data.pagination).toEqual({
				total: 150,
				count: 20,
				limit: 20,
				offset: 40, // (3-1) * 20
				page: 3,
				totalPages: 8,
				hasNext: true,
				hasPrevious: true,
			});

			expect(transformedNames()).toEqual(
				Array.from(
					{ length: 20 },
					(_, i) => `item-${String(i + 40).padStart(4, "0")}`,
				),
			);
		});

		it("should filter by plugin type correctly", async () => {
			await db.orm.public.Plugin.createAll([plugin("wrong")]);
			const req = createMockRequest({ type: "package-manager" });
			await GET(req);

			expect(transformedNames()).toEqual(["test-plugin"]);
		});

		it("should match a type case-insensitively to its stored value", async () => {
			await db.orm.public.Plugin.createAll([
				{ ...plugin("system"), type: "SYSTEM" },
			]);
			const req = createMockRequest({ type: "System" });
			await GET(req);

			expect(transformedNames()).toEqual(["system"]);
		});

		it("should reject an unsupported type with 400", async () => {
			const { createApiError } = (await import("@/lib/logger")) as unknown as {
				createApiError: Mock;
			};
			createApiError.mockReturnValueOnce(
				new Response("Error", { status: 400 }),
			);
			const req = createMockRequest({ type: "system-setup" });
			const response = await GET(req);

			expect(response.status).toBe(400);
			expect(createApiError).toHaveBeenCalledWith(
				"Unsupported plugin type: system-setup",
				400,
				"INVALID_FILTER",
				{
					parameter: "type",
					allowed: ["installer", "package-manager", "system", "utility"],
				},
				"/api/v1/plugins",
			);
			expect(statements).toEqual([]);
		});

		it("should filter by installer type correctly", async () => {
			await db.orm.public.Plugin.createAll([
				{ ...plugin("installer"), type: "installer" },
			]);
			const req = createMockRequest({ type: "installer" });
			await GET(req);

			expect(transformedNames()).toEqual(["installer"]);
		});

		it("should handle search queries correctly", async () => {
			await db.orm.public.Plugin.createAll([
				plugin("Package Manager Name"),
				{ ...plugin("description"), description: "PACKAGE MANAGER" },
			]);
			const req = createMockRequest({ search: "package manager" });
			await GET(req);

			expect(transformedNames()).toEqual([
				"Package Manager Name",
				"description",
			]);
		});

		it("should combine type and search filters correctly", async () => {
			await db.orm.public.Plugin.createAll([
				{ ...plugin("docker"), type: "installer" },
				{ ...plugin("description"), description: "DOCKER", type: "installer" },
				{ ...plugin("wrong"), type: "installer" },
				plugin("docker-wrong"),
			]);
			const req = createMockRequest({
				type: "installer",
				search: "docker",
			});
			await GET(req);

			expect(transformedNames()).toEqual(["description", "docker"]);
		});

		it("should order results by priority and name", async () => {
			await db.orm.public.Plugin.createAll([
				{ ...plugin("z"), priority: 1 },
				plugin("a"),
				{ ...plugin("b"), priority: 100 },
			]);
			const req = createMockRequest();
			await GET(req);

			expect(transformedNames()).toEqual(["z", "a", "test-plugin", "b"]);
		});

		it("should include proper headers", async () => {
			const req = createMockRequest();
			const response = await GET(req);

			expect(response.headers.get("Cache-Control")).toBe(
				"public, max-age=60, s-maxage=240, must-revalidate",
			);
			expect(response.headers.get("X-Total-Count")).toBe("1");
			expect(response.headers.get("X-Registry-Optimized")).toBe("true");
			expect(response.headers.get("X-API-Version")).toBe("2.1.0");
		});

		it("should handle validation errors for pagination", async () => {
			const mockError = { field: "limit", message: "Limit too high" };
			validatePaginationParams.mockReturnValue({
				success: false,
				error: mockError,
			});

			const { createApiError } = (await import("@/lib/logger")) as unknown as {
				createApiError: Mock<
					(
						...args: Parameters<typeof import("@/lib/logger").createApiError>
					) => Response
				>;
				logDatabaseError: Mock;
			};
			createApiError.mockReturnValue(
				new Response("Validation Error", { status: 400 }),
			);

			const req = createMockRequest({ limit: "500" });
			const response = await GET(req);

			expect(response.status).toBe(400);
			expect(createApiError).toHaveBeenCalledWith(
				"Invalid pagination parameters",
				400,
			);
		});

		it("should use transformation service for formatting plugins", async () => {
			const req = createMockRequest();
			await GET(req);

			expect(mockTransformationService.transformPlugins).toHaveBeenCalledWith([
				expect.objectContaining({
					...mockPlugin,
					downloadCount: 1500,
					lastDownload: mockPlugin.lastDownload,
				}),
			]);
		});

		it("should handle plugins with null download counts", async () => {
			const pluginWithNullDownloads = {
				...mockPlugin,
				downloadCount: null,
				lastDownload: null,
			};
			await pg.exec(
				`ALTER TABLE plugins ALTER COLUMN "downloadCount" DROP NOT NULL; UPDATE plugins SET "downloadCount"=NULL, "lastDownload"=NULL`,
			);

			const req = createMockRequest();
			await GET(req);

			expect(mockTransformationService.transformPlugins).toHaveBeenCalledWith([
				expect.objectContaining({
					...pluginWithNullDownloads,
					downloadCount: 0, // Should default to 0
					lastDownload: null,
				}),
			]);
		});

		it("should handle empty results correctly", async () => {
			await clearDatabase();
			mockTransformationService.transformPlugins.mockResolvedValue([]);

			const req = createMockRequest();
			const response = await GET(req);
			const data = await response.json();

			expect(data.items).toHaveLength(0);
			expect(data.pagination.total).toBe(0);
			expect(data.pagination.hasNext).toBe(false);
			expect(data.pagination.hasPrevious).toBe(false);
		});

		it("should handle database errors gracefully", async () => {
			const dbError = connectionError("Database connection failed");
			beforeStatement.mockImplementation(() => {
				throw dbError;
			});

			const { createApiError, logDatabaseError } = (await import(
				"@/lib/logger"
			)) as unknown as {
				createApiError: Mock<
					(
						...args: Parameters<typeof import("@/lib/logger").createApiError>
					) => Response
				>;
				logDatabaseError: Mock;
			};
			createApiError.mockReturnValue(
				new Response("Database Error", { status: 500 }),
			);

			const req = createMockRequest();
			const response = await GET(req);

			expect(response.status).toBe(500);
			expect(logDatabaseError).toHaveBeenCalledWith(dbError, "plugins_fetch");
			expect(createApiError).toHaveBeenCalledWith(
				"Failed to fetch plugins",
				500,
			);
		});

		it("should handle large result sets with proper pagination", async () => {
			await seedPage(500);
			validatePaginationParams.mockReturnValue({
				success: true,
				data: { page: 2, limit: 25 },
			});

			const req = createMockRequest({ page: "2", limit: "25" });
			const response = await GET(req);
			const data = await response.json();

			expect(data.pagination).toEqual({
				total: 500,
				count: 25,
				limit: 25,
				offset: 25, // (2-1) * 25
				page: 2,
				totalPages: 20,
				hasNext: true,
				hasPrevious: true,
			});
			expect(transformedNames()).toEqual(
				Array.from(
					{ length: 25 },
					(_, i) => `item-${String(i + 25).padStart(4, "0")}`,
				),
			);
		});

		it("should filter plugins by multiple criteria simultaneously", async () => {
			await db.orm.public.Plugin.createAll([
				...Array.from({ length: 22 }, (_, i) => ({
					...plugin(`system-${String(i).padStart(2, "0")}`),
					type: "utility",
					priority: i === 21 ? 1 : 10,
				})),
				plugin("system-other"),
				{ ...plugin("wrong"), type: "utility" },
			]);
			const req = createMockRequest({
				type: "utility",
				search: "system",
				page: "2",
				limit: "10",
			});

			validatePaginationParams.mockReturnValue({
				success: true,
				data: { page: 2, limit: 10 },
			});

			await GET(req);

			expect(transformedNames()).toEqual([
				"system-09",
				"system-10",
				"system-11",
				"system-12",
				"system-13",
				"system-14",
				"system-15",
				"system-16",
				"system-17",
				"system-18",
			]);
		});

		it("should preserve plugin metadata in transformation", async () => {
			const req = createMockRequest();
			await GET(req);

			const transformationCall =
				mockTransformationService.transformPlugins.mock.calls[0][0];
			expect(transformationCall[0]).toEqual(
				expect.objectContaining({
					name: mockPlugin.name,
					description: mockPlugin.description,
					type: mockPlugin.type,
					priority: mockPlugin.priority,
					status: mockPlugin.status,
					supports: mockPlugin.supports,
					platforms: mockPlugin.platforms,
					githubUrl: mockPlugin.githubUrl,
					downloadCount: mockPlugin.downloadCount,
					lastDownload: mockPlugin.lastDownload,
				}),
			);
		});
	});
});

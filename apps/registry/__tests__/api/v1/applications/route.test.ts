import type { NextRequest } from "next/server";
import { beforeEach, describe, expect, it, type Mock, vi } from "vitest";
import {
	application,
	clearDatabase,
	db,
	statements,
} from "@/__tests__/database";

vi.mock("@/lib/transformation-service", () => ({
	transformationService: {
		transformApplications: vi.fn(),
	},
}));

vi.mock("@/lib/validation", () => ({
	validatePaginationParams: vi.fn(() => ({
		success: true,
		data: { page: 1, limit: 50 },
	})),
	validatePlatform: vi.fn((val) => val),
	validateSearchQuery: vi.fn((val) => val),
}));

vi.mock("@/lib/filter-values", async (importOriginal) => ({
	...(await importOriginal<typeof import("@/lib/filter-values")>()),
	listApplicationCategories: vi.fn(async () => [
		"Databases",
		"Development Tools",
		"development",
	]),
}));

vi.mock("@/lib/logger", () => ({
	logger: { debug: vi.fn(), info: vi.fn(), warn: vi.fn(), error: vi.fn() },
	createApiError: vi.fn(() => new Response("Error", { status: 400 })),
}));

vi.mock("@/lib/error-handler", () => ({
	withErrorHandling: vi.fn((handler) => handler),
	safeDatabase: vi.fn((fn: () => Promise<unknown>) => fn()),
}));

// Import route handler after all mocks are set up
import { GET } from "@/app/api/v1/applications/route";

// Get references to the mocked modules
const { transformationService: mockTransformationService } = (await import(
	"@/lib/transformation-service"
)) as unknown as any;
const { validatePaginationParams } = (await import(
	"@/lib/validation"
)) as unknown as any;

const createMockRequest = (params: Record<string, string> = {}) => {
	const url = new URL("http://localhost/api/v1/applications");
	Object.entries(params).forEach(([key, value]) => {
		url.searchParams.set(key, value);
	});

	return {
		url: url.toString(),
		nextUrl: url,
	} as NextRequest;
};

import type { CreateInput } from "@prisma/orm-postgres/orm-client";
import type { Contract } from "@/prisma/contract/contract";

const mockApplication: CreateInput<Contract, "Application"> = {
	id: "app-1",
	name: "test-app",
	description: "Test application",
	category: "development",
	official: true,
	default: false,
	tags: ["test", "development"],
	desktopEnvironments: ["gnome"],
	githubUrl: "https://github.com/test/app",
	githubPath: "/path/to/app",
	// Stored as the YAML catalog writes it (scripts/sync-database.ts)
	platforms: {
		install: [
			{
				provider: "apt",
				platforms: ["debian"],
				official: true,
				apt: {
					packages: ["test-app"],
					options: { uninstall_command: "test-app" },
				},
			},
			{
				provider: "dnf",
				platforms: ["fedora"],
				dnf: { packages: ["test-app"] },
			},
			{
				provider: "brew",
				platforms: ["macos"],
				brew: { packages: ["test-app"] },
			},
		],
	},
	createdAt: new Date(),
	updatedAt: new Date(),
	lastSynced: new Date(),
};

const mockFormattedApplication = {
	name: "test-app",
	description: "Test application",
	category: "development",
	official: true,
	default: false,
	tags: ["test", "development"],
	platforms: {
		install: [
			{
				provider: "apt",
				platforms: ["debian"],
				official: true,
				apt: { packages: ["test-app"] },
			},
		],
	},
	githubUrl: "https://github.com/test/app",
};

const transformedNames = () =>
	mockTransformationService.transformApplications.mock.calls[0][0].map(
		(row: { name: string }) => row.name,
	);
async function seedPage(size: number) {
	await clearDatabase();
	await db.orm.public.Application.createAll(
		Array.from({ length: size }, (_, i) =>
			application(`item-${String(i).padStart(4, "0")}`),
		),
	);
	mockTransformationService.transformApplications.mockImplementationOnce(
		(rows: unknown[]) => rows,
	);
}
describe("/api/v1/applications", () => {
	beforeEach(async () => {
		vi.clearAllMocks();

		await db.orm.public.Application.create(mockApplication);
		statements.length = 0;
		mockTransformationService.transformApplications.mockResolvedValue([
			mockFormattedApplication,
		]);
		validatePaginationParams.mockReturnValue({
			success: true,
			data: { page: 1, limit: 50 },
		});
	});

	describe("GET", () => {
		it("should return paginated applications with default parameters", async () => {
			const req = createMockRequest();

			const response = await GET(req);
			const data = await response.json();

			expect(response.status).toBe(200);
			expect(data).toHaveProperty("items");
			expect(data).toHaveProperty("pagination");
			expect(data).toHaveProperty("meta");

			expect(data.items).toHaveLength(1);
			expect(data.items[0]).toEqual(mockFormattedApplication);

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
				data: { page: 2, limit: 25 },
			});
			await seedPage(100);

			const req = createMockRequest({ page: "2", limit: "25" });
			const response = await GET(req);
			const data = await response.json();

			expect(data.pagination).toEqual({
				total: 100,
				count: 25,
				limit: 25,
				offset: 25,
				page: 2,
				totalPages: 4,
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

		it("should filter by category correctly", async () => {
			await db.orm.public.Application.createAll([
				{ ...application("other"), category: "other" },
			]);
			const req = createMockRequest({ category: "development" });
			await GET(req);

			expect(transformedNames()).toEqual(["test-app"]);
		});

		it("should match a category case-insensitively to its stored value", async () => {
			await db.orm.public.Application.createAll([
				{ ...application("mysql"), category: "DATABASES" },
			]);
			const req = createMockRequest({ category: "databases" });
			const response = await GET(req);

			expect(response.status).toBe(200);
			expect(transformedNames()).toEqual(["mysql"]);
		});

		it("should reject an unsupported category with 400", async () => {
			const { createApiError } = await import("@/lib/logger");
			const req = createMockRequest({ category: "nope" });
			const response = await GET(req);

			expect(response.status).toBe(400);
			expect(createApiError).toHaveBeenCalledWith(
				"Unsupported category: nope",
				400,
				"INVALID_FILTER",
				{
					parameter: "category",
					allowed: ["Databases", "Development Tools", "development"],
				},
				"/api/v1/applications",
			);
			expect(statements).toEqual([]);
		});

		it("should reject an unsupported platform with 400", async () => {
			const { validatePlatform } = (await import(
				"@/lib/validation"
			)) as unknown as { validatePlatform: Mock };
			validatePlatform.mockReturnValueOnce(undefined);
			const req = createMockRequest({ platform: "amiga" });
			const response = await GET(req);

			expect(response.status).toBe(400);
			expect(statements).toEqual([]);
		});

		it("should filter by platform correctly", async () => {
			await db.orm.public.Application.createAll([
				{ ...application("supported"), supportsLinux: true },
			]);
			const req = createMockRequest({ platform: "linux" });
			await GET(req);

			expect(transformedNames()).toEqual(["supported"]);
		});

		it("should filter by macOS platform correctly", async () => {
			await db.orm.public.Application.createAll([
				{ ...application("supported"), supportsMacOS: true },
			]);
			const req = createMockRequest({ platform: "macos" });
			await GET(req);

			expect(transformedNames()).toEqual(["supported"]);
		});

		it("should filter by Windows platform correctly", async () => {
			await db.orm.public.Application.createAll([
				{ ...application("supported"), supportsWindows: true },
			]);
			const req = createMockRequest({ platform: "windows" });
			await GET(req);

			expect(transformedNames()).toEqual(["supported"]);
		});

		it("should handle search queries correctly", async () => {
			await db.orm.public.Application.createAll([
				application("Test Search Name"),
				{ ...application("tagged"), tags: ["test search"] },
				{ ...application("description"), description: "TEST SEARCH" },
			]);
			const req = createMockRequest({ search: "test search" });
			await GET(req);

			expect(transformedNames()).toEqual([
				"Test Search Name",
				"description",
				"tagged",
			]);
		});

		it("should combine multiple filters correctly", async () => {
			await db.orm.public.Application.createAll([
				{ ...application("editor"), supportsLinux: true },
				{ ...application("tagged"), tags: ["editor"], supportsLinux: true },
				{
					...application("another"),
					description: "EDITOR",
					supportsLinux: true,
				},
				application("editor-unsupported"),
				{
					...application("editor-system"),
					category: "system",
					supportsLinux: true,
				},
			]);
			const req = createMockRequest({
				category: "development",
				platform: "linux",
				search: "editor",
			});
			await GET(req);

			expect(transformedNames()).toEqual(["another", "editor", "tagged"]);
		});

		it("should include platform support information in response", async () => {
			const req = createMockRequest();
			const response = await GET(req);
			const data = await response.json();

			// Catalog v2 install options are embedded in the JSON platforms field
			expect(data.items[0]).toHaveProperty("platforms");
			expect(data.items[0].platforms).toHaveProperty("install");
			expect(Array.isArray(data.items[0].platforms.install)).toBe(true);
		});

		it("should order results correctly", async () => {
			await db.orm.public.Application.createAll([
				{ ...application("z-default"), default: true },
				{ ...application("b"), official: true },
				application("a"),
				{ ...application("z-both"), official: true, default: true },
			]);
			const req = createMockRequest();
			await GET(req);

			expect(transformedNames()).toEqual([
				"z-both",
				"z-default",
				"b",
				"test-app",
				"a",
			]);
		});

		it("should include proper headers", async () => {
			const req = createMockRequest();
			const response = await GET(req);

			expect(response.headers.get("Cache-Control")).toBe(
				"public, max-age=600, s-maxage=1200, stale-while-revalidate=1800",
			);
			expect(response.headers.get("X-Total-Count")).toBe("1");
			expect(response.headers.get("X-Registry-Optimized")).toBe("true");
			expect(response.headers.get("X-API-Version")).toBe("2.1.0");
		});

		it("should handle validation errors for pagination", async () => {
			const mockError = { field: "page", message: "Invalid page number" };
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

			const req = createMockRequest({ page: "invalid" });
			const response = await GET(req);

			expect(response.status).toBe(400);
			expect(createApiError).toHaveBeenCalledWith(
				"Invalid pagination parameters",
				400,
				undefined,
				mockError,
				"/api/v1/applications",
			);
		});

		it("should use transformation service for formatting applications", async () => {
			const req = createMockRequest();
			await GET(req);

			expect(
				mockTransformationService.transformApplications,
			).toHaveBeenCalledWith([
				expect.objectContaining({
					name: "test-app",
					description: "Test application",
					category: "development",
					official: true,
					default: false,
					tags: ["test", "development"],
					desktopEnvironments: ["gnome"],
					githubPath: "/path/to/app",
					platforms: {
						install: [
							{
								provider: "apt",
								platforms: ["debian"],
								official: true,
								apt: {
									packages: ["test-app"],
									options: { uninstall_command: "test-app" },
								},
							},
							{
								provider: "dnf",
								platforms: ["fedora"],
								dnf: { packages: ["test-app"] },
							},
							{
								provider: "brew",
								platforms: ["macos"],
								brew: { packages: ["test-app"] },
							},
						],
					},
				}),
			]);
		});

		it("should handle empty results correctly", async () => {
			await clearDatabase();
			mockTransformationService.transformApplications.mockResolvedValue([]);

			const req = createMockRequest();
			const response = await GET(req);
			const data = await response.json();

			expect(data.items).toHaveLength(0);
			expect(data.pagination.total).toBe(0);
			expect(data.pagination.hasNext).toBe(false);
			expect(data.pagination.hasPrevious).toBe(false);
		});

		it("should handle large result sets with proper pagination", async () => {
			await seedPage(1000);
			validatePaginationParams.mockReturnValue({
				success: true,
				data: { page: 5, limit: 20 },
			});

			const req = createMockRequest({ page: "5", limit: "20" });
			const response = await GET(req);
			const data = await response.json();

			expect(data.pagination).toEqual({
				total: 1000,
				count: 20,
				limit: 20,
				offset: 80, // (5-1) * 20
				page: 5,
				totalPages: 50,
				hasNext: true,
				hasPrevious: true,
			});
			expect(transformedNames()).toEqual(
				Array.from(
					{ length: 20 },
					(_, i) => `item-${String(i + 80).padStart(4, "0")}`,
				),
			);
		});
	});
});

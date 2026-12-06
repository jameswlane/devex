import type { NextRequest } from "next/server";
import { describe, expect, it, vi } from "vitest";

vi.mock("@/lib/prisma", () => ({
	prisma: { application: { findUnique: vi.fn() } },
}));

vi.mock("@/lib/error-handler", () => ({
	withErrorHandling: vi.fn((handler) => handler),
	safeDatabase: vi.fn((fn: () => Promise<unknown>) => fn()),
}));

vi.mock("@/lib/cache-invalidation", () => ({
	invalidateOnDataChange: vi.fn(),
	withCacheInvalidation: vi.fn((handler) => handler),
}));

vi.mock("@/lib/logger", () => ({
	logger: { debug: vi.fn(), info: vi.fn(), warn: vi.fn(), error: vi.fn() },
	createApiError: vi.fn(() => new Response("Error", { status: 404 })),
}));

import { GET } from "@/app/api/v1/applications/[id]/route";

const { prisma } = (await import("@/lib/prisma")) as unknown as {
	prisma: { application: { findUnique: ReturnType<typeof vi.fn> } };
};

describe("GET /api/v1/applications/[id]", () => {
	it("serves catalog v2 install options unchanged, like the list response (#479, #857)", async () => {
		prisma.application.findUnique.mockResolvedValue({
			id: "app_mysql",
			name: "MySQL",
			platforms: {
				install: [
					{
						provider: "docker",
						official: true,
						docker: { packages: ["mysql:8.4"] },
					},
				],
				depends_on: ["docker"],
			},
		});

		const response = await GET({} as NextRequest, {
			params: Promise.resolve({ id: "MySQL" }),
		});
		const data = await response.json();

		expect(response.headers.get("Cache-Control")).toBe(
			"public, max-age=60, must-revalidate",
		);
		expect(response.headers.get("Vercel-CDN-Cache-Control")).toBe(
			"public, s-maxage=1200, stale-while-revalidate=1800",
		);
		expect(response.headers.get("Vercel-Cache-Tag")).toBe(
			"application:app_mysql,applications,registry",
		);
		expect(response.headers.get("Vary")).toBe("Accept-Encoding");
		expect(data.platforms).toEqual({
			install: [
				{
					provider: "docker",
					official: true,
					docker: { packages: ["mysql:8.4"] },
				},
			],
			depends_on: ["docker"],
		});
	});

	it("builds an ASCII cache tag from application.id for non-ASCII or comma names", async () => {
		prisma.application.findUnique.mockResolvedValue({
			id: "clx123abc",
			name: "東京,app",
			platforms: {},
		});

		const response = await GET({} as NextRequest, {
			params: Promise.resolve({ id: "東京,app" }),
		});

		expect(response.status).toBe(200);
		expect(response.headers.get("Vercel-Cache-Tag")).toBe(
			"application:clx123abc,applications,registry",
		);
	});
});

import type { NextRequest } from "next/server";
import { describe, expect, it, vi } from "vitest";
import { application, db, statements } from "@/__tests__/database";

vi.mock("@/lib/auth/require-api-key", () => ({
	ADMIN_API_KEY_ENV: "REGISTRY_ADMIN_API_KEY",
	withApiKey: vi.fn((_env, handler) => handler),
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
	createApiError: vi.fn(() => new Response("Error", { status: 400 })),
}));

import { PUT } from "@/app/api/v1/applications/[id]/route";
import { POST } from "@/app/api/v1/applications/route";
import { platformSupportFlags } from "@/lib/application-platforms";

const jsonRequest = (body: unknown) =>
	({ json: async () => body }) as unknown as NextRequest;

describe("application writes keep the platform columns in sync (#494)", () => {
	it("reads the OS family from arch- and libc-qualified platforms (#983)", () => {
		expect(
			platformSupportFlags({
				install: [
					{ provider: "npm", platforms: ["linux:glibc", "macos/arm64"] },
					{ provider: "mise", platforms: ["windows/amd64"] },
				],
			}),
		).toEqual({
			supportsLinux: true,
			supportsMacOS: true,
			supportsWindows: true,
		});
	});

	it("derives the columns from the stored catalog v2 platforms", () => {
		expect(
			platformSupportFlags({
				install: [{ provider: "apt", platforms: ["debian", "ubuntu"] }],
			}),
		).toEqual({
			supportsLinux: true,
			supportsMacOS: false,
			supportsWindows: false,
		});
		expect(platformSupportFlags({ install: [{ provider: "docker" }] })).toEqual(
			{
				supportsLinux: true,
				supportsMacOS: true,
				supportsWindows: true,
			},
		);
		expect(platformSupportFlags(undefined)).toEqual({
			supportsLinux: false,
			supportsMacOS: false,
			supportsWindows: false,
		});
	});

	it("POST sets supportsLinux for a new Linux app", async () => {
		await POST(
			jsonRequest({
				name: "bat",
				description: "cat clone",
				category: "development",
				platforms: {
					install: [{ provider: "apt", platforms: ["linux"] }],
				},
			}),
		);

		expect(
			await db.orm.public.Application.where({ name: "bat" }).first(),
		).toMatchObject({
			supportsLinux: true,
			supportsMacOS: false,
			supportsWindows: false,
		});
	});

	it("PUT recomputes the columns when platforms change", async () => {
		await db.orm.public.Application.create({
			...application("bat"),
			supportsLinux: true,
		});
		await PUT(
			jsonRequest({
				platforms: {
					install: [{ provider: "winget", platforms: ["windows"] }],
				},
			}),
			{
				params: Promise.resolve({ id: "bat" }),
			},
		);

		expect(
			await db.orm.public.Application.where({ name: "bat" }).first(),
		).toMatchObject({
			supportsLinux: false,
			supportsMacOS: false,
			supportsWindows: true,
		});
	});

	it("PUT leaves the columns alone when platforms are not sent", async () => {
		await db.orm.public.Application.create({
			...application("bat"),
			supportsLinux: true,
		});
		await PUT(jsonRequest({ description: "new" }), {
			params: Promise.resolve({ id: "bat" }),
		});

		expect(
			await db.orm.public.Application.where({ name: "bat" }).first(),
		).toMatchObject({ description: "new", supportsLinux: true });
		expect(
			statements.find((sql) => sql.startsWith("UPDATE"))?.split("RETURNING")[0],
		).not.toContain("supportsLinux");
	});
});

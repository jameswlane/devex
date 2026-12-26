import { db } from "@/__tests__/database";
/**
 * @vitest-environment node
 */

import { NextRequest } from "next/server";
import { beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("@/lib/auth/require-api-key", () => ({
	ADMIN_API_KEY_ENV: "REGISTRY_ADMIN_API_KEY",
	withApiKey: (_env: string, handler: unknown) => handler,
}));

vi.mock("@/lib/cache-invalidation", () => ({
	invalidateOnDataChange: vi.fn(),
}));

const { POST: createPlugin } = await import("@/app/api/v1/plugins/route");
const { POST: createApplication } = await import(
	"@/app/api/v1/applications/route"
);

const post = (path: string, body: unknown) =>
	new NextRequest(`http://localhost${path}`, {
		method: "POST",
		headers: {
			"content-type": "application/json",
			"x-request-id": "missing-test",
		},
		body: JSON.stringify(body),
	});

// Lookup routes accept names, never cuids (#497)
describe("Location headers on create", () => {
	beforeEach(() => vi.clearAllMocks());

	it("points a created plugin at its name", async () => {
		const response = await createPlugin(
			post("/api/v1/plugins", {
				name: "tool shell/x",
				description: "Shell",
				type: "tool",
			}),
		);

		expect(response.headers.get("Location")).toBe(
			"/api/v1/plugins/tool%20shell%2Fx",
		);
	});

	it("points a created application at its name", async () => {
		const response = await createApplication(
			post("/api/v1/applications", {
				name: "git",
				description: "Version control",
				category: "development",
			}),
		);

		expect(response.headers.get("Location")).toBe("/api/v1/applications/git");
	});
});

it.each(["plugins", "applications"])(
	"returns 409 for a duplicate %s name",
	async (resource) => {
		const create = resource === "plugins" ? createPlugin : createApplication;
		const request = () =>
			post(`/api/v1/${resource}`, {
				name: "dupe",
				description: "test",
				type: "tool",
				category: "dev",
			});
		expect((await create(request())).ok).toBe(true);
		const response = await create(request());
		expect(response.status).toBe(409);
		expect((await response.json()).error.code).toBe("CONFLICT");
	},
);
it.each(["plugins", "applications"])(
	"returns 404 when updating or deleting a missing row in %s",
	async (resource) => {
		const { PUT, DELETE } =
			resource === "plugins"
				? await import("@/app/api/v1/plugins/[id]/route")
				: await import("@/app/api/v1/applications/[id]/route");
		const ctx = { params: Promise.resolve({ id: "missing" }) };
		for (const [op, handler] of [
			["update", PUT],
			["delete", DELETE],
		] as const) {
			const response = await handler(
				post(`/api/v1/${resource}/missing`, { description: "new" }),
				ctx,
			);
			expect(response.status).toBe(404);
			expect(response.headers.get("x-request-id")).toBe("missing-test");
			expect((await response.json()).error).toMatchObject({
				message: "Resource not found",
				code: "NOT_FOUND",
				requestId: "missing-test",
				path: `${op}-${resource.slice(0, -1)}`,
			});
		}
	},
);
it("applies the baseline to an empty database including foreign keys", async () => {
	expect(await db.orm.public.Plugin.all()).toEqual([]);
	await expect(
		db.orm.public.PluginVersion.create({
			pluginId: "unknown",
			version: "1",
			tag: "v1",
		}),
	).rejects.toMatchObject({ sqlState: "23503" });
});

it.each(["plugins", "applications"])(
	"returns 422 for a value too long for its %s column",
	async (resource) => {
		const create = resource === "plugins" ? createPlugin : createApplication;
		const response = await create(
			post(`/api/v1/${resource}`, {
				name: "x".repeat(5000),
				description: "test",
				type: "tool",
				category: "dev",
			}),
		);
		expect(response.status).toBe(422);
		expect(await response.json()).toMatchObject({
			error: { code: "VALIDATION_ERROR" },
		});
	},
);

it.each(["plugins", "applications"])(
	"returns 400 for malformed or non-object JSON in %s create and update",
	async (resource) => {
		const create = resource === "plugins" ? createPlugin : createApplication;
		const { PUT: update } =
			resource === "plugins"
				? await import("@/app/api/v1/plugins/[id]/route")
				: await import("@/app/api/v1/applications/[id]/route");
		const ctx = { params: Promise.resolve({ id: "missing" }) };

		for (const rawBody of ["{bad", "null"]) {
			const makeRequest = (method: "POST" | "PUT", path: string) =>
				new NextRequest(`http://localhost${path}`, {
					method,
					headers: { "content-type": "application/json" },
					body: rawBody,
				});

			for (const response of [
				await create(makeRequest("POST", `/api/v1/${resource}`)),
				await update(makeRequest("PUT", `/api/v1/${resource}/missing`), ctx),
			]) {
				expect(response.status).toBe(400);
				expect((await response.json()).error).toMatchObject({
					code: "INVALID_REQUEST",
					message: "Request body must be a valid JSON object",
				});
			}
		}
	},
);

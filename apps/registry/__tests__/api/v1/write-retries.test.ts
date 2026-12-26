/**
 * @vitest-environment node
 */

import { NextRequest } from "next/server";
import { beforeEach, describe, expect, it, vi } from "vitest";
import {
	application,
	beforeStatement,
	connectionError,
	db,
	plugin,
	statements,
} from "@/__tests__/database";

vi.mock("@/lib/auth/require-api-key", () => ({
	ADMIN_API_KEY_ENV: "REGISTRY_ADMIN_API_KEY",
	withApiKey: (_env: string, handler: unknown) => handler,
}));

vi.mock("@/lib/cache-invalidation", () => ({
	invalidateOnDataChange: vi.fn(),
}));

const { invalidateOnDataChange } = await import("@/lib/cache-invalidation");
const { POST: createApplication } = await import(
	"@/app/api/v1/applications/route"
);
const { PUT: updateApplication, DELETE: deleteApplication } = await import(
	"@/app/api/v1/applications/[id]/route"
);
const { PUT: updatePlugin, DELETE: deletePlugin } = await import(
	"@/app/api/v1/plugins/[id]/route"
);

const jsonRequest = (method: string, path: string, body?: unknown) =>
	new NextRequest(`http://localhost${path}`, {
		method,
		headers: body ? { "content-type": "application/json" } : undefined,
		body: body ? JSON.stringify(body) : undefined,
	});

const params = (id: string) => ({ params: Promise.resolve({ id }) });

interface WriteCase {
	name: string;
	operation: "create" | "update" | "delete";
	resource: "application" | "plugin";
	writeSql: RegExp;
	seed?: () => Promise<string>;
	invoke: () => Promise<Response>;
}

const cases: WriteCase[] = [
	{
		name: "POST /api/v1/applications",
		operation: "create",
		resource: "application",
		writeSql: /\bINSERT INTO\b.*"applications"/i,
		invoke: () =>
			createApplication(
				jsonRequest("POST", "/api/v1/applications", {
					name: "git",
					description: "Version control",
					category: "development",
				}),
			),
	},
	{
		name: "PUT /api/v1/applications/[id]",
		operation: "update",
		resource: "application",
		writeSql: /\bUPDATE\b.*"applications"/i,
		seed: async () =>
			(await db.orm.public.Application.create(application("git"))).id,
		invoke: () =>
			updateApplication(
				jsonRequest("PUT", "/api/v1/applications/git", {
					description: "Updated",
				}),
				params("git"),
			),
	},
	{
		name: "DELETE /api/v1/applications/[id]",
		operation: "delete",
		resource: "application",
		writeSql: /\bDELETE FROM\b.*"applications"/i,
		seed: async () =>
			(await db.orm.public.Application.create(application("git"))).id,
		invoke: () =>
			deleteApplication(
				jsonRequest("DELETE", "/api/v1/applications/git"),
				params("git"),
			),
	},
	{
		name: "PUT /api/v1/plugins/[id]",
		operation: "update",
		resource: "plugin",
		writeSql: /\bUPDATE\b.*"plugins"/i,
		seed: async () =>
			(await db.orm.public.Plugin.create(plugin("tool-git"))).id,
		invoke: () =>
			updatePlugin(
				jsonRequest("PUT", "/api/v1/plugins/tool-git", {
					description: "Updated",
				}),
				params("tool-git"),
			),
	},
	{
		name: "DELETE /api/v1/plugins/[id]",
		operation: "delete",
		resource: "plugin",
		writeSql: /\bDELETE FROM\b.*"plugins"/i,
		seed: async () =>
			(await db.orm.public.Plugin.create(plugin("tool-git"))).id,
		invoke: () =>
			deletePlugin(
				jsonRequest("DELETE", "/api/v1/plugins/tool-git"),
				params("tool-git"),
			),
	},
];

describe("registry write retry policy", () => {
	beforeEach(() => {
		vi.mocked(invalidateOnDataChange).mockClear();
	});

	it.each(cases)(
		"does not retry $name on a connection error",
		async ({ writeSql, seed, invoke }) => {
			await seed?.();
			statements.length = 0;

			let faulted = false;
			beforeStatement.mockImplementation((sql) => {
				if (!faulted && writeSql.test(sql)) {
					faulted = true;
					throw connectionError();
				}
			});

			const response = await invoke();

			expect(response.status).toBe(503);
			expect(statements.filter((sql) => writeSql.test(sql))).toHaveLength(1);
			expect(invalidateOnDataChange).not.toHaveBeenCalled();
		},
	);

	it.each(cases)(
		"invalidates cache once after $name succeeds",
		async ({ operation, resource, seed, invoke }) => {
			const seededId = await seed?.();

			const response = await invoke();

			expect(response.ok).toBe(true);
			const id = seededId ?? (await response.json()).application.id;
			expect(invalidateOnDataChange).toHaveBeenCalledTimes(1);
			expect(invalidateOnDataChange).toHaveBeenCalledWith(
				operation,
				resource,
				id,
			);
		},
	);
});

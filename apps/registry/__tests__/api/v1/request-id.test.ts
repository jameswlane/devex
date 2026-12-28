import { NextRequest } from "next/server";
import {
	afterEach,
	beforeEach,
	describe,
	expect,
	it,
	type MockInstance,
	vi,
} from "vitest";

const requestState = vi.hoisted(() => ({ headers: new Headers() }));

vi.mock("next/headers", () => ({
	headers: async () => requestState.headers,
}));

vi.mock("@/lib/prisma", () => ({
	get prisma() {
		throw new Error("database is down");
	},
}));

vi.mock("@/lib/cache-revalidation", async (importOriginal) => ({
	...(await importOriginal<typeof import("@/lib/cache-revalidation")>()),
	revalidateStatsCaches: async () => {
		throw new Error("cache is down");
	},
}));

import { GET as handleNotFound } from "@/app/api/[...path]/route";
import {
	POST as createApplication,
	GET as getApplications,
} from "@/app/api/v1/applications/route";
import { GET as downloadPlugin } from "@/app/api/v1/plugins/[id]/download/[platform]/route";
import { POST as recordRelease } from "@/app/api/v1/plugins/[id]/releases/route";
import { POST as createPlugin } from "@/app/api/v1/plugins/route";
import { GET as getRegistryJson } from "@/app/api/v1/registry.json/route";
import { GET as streamRegistry } from "@/app/api/v1/registry-stream/route";
import { POST as revalidate } from "@/app/api/v1/revalidate/route";
import { logger } from "@/lib/logger";

const ADMIN_KEY = "test-admin-key";
const UUID_PATTERN =
	/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

interface ErrorBody {
	success: false;
	error: {
		code: string;
		message: string;
		requestId: string;
	};
}

interface RouteCase {
	name: string;
	expectedStatus: number;
	call: (requestId: string) => Promise<Response>;
}

function makeRequest(
	path: string,
	{
		method = "GET",
		requestId,
		token,
		body,
	}: {
		method?: string;
		requestId?: string;
		token?: string;
		body?: unknown;
	} = {},
): NextRequest {
	const headers: Record<string, string> = {};
	if (requestId !== undefined) {
		headers["x-request-id"] = requestId;
	}
	if (token !== undefined) {
		headers.authorization = `Bearer ${token}`;
	}
	if (body !== undefined) {
		headers["content-type"] = "application/json";
	}
	const req = new NextRequest(`http://localhost${path}`, {
		method,
		headers,
		body: body === undefined ? undefined : JSON.stringify(body),
	});
	requestState.headers = req.headers;
	return req;
}

const routeCases: RouteCase[] = [
	{
		name: "POST /api/v1/plugins {}",
		expectedStatus: 400,
		call: (requestId) =>
			createPlugin(
				makeRequest("/api/v1/plugins", {
					method: "POST",
					requestId,
					token: ADMIN_KEY,
					body: {},
				}),
			),
	},
	{
		name: "POST /api/v1/applications {}",
		expectedStatus: 400,
		call: (requestId) =>
			createApplication(
				makeRequest("/api/v1/applications", {
					method: "POST",
					requestId,
					token: ADMIN_KEY,
					body: {},
				}),
			),
	},
	{
		name: "GET /api/v1/applications?platform=bogus",
		expectedStatus: 400,
		call: (requestId) =>
			getApplications(
				makeRequest("/api/v1/applications?platform=bogus", { requestId }),
			),
	},
	{
		name: "GET /api/v1/plugins/x/download/bogus",
		expectedStatus: 400,
		call: (requestId) =>
			downloadPlugin(
				makeRequest("/api/v1/plugins/x/download/bogus", { requestId }),
				{ params: Promise.resolve({ id: "x", platform: "bogus" }) },
			),
	},
	{
		name: "GET /api/nope",
		expectedStatus: 404,
		call: (requestId) =>
			handleNotFound(makeRequest("/api/nope", { requestId }), {
				params: Promise.resolve({ path: ["nope"] }),
			}),
	},
];

/** Errors whose body clients already read, so only the header has the ID. */
const ownBodyCases: (RouteCase & { body: unknown; logged?: string })[] = [
	{
		name: "GET /api/v1/registry.json with the database down",
		expectedStatus: 500,
		body: { error: "Failed to load plugin registry" },
		logged: "Database error occurred",
		call: (requestId) =>
			getRegistryJson(makeRequest("/api/v1/registry.json", { requestId })),
	},
	{
		name: "GET /api/v1/registry-stream with the database down",
		expectedStatus: 500,
		body: { error: "Failed to stream plugin registry" },
		logged: "Database error occurred",
		call: (requestId) =>
			streamRegistry(makeRequest("/api/v1/registry-stream", { requestId })),
	},
	{
		name: "GET /api/v1/registry-stream from a client that cannot stream",
		expectedStatus: 400,
		body: {
			error:
				"Client does not support streaming. Use format=json for compatibility.",
		},
		call: (requestId) => {
			const request = makeRequest("/api/v1/registry-stream", { requestId });
			request.headers.set("user-agent", "MSIE 6.0");
			return streamRegistry(request);
		},
	},
	{
		name: "POST /api/v1/plugins/x/releases without a signature",
		expectedStatus: 401,
		body: {
			success: false,
			error: {
				code: "UNAUTHORIZED",
				message: "Invalid release signature or timestamp",
			},
		},
		call: (requestId) =>
			recordRelease(
				makeRequest("/api/v1/plugins/x/releases", {
					method: "POST",
					requestId,
					body: {},
				}),
				{ params: Promise.resolve({ id: "x" }) },
			),
	},
	...(
		[
			[null, 400, "Request body must be a valid JSON object"],
			[
				{ type: "bogus" },
				400,
				"Invalid 'type' parameter. Use: tag, path, stats, entity, all, plugin-cdn, or registry-cdn",
			],
			[{ type: "tag" }, 400, "Missing or invalid 'tags' array"],
			[{ type: "path" }, 400, "Missing 'path' parameter"],
			[{ type: "entity" }, 400, "Missing entity.type or entity.id"],
			[{ type: "stats" }, 500, "Cache revalidation failed"],
		] as const
	).map(([body, expectedStatus, error]) => ({
		name: `POST /api/v1/revalidate ${JSON.stringify(body)}`,
		expectedStatus,
		body: { error },
		logged: expectedStatus === 500 ? "Cache revalidation failed" : undefined,
		call: (requestId: string) =>
			revalidate(
				makeRequest("/api/v1/revalidate", {
					method: "POST",
					requestId,
					token: ADMIN_KEY,
					body,
				}),
			),
	})),
];

describe("x-request-id propagation on error responses", () => {
	let errorSpy: MockInstance<typeof logger.error>;
	let warnSpy: MockInstance<typeof logger.warn>;

	beforeEach(() => {
		vi.stubEnv("REGISTRY_ADMIN_API_KEY", ADMIN_KEY);
		vi.stubEnv("REVALIDATE_API_KEY", ADMIN_KEY);
		vi.stubEnv("REGISTRY_RELEASE_WEBHOOK_SECRET", "test-secret");
		errorSpy = vi.spyOn(logger, "error").mockImplementation(() => {});
		warnSpy = vi.spyOn(logger, "warn").mockImplementation(() => {});
		vi.spyOn(logger, "info").mockImplementation(() => {});
	});

	afterEach(() => {
		vi.restoreAllMocks();
		vi.unstubAllEnvs();
	});

	it.each(routeCases)(
		"preserves caller x-request-id for $name",
		async ({ expectedStatus, call }) => {
			const sentId = "req-123";
			const response = await call(sentId);
			const body = (await response.json()) as ErrorBody;

			expect(response.status).toBe(expectedStatus);
			expect(response.headers.get("X-Request-ID")).toBe(sentId);
			expect(body.error.requestId).toBe(sentId);
			expect(errorSpy).toHaveBeenCalledWith(
				"API error response",
				expect.objectContaining({ requestId: sentId }),
			);
		},
	);

	it.each(ownBodyCases)(
		"returns the caller's ID in the header and keeps the body of $name",
		async ({ expectedStatus, body, logged, call }) => {
			const response = await call("req-123");

			expect(response.status).toBe(expectedStatus);
			expect(response.headers.get("X-Request-ID")).toBe("req-123");
			expect(await response.json()).toEqual(body);
			if (logged) {
				expect(errorSpy).toHaveBeenCalledWith(
					logged,
					expect.objectContaining({ requestId: "req-123" }),
					expect.any(Error),
				);
			}
		},
	);

	it.each([
		["spaces", "bad request id"],
		["over 128 characters", "a".repeat(129)],
	])(
		"replaces a malformed x-request-id (%s) with a UUID",
		async (_label, badId) => {
			const response = await handleNotFound(
				makeRequest("/api/nope", { requestId: badId }),
				{ params: Promise.resolve({ path: ["nope"] }) },
			);
			const body = (await response.json()) as ErrorBody;
			const returnedId = response.headers.get("X-Request-ID");

			expect(response.status).toBe(404);
			expect(returnedId).toMatch(UUID_PATTERN);
			expect(returnedId).not.toBe(badId);
			expect(body.error.requestId).toBe(returnedId);
			expect(errorSpy).toHaveBeenCalledWith(
				"API error response",
				expect.objectContaining({ requestId: returnedId }),
			);
		},
	);

	it("preserves caller x-request-id on 401 from the API key guard", async () => {
		const sentId = "req-auth-401";
		const response = await createPlugin(
			makeRequest("/api/v1/plugins", {
				method: "POST",
				requestId: sentId,
				body: {},
			}),
		);
		const body = (await response.json()) as ErrorBody;

		expect(response.status).toBe(401);
		expect(response.headers.get("X-Request-ID")).toBe(sentId);
		expect(body.error.requestId).toBe(sentId);
		expect(warnSpy).toHaveBeenCalledWith(
			"Unauthorized request to protected endpoint",
			expect.objectContaining({ requestId: sentId }),
		);
	});

	it("preserves caller x-request-id on 503 when the API key is not configured", async () => {
		vi.stubEnv("REGISTRY_ADMIN_API_KEY", "");
		const sentId = "req-auth-503";
		const response = await createPlugin(
			makeRequest("/api/v1/plugins", {
				method: "POST",
				requestId: sentId,
				body: {},
			}),
		);
		const body = (await response.json()) as ErrorBody;

		expect(response.status).toBe(503);
		expect(response.headers.get("X-Request-ID")).toBe(sentId);
		expect(body.error.requestId).toBe(sentId);
		expect(errorSpy).toHaveBeenCalledWith(
			"API key guard misconfigured: secret is not set",
			expect.objectContaining({ requestId: sentId }),
		);
	});
});

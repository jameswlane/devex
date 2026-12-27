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

import { GET as handleNotFound } from "@/app/api/[...path]/route";
import {
	POST as createApplication,
	GET as getApplications,
} from "@/app/api/v1/applications/route";
import { GET as downloadPlugin } from "@/app/api/v1/plugins/[id]/download/[platform]/route";
import { POST as createPlugin } from "@/app/api/v1/plugins/route";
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

describe("x-request-id propagation on error responses", () => {
	let errorSpy: MockInstance<typeof logger.error>;
	let warnSpy: MockInstance<typeof logger.warn>;

	beforeEach(() => {
		vi.stubEnv("REGISTRY_ADMIN_API_KEY", ADMIN_KEY);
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

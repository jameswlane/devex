import { NextRequest, type NextResponse } from "next/server";
import {
	afterEach,
	beforeEach,
	describe,
	expect,
	it,
	type MockInstance,
	vi,
} from "vitest";
import {
	classifyError,
	isRetryableDatabaseError,
	RegistryErrorHandler,
	RequestValidationError,
	safeDatabase,
	withErrorHandling,
} from "@/lib/error-handler";
import { createApiError, logger } from "@/lib/logger";
import { resolveRequestId } from "@/lib/request-id";

const MISSING_TABLE_MESSAGE =
	'relation "public.plugin_versions" does not exist';
class SqlQueryError extends Error {
	readonly name = "SqlQueryError";
	constructor(
		message: string,
		readonly sqlState: string,
	) {
		super(message);
	}
}
function knownError(code: string, message = `Prisma failure ${code}`) {
	return code.includes(".")
		? Object.assign(new Error(message), { name: "RuntimeError", code })
		: new SqlQueryError(message, code);
}
function connectionError(message: string) {
	return Object.assign(new Error(message), {
		name: "SqlConnectionError",
		kind: "sql_connection",
	});
}
class ForeignSqlQueryError extends Error {
	readonly name = "SqlQueryError";
	constructor(
		message: string,
		readonly sqlState: string,
	) {
		super(message);
	}
}

interface ErrorBody {
	success: boolean;
	error: {
		code: string;
		message: string;
		details?: Record<string, unknown>;
		timestamp: string;
		requestId: string;
		path?: string;
	};
	meta: { version: string; environment: string };
}

async function readBody(response: NextResponse): Promise<ErrorBody> {
	return (await response.json()) as ErrorBody;
}

// Strings that must never reach a production response body.
const INTERNAL_MARKERS = [
	"prisma",
	"Prisma",
	"plugin_versions",
	"findUnique",
	"invocation",
	"stack",
	" at ",
	"PrismaClient",
];

function setNodeEnv(value: string) {
	Object.defineProperty(process.env, "NODE_ENV", {
		value,
		configurable: true,
		writable: true,
		enumerable: true,
	});
}

describe("error classification and responses", () => {
	const originalNodeEnv = process.env.NODE_ENV;
	let errorSpy: MockInstance<typeof logger.error>;

	beforeEach(() => {
		errorSpy = vi.spyOn(logger, "error").mockImplementation(() => {});
		vi.spyOn(logger, "warn").mockImplementation(() => {});
		vi.spyOn(logger, "info").mockImplementation(() => {});
	});

	afterEach(() => {
		vi.restoreAllMocks();
		setNodeEnv(originalNodeEnv ?? "test");
	});

	describe("classifyError", () => {
		it.each([
			["RUNTIME.NO_ROWS", 404, "NOT_FOUND"],
			["02000", 404, "NOT_FOUND"],
			["23505", 409, "CONFLICT"],
			["23503", 409, "CONFLICT"],
			["ORM.ARGUMENT_INVALID", 500, "INTERNAL_ERROR"],
			["22001", 422, "VALIDATION_ERROR"],
			["23502", 422, "VALIDATION_ERROR"],
			["42P01", 503, "SERVICE_UNAVAILABLE"],
			["42703", 503, "SERVICE_UNAVAILABLE"],
			["53300", 503, "SERVICE_UNAVAILABLE"],
			["DRIVER.CONNECTION_FAILED", 503, "SERVICE_UNAVAILABLE"],
			["08001", 503, "SERVICE_UNAVAILABLE"],
			["57014", 503, "SERVICE_UNAVAILABLE"],
			["57P01", 503, "SERVICE_UNAVAILABLE"],
			["40001", 503, "SERVICE_UNAVAILABLE"],
			["40P01", 503, "SERVICE_UNAVAILABLE"],
			["57P02", 503, "SERVICE_UNAVAILABLE"],
			["08006", 503, "SERVICE_UNAVAILABLE"],
			["DRIVER.NOT_CONNECTED", 503, "SERVICE_UNAVAILABLE"],
			["RUNTIME.TRANSACTION_TIMEOUT", 503, "SERVICE_UNAVAILABLE"],
			["08000", 503, "SERVICE_UNAVAILABLE"],
			["42601", 500, "INTERNAL_ERROR"],
			["XX000", 500, "INTERNAL_ERROR"],
		])("maps known request error %s to %i %s", (code, status, errorCode) => {
			const result = classifyError(knownError(code));
			expect(result.status).toBe(status);
			expect(result.code).toBe(errorCode);
			expect(result.prismaCode).toBe(code);
			expect(result.clientError).toBe(status < 500);
		});

		it.each([
			[
				"DRIVER.CONNECTION_FAILED",
				knownError(
					"DRIVER.CONNECTION_FAILED",
					"Can't reach database server at db.internal:5432",
				),
				503,
				"SERVICE_UNAVAILABLE",
			],
			[
				"SqlConnectionError",
				connectionError("driver exploded"),
				503,
				"SERVICE_UNAVAILABLE",
			],
			[
				"RUNTIME.INTERNAL",
				knownError("RUNTIME.INTERNAL", "engine panicked"),
				500,
				"INTERNAL_ERROR",
			],
			[
				"ORM.FIELD_UNKNOWN",
				knownError(
					"ORM.FIELD_UNKNOWN",
					"Invalid `prisma.orm.public.Plugin.all()` invocation: Unknown argument `bogus`",
				),
				500,
				"INTERNAL_ERROR",
			],
		])("maps %s to %i %s", (_name, error, status, errorCode) => {
			const result = classifyError(error);
			expect(result.status).toBe(status);
			expect(result.code).toBe(errorCode);
			expect(result.clientError).toBe(false);
		});

		it("classifies Prisma errors from another runtime copy by name", () => {
			const foreign = new ForeignSqlQueryError(MISSING_TABLE_MESSAGE, "42P01");
			expect(foreign).not.toBeInstanceOf(SqlQueryError);
			expect(classifyError(foreign)).toMatchObject({
				status: 503,
				code: "SERVICE_UNAVAILABLE",
				prismaCode: "42P01",
			});
		});

		it("does not turn an error whose message says 'invalid' into a 4xx", () => {
			const result = classifyError(new Error("Invalid state in cache layer"));
			expect(result.status).toBe(500);
			expect(result.code).toBe("INTERNAL_ERROR");
		});

		it("keeps explicit request validation errors as 422 with their message", () => {
			const result = classifyError(
				new RequestValidationError("version must be semver"),
			);
			expect(result).toMatchObject({
				status: 422,
				code: "VALIDATION_ERROR",
				message: "version must be semver",
				clientError: true,
			});
		});

		it("uses the resource name in client-facing messages", () => {
			expect(
				classifyError(knownError("RUNTIME.NO_ROWS"), { resource: "Plugin" }),
			).toMatchObject({ message: "Plugin not found" });
			expect(
				classifyError(knownError("23505"), { resource: "Plugin" }),
			).toMatchObject({ message: "Plugin already exists" });
		});
	});

	describe("isRetryableDatabaseError", () => {
		it.each([
			"DRIVER.CONNECTION_FAILED",
			"08001",
			"57014",
			"57P01",
			"53300",
			"40001",
			"40P01",
			"57P03",
			"08003",
		])("retries transient code %s", (code) => {
			expect(isRetryableDatabaseError(knownError(code))).toBe(true);
		});

		it.each(["23505", "23503", "RUNTIME.NO_ROWS", "42P01", "42703", "42601"])(
			"does not retry %s",
			(code) => {
				expect(isRetryableDatabaseError(knownError(code))).toBe(false);
			},
		);

		it("does not retry query validation errors or panics", () => {
			expect(
				isRetryableDatabaseError(knownError("ORM.FIELD_UNKNOWN", "bad query")),
			).toBe(false);
			expect(
				isRetryableDatabaseError(knownError("RUNTIME.INTERNAL", "panic")),
			).toBe(false);
		});
	});

	describe("safeDatabase", () => {
		it("fails fast on a missing table instead of retrying", async () => {
			const error = knownError("42P01", MISSING_TABLE_MESSAGE);
			const operation = vi.fn<() => Promise<never>>().mockRejectedValue(error);

			await expect(
				safeDatabase(operation, { operation: "fetch-plugin-version" }),
			).rejects.toBe(error);
			expect(operation).toHaveBeenCalledTimes(1);
		});
	});

	describe("production responses", () => {
		beforeEach(() => setNodeEnv("production"));

		it("answers the missing-table case with a generic 503", async () => {
			const error = new ForeignSqlQueryError(MISSING_TABLE_MESSAGE, "42P01");
			const response = RegistryErrorHandler.handleError(error, {
				operation: "fetch-plugin-version",
				requestId: "req-prod-1",
			});
			const body = await readBody(response);

			expect(response.status).toBe(503);
			expect(response.headers.get("X-Error-Code")).toBe("SERVICE_UNAVAILABLE");
			expect(response.headers.get("X-Request-ID")).toBe("req-prod-1");
			expect(body).toMatchObject({
				success: false,
				error: {
					code: "SERVICE_UNAVAILABLE",
					message: "Service temporarily unavailable, please retry later",
					requestId: "req-prod-1",
					path: "fetch-plugin-version",
					timestamp: expect.any(String),
				},
				meta: { environment: "production" },
			});
			expect(body.error.details).toBeUndefined();
		});

		it.each([
			knownError("42P01", MISSING_TABLE_MESSAGE),
			knownError("42703", "The column `plugins.sdk_version` does not exist"),
			knownError("42601", "Raw query failed: SELECT * FROM plugins"),
			knownError(
				"DRIVER.CONNECTION_FAILED",
				"Can't reach database server at db.internal:5432",
			),
			connectionError("driver exploded"),
			knownError("RUNTIME.INTERNAL", "engine panicked"),
			knownError(
				"ORM.FIELD_UNKNOWN",
				"Invalid `prisma.orm.public.Plugin.all()` invocation",
			),
			new Error("Validation failed: invalid input at prisma.plugin"),
			new TypeError("Cannot read properties of undefined (reading 'stack')"),
		])("does not leak internals for %p", async (error) => {
			const response = RegistryErrorHandler.handleError(error, {
				operation: "fetch-plugin-version",
			});
			const raw = JSON.stringify(await readBody(response));

			expect(response.status).toBeGreaterThanOrEqual(500);
			for (const marker of INTERNAL_MARKERS) {
				expect(raw).not.toContain(marker);
			}
			expect(raw).not.toContain(error.message);
		});

		it("keeps client-error responses free of Prisma details", async () => {
			const response = RegistryErrorHandler.handleError(
				knownError(
					"RUNTIME.NO_ROWS",
					"No PluginVersion found in table plugin_versions",
				),
				{ operation: "fetch-plugin-version", resource: "Plugin version" },
			);
			const body = await readBody(response);

			expect(response.status).toBe(404);
			expect(body.error.message).toBe("Plugin version not found");
			expect(JSON.stringify(body)).not.toContain("plugin_versions");
			expect(body.error.details).toBeUndefined();
		});

		it("strips caller-supplied details from 5xx responses", async () => {
			const response = await createApiError(
				"Database operation failed",
				500,
				undefined,
				{ query: "SELECT * FROM plugins" },
				"test",
			);
			const body = await readBody(response);
			expect(body.error.details).toBeUndefined();
		});

		it("keeps details on 4xx responses", async () => {
			const response = await createApiError(
				"Invalid platform format",
				400,
				undefined,
				{ field: "platform" },
			);
			const body = await readBody(response);
			expect(body.error.details).toEqual({ field: "platform" });
		});
	});

	describe("development responses", () => {
		beforeEach(() => setNodeEnv("development"));

		it("includes the underlying error to help debugging", async () => {
			const response = RegistryErrorHandler.handleError(
				knownError("42P01", MISSING_TABLE_MESSAGE),
				{ operation: "fetch-plugin-version" },
			);
			const body = await readBody(response);

			expect(response.status).toBe(503);
			expect(body.error.message).toBe(
				"Service temporarily unavailable, please retry later",
			);
			expect(body.error.details).toMatchObject({
				errorName: "SqlQueryError",
				errorMessage: MISSING_TABLE_MESSAGE,
				prismaCode: "42P01",
			});
		});
	});

	describe("request ids", () => {
		it("logs the internal error under the same requestId the client sees", async () => {
			setNodeEnv("production");
			const response = RegistryErrorHandler.handleError(
				knownError("42P01", MISSING_TABLE_MESSAGE),
				{ operation: "fetch-plugin-version" },
			);
			const body = await readBody(response);
			const requestId = body.error.requestId;

			expect(requestId).toMatch(/^[0-9a-f-]{36}$/);
			expect(response.headers.get("X-Request-ID")).toBe(requestId);
			expect(errorSpy).toHaveBeenCalledWith(
				"Prisma database error",
				expect.objectContaining({
					requestId,
					errorCode: "42P01",
					errorMessage: MISSING_TABLE_MESSAGE,
					operation: "fetch-plugin-version",
				}),
				expect.any(SqlQueryError),
			);
		});

		it("propagates a well-formed x-request-id through withErrorHandling", async () => {
			const handler = withErrorHandling(
				async () => {
					throw knownError("42P01", MISSING_TABLE_MESSAGE);
				},
				"fetch-plugin-version",
				false,
			);
			const response = await handler(
				new NextRequest(
					"https://registry.devex.sh/api/v1/plugins/x/versions/latest",
					{ headers: { "x-request-id": "edge-abc123" } },
				),
			);
			const body = await readBody(response);

			expect(response.status).toBe(503);
			expect(body.error.requestId).toBe("edge-abc123");
			expect(errorSpy).toHaveBeenCalledWith(
				"Prisma database error",
				expect.objectContaining({ requestId: "edge-abc123" }),
				expect.any(Error),
			);
		});

		it("replaces malformed request ids", () => {
			expect(resolveRequestId("req-1")).toBe("req-1");
			expect(resolveRequestId("bad id\nwith newline")).toMatch(
				/^[0-9a-f-]{36}$/,
			);
			expect(resolveRequestId(null)).toMatch(/^[0-9a-f-]{36}$/);
			expect(resolveRequestId("x".repeat(200))).toMatch(/^[0-9a-f-]{36}$/);
		});
	});
});

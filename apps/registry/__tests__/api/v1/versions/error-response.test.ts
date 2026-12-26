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
import { db, pg, statements } from "@/__tests__/database";

vi.mock("@/lib/rate-limit-redis", () => ({
	REDIS_RATE_LIMIT_CONFIGS: { default: {}, sync: {}, search: {}, registry: {} },
	withRedisRateLimit: (
		handler: (request: NextRequest) => Promise<NextResponse>,
	) => handler,
}));

import { GET } from "@/app/api/v1/plugins/[id]/versions/[version]/route";
import { logger } from "@/lib/logger";
import { redis } from "@/lib/redis";

const plugin = {
	id: "plugin-1",
	name: "package-manager-apt",
	shortName: "apt",
	latestVersion: "1.10.0",
	description: "apt",
	type: "package-manager",
};

const MISSING_TABLE_MESSAGE =
	'relation "public.plugin_versions" does not exist';
function setNodeEnv(value: string) {
	Object.defineProperty(process.env, "NODE_ENV", {
		value,
		configurable: true,
		writable: true,
		enumerable: true,
	});
}

describe("GET /api/v1/plugins/[id]/versions/latest with plugin_versions missing", () => {
	const originalNodeEnv = process.env.NODE_ENV;
	let errorSpy: MockInstance<typeof logger.error>;

	beforeEach(async () => {
		await redis.disconnect();
		errorSpy = vi.spyOn(logger, "error").mockImplementation(() => {});
		vi.spyOn(logger, "warn").mockImplementation(() => {});
		vi.spyOn(logger, "info").mockImplementation(() => {});
		await db.orm.public.Plugin.create(plugin);
		await pg.exec("ALTER TABLE plugin_versions RENAME TO missing_versions");
		setNodeEnv("production");
	});

	afterEach(async () => {
		await pg.exec("ALTER TABLE missing_versions RENAME TO plugin_versions");
		vi.restoreAllMocks();
		setNodeEnv(originalNodeEnv ?? "test");
	});

	it("answers 503 with a generic body and logs the cause with the requestId", async () => {
		const response = await GET(
			new NextRequest(
				"https://registry.devex.sh/api/v1/plugins/package-manager-apt/versions/latest",
			),
			{
				params: Promise.resolve({
					id: "package-manager-apt",
					version: "latest",
				}),
			},
		);
		const body = (await response.json()) as {
			success: boolean;
			error: { code: string; message: string; requestId: string };
		};

		expect(response.status).toBe(503);
		expect(body.success).toBe(false);
		expect(body.error.code).toBe("SERVICE_UNAVAILABLE");
		expect(body.error.message).toBe(
			"Service temporarily unavailable, please retry later",
		);
		const raw = JSON.stringify(body);
		expect(raw).not.toContain("plugin_versions");
		expect(raw).not.toContain("Prisma");
		expect(raw).not.toContain("VALIDATION_ERROR");

		// Not retried: a missing table fails the same way every time.
		expect(
			statements.filter((sql) => sql.includes("plugin_versions")),
		).toHaveLength(1);
		expect(errorSpy).toHaveBeenCalledWith(
			"Prisma database error",
			expect.objectContaining({
				requestId: body.error.requestId,
				errorCode: "42P01",
				errorMessage: MISSING_TABLE_MESSAGE,
			}),
			expect.any(Error),
		);
	});
});

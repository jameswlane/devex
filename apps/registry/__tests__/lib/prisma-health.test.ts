import { Pool } from "pg";
import {
	afterAll,
	beforeAll,
	beforeEach,
	describe,
	expect,
	it,
	vi,
} from "vitest";
import { connectionError, url } from "@/__tests__/database";
import { pingDatabase } from "@/lib/database";
import { createMonitoredPrismaClient } from "@/lib/database-monitoring";

const real =
	await vi.importActual<typeof import("@/lib/prisma")>("@/lib/prisma");
const { checkDatabaseHealth, poolManager } = real;
beforeAll(async () => {
	process.env.DATABASE_URL = url;
	await real.disconnectPrisma();
	await real.connectPrisma();
});
afterAll(() => real.disconnectPrisma());

describe("checkDatabaseHealth", () => {
	beforeEach(() => {
		vi.restoreAllMocks();
		poolManager.stop();
	});

	it("only retries transient SQL failures, even from another runtime bundle", async () => {
		const retry = {
			initialDelay: 0,
			maxDelay: 0,
			backoffFactor: 1,
			maxAttempts: 3,
		};
		const operation = vi
			.fn()
			.mockRejectedValueOnce({ name: "SqlQueryError", sqlState: "40001" })
			.mockRejectedValueOnce({ name: "SqlQueryError", sqlState: "23505" })
			.mockResolvedValue("unexpected");
		await expect(real.withRetry(operation, retry)).rejects.toMatchObject({
			sqlState: "23505",
		});
		expect(operation).toHaveBeenCalledTimes(2);
	});
	it("ends the supplied pool once and reconnects with a working client", async () => {
		const end = vi.spyOn(Pool.prototype, "end");
		const initial = real.prisma;
		await real.disconnectPrisma();
		await real.disconnectPrisma();
		expect(end).toHaveBeenCalledTimes(1);
		await real.connectPrisma();
		expect(real.prisma).not.toBe(initial);
		expect((await checkDatabaseHealth()).status).toBe("healthy");
	});
	it("records SQL statement activity on a monitored client", async () => {
		const monitored = createMonitoredPrismaClient(url);
		try {
			await pingDatabase(monitored.database.client);
			expect(monitored.getPerformanceStats()).toMatchObject({
				totalQueries: 1,
				queryDistribution: { SELECT: 1 },
			});
		} finally {
			await monitored.database.close();
		}
	});
	it("reports only measured values, with no placeholder pool metrics", async () => {
		const health = await checkDatabaseHealth();

		expect(Object.keys(health).sort()).toEqual(["latency", "status"]);
		expect(health.status).toBe("healthy");
		expect(health.latency).toBeGreaterThanOrEqual(0);
	});

	it("reports the error when the query fails", async () => {
		vi.spyOn(real.prisma, "query").mockImplementationOnce(() => {
			throw connectionError();
		});

		await expect(checkDatabaseHealth()).resolves.toEqual({
			status: "unhealthy",
			error: "connection refused",
		});
	});

	it("does not start background health polling unless explicitly opted in", async () => {
		const queryRaw = vi.spyOn(real.prisma, "query").mockImplementation(() => {
			throw connectionError();
		});
		const originalEnv = process.env;
		vi.useFakeTimers();
		let freshPoolManager: { stop: () => void } | undefined;
		try {
			process.env = { ...originalEnv, NODE_ENV: "development" };
			delete process.env.VERCEL;
			delete process.env.NEXT_PHASE;
			delete process.env.ENABLE_DB_HEALTH_POLLING;

			vi.resetModules();
			({ poolManager: freshPoolManager } =
				await vi.importActual<typeof real>("@/lib/prisma"));
			await vi.advanceTimersByTimeAsync(60_000);
			expect(queryRaw).not.toHaveBeenCalled();
			freshPoolManager.stop();

			process.env.ENABLE_DB_HEALTH_POLLING = "true";
			vi.resetModules();
			({ poolManager: freshPoolManager } =
				await vi.importActual<typeof real>("@/lib/prisma"));

			await vi.advanceTimersByTimeAsync(30_000);
			expect(queryRaw).toHaveBeenCalledTimes(1);
		} finally {
			freshPoolManager?.stop();
			process.env = originalEnv;
			vi.useRealTimers();
		}
	});
});

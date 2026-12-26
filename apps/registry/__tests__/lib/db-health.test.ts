import { beforeEach, describe, expect, it, vi } from "vitest";
import {
	beforeStatement,
	connectionError,
	statements,
} from "@/__tests__/database";

const redisHealth = vi.hoisted(() => vi.fn());

vi.mock("@/lib/redis", () => ({ checkRedisHealth: redisHealth }));

import { DatabaseHealthMonitor, DatabaseRecovery } from "@/lib/db-health";

describe("DatabaseHealthMonitor", () => {
	beforeEach(() => {
		vi.clearAllMocks();
		redisHealth.mockResolvedValue({
			status: "healthy",
			backend: "upstash",
			latency: 2,
		});
	});

	it("reports measured values only, with no write probe or pool numbers", async () => {
		const health = await new DatabaseHealthMonitor().checkHealth(true);

		expect(health.status).toBe("healthy");
		expect(health).not.toHaveProperty("connections");
		expect(Object.keys(health.latency)).toEqual(["read"]);
		expect(health.redis).toEqual({
			status: "healthy",
			backend: "upstash",
			latency: 2,
		});
		expect(statements).toEqual(["SELECT 1 AS ok"]);
	});

	it("is unhealthy when the database read fails", async () => {
		beforeStatement.mockImplementation(() => {
			throw connectionError();
		});

		const health = await new DatabaseHealthMonitor().checkHealth(true);

		expect(health.status).toBe("unhealthy");
		expect(health.errors[0]).toContain("connection refused");
	});

	it("is degraded when only Redis is the in-memory fallback", async () => {
		redisHealth.mockResolvedValue({ status: "unhealthy", backend: "memory" });

		const health = await new DatabaseHealthMonitor().checkHealth(true);

		expect(health.status).toBe("degraded");
		expect(health.redis?.backend).toBe("memory");
	});
});

describe("DatabaseRecovery", () => {
	it("recovers without closing the client other server bundles use", async () => {
		// The mocked module has no disconnectPrisma, so closing it would fail here.
		await expect(DatabaseRecovery.attemptRecovery()).resolves.toBe(true);
	});
});

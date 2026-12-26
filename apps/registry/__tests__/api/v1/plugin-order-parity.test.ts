import type { NextRequest } from "next/server";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { db, plugin } from "@/__tests__/database";

// #487: every endpoint that lists plugins must order them the same way.
// Lower priority numbers are preferred, so priority sorts ascending.

vi.mock("@/lib/redis", () => ({
	redis: { get: vi.fn(), set: vi.fn(), del: vi.fn() },
	upstashRedis: {},
	ioRedisClient: {},
	createRedisStore: vi.fn(() => ({})),
}));

vi.mock("@/lib/download-stats", () => ({
	getDailyDownloads: vi.fn().mockResolvedValue(0),
}));

vi.mock("@/lib/db-health", () => ({
	dbCircuitBreaker: {
		execute: vi.fn((fn: () => Promise<unknown>) => fn()),
	},
	dbHealthMonitor: { checkHealth: vi.fn() },
}));

vi.mock("@/lib/rate-limit", () => ({
	withRateLimit: vi.fn((handler) => handler),
	RATE_LIMIT_CONFIGS: { registry: {}, plugins: {}, api: {} },
}));

import { GET as getPlugins } from "@/app/api/v1/plugins/route";
import { GET as getRegistry } from "@/app/api/v1/registry/route";
import { registryService } from "@/lib/registry-service";

const ASCENDING_PRIORITY = ["brew-a", "brew-b", "brew-z"];
const names = (rows: { name: string }[]) => rows.map((row) => row.name);
describe("plugin priority order across endpoints (#487)", () => {
	beforeEach(async () => {
		await db.orm.public.Plugin.createAll(
			["brew-z", "brew-b", "brew-a"].map((name) => ({
				...plugin(name),
				priority: name === "brew-z" ? 95 : 5,
			})),
		);
	});
	it("/api/v1/registry sorts priority ascending", async () => {
		const url = new URL(
			"http://localhost/api/v1/registry?resource=plugins&limit=3",
		);
		const response = await getRegistry({ nextUrl: url } as NextRequest);

		expect(response.status).toBe(200);
		expect(names((await response.json()).data.plugins)).toEqual(
			ASCENDING_PRIORITY,
		);
	});

	it("/api/v1/plugins sorts priority ascending", async () => {
		const response = await getPlugins(
			new Request("http://localhost/api/v1/plugins?limit=3") as NextRequest,
		);

		expect(response.status).toBe(200);
		expect(names((await response.json()).items)).toEqual(ASCENDING_PRIORITY);
	});

	it("registry and plugins endpoints use the same order", async () => {
		const registry = await getRegistry({
			nextUrl: new URL("http://localhost/api/v1/registry?resource=plugins"),
		} as NextRequest);
		const registryOrder = names((await registry.json()).data.plugins);

		const plugins = await getPlugins(
			new Request("http://localhost/api/v1/plugins") as NextRequest,
		);
		const pluginsOrder = names((await plugins.json()).items);

		expect(registryOrder).toEqual(pluginsOrder);
	});

	it("registry search ranks preferred (low priority number) plugins first", async () => {
		const result = await registryService.searchRegistry({
			query: "brew",
			resource: "plugins",
			limit: 5,
		});

		expect(result.plugins.map((p) => p.name).at(-1)).toBe("brew-z");
		expect(result.plugins).toHaveLength(3);
	});
});

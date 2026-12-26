import { describe, expect, it } from "vitest";
import { db, plugin, statements } from "@/__tests__/database";
import { recordRegistryStatsSnapshot } from "../../lib/registry-stats";

describe("recordRegistryStatsSnapshot", () => {
	it("stores real download totals and never writes dailyDownloads", async () => {
		await db.orm.public.Plugin.createAll([
			{ ...plugin("active"), downloadCount: 20 },
			{ ...plugin("inactive"), downloadCount: 10, status: "deprecated" },
		]);
		await db.orm.public.Stack.create({
			name: "stack",
			description: "stack",
			category: "tools",
			platforms: [],
			applications: [],
			configs: [],
			plugins: [],
			desktopEnvironments: [],
			downloadCount: 7,
		});
		await recordRegistryStatsSnapshot(db);
		const first = await db.orm.public.RegistryStats.firstOrThrow();
		expect(first).toMatchObject({
			dailyDownloads: 0,
			totalDownloads: 37,
			totalPlugins: 1,
		});
		await db.orm.public.RegistryStats.where({ id: first.id }).updateFirst({
			dailyDownloads: 8,
		});
		await recordRegistryStatsSnapshot(db);
		expect(await db.orm.public.RegistryStats.all()).toEqual([
			{ ...first, dailyDownloads: 8 },
		]);
		for (const sql of statements.filter(
			(sql) => sql.startsWith("INSERT") && sql.includes("registry_stats"),
		))
			expect(sql.split("RETURNING")[0]).not.toContain("dailyDownloads");
	});
});

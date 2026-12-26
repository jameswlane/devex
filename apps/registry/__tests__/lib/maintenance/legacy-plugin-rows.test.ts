import { beforeEach, describe, expect, it, vi } from "vitest";
import { clearDatabase, db, plugin, statements } from "@/__tests__/database";
import {
	findLegacyPluginRows,
	removeLegacyPluginRows,
} from "@/lib/maintenance/legacy-plugin-rows";

const aliased = [
	{ id: "p-apt", name: "package-manager-apt", shortName: "apt" },
	{ id: "p-git", name: "tool-git", shortName: "git" },
];
const candidates = [
	{ id: "l-apt", name: "apt", downloadCount: 3 },
	{ id: "l-git", name: "git", downloadCount: 0 },
];

describe("legacy plugin rows", () => {
	beforeEach(async () => {
		await db.orm.public.Plugin.createAll(
			[...aliased, ...candidates].map((row) => ({
				...plugin(row.name),
				...row,
			})),
		);
	});
	it("only considers unreleased rows named after another plugin's short name", async () => {
		await db.orm.public.Plugin.createAll([
			{ ...plugin("tool-a"), shortName: "a" },
			{ ...plugin("tool-b"), shortName: "b" },
			{ ...plugin("a"), latestVersion: "v1" },
			{ ...plugin("b"), id: "b" },
			plugin("unrelated"),
		]);
		await db.orm.public.PluginVersion.create({
			pluginId: "b",
			tag: "v1",
			version: "1",
		});
		const rows = await findLegacyPluginRows(db);
		expect(rows.map((row) => [row.legacyName, row.pluginName])).toEqual([
			["apt", "package-manager-apt"],
			["git", "tool-git"],
		]);
	});

	it("reports without changing anything on a dry run", async () => {
		const result = await removeLegacyPluginRows(db, { apply: false });
		expect(result).toMatchObject({ applied: false });
		expect(result.rows).toHaveLength(2);
		expect(await db.orm.public.Plugin.all()).toHaveLength(4);
		expect(statements.some((sql) => sql.includes("DELETE"))).toBe(false);
	});

	it("merges download counts into the real plugin, then deletes the legacy rows", async () => {
		const result = await removeLegacyPluginRows(db, { apply: true });
		expect(result.applied).toBe(true);
		expect(statements.filter((sql) => sql.startsWith("UPDATE"))).toHaveLength(
			1,
		);
		expect(
			await db.orm.public.Plugin.orderBy((p) => p.id.asc())
				.select("id", "downloadCount")
				.all(),
		).toEqual([
			{ id: "p-apt", downloadCount: 3 },
			{ id: "p-git", downloadCount: 0 },
		]);
	});

	it("does nothing when there are no legacy rows", async () => {
		await clearDatabase();
		await db.orm.public.Plugin.createAll(
			aliased.map((row) => ({ ...plugin(row.name), ...row })),
		);
		const transaction = vi.spyOn(db, "transaction");
		const result = await removeLegacyPluginRows(db, { apply: true });
		expect(result).toEqual({ rows: [], applied: false });
		expect(transaction).not.toHaveBeenCalled();
	});
});
